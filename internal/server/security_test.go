package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rookerylabs/rookery/internal/agent"
	"github.com/rookerylabs/rookery/internal/alert"
	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/oidc"
	"github.com/rookerylabs/rookery/internal/quadlet"
	"github.com/rookerylabs/rookery/internal/rhost"
	"github.com/rookerylabs/rookery/internal/systemd"
	"github.com/rookerylabs/rookery/internal/userstore"
)

func TestOIDCOnlyShareKeysAreUnique(t *testing.T) {
	mk := func() *Server {
		client, err := oidc.New(oidc.Config{
			Issuer:       "https://idp.example",
			ClientID:     "rookery",
			ClientSecret: "secret",
		})
		if err != nil {
			t.Fatal(err)
		}
		store, err := userstore.Open(filepath.Join(t.TempDir(), "rookery.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.DB().Close() })
		return New(Options{
			Areas:                []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
			Systemd:              &fakeSystemd{},
			Validate:             okValidator,
			Users:                store,
			OIDC:                 client,
			DisablePasswordLogin: true,
		})
	}
	srv1 := mk()
	srv2 := mk()
	tok1 := srv1.mintShare(time.Now().Add(time.Hour))
	if tok1 == "" {
		t.Fatal("srv1.mintShare returned empty token")
	}
	if !srv1.shareValid(tok1) {
		t.Fatal("srv1 rejected its own share token")
	}
	if srv2.shareValid(tok1) {
		t.Fatal("srv2 accepted srv1's share token — share HMAC key is not unique per instance")
	}
}

func TestSSHTargetOptionInjectionBlocked(t *testing.T) {
	srv, store := newUsersServer(t)
	if err := store.Create("admin", "adminpass123", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	admin := loginCookie(t, srv, "admin", "adminpass123")
	rec := doAs(t, srv, admin, "POST", "/api/nodes", `{"id":"evil","target":"-oProxyCommand=id"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malicious ssh target status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	argv := rhost.Argv("root@nas", "true")
	dashIdx, targetIdx := -1, -1
	for i, a := range argv {
		if a == "--" && dashIdx == -1 {
			dashIdx = i
		}
		if a == "root@nas" {
			targetIdx = i
		}
	}
	if dashIdx == -1 || targetIdx == -1 || dashIdx >= targetIdx {
		t.Fatalf("rhost.Argv must place -- before target, got %v", argv)
	}
}

func TestViewerCanLogoutAndRevocationWorks(t *testing.T) {
	srv, store := newUsersServer(t)
	if err := store.Create("boss", "adminpass123", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("viewer", "viewerpass1", userstore.RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("second", "adminpass456", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}

	// Viewer must be able to log out (previously 403).
	viewerCookie := loginCookie(t, srv, "viewer", "viewerpass1")
	if rec := doAs(t, srv, viewerCookie, "POST", "/api/logout", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer logout status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(t, srv, viewerCookie, "GET", "/api/units", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out viewer still accepted: %d", rec.Code)
	}

	// Demoting an admin immediately revokes their active session.
	adminCookie := loginCookie(t, srv, "boss", "adminpass123")
	secondCookie := loginCookie(t, srv, "second", "adminpass456")
	if rec := doAs(t, srv, adminCookie, "PATCH", "/api/users/second", `{"role":"viewer"}`); rec.Code != http.StatusOK {
		t.Fatalf("demote second: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(t, srv, secondCookie, "GET", "/api/units", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("demoted admin session survived: %d, want 401", rec.Code)
	}

	// Deleting a user immediately revokes their active session.
	secondCookie = loginCookie(t, srv, "second", "adminpass456")
	if rec := doAs(t, srv, adminCookie, "DELETE", "/api/users/second", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete second: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(t, srv, secondCookie, "GET", "/api/units", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("deleted user session survived: %d, want 401", rec.Code)
	}
}

func TestMetricsEnforcesOnboardingAndSecurityHeaders(t *testing.T) {
	srv, store := newUsersServer(t)
	if err := store.CreateWithProfile(userstore.User{
		Name:               "admin",
		Email:              "admin@example.com",
		Role:               userstore.RoleAdmin,
		MustChangePassword: true,
	}, "temporarypass"); err != nil {
		t.Fatal(err)
	}
	cookie := loginCookie(t, srv, "admin", "temporarypass")
	rec := doAs(t, srv, cookie, "GET", "/metrics", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("pre-onboarding /metrics = %d, want 403", rec.Code)
	}
	for _, hdr := range []string{"X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Content-Security-Policy", "Cache-Control"} {
		if rec.Header().Get(hdr) == "" {
			t.Errorf("missing security header %s", hdr)
		}
	}
}

func TestCSRFBlocksCrossOriginMutation(t *testing.T) {
	srv, store := newUsersServer(t)
	if err := store.Create("admin", "adminpass123", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	cookie := loginCookie(t, srv, "admin", "adminpass123")
	req := httptest.NewRequest("POST", "/api/share", strings.NewReader("{}"))
	req.Host = "rookery.home.arpa"
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST status = %d, want 403", rec.Code)
	}
}

func TestResourceInspectRejectsPathTraversal(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "GET", "/api/resources/inspect?scope=system&kind=network&name=../secrets", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("path traversal inspect status = %d, want 400", rec.Code)
	}
	if err := quadlet.CheckName("-evil.container"); err == nil {
		t.Error("quadlet.CheckName accepted leading hyphen")
	}
}

func TestOriginHostMatchesIPv6(t *testing.T) {
	if originHostMatches("[2001:db8::1]:8080", "[::1]:7665") {
		t.Fatal("IPv6 different hosts matched")
	}
	if !originHostMatches("[::1]:5173", "[::1]:7665") {
		t.Fatal("IPv6 loopback dev ports should match")
	}
	if originHostMatches("example.com:8080", "example.com:7665") {
		t.Fatal("non-loopback differing ports must not match")
	}
}

func TestRestoreAppDBIgnoresMaliciousColumns(t *testing.T) {
	curDir := t.TempDir()
	curDB, err := appdb.Open(filepath.Join(curDir, "cur.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer curDB.Close()

	evilDir := t.TempDir()
	evilPath := filepath.Join(evilDir, "evil.db")
	evilDB, err := appdb.Open(evilPath)
	if err != nil {
		t.Fatal(err)
	}
	// Inject a column with SQL metacharacters into the uploaded DB's settings table.
	if _, err := evilDB.Exec(`ALTER TABLE settings ADD COLUMN "x); DROP TABLE users; --" TEXT DEFAULT ''`); err != nil {
		t.Fatal(err)
	}
	if err := appdb.PutSetting(evilDB, "gitTracking", true); err != nil {
		t.Fatal(err)
	}
	_ = evilDB.Close()

	// Build a valid backup tar.gz containing evil.db.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	rawDB, err := snapshotAppDB(curDB)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB
	// Re-open evilPath directly as bytes
	evilBytes, err := readRegularFileNoSymlink(evilPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := restoreAppDB(curDB, evilBytes); err != nil {
		t.Fatalf("restoreAppDB failed: %v", err)
	}
	if !tableExists(curDB, "users") {
		t.Fatal("users table was dropped by malicious column name")
	}
	_ = tw.Close()
	_ = gz.Close()
}

func TestAlertRedactionInSettings(t *testing.T) {
	redacted := alert.RedactSpec("telegram://123456:ABCDEF_SECRET@99999,https://user:pass@hook.example/path?token=xyz")
	if strings.Contains(redacted, "ABCDEF_SECRET") || strings.Contains(redacted, "pass") || strings.Contains(redacted, "xyz") {
		t.Fatalf("secrets leaked in RedactSpec: %q", redacted)
	}
	if !strings.Contains(redacted, "telegram://***@99999") {
		t.Fatalf("unexpected redaction: %q", redacted)
	}
}

func TestAgentScopeBulkActionAndUpdateSafety(t *testing.T) {
	var agentCalls []string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentCalls = append(agentCalls, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer hs.Close()

	sysd := &fakeSystemd{}
	srv := New(Options{
		Areas: []Area{{
			Label:      "pi.system",
			NodeID:     "pi",
			Agent:      agent.New(hs.URL, "tok"),
			AgentScope: "system",
		}},
		Systemd:  sysd,
		Validate: okValidator,
	})

	// Bulk action must route to the agent, not local systemd.
	rec, _ := doJSON(t, srv, "POST", "/api/units/bulk-action", `{"action":"restart","units":[{"scope":"pi.system","name":"web.container"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk-action status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.Join(agentCalls, "\n"), "/v1/units/web.container/restart?scope=system") {
		t.Fatalf("bulk-action did not call agent: %v", agentCalls)
	}
	if len(sysd.calls) != 0 {
		t.Fatalf("bulk-action wrongly called local systemd: %v", sysd.calls)
	}

	// Update unit on agent scope must route to the agent cleanly (no slice panic).
	agentCalls = nil
	rec, _ = doJSON(t, srv, "POST", "/api/units/pi.system/web.container/update", "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("agent update status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.Join(agentCalls, "\n"), "/v1/units/web.container/update?scope=system") {
		t.Fatalf("agent update did not call agent: %v", agentCalls)
	}
	if len(sysd.calls) != 0 {
		t.Fatalf("agent update wrongly called local systemd: %v", sysd.calls)
	}
}
