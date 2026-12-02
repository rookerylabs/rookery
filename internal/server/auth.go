package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/oidc"
	"github.com/rookerylabs/rookery/internal/userstore"
)

const (
	sessionCookie     = "rookery_session"
	shareCookie       = "rookery_share"
	oidcCookie        = "rookery_oidc"
	defaultSessionTTL = 24 * time.Hour
	shareTTL          = 7 * 24 * time.Hour
	maxOIDCStates     = 1024
	maxAuthBodyBytes  = 64 << 10
)

// session is one logged-in browser or API token principal.
type session struct {
	user   string
	role   string
	nodes  []string // non-empty restricts API token access to listed node IDs
	expiry time.Time
}

// sessions stores active login tokens (in-memory or backed by SQLite).
// Expiry is sliding: authenticated activity pushes it out by the TTL.
type sessions struct {
	mu     sync.Mutex
	tokens map[string]*session
	ttl    time.Duration
	db     *sql.DB
}

type oidcState struct {
	nonce    string
	verifier string
	binding  string
	expiry   time.Time
}

type oidcStates struct {
	mu     sync.Mutex
	states map[string]oidcState
}

func newOIDCStates() *oidcStates {
	return &oidcStates{states: map[string]oidcState{}}
}

func (s *oidcStates) create(nonce, verifier, binding string) (string, error) {
	state, err := oidc.RandomToken()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.states {
		if now.After(v.expiry) {
			delete(s.states, k)
		}
	}
	if len(s.states) >= maxOIDCStates {
		return "", errors.New("too many pending OIDC logins")
	}
	s.states[state] = oidcState{
		nonce:    nonce,
		verifier: verifier,
		binding:  binding,
		expiry:   now.Add(10 * time.Minute),
	}
	return state, nil
}

func (s *oidcStates) take(state, binding string) (oidcState, bool) {
	if state == "" || binding == "" {
		return oidcState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.states[state]
	if !ok {
		return oidcState{}, false
	}
	if subtle.ConstantTimeCompare([]byte(v.binding), []byte(binding)) != 1 {
		return oidcState{}, false
	}
	delete(s.states, state)
	if time.Now().After(v.expiry) {
		return oidcState{}, false
	}
	return v, true
}

type authRateLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	limit    int
	window   time.Duration
}

func newAuthRateLimiter(limit int, window time.Duration) *authRateLimiter {
	return &authRateLimiter{
		attempts: map[string][]time.Time{},
		limit:    limit,
		window:   window,
	}
}

func (l *authRateLimiter) allow(key string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	cutoff := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()
	prev := l.attempts[key]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
		return true
	}
	l.attempts[key] = kept
	return len(kept) < l.limit
}

func (l *authRateLimiter) recordFailure(key string) {
	if l == nil {
		return
	}
	now := time.Now()
	cutoff := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.attempts) >= 4096 {
		for k, list := range l.attempts {
			if len(list) == 0 || !list[len(list)-1].After(cutoff) {
				delete(l.attempts, k)
			}
		}
		if len(l.attempts) >= 4096 {
			clear(l.attempts)
		}
	}
	prev := l.attempts[key]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	l.attempts[key] = append(kept, now)
}

func (l *authRateLimiter) reset(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.attempts, key)
	l.mu.Unlock()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

func isLoopbackRemote(remoteAddr string) bool {
	ip := net.ParseIP(clientIP(&http.Request{RemoteAddr: remoteAddr}))
	return ip != nil && ip.IsLoopback()
}

func newSessions(ttl time.Duration) *sessions {
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	return &sessions{tokens: map[string]*session{}, ttl: ttl}
}

func (s *sessions) useDB(db *sql.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.db = db
	_ = appdb.DeleteExpiredSessions(db, time.Now())
}

func sessionHash(token string) string {
	sum := sha256.Sum256([]byte("rookery-session:" + token))
	return hex.EncodeToString(sum[:])
}

func bearerHash(token string) string {
	sum := sha256.Sum256([]byte("rookery-api-token:" + token))
	return hex.EncodeToString(sum[:])
}

func (s *sessions) create(user, role string) string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(err) // crypto/rand failure is not a recoverable state
	}
	token := hex.EncodeToString(buf)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.db != nil {
		_ = appdb.DeleteExpiredSessions(s.db, now)
		_ = appdb.PutSession(s.db, sessionHash(token), user, role, now.Add(s.ttl), now)
		return token
	}
	for t, sess := range s.tokens { // lazy cleanup
		if now.After(sess.expiry) {
			delete(s.tokens, t)
		}
	}
	s.tokens[token] = &session{user: user, role: role, expiry: now.Add(s.ttl)}
	return token
}

