package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rookerylabs/rookery/internal/appdb"
)

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func generateTOTPSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return totpBase32.EncodeToString(buf), nil
}

func totpCodeAt(secretB32 string, at time.Time) (string, error) {
	clean := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secretB32), " ", ""))
	key, err := totpBase32.DecodeString(clean)
	if err != nil {
		return "", err
	}
	step := uint64(at.Unix() / 30)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], step)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff) % 1000000
	return fmt.Sprintf("%06d", code), nil
}

// verifyTOTP checks a 6-digit RFC 6238 TOTP code with ±1 30-second window for clock skew.
func verifyTOTP(secretB32, code string, now time.Time) bool {
	code = strings.TrimSpace(strings.ReplaceAll(code, " ", ""))
	if len(code) != 6 {
		return false
	}
	for _, delta := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		want, err := totpCodeAt(secretB32, now.Add(delta))
		if err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

func totpAuthURI(username, secretB32 string) string {
	label := url.PathEscape("Rookery:" + username)
	q := url.Values{}
	q.Set("secret", secretB32)
	q.Set("issuer", "Rookery")
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + label + "?" + q.Encode()
}

func (s *Server) userTOTPEnabled(username string) bool {
	if s.users == nil || username == "" || strings.HasPrefix(username, "token:") {
		return false
	}
	row, ok, err := appdb.GetUserTOTP(s.users.DB(), username)
	return err == nil && ok && row.Enabled
}

func (s *Server) handleGetMyTOTP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(r)
	if !ok || strings.HasPrefix(sess.user, "token:") {
		httpError(w, http.StatusForbidden, "TOTP is available for interactive user sessions only")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": s.userTOTPEnabled(sess.user),
	})
}

func (s *Server) handleSetupMyTOTP(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	sess, ok := s.session(r)
	if !ok || strings.HasPrefix(sess.user, "token:") {
		httpError(w, http.StatusForbidden, "TOTP is available for interactive user sessions only")
		return
	}
	if _, exists := s.users.Get(sess.user); !exists {
		httpError(w, http.StatusBadRequest, "TOTP is only supported for local accounts")
		return
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := appdb.PutUserTOTP(s.users.DB(), sess.user, secret, false); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secret":     secret,
		"otpauthUri": totpAuthURI(sess.user, secret),
	})
}

func (s *Server) handleEnableMyTOTP(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	sess, ok := s.session(r)
	if !ok || strings.HasPrefix(sess.user, "token:") {
		httpError(w, http.StatusForbidden, "TOTP is available for interactive user sessions only")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	row, exists, err := appdb.GetUserTOTP(s.users.DB(), sess.user)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !exists || row.SecretB32 == "" {
		httpError(w, http.StatusBadRequest, "run TOTP setup first")
		return
	}
	if !verifyTOTP(row.SecretB32, req.Code, time.Now()) {
		httpError(w, http.StatusUnauthorized, "invalid verification code")
		return
	}
	if err := appdb.EnableUserTOTP(s.users.DB(), sess.user); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "user.totp.enable", sess.user, nil)
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true})
}

func (s *Server) handleDisableMyTOTP(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	sess, ok := s.session(r)
	if !ok || strings.HasPrefix(sess.user, "token:") {
		httpError(w, http.StatusForbidden, "TOTP is available for interactive user sessions only")
		return
	}
	var req struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if _, valid := s.users.Verify(sess.user, req.Password); !valid {
		httpError(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	row, exists, err := appdb.GetUserTOTP(s.users.DB(), sess.user)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if exists && row.Enabled && !verifyTOTP(row.SecretB32, req.Code, time.Now()) {
		httpError(w, http.StatusUnauthorized, "invalid verification code")
		return
	}
	if err := appdb.DeleteUserTOTP(s.users.DB(), sess.user); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "user.totp.disable", sess.user, nil)
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}
