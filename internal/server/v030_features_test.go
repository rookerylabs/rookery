package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "github.com/rookerylabs/rookery-agent-api"
	"github.com/rookerylabs/rookery/internal/agent"
	"github.com/rookerylabs/rookery/internal/mesh"
	"github.com/rookerylabs/rookery/internal/userstore"
)

func TestTOTP2FALifecycle(t *testing.T) {
	dir := t.TempDir()
	us, err := userstore.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer us.DB().Close()
	if err := us.Create("alice", "s3cur3-passw0rd!", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	srv := New(Options{Users: us, Systemd: &fakeSystemd{}})

	// Log in first (no TOTP yet).
	login := func(code string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": "alice", "password": "s3cur3-passw0rd!", "totp": code})
		req := httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:12345"
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	w := login("")
	if w.Code != http.StatusOK {
		t.Fatalf("initial login status = %d: %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()

	// Setup TOTP.
	req := httptest.NewRequest(http.MethodPost, "/api/me/totp/setup", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("totp setup = %d: %s", w.Code, w.Body.String())
	}
	var setupResp struct {
		Secret     string `json:"secret"`
		OTPAuthURI string `json:"otpauthUri"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &setupResp)
	if setupResp.Secret == "" || !strings.HasPrefix(setupResp.OTPAuthURI, "otpauth://totp/") {
		t.Fatalf("bad setup response: %+v", setupResp)
	}

	// Enable with valid code.
	code, err := totpCodeAt(setupResp.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/me/totp/enable", strings.NewReader(`{"code":"`+code+`"}`))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("totp enable = %d: %s", w.Code, w.Body.String())
	}

	// Login without TOTP must now return 401 with totpRequired: true.
	w = login("")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"totpRequired":true`) {
		t.Fatalf("expected totpRequired 401, got %d: %s", w.Code, w.Body.String())
	}

	// Login with valid TOTP succeeds.
	w = login(code)
	if w.Code != http.StatusOK {
		t.Fatalf("login with valid TOTP = %d: %s", w.Code, w.Body.String())
	}

	// Disable TOTP.
	req = httptest.NewRequest(http.MethodPost, "/api/me/totp/disable", strings.NewReader(`{"password":"s3cur3-passw0rd!","code":"`+code+`"}`))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("totp disable = %d: %s", w.Code, w.Body.String())
	}
	if w = login(""); w.Code != http.StatusOK {
		t.Fatalf("login after disabling TOTP = %d: %s", w.Code, w.Body.String())
	}
}

func TestNodeScopedAPIToken(t *testing.T) {
	dir := t.TempDir()
	us, err := userstore.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer us.DB().Close()
	if err := us.Create("admin", "admin-p@ssw0rd!", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	nasDir := filepath.Join(dir, "nas")
	otherDir := filepath.Join(dir, "other")
	_ = os.MkdirAll(nasDir, 0o700)
	_ = os.MkdirAll(otherDir, 0o700)

	srv := New(Options{
		Users:   us,
		Systemd: &fakeSystemd{},
		Areas: []Area{
			{Label: "nas", NodeID: "nas", Dirs: []string{nasDir}},
			{Label: "other", NodeID: "other", Dirs: []string{otherDir}},
		},
	})

	// Login as admin to mint a node-scoped token restricted to "nas".
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"admin","password":"admin-p@ssw0rd!"}`))
	req.RemoteAddr = "127.0.0.1:5555"
	srv.ServeHTTP(w, req)
	cookies := w.Result().Cookies()

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/tokens", strings.NewReader(`{"name":"nas-only","role":"admin","nodes":["nas"]}`))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("create token = %d: %s", w.Code, w.Body.String())
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &tokResp)

	// Allowed node query succeeds.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/units?node=nas", nil)
	req.Header.Set("Authorization", "Bearer "+tokResp.Token)
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("allowed node = %d: %s", w.Code, w.Body.String())
	}

	// Disallowed node query is rejected with 403.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/units?node=other", nil)
	req.Header.Set("Authorization", "Bearer "+tokResp.Token)
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("disallowed node = %d, want 403", w.Code)
	}

	// Disallowed scope unit path is rejected with 403.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/units/other/app.container", nil)
	req.Header.Set("Authorization", "Bearer "+tokResp.Token)
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("disallowed scope = %d, want 403", w.Code)
	}

	// Global user mutation is rejected with 403 for node-scoped token.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/users", strings.NewReader(`{"username":"bob","password":"password1234","role":"viewer"}`))
	req.Header.Set("Authorization", "Bearer "+tokResp.Token)
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("global mutation with node-scoped token = %d, want 403", w.Code)
	}
}

func TestBackupRequiresChecksumsAndVerifiesSignature(t *testing.T) {
	dir := t.TempDir()
	unitDir := filepath.Join(dir, "units")
	_ = os.MkdirAll(unitDir, 0o700)
	_ = os.WriteFile(filepath.Join(unitDir, "app.container"), []byte("[Container]\nImage=alpine\n"), 0o600)

	us, err := userstore.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer us.DB().Close()
	srv := New(Options{
		Users:   us,
		Systemd: &fakeSystemd{},
		Areas:   []Area{{Label: "system", Dirs: []string{unitDir}}},
	})

	// Download backup and dry-run restore on same instance -> verified signature.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/backup", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("backup = %d: %s", w.Code, w.Body.String())
	}
	archiveBytes := w.Body.Bytes()

	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, "/api/restore?dryRun=1", bytes.NewReader(archiveBytes)))
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"signatureStatus":"verified"`) {
		t.Fatalf("dry-run restore = %d: %s", w2.Code, w2.Body.String())
	}

	// Archive with missing SHA256 entry must now be rejected.
	var bad bytes.Buffer
	gz := gzip.NewWriter(&bad)
	tw := tar.NewWriter(gz)
	_ = writeTarFile(tw, "quadlets/system/app.container", []byte("[Container]\nImage=alpine\n"), 0o644)
	_ = writeTarFile(tw, "manifest.json", []byte(`{"files":["quadlets/system/app.container"],"sha256":{}}`), 0o644)
	_ = tw.Close()
	_ = gz.Close()

	w3 := httptest.NewRecorder()
	srv.ServeHTTP(w3, httptest.NewRequest(http.MethodPost, "/api/restore?dryRun=1", bytes.NewReader(bad.Bytes())))
	if w3.Code != http.StatusBadRequest || !strings.Contains(w3.Body.String(), "missing sha256") {
		t.Fatalf("expected missing sha256 rejection, got %d: %s", w3.Code, w3.Body.String())
	}
}

func TestSubdirectoryQuadletDiscoveryAndReadWrite(t *testing.T) {
	dir := t.TempDir()
	quadDir := filepath.Join(dir, "systemd")
	subDir := filepath.Join(quadDir, "paperless")
	_ = os.MkdirAll(subDir, 0o700)
	_ = os.WriteFile(filepath.Join(subDir, "paperless.container"), []byte("[Container]\nImage=ghcr.io/paperless-ngx/paperless-ngx:latest\nAutoUpdate=registry\n"), 0o600)

	// Symlinked subdirectory (git-repo pattern) should also be discovered.
	repoDir := filepath.Join(dir, "git-repo", "media")
	_ = os.MkdirAll(repoDir, 0o700)
	_ = os.WriteFile(filepath.Join(repoDir, "jellyfin.container"), []byte("[Container]\nImage=jellyfin/jellyfin:latest\n"), 0o600)
	_ = os.Symlink(filepath.Join(dir, "git-repo"), filepath.Join(quadDir, "repo-link"))

	// Direct symlink file must still be ignored.
	_ = os.Symlink("/etc/hostname", filepath.Join(quadDir, "evil.container"))

	srv := New(Options{
		Systemd: &fakeSystemd{},
		Areas:   []Area{{Label: "system", Dirs: []string{quadDir}}},
	})

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/units", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list units = %d: %s", w.Code, w.Body.String())
	}
	var listResp struct {
		Units []unitJSON `json:"units"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listResp)
	byName := map[string]unitJSON{}
	for _, u := range listResp.Units {
		byName[u.Name] = u
	}
	if _, bad := byName["evil.container"]; bad {
		t.Fatalf("symlink file evil.container should never be discovered")
	}
	if p, ok := byName["paperless.container"]; !ok || p.Subdir != "paperless" || p.ReadOnly || p.AutoUpdate != "registry" {
		t.Fatalf("unexpected paperless unit: %+v", p)
	}
	if j, ok := byName["jellyfin.container"]; !ok || j.Subdir != "repo-link/media" {
		t.Fatalf("unexpected jellyfin unit: %+v", j)
	}

	// Reading the subdirectory unit by name resolves to its actual path.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/units/system/paperless.container", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "paperless-ngx") {
		t.Fatalf("get subdir unit = %d: %s", w.Code, w.Body.String())
	}
}

func TestRuntimeAgentNodeAndMeshEndpoints(t *testing.T) {
	// Self-signed TLS agent server verifying custom CA PEM support.
	tlsAgent := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.HeaderAuth) != "Bearer per-host-secret-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case api.PathScopes:
			_ = json.NewEncoder(w).Encode(api.HostInfo{
				Host:         "pi5",
				AgentVersion: "0.5.0",
				WireVersion:  api.Version,
				Scopes:       []api.Scope{{ID: "system", Label: "system", System: true}},
				Mesh:         []api.MeshStatus{{Provider: "headscale", Connected: true, SelfIP: "100.64.0.9"}},
			})
		case api.PathUnits:
			_ = json.NewEncoder(w).Encode([]api.Unit{{Name: "app.container", Kind: "container", Service: "app.service", Subdir: "apps"}})
		case api.PathMetrics:
			_ = json.NewEncoder(w).Encode(api.HostMetrics{Hostname: "pi5", Cores: 4})
		case api.UnitUpdateURL("app.container"):
			_ = json.NewEncoder(w).Encode(api.UpdateResult{Unit: "app.container", Image: "alpine:latest", Pulled: true, Restarted: true})
		case api.PathImagesPrune:
			_ = json.NewEncoder(w).Encode(api.PruneResult{Deleted: []string{"sha256:abc"}, ReclaimedBytes: 4096})
		case api.PathSecrets:
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode([]api.Secret{{ID: "1", Name: "db_pass"}})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsAgent.Close()
	tlsCAPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsAgent.Certificate().Raw}))

	// Mock Headscale API for /api/mesh test.
	hsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"nodes":[{"id":"9","name":"pi5","givenName":"pi5","ipAddresses":["127.0.0.1"],"online":true}]}`))
	}))
	defer hsSrv.Close()

	dir := t.TempDir()
	us, err := userstore.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer us.DB().Close()

	srv := New(Options{
		Users:      us,
		Systemd:    &fakeSystemd{},
		AgentTLS:   agent.TLSOptions{},
		MeshConfig: mesh.Config{},
	})

	// 1. Add runtime agent node with custom CA PEM & per-agent token.
	addBody, _ := json.Marshal(map[string]any{
		"kind":  "agent",
		"id":    "pi5",
		"url":   tlsAgent.URL,
		"token": "per-host-secret-token",
		"caPem": tlsCAPEM,
	})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/nodes", bytes.NewReader(addBody)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agentVersion":"0.5.0"`) {
		t.Fatalf("add agent node = %d: %s", w.Code, w.Body.String())
	}

	// 2. Agent unit update, image prune, and secrets parity.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/units/pi5.system/app.container/update", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pulled":"alpine:latest"`) {
		t.Fatalf("agent unit update = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/images/prune?all=true&node=pi5", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reclaimedBytes":4096`) {
		t.Fatalf("agent prune = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/secrets?scope=pi5.system", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"db_pass"`) {
		t.Fatalf("agent secrets = %d: %s", w.Code, w.Body.String())
	}

	// 3. Configure Headscale mesh API via PUT /api/mesh/config and verify GET /api/mesh marks pi5 as managed & never leaks API key.
	meshBody, _ := json.Marshal(map[string]any{
		"headscale": map[string]any{"url": hsSrv.URL, "apiKey": "super-secret-hs-key"},
	})
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/mesh/config", bytes.NewReader(meshBody)))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "super-secret-hs-key") {
		t.Fatalf("put mesh config = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/mesh", nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "super-secret-hs-key") || !strings.Contains(w.Body.String(), `"managed":true`) {
		t.Fatalf("get mesh = %d: %s", w.Code, w.Body.String())
	}

	// 4. Refresh & delete runtime agent node.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/nodes/pi5/refresh", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("refresh agent node = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/nodes/pi5", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("delete agent node = %d: %s", w.Code, w.Body.String())
	}
}