// get returns the live session for token and slides its expiry.
func (s *sessions) get(token string) (*session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.db != nil {
		row, ok, err := appdb.GetSession(s.db, sessionHash(token))
		if err != nil || !ok {
			return nil, false
		}
		if now.After(row.ExpiresAt) {
			_ = appdb.DeleteSession(s.db, row.IDHash)
			return nil, false
		}
		expiry := now.Add(s.ttl)
		if now.Sub(row.LastSeenAt) >= time.Minute || row.ExpiresAt.Sub(now) < s.ttl/2 {
			_ = appdb.PutSession(s.db, row.IDHash, row.Username, row.Role, expiry, now)
		} else {
			expiry = row.ExpiresAt
		}
		return &session{user: row.Username, role: row.Role, expiry: expiry}, true
	}
	sess, ok := s.tokens[token]
	if !ok {
		return nil, false
	}
	if now.After(sess.expiry) {
		delete(s.tokens, token)
		return nil, false
	}
	sess.expiry = now.Add(s.ttl)
	return sess, true
}

func (s *sessions) revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = appdb.DeleteSession(s.db, sessionHash(token))
	}
	delete(s.tokens, token)
}

func (s *sessions) revokeUser(user, exceptToken string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exceptHash := ""
	if exceptToken != "" {
		exceptHash = sessionHash(exceptToken)
	}
	if s.db != nil {
		_ = appdb.DeleteUserSessions(s.db, user, exceptHash)
	}
	for token, sess := range s.tokens {
		if sess.user == user && token != exceptToken {
			delete(s.tokens, token)
		}
	}
}

/* ---------- access decisions ---------- */

// authConfigured reports whether any credential exists: a legacy -password
// or at least one account in the user store.
func (s *Server) authConfigured() bool {
	return s.oidc != nil || (!s.noPassword && (s.password != "" || (s.users != nil && !s.users.Empty())))
}

// setupNeeded reports whether the first-run wizard should run: a user store
// is wired up, has no accounts, and no legacy password covers for it.
func (s *Server) setupNeeded() bool {
	return !s.noPassword && s.users != nil && s.users.Empty() && s.password == "" && s.oidc == nil
}

// authRequired reports whether the request must carry a valid session.
// Static assets and the auth/setup endpoints stay reachable so the login
// and wizard pages can render.
func (s *Server) authRequired(r *http.Request) bool {
	if !s.authConfigured() {
		return false
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	switch r.URL.Path {
	case "/api/login", "/api/auth", "/api/setup", "/api/onboarding", "/api/oidc/login", "/api/oidc/callback":
		return false
	}
	return true
}

// session returns the request's live session, if any.
func (s *Server) session(r *http.Request) (*session, bool) {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if s.users == nil {
			return nil, false
		}
		raw := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if raw == "" {
			return nil, false
		}
		tok, ok, err := appdb.GetAPIToken(s.users.DB(), bearerHash(raw))
		if err != nil || !ok {
			return nil, false
		}
		if tok.ExpiresAt != "" {
			exp, err := time.Parse(time.RFC3339Nano, tok.ExpiresAt)
			if err != nil || time.Now().After(exp) {
				return nil, false
			}
		}
		_ = appdb.TouchAPIToken(s.users.DB(), tok.IDHash)
		return &session{user: "token:" + tok.Name, role: tok.Role, nodes: tok.Nodes, expiry: time.Now().Add(s.sess.ttl)}, true
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, false
	}
	sess, ok := s.sess.get(c.Value)
	if !ok {
		return nil, false
	}
	if s.users != nil {
		if u, exists := s.users.Get(sess.user); exists {
			sess.role = u.Role
		}
	}
	return sess, true
}

// tokenAllowsRequest enforces optional per-node restrictions configured on an
// API bearer token. Unrestricted tokens and interactive sessions always pass.
func (s *Server) tokenAllowsRequest(sess *session, r *http.Request) bool {
	if sess == nil || len(sess.nodes) == 0 {
		return true
	}
	allowed := map[string]bool{}
	for _, n := range sess.nodes {
		allowed[n] = true
	}
	// Node-scoped tokens cannot mutate global server/user/token/backup/mesh settings.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		for _, restricted := range []string{"/api/users", "/api/tokens", "/api/settings", "/api/restore", "/api/mesh", "/api/nodes", "/api/policies/waivers"} {
			if strings.HasPrefix(r.URL.Path, restricted) {
				return false
			}
		}
	}
	if nodeQ := strings.TrimSpace(r.URL.Query().Get("node")); nodeQ != "" && !allowed[nodeQ] {
		return false
	}
	if scopeQ := strings.TrimSpace(r.URL.Query().Get("scope")); scopeQ != "" {
		if area, ok := s.area(scopeQ); ok && !allowed[areaNodeID(area)] {
			return false
		}
	}
	// Check /api/units/{scope}/... path prefix.
	if strings.HasPrefix(r.URL.Path, "/api/units/") {
		rest := strings.TrimPrefix(r.URL.Path, "/api/units/")
		if scopeSeg, _, ok := strings.Cut(rest, "/"); ok && scopeSeg != "" && scopeSeg != "bulk-action" {
			if area, found := s.area(scopeSeg); found && !allowed[areaNodeID(area)] {
				return false
			}
		}
	}
	return true
}

func (s *Server) authenticated(r *http.Request) bool {
	_, ok := s.session(r)
	return ok
}

// readOnlyRequest reports whether a GET-only principal (viewer role or
// share link) may perform this request.
func readOnlyAllowed(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	// No secrets metadata and no account list for read-only principals.
	return !strings.HasPrefix(r.URL.Path, "/api/secrets") &&
		!strings.HasPrefix(r.URL.Path, "/api/users") &&
		!strings.HasPrefix(r.URL.Path, "/api/tokens") &&
		!strings.HasPrefix(r.URL.Path, "/api/settings") &&
		!strings.HasPrefix(r.URL.Path, "/api/audit") &&
		!strings.HasPrefix(r.URL.Path, "/api/backup")
}

/* ---------- read-only share links ----------
   A share token is expiry.HMAC(expiry), keyed off the credential material:
   it survives restarts with no state of its own, and changing any password
   revokes every outstanding link. Enforcement lives in ServeHTTP — the UI
   hiding buttons is cosmetics, this is the boundary. */

func (s *Server) shareKey() ([]byte, bool) {
	if len(s.shareSecret) < 32 {
		return nil, false
	}
	h := sha256.New()
	h.Write([]byte("rookery-share:"))
	h.Write(s.shareSecret)
	h.Write([]byte(":"))
	h.Write([]byte(s.password))
	if s.users != nil {
		fp := s.users.Fingerprint()
		if fp == "" {
			return nil, false
		}
		h.Write([]byte(":"))
		h.Write([]byte(fp))
	}
	return h.Sum(nil), true
}

func (s *Server) mintShare(expiry time.Time) string {
	key, ok := s.shareKey()
	if !ok {
		return ""
	}
	msg := strconv.FormatInt(expiry.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("share:" + msg))
	return msg + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) shareValid(token string) bool {
	key, ok := s.shareKey()
	if !ok {
		return false
	}
	expStr, sig, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("share:" + expStr))
	want, err := hex.DecodeString(sig)
	return err == nil && hmac.Equal(mac.Sum(nil), want)
}

// shareAccess reports whether the request carries a valid share token
// (query param on first visit, cookie afterwards).
func (s *Server) shareAccess(r *http.Request) bool {
	if !s.authConfigured() {
		return false
	}
	if tok := r.URL.Query().Get("share"); tok != "" && s.shareValid(tok) {
		return true
	}
	c, err := r.Cookie(shareCookie)
	return err == nil && s.shareValid(c.Value)
}

func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	if !s.authConfigured() {
		httpError(w, http.StatusBadRequest, "no credentials are set — this instance is already open")
		return
	}
	ttl := s.shareTTL
	if ttl <= 0 {
		ttl = shareTTL
	}
	expiry := time.Now().Add(ttl)
	token := s.mintShare(expiry)
	s.audit(r, "share.create", "dashboard", map[string]any{"expires": expiry.Unix()})
	writeJSON(w, http.StatusOK, map[string]any{
		"token":   token,
		"expires": expiry.Unix(),
	})
}

/* ---------- endpoints ---------- */

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	sess, loggedIn := s.session(r)
	share := s.authConfigured() && !loggedIn && s.shareAccess(r)
	onboarding := false
	email := ""
	if loggedIn && s.users != nil {
		if u, ok := s.users.Get(sess.user); ok {
			onboarding = u.MustChangePassword || u.MustSetEmail
			email = u.Email
		}
	}
	resp := map[string]any{
		"required":      s.authConfigured(),
		"authenticated": !s.authConfigured() || loggedIn || share,
		"readOnly":      share || (loggedIn && sess.role == userstore.RoleViewer),
		"setupNeeded":   s.setupNeeded(),
		"passwordLogin": !s.noPassword,
		"onboarding":    onboarding,
	}
	if s.oidc != nil {
		resp["oidc"] = map[string]any{"enabled": true, "name": s.oidc.ProviderName()}
	}
	if loggedIn {
		resp["username"] = sess.user
		resp["role"] = sess.role
		resp["email"] = email
		resp["totpEnabled"] = s.userTOTPEnabled(sess.user)
		if len(sess.nodes) > 0 {
			resp["nodes"] = sess.nodes
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSetup is the first-run wizard's endpoint: it creates the initial
// admin account and logs the browser straight in. It only works while no
// credentials exist at all, so it can never be used to add a backdoor.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusOK, map[string]any{"needed": s.setupNeeded()})
		return
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if !s.setupNeeded() {
		httpError(w, http.StatusForbidden, "setup has already been completed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.users.Create(req.Username, req.Password, userstore.RoleAdmin); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.setSessionCookie(w, r, s.sess.create(req.Username, userstore.RoleAdmin))
	s.auditAs(req.Username, "setup.complete", req.Username, nil)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": req.Username, "role": userstore.RoleAdmin})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.noPassword {
		httpError(w, http.StatusForbidden, "username/password login is disabled")
		return
	}
	if !s.authConfigured() {
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
		return
	}
	ip := clientIP(r)
	if !s.loginLimiter.allow(ip) {
		httpError(w, http.StatusTooManyRequests, "too many failed login attempts; try again later")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	user, role, ok := "", "", false
	if s.users != nil && !s.users.Empty() {
		if u, valid := s.users.VerifyUser(req.Username, req.Password); valid {
			user, role, ok = u.Name, u.Role, true
		}
	}
	if !ok && s.password != "" {
		// Legacy single-password mode (ROOKERY_PASSWORD): any/empty
		// username, compared via digests so length doesn't leak timing.
		got := sha256.Sum256([]byte(req.Password))
		want := sha256.Sum256([]byte(s.password))
		if subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
			user, role, ok = "admin", userstore.RoleAdmin, true
		}
	}
	if !ok {
		s.loginLimiter.recordFailure(ip)
		s.auditAs(strings.TrimSpace(req.Username), "auth.login.failed", strings.TrimSpace(req.Username), map[string]any{"ip": ip})
		time.Sleep(300 * time.Millisecond) // slow down brute force
		httpError(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	if s.users != nil {
		if row, hasTOTP, err := appdb.GetUserTOTP(s.users.DB(), user); err == nil && hasTOTP && row.Enabled {
			if strings.TrimSpace(req.TOTP) == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error":        "two-factor authentication code required",
					"totpRequired": true,
				})
				return
			}
			if !verifyTOTP(row.SecretB32, req.TOTP, time.Now()) {
				s.loginLimiter.recordFailure(ip)
				s.auditAs(user, "auth.login.totp_failed", user, map[string]any{"ip": ip})
				time.Sleep(300 * time.Millisecond)
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error":        "invalid two-factor authentication code",
					"totpRequired": true,
				})
				return
			}
		}
	}
	s.loginLimiter.reset(ip)
	s.setSessionCookie(w, r, s.sess.create(user, role))
	onboarding := s.users != nil && s.users.NeedsOnboarding(user)
	s.auditAs(user, "auth.login", user, map[string]any{"role": role, "onboarding": onboarding})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": user, "role": role, "onboarding": onboarding})
}

func (s *Server) handleOnboarding(w http.ResponseWriter, r *http.Request) {
	sess, loggedIn := s.session(r)
	if !loggedIn {
		httpError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no local user store configured")
		return
	}
	if !s.users.NeedsOnboarding(sess.user) {
		writeJSON(w, http.StatusOK, map[string]any{"updated": sess.user})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
	var req struct {
		Email           string `json:"email"`
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.users.CompleteOnboarding(sess.user, req.Email, req.CurrentPassword, req.NewPassword); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	currentToken := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		currentToken = c.Value
	}
	s.sess.revokeUser(sess.user, currentToken)
	s.audit(r, "onboarding.complete", sess.user, map[string]any{"emailSet": req.Email != ""})
	writeJSON(w, http.StatusOK, map[string]any{"updated": sess.user})
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	nonce, err := oidc.RandomToken()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "could not create OIDC nonce")
		return
	}
	verifier, err := oidc.RandomToken()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "could not create OIDC verifier")
		return
	}
	binding, err := oidc.RandomToken()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "could not create OIDC binding")
		return
	}
	state, err := s.oidcStates.create(nonce, verifier, binding)
	if err != nil {
		httpError(w, http.StatusTooManyRequests, "too many pending OIDC logins")
		return
	}
	u, err := s.oidc.AuthCodeURLWithPKCE(r.Context(), s.oidcRedirectURL(r), state, nonce, oidc.PKCEChallenge(verifier))
	if err != nil {
		httpError(w, http.StatusBadGateway, "could not reach OIDC provider")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oidcCookie,
		Value:    binding,
		Path:     "/api/oidc",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
		MaxAge:   600,
	})
	http.Redirect(w, r, u, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	clearOIDCCookie := func() {
		http.SetCookie(w, &http.Cookie{
			Name:     oidcCookie,
			Value:    "",
			Path:     "/api/oidc",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   s.isSecureRequest(r),
			MaxAge:   -1,
		})
	}
	defer clearOIDCCookie()
	if msg := r.URL.Query().Get("error"); msg != "" {
		s.auditAs("oidc", "auth.oidc.failed", msg, map[string]any{"provider": s.oidc.ProviderName()})
		httpError(w, http.StatusUnauthorized, "OIDC login failed")
		return
	}
	bindingCookie, err := r.Cookie(oidcCookie)
	if err != nil || bindingCookie.Value == "" {
		s.auditAs("oidc", "auth.oidc.failed", "missing_binding", map[string]any{"provider": s.oidc.ProviderName()})
		httpError(w, http.StatusBadRequest, "OIDC session cookie is missing or expired")
		return
	}
	st, ok := s.oidcStates.take(r.URL.Query().Get("state"), bindingCookie.Value)
	if !ok {
		s.auditAs("oidc", "auth.oidc.failed", "invalid_state", map[string]any{"provider": s.oidc.ProviderName()})
		httpError(w, http.StatusBadRequest, "OIDC state is missing or expired")
		return
	}
	claims, err := s.oidc.ExchangeWithPKCE(r.Context(), r.URL.Query().Get("code"), s.oidcRedirectURL(r), st.nonce, st.verifier)
	if err != nil {
		s.auditAs("oidc", "auth.oidc.failed", "exchange_error", map[string]any{"provider": s.oidc.ProviderName()})
		httpError(w, http.StatusUnauthorized, "OIDC token verification failed")
		return
	}
	user, role := s.resolveOIDCIdentity(claims)
	s.setSessionCookie(w, r, s.sess.create(user, role))
	s.auditAs(user, "auth.oidc.login", user, map[string]any{"role": role, "provider": s.oidc.ProviderName()})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) resolveOIDCIdentity(claims oidc.Claims) (string, string) {
	if s.users != nil {
		// Require explicit email_verified == true before linking an OIDC login to a local account.
		if claims.EmailVerified != nil && *claims.EmailVerified {
			if u, ok := s.users.GetByEmail(claims.Email); ok {
				return u.Name, u.Role
			}
		}
		// Prevent unlinked OIDC identities from colliding with existing local usernames.
		if _, collides := s.users.Get(claims.Username); collides {
			return "oidc:" + claims.Username, claims.Role
		}
	}
	return claims.Username, claims.Role
}

func (s *Server) isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.trustProxy || isLoopbackRemote(r.RemoteAddr) {
		return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	}
	return false
}

func validHostHeader(h string) bool {
	h = strings.TrimSpace(h)
	if h == "" || strings.ContainsAny(h, "/\\@? \t\r\n") {
		return false
	}
	return true
}

func (s *Server) oidcRedirectURL(r *http.Request) string {
	if s.oidc != nil && s.oidc.RedirectURL() != "" {
		return s.oidc.RedirectURL()
	}
	scheme := "http"
	if s.isSecureRequest(r) {
		scheme = "https"
	}
	host := r.Host
	if s.trustProxy || isLoopbackRemote(r.RemoteAddr) {
		if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); validHostHeader(forwarded) {
			host = forwarded
		}
	}
	return scheme + "://" + host + "/api/oidc/callback"
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
		MaxAge:   int(s.sess.ttl.Seconds()),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if sess, ok := s.session(r); ok {
		s.auditAs(sess.user, "auth.logout", sess.user, nil)
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sess.revoke(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}
