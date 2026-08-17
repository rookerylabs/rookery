package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/gitstore"
	"github.com/rookerylabs/rookery/internal/podman"
	"github.com/rookerylabs/rookery/internal/quadlet"
	"github.com/rookerylabs/rookery/internal/rhost/rhosttest"
	"github.com/rookerylabs/rookery/internal/systemd"
	"github.com/rookerylabs/rookery/internal/userstore"
)

// fakeSystemd records calls and serves canned per-unit states.
type fakeSystemd struct {
	calls  []string
	states map[string]systemd.UnitStatus
	err    error
	fail   map[string]error
}

func (f *fakeSystemd) record(op string, scope systemd.Scope, unit string) error {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s", op, scope, unit))
	if f.fail != nil {
		if e, ok := f.fail[op]; ok {
			return e
		}
	}
	return f.err
}

func (f *fakeSystemd) Start(_ context.Context, s systemd.Scope, u string) error {
	return f.record("start", s, u)
}
func (f *fakeSystemd) Stop(_ context.Context, s systemd.Scope, u string) error {
	return f.record("stop", s, u)
}
func (f *fakeSystemd) Restart(_ context.Context, s systemd.Scope, u string) error {
	return f.record("restart", s, u)
}
func (f *fakeSystemd) Enable(_ context.Context, s systemd.Scope, u string) error {
	return f.record("enable", s, u)
}
func (f *fakeSystemd) Disable(_ context.Context, s systemd.Scope, u string) error {
	return f.record("disable", s, u)
}
func (f *fakeSystemd) DaemonReload(_ context.Context, s systemd.Scope) error {
	return f.record("daemon-reload", s, "")
}
func (f *fakeSystemd) Status(_ context.Context, _ systemd.Scope, units []string) ([]systemd.UnitStatus, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]systemd.UnitStatus, len(units))
	for i, u := range units {
		if st, ok := f.states[u]; ok {
			out[i] = st
		} else {
			out[i] = systemd.UnitStatus{Load: "not-found", Active: "inactive", Sub: "dead"}
		}
	}
	return out, nil
}

func okValidator(_ context.Context, _ bool, _, _ string) (quadlet.ValidationResult, error) {
	return quadlet.ValidationResult{Available: true, Valid: true, Output: "ok", Stage: "generator"}, nil
}

func rejectValidator(_ context.Context, _ bool, _, _ string) (quadlet.ValidationResult, error) {
	return quadlet.ValidationResult{Available: true, Valid: false, Output: "bad key", Stage: "generator"}, nil
}

func newTestServer(t *testing.T, validate ValidateFunc) (*Server, *fakeSystemd, string) {
	t.Helper()
	dir := t.TempDir()
	unit := "[Unit]\nDescription=Jellyfin\n\n[Container]\nImage=docker.io/jellyfin/jellyfin:latest\n"
	if err := os.WriteFile(filepath.Join(dir, "jellyfin.container"), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{
		"jellyfin.service": {Load: "loaded", Active: "active", Sub: "running", UnitFile: "generated"},
	}}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}}},
		Systemd:  sysd,
		Validate: validate,
		Version:  "test",
	})
	return srv, sysd, dir
}

func doJSON(t *testing.T, srv *Server, method, path string, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd *strings.Reader
	if body == "" {
		rd = strings.NewReader("")
	} else {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	out := map[string]any{}
	if rec.Body.Len() > 0 && strings.Contains(rec.Header().Get("Content-Type"), "json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: invalid JSON response: %v\n%s", method, path, err, rec.Body.String())
		}
	}
	return rec, out
}

func doBytesAs(t *testing.T, srv *Server, cookie, method, path string, body []byte, contentType string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	out := map[string]any{}
	if rec.Body.Len() > 0 && strings.Contains(rec.Header().Get("Content-Type"), "json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: invalid JSON response: %v\n%s", method, path, err, rec.Body.String())
		}
	}
	return rec, out
}

func TestListUnits(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, body := doJSON(t, srv, "GET", "/api/units", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	units := body["units"].([]any)
	if len(units) != 1 {
		t.Fatalf("got %d units, want 1", len(units))
	}
	u := units[0].(map[string]any)
	for k, want := range map[string]string{
		"name": "jellyfin.container", "kind": "container", "scope": "system",
		"service": "jellyfin.service", "active": "active", "sub": "running",
		"description": "Jellyfin", "image": "docker.io/jellyfin/jellyfin:latest",
	} {
		if u[k] != want {
			t.Errorf("unit[%q] = %v, want %q", k, u[k], want)
		}
	}
}

func TestListUnitsPodMembership(t *testing.T) {
	srv, _, dir := newTestServer(t, okValidator)
	pod := "[Pod]\nPublishPort=2283:2283\n"
	member := "[Container]\nImage=ghcr.io/immich-app/server:release\nPod=immich.pod\n"
	for name, content := range map[string]string{"immich.pod": pod, "immich-server.container": member} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, body := doJSON(t, srv, "GET", "/api/units", "")
	pods := map[string]string{}
	for _, raw := range body["units"].([]any) {
		u := raw.(map[string]any)
		pods[u["name"].(string)], _ = u["pod"].(string)
	}
	if pods["immich-server.container"] != "immich.pod" {
		t.Errorf("member pod ref = %q, want immich.pod", pods["immich-server.container"])
	}
	if pods["jellyfin.container"] != "" {
		t.Errorf("standalone container has pod ref %q", pods["jellyfin.container"])
	}
}

func TestListUnitsSystemdDown(t *testing.T) {
	srv, sysd, _ := newTestServer(t, okValidator)
	sysd.err = fmt.Errorf("dbus is on fire")
	rec, body := doJSON(t, srv, "GET", "/api/units", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	units := body["units"].([]any)
	if len(units) != 1 {
		t.Fatalf("files on disk must still be listed; got %d units", len(units))
	}
	if u := units[0].(map[string]any); u["load"] != "unknown" {
		t.Errorf("load = %v, want unknown", u["load"])
	}
	if errs := body["scopeErrors"].(map[string]any); !strings.Contains(errs["system"].(string), "on fire") {
		t.Errorf("scopeErrors = %v", errs)
	}
}

func TestListUnitsFourKindSystemdParity(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"rook.container": "[Container]\nImage=example.test/rook\n",
		"rook.pod":       "[Pod]\n",
		"rook.network":   "[Network]\n",
		"rook.volume":    "[Volume]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{
		"rook.service":         {Load: "loaded", Active: "active", Sub: "running", UnitFile: "generated"},
		"rook-pod.service":     {Load: "loaded", Active: "inactive", Sub: "dead", UnitFile: "generated"},
		"rook-network.service": {Load: "loaded", Active: "failed", Sub: "failed", UnitFile: "generated", Result: "exit-code", ExitCode: 1},
		"rook-volume.service":  {Load: "not-found", Active: "inactive", Sub: "dead", UnitFile: "generated"},
	}}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}}},
		Systemd:  sysd,
		Validate: okValidator,
		Version:  "test",
	})
	rec, body := doJSON(t, srv, "GET", "/api/units", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	units, ok := body["units"].([]any)
	if !ok || len(units) != 4 {
		t.Fatalf("got %v units, want 4", body["units"])
	}
	byName := map[string]map[string]any{}
	for _, raw := range units {
		u := raw.(map[string]any)
		byName[u["name"].(string)] = u
	}
	// Exactly four kinds, mapping via generator names.
	wantKinds := map[string]string{"rook.container": "container", "rook.pod": "pod", "rook.network": "network", "rook.volume": "volume"}
	for name, wantKind := range wantKinds {
		u, ok := byName[name]
		if !ok {
			t.Fatalf("missing unit %q", name)
		}
		if u["kind"] != wantKind {
			t.Errorf("%s kind = %v, want %q", name, u["kind"], wantKind)
		}
		svc, _ := quadlet.ServiceName(name)
		if u["service"] != svc {
			t.Errorf("%s service = %v, want %q", name, u["service"], svc)
		}
	}
	// Parity: API echoes exact systemctl-show values.
	cases := []struct {
		name     string
		load     string
		active   string
		sub      string
		result   string
		exitCode float64
	}{
		{"rook.container", "loaded", "active", "running", "", 0},
		{"rook.pod", "loaded", "inactive", "dead", "", 0},
		{"rook.network", "loaded", "failed", "failed", "exit-code", 1},
		{"rook.volume", "not-found", "inactive", "dead", "", 0},
	}
	for _, c := range cases {
		u := byName[c.name]
		if u["load"] != c.load {
			t.Errorf("%s load = %v, want %q", c.name, u["load"], c.load)
		}
		if u["active"] != c.active {
			t.Errorf("%s active = %v, want %q", c.name, u["active"], c.active)
		}
		if u["sub"] != c.sub {
			t.Errorf("%s sub = %v, want %q", c.name, u["sub"], c.sub)
		}
		// result is omitted when empty, so check "" vs present.
		gotResult, _ := u["result"].(string)
		if gotResult != c.result {
			t.Errorf("%s result = %q, want %q", c.name, gotResult, c.result)
		}
		if c.exitCode != 0 && u["exitCode"] != c.exitCode {
			t.Errorf("%s exitCode = %v, want %v", c.name, u["exitCode"], c.exitCode)
		}
	}
	// Ordering-invariant: pod (inactive) not swapped with container (active).
	if byName["rook.container"]["active"] == "inactive" || byName["rook.pod"]["active"] == "active" {
		t.Errorf("status appears swapped: container active=%v pod active=%v", byName["rook.container"]["active"], byName["rook.pod"]["active"])
	}
}

func TestMetricsEndpoint(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "GET", "/metrics", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"rookery_build_info", "rookery_units", "rookery_node_reachable"} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}

func TestLicenseStatusCountsUniqueManagedNodes(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	srv.areas = append(srv.areas,
		Area{Label: "alice", Scope: systemd.Scope{User: "alice"}, Dirs: []string{t.TempDir()}},
		Area{Label: "nas.root", NodeID: "nas", Scope: systemd.Scope{SSH: "root@nas.local"}, Dirs: []string{"/etc/containers/systemd"}},
		Area{Label: "nas.user", NodeID: "nas", Scope: systemd.Scope{User: "podman", SSH: "podman@nas.local"}, Dirs: []string{"/home/podman/.config/containers/systemd"}},
	)
	rec, body := doJSON(t, srv, "GET", "/api/license", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	lic := body["license"].(map[string]any)
	if got := int(lic["managedNodes"].(float64)); got != 2 {
		t.Fatalf("managedNodes = %d, want 2", got)
	}
	if got := int(lic["nodesRemaining"].(float64)); got != 1 {
		t.Fatalf("nodesRemaining = %d, want 1", got)
	}
	if got := int(lic["nodesOverLimit"].(float64)); got != 0 {
		t.Fatalf("nodesOverLimit = %d, want 0", got)
	}
	if lic["enterpriseAvailable"] != true {
		t.Fatalf("enterpriseAvailable = %v, want true", lic["enterpriseAvailable"])
	}
	if got := int(lic["localUserLimit"].(float64)); got != 0 {
		t.Fatalf("localUserLimit = %d, want 0 for unlimited", got)
	}
	if got := int(lic["ssoUserLimit"].(float64)); got != 0 {
		t.Fatalf("ssoUserLimit = %d, want 0 for unlimited", got)
	}
	nodes := lic["nodes"].([]any)
	if len(nodes) != 2 || nodes[0] != "local" || nodes[1] != "nas" {
		t.Fatalf("nodes = %#v, want local/nas", nodes)
	}
}

func TestLicenseStatusFlagsAboveFreeAllowanceWithoutEnforcement(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	srv.areas = []Area{
		{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}},
		{Label: "one", Scope: systemd.Scope{SSH: "root@one"}, Dirs: []string{"/etc/containers/systemd"}},
		{Label: "two", Scope: systemd.Scope{SSH: "root@two"}, Dirs: []string{"/etc/containers/systemd"}},
		{Label: "three", Scope: systemd.Scope{SSH: "root@three"}, Dirs: []string{"/etc/containers/systemd"}},
	}
	_, body := doJSON(t, srv, "GET", "/api/license", "")
	lic := body["license"].(map[string]any)
	if got := int(lic["managedNodes"].(float64)); got != 4 {
		t.Fatalf("managedNodes = %d, want 4", got)
	}
	if got := int(lic["nodesRemaining"].(float64)); got != 0 {
		t.Fatalf("nodesRemaining = %d, want 0", got)
	}
	if got := int(lic["nodesOverLimit"].(float64)); got != 1 {
		t.Fatalf("nodesOverLimit = %d, want 1", got)
	}
	if lic["enterpriseAvailable"] != false {
		t.Fatalf("enterpriseAvailable = %v, want false", lic["enterpriseAvailable"])
	}
	if lic["enforcement"] != "disabled" {
		t.Fatalf("enforcement = %v, want disabled", lic["enforcement"])
	}
	if got := int(lic["ssoUserLimit"].(float64)); got != 0 {
		t.Fatalf("ssoUserLimit = %d, want unlimited even above node allowance", got)
	}
}

func TestNodeInventoryGroupsScopesByManagedNode(t *testing.T) {
	rhosttest.InstallShim(t)
	srv, _, dir := newTestServer(t, okValidator)
	if err := os.WriteFile(filepath.Join(dir, "failed.container"), []byte("[Container]\nImage=example.test/failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.sysd.(*fakeSystemd).states["failed.service"] = systemd.UnitStatus{Load: "loaded", Active: "failed", Sub: "failed"}
	remoteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(remoteDir, "remote.container"), []byte("[Container]\nImage=example.test/remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	remoteUserDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(remoteUserDir, "remote-user.container"), []byte("[Container]\nImage=example.test/remote-user\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.areas = append(srv.areas,
		Area{Label: "alice", Scope: systemd.Scope{User: "alice"}, Dirs: []string{t.TempDir()}},
		Area{Label: "nas.root", NodeID: "nas", Scope: systemd.Scope{SSH: "root@nas.local"}, Dirs: []string{remoteDir}},
		Area{Label: "nas.user", NodeID: "nas", Scope: systemd.Scope{User: "alice", SSH: "alice@nas.local"}, Dirs: []string{remoteUserDir}},
	)
	srv.sysd.(*fakeSystemd).states["remote.service"] = systemd.UnitStatus{Load: "loaded", Active: "active", Sub: "running"}
	srv.sysd.(*fakeSystemd).states["remote-user.service"] = systemd.UnitStatus{Load: "loaded", Active: "active", Sub: "running"}

	rec, body := doJSON(t, srv, "GET", "/api/nodes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	nodes := body["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want local and remote", len(nodes))
	}
	local := nodes[0].(map[string]any)
	if local["id"] != "local" || int(local["units"].(float64)) != 2 || int(local["failed"].(float64)) != 1 {
		t.Fatalf("local node = %#v", local)
	}
	remote := nodes[1].(map[string]any)
	if remote["id"] != "nas" || remote["local"] != false || int(remote["running"].(float64)) != 2 {
		t.Fatalf("remote node = %#v", remote)
	}
	rootful := remote["rootful"].(map[string]any)
	if int(rootful["units"].(float64)) != 1 || int(rootful["running"].(float64)) != 1 {
		t.Fatalf("remote rootful = %#v", rootful)
	}
	rootless := remote["rootless"].(map[string]any)
	if int(rootless["units"].(float64)) != 1 || int(rootless["running"].(float64)) != 1 {
		t.Fatalf("remote rootless = %#v", rootless)
	}
}

func TestNodeLabelsPersistInAppDB(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	srv.users = store

	rec, body := doJSON(t, srv, "PATCH", "/api/nodes/local/labels", `{"labels":["prod","gpu","prod"," GPU "]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH status %d: %s", rec.Code, rec.Body.String())
	}
	nodes := body["nodes"].([]any)
	labels := nodes[0].(map[string]any)["labels"].([]any)
	if fmt.Sprint(labels) != "[gpu prod]" {
		t.Fatalf("labels = %v, want [gpu prod]", labels)
	}

	rec, body = doJSON(t, srv, "GET", "/api/nodes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status %d: %s", rec.Code, rec.Body.String())
	}
	labels = body["nodes"].([]any)[0].(map[string]any)["labels"].([]any)
	if fmt.Sprint(labels) != "[gpu prod]" {
		t.Fatalf("persisted labels = %v, want [gpu prod]", labels)
	}
}

func TestNodeGroupsDerivedFromLabels(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	srv.users = store
	if err := appdb.PutNodeLabels(store.DB(), "local", []string{"prod", "gpu"}); err != nil {
		t.Fatal(err)
	}
	rec, body := doJSON(t, srv, "GET", "/api/groups", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	groups := body["groups"].([]any)
	seen := map[string]bool{}
	for _, raw := range groups {
		g := raw.(map[string]any)
		seen[g["label"].(string)] = true
		if g["label"] == "prod" && int(g["units"].(float64)) != 1 {
			t.Fatalf("prod group = %#v", g)
		}
	}
	if !seen["gpu"] || !seen["prod"] {
		t.Fatalf("groups = %#v, want gpu and prod", groups)
	}
}

func TestAuditEventsRecordedForMutations(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	srv.users = store

	rec, _ := doJSON(t, srv, "PATCH", "/api/nodes/local/labels", `{"labels":["prod"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH status %d: %s", rec.Code, rec.Body.String())
	}
	rec, body := doJSON(t, srv, "GET", "/api/audit", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET audit status %d: %s", rec.Code, rec.Body.String())
	}
	events := body["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	ev := events[0].(map[string]any)
	if ev["action"] != "node.labels" || ev["target"] != "local" {
		t.Fatalf("event = %#v", ev)
	}
}

func TestAuditEventsRecordedForLogin(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	if err := store.Create("admin", "correct-password", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	srv.users = store

	rec, _ := doJSON(t, srv, "POST", "/api/login", `{"username":"admin","password":"correct-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status %d: %s", rec.Code, rec.Body.String())
	}
	events, err := appdb.ListAuditEvents(store.DB(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Actor != "admin" || events[0].Action != "auth.login" {
		t.Fatalf("events = %#v", events)
	}
}

func TestBackupIncludesManifestAndQuadlets(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "GET", "/api/backup", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("content-type = %q", ct)
	}
	gz, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	seen := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		seen[h.Name] = string(data)
	}
	if !strings.Contains(seen["manifest.json"], `"files"`) {
		t.Fatalf("manifest missing or invalid: %q", seen["manifest.json"])
	}
	if !strings.Contains(seen["quadlets/system/jellyfin.container"], "Image=docker.io/jellyfin") {
		t.Fatalf("quadlet missing from backup: keys=%v", seen)
	}
}

func TestRestoreDryRunApplyAndTamperReject(t *testing.T) {
	srv, _, dir := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	if err := store.Create("admin", "correct-password", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("viewer", "viewer-password", userstore.RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := appdb.PutSetting(store.DB(), "alerts", "ntfy://example/topic"); err != nil {
		t.Fatal(err)
	}
	srv.users = store
	srv.sess.useDB(store.DB())
	cookie := loginCookie(t, srv, "admin", "correct-password")

	req := httptest.NewRequest("GET", "/api/backup", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("backup: %d %s", rec.Code, rec.Body.String())
	}
	backup := rec.Body.Bytes()

	if err := os.Remove(filepath.Join(dir, "jellyfin.container")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("viewer"); err != nil {
		t.Fatal(err)
	}
	if err := appdb.PutSetting(store.DB(), "alerts", ""); err != nil {
		t.Fatal(err)
	}

	rec, body := doBytesAs(t, srv, cookie, "POST", "/api/restore?dryRun=1", backup, "application/gzip")
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run: %d %s", rec.Code, rec.Body.String())
	}
	if len(body["changes"].([]any)) == 0 {
		t.Fatalf("dry-run changes empty: %v", body)
	}
	if _, err := os.Stat(filepath.Join(dir, "jellyfin.container")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote unit file, stat err=%v", err)
	}

	rec, _ = doBytesAs(t, srv, cookie, "POST", "/api/restore", tamperBackup(t, backup), "application/gzip")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("tampered restore status %d, want 400: %s", rec.Code, rec.Body.String())
	}

	rec, _ = doBytesAs(t, srv, cookie, "POST", "/api/restore", backup, "application/gzip")
	if rec.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "jellyfin.container")); err != nil {
		t.Fatalf("unit not restored: %v", err)
	}
	if _, ok := store.Get("viewer"); !ok {
		t.Fatal("viewer account not restored")
	}
	settings, err := appdb.GetSettings(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	foundSetting := false
	for _, s := range settings {
		if s.Key == "alerts" && strings.Contains(string(s.Value), "ntfy://example/topic") {
			foundSetting = true
		}
	}
	if !foundSetting {
		t.Fatalf("settings not restored: %#v", settings)
	}
}

func tamperBackup(t *testing.T, data []byte) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	modes := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = body
		modes[h.Name] = h.Mode
	}
	gz.Close()
	for name := range files {
		if strings.HasPrefix(name, "quadlets/") {
			files[name] = append(files[name], []byte("\n# tampered\n")...)
			break
		}
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := writeTarFile(tw, name, body, modes[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPolicyFindings(t *testing.T) {
	srv, _, dir := newTestServer(t, okValidator)
	risky := `[Container]
Image=docker.io/library/postgres:latest
Privileged=true
Volume=/srv/db:/var/lib/postgresql/data
`
	if err := os.WriteFile(filepath.Join(dir, "db.container"), []byte(risky), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, body := doJSON(t, srv, "GET", "/api/policies", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	findings := body["findings"].([]any)
	got := map[string]bool{}
	for _, raw := range findings {
		f := raw.(map[string]any)
		if f["unit"] == "db.container" {
			got[f["policy"].(string)] = true
		}
	}
	for _, policy := range []string{"latest-tag", "privileged-container", "selinux-bind-mount"} {
		if !got[policy] {
			t.Fatalf("missing policy %s in findings %#v", policy, findings)
		}
	}
}

func TestPolicyWaivers(t *testing.T) {
	srv, _, dir := newTestServer(t, okValidator)
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB().Close() })
	srv.users = store
	if err := os.WriteFile(filepath.Join(dir, "db.container"), []byte("[Container]\nImage=docker.io/library/postgres:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, body := doJSON(t, srv, "GET", "/api/policies", "")
	var key string
	for _, raw := range body["findings"].([]any) {
		f := raw.(map[string]any)
		if f["unit"] == "db.container" && f["policy"] == "latest-tag" {
			key = f["key"].(string)
		}
	}
	if key == "" {
		t.Fatal("latest-tag finding key not found")
	}
	rec, body := doJSON(t, srv, "POST", "/api/policies/waivers", fmt.Sprintf(`{"key":%q,"reason":"accepted for lab"}`, key))
	if rec.Code != http.StatusOK {
		t.Fatalf("waive status %d: %s", rec.Code, rec.Body.String())
	}
	foundWaived := false
	for _, raw := range body["findings"].([]any) {
		f := raw.(map[string]any)
		if f["key"] == key && f["waived"] == true && f["waiverReason"] == "accepted for lab" {
			foundWaived = true
		}
	}
	if !foundWaived {
		t.Fatalf("waived finding not returned: %#v", body["findings"])
	}
	rec, body = doJSON(t, srv, "DELETE", "/api/policies/waivers/"+key, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("unwaive status %d: %s", rec.Code, rec.Body.String())
	}
	for _, raw := range body["findings"].([]any) {
		f := raw.(map[string]any)
		if f["key"] == key && f["waived"] == true {
			t.Fatalf("finding still waived after delete: %#v", f)
		}
	}
}

func TestGetUnit(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, body := doJSON(t, srv, "GET", "/api/units/system/jellyfin.container", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(body["content"].(string), "Image=docker.io/jellyfin") {
		t.Errorf("content = %q", body["content"])
	}
	rec, _ = doJSON(t, srv, "GET", "/api/units/system/nope.container", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing unit: status %d, want 404", rec.Code)
	}
	rec, _ = doJSON(t, srv, "GET", "/api/units/mars/jellyfin.container", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown scope: status %d, want 404", rec.Code)
	}
}

func TestPutUnitWritesAndReloads(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	content := "[Container]\nImage=docker.io/library/nginx:latest\n"
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/web.container",
		fmt.Sprintf(`{"content": %q, "restart": true}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if body["created"] != true {
		t.Error("created flag not set for a new unit")
	}
	got, err := os.ReadFile(filepath.Join(dir, "web.container"))
	if err != nil || string(got) != content {
		t.Fatalf("file on disk = %q, %v", got, err)
	}
	joined := strings.Join(sysd.calls, "; ")
	if !strings.Contains(joined, "daemon-reload") || !strings.Contains(joined, "restart system web.service") {
		t.Errorf("systemd calls = %q; want daemon-reload then restart", joined)
	}
}

func TestPutUnitOrderingReloadBeforeRestart(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	content := "[Container]\nImage=docker.io/library/nginx:latest\n"
	rec, _ := doJSON(t, srv, "PUT", "/api/units/system/web.container",
		fmt.Sprintf(`{"content": %q, "restart": true}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.ReadFile(filepath.Join(dir, "web.container")); err != nil {
		t.Fatalf("file not on disk: %v", err)
	}
	reloadIdx := -1
	restartIdx := -1
	for i, c := range sysd.calls {
		if strings.HasPrefix(c, "daemon-reload") && reloadIdx == -1 {
			reloadIdx = i
		}
		if strings.HasPrefix(c, "restart") && restartIdx == -1 {
			restartIdx = i
		}
	}
	if reloadIdx == -1 || restartIdx == -1 {
		t.Fatalf("calls = %v, want daemon-reload and restart", sysd.calls)
	}
	if reloadIdx > restartIdx {
		t.Errorf("ordering violation: daemon-reload at %d must be before restart at %d; calls=%v", reloadIdx, restartIdx, sysd.calls)
	}
	// Without restart, only reload should appear.
	srv2, sysd2, _ := newTestServer(t, okValidator)
	rec, _ = doJSON(t, srv2, "PUT", "/api/units/system/web.container",
		fmt.Sprintf(`{"content": %q, "restart": false}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("no-restart status %d", rec.Code)
	}
	for _, c := range sysd2.calls {
		if strings.HasPrefix(c, "restart") {
			t.Errorf("restart issued without request: %v", sysd2.calls)
		}
	}
	if len(sysd2.calls) == 0 || !strings.HasPrefix(sysd2.calls[0], "daemon-reload") {
		t.Errorf("daemon-reload not first without restart: %v", sysd2.calls)
	}
}

func TestPutUnitDaemonReloadFailureDegradesToWarning(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	sysd.fail = map[string]error{"daemon-reload": fmt.Errorf("reload broke")}
	content := "[Container]\nImage=docker.io/library/redis:7\n"
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/cache.container",
		fmt.Sprintf(`{"content": %q}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	warnings := body["warnings"].([]any)
	found := false
	for _, w := range warnings {
		if strings.Contains(w.(string), "daemon-reload") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want daemon-reload entry", warnings)
	}
	got, err := os.ReadFile(filepath.Join(dir, "cache.container"))
	if err != nil || string(got) != content {
		t.Fatalf("file not persisted after reload failure: %q %v", got, err)
	}
	if len(sysd.calls) == 0 || !strings.Contains(sysd.calls[0], "daemon-reload") {
		t.Errorf("daemon-reload not recorded: %v", sysd.calls)
	}
}

func TestPutUnitRestartFailureDegradesToWarning(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	sysd.fail = map[string]error{"restart": fmt.Errorf("restart broke")}
	content := "[Container]\nImage=docker.io/library/redis:7\n"
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/cache.container",
		fmt.Sprintf(`{"content": %q, "restart": true}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	warnings := body["warnings"].([]any)
	found := false
	for _, w := range warnings {
		if strings.Contains(w.(string), "restart") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want restart entry", warnings)
	}
	got, err := os.ReadFile(filepath.Join(dir, "cache.container"))
	if err != nil || string(got) != content {
		t.Fatalf("file not persisted after restart failure: %q %v", got, err)
	}
	hasReload, hasRestart := false, false
	for _, c := range sysd.calls {
		if strings.HasPrefix(c, "daemon-reload") {
			hasReload = true
		}
		if strings.HasPrefix(c, "restart") {
			hasRestart = true
		}
	}
	if !hasReload || !hasRestart {
		t.Errorf("calls = %v, want both daemon-reload and restart (restart warned)", sysd.calls)
	}
	// Ordering still holds even when restart fails.
	reloadIdx, restartIdx := -1, -1
	for i, c := range sysd.calls {
		if strings.HasPrefix(c, "daemon-reload") && reloadIdx == -1 {
			reloadIdx = i
		}
		if strings.HasPrefix(c, "restart") && restartIdx == -1 {
			restartIdx = i
		}
	}
	if reloadIdx > restartIdx {
		t.Errorf("ordering violation under restart failure: %v", sysd.calls)
	}
}

func TestPutUnitGitFailureDegradesToWarning(t *testing.T) {
	dir := t.TempDir()
	store, err := gitstore.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{}}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}, Git: store}},
		Systemd:  sysd,
		Validate: okValidator,
		Version:  "test",
	})
	// Sabotage the git repo so CommitFile fails but the write still lands.
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	content := "[Container]\nImage=docker.io/library/nginx:latest\n"
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/web.container",
		fmt.Sprintf(`{"content": %q}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	warnings := body["warnings"].([]any)
	found := false
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w.(string)), "git") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want git entry", warnings)
	}
	got, err := os.ReadFile(filepath.Join(dir, "web.container"))
	if err != nil || string(got) != content {
		t.Fatalf("file not persisted after git failure: %q %v", got, err)
	}
}

func TestPutUnitValidationRejection(t *testing.T) {
	srv, sysd, dir := newTestServer(t, rejectValidator)
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/bad.container", `{"content": "[Container]\n"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	v := body["validation"].(map[string]any)
	if v["valid"] != false || v["output"] != "bad key" {
		t.Errorf("validation = %v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.container")); !os.IsNotExist(err) {
		t.Error("rejected unit must not be written to disk")
	}
	if len(sysd.calls) != 0 {
		t.Errorf("rejected unit must not touch systemd; calls = %v", sysd.calls)
	}
}

func TestPutUnitStaleBaseRejected(t *testing.T) {
	srv, _, dir := newTestServer(t, okValidator)
	loaded := "[Container]\nImage=docker.io/jellyfin/jellyfin:latest\n"
	// Someone else changes the file after our editor loaded it.
	changed := "[Container]\nImage=docker.io/jellyfin/jellyfin:10.9\n"
	if err := os.WriteFile(filepath.Join(dir, "jellyfin.container"), []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/jellyfin.container",
		fmt.Sprintf(`{"content": "[Container]\nImage=x\n", "baseContent": %q}`, loaded))
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale save: status %d (%v), want 409", rec.Code, body)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "jellyfin.container")); string(got) != changed {
		t.Error("stale save modified the file")
	}
	// Matching base saves fine; omitted base keeps the old unchecked behavior.
	rec, _ = doJSON(t, srv, "PUT", "/api/units/system/jellyfin.container",
		fmt.Sprintf(`{"content": "[Container]\nImage=y\n", "baseContent": %q}`, changed))
	if rec.Code != http.StatusOK {
		t.Errorf("fresh save: status %d, want 200", rec.Code)
	}
	rec, _ = doJSON(t, srv, "PUT", "/api/units/system/jellyfin.container", `{"content": "[Container]\nImage=z\n"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("no-base save: status %d, want 200", rec.Code)
	}
}

func TestPutUnitBadName(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	for _, name := range []string{"evil.txt", "..%2Fowned.container", ".hidden.container"} {
		rec, _ := doJSON(t, srv, "PUT", "/api/units/system/"+name, `{"content": ""}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %q: status %d, want 400", name, rec.Code)
		}
	}
}

func TestAction(t *testing.T) {
	srv, sysd, _ := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "POST", "/api/units/system/jellyfin.container/action", `{"action":"stop"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if want := "stop system jellyfin.service"; len(sysd.calls) == 0 || sysd.calls[0] != want {
		t.Errorf("calls = %v, want [%q]", sysd.calls, want)
	}
	rec, _ = doJSON(t, srv, "POST", "/api/units/system/jellyfin.container/action", `{"action":"self-destruct"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown action: status %d, want 400", rec.Code)
	}
}

func TestActionEnableDisableMutatesInstallSection(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	path := filepath.Join(dir, "jellyfin.container")
	if err := os.WriteFile(path, []byte("[Container]\nImage=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, _ := doJSON(t, srv, "POST", "/api/units/system/jellyfin.container/action", `{"action":"enable"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: status %d: %s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.Contains(got, "[Install]\nWantedBy=multi-user.target\n") {
		t.Fatalf("enable content = %q", got)
	}
	if len(sysd.calls) != 1 || !strings.HasPrefix(sysd.calls[0], "daemon-reload system") {
		t.Fatalf("enable systemd calls = %v, want daemon-reload only", sysd.calls)
	}

	rec, _ = doJSON(t, srv, "POST", "/api/units/system/jellyfin.container/action", `{"action":"disable"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable: status %d: %s", rec.Code, rec.Body.String())
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); strings.Contains(got, "WantedBy=") || strings.Contains(got, "RequiredBy=") || strings.Contains(got, "Alias=") {
		t.Fatalf("disable content still has install links = %q", got)
	}
}

func TestSetInstallEnabledPreservesExistingInstall(t *testing.T) {
	content := "# keep\n[Unit]\nDescription=x\n\n[Install]\n# keep install comment\nWantedBy=default.target\nAlias=x.service\n"
	got := setInstallEnabled(content, false, "multi-user.target")
	if !strings.Contains(got, "# keep install comment") {
		t.Fatalf("disable dropped comments: %q", got)
	}
	if strings.Contains(got, "WantedBy=") || strings.Contains(got, "Alias=") {
		t.Fatalf("disable kept install links: %q", got)
	}
	got = setInstallEnabled(got, true, "multi-user.target")
	if !strings.Contains(got, "WantedBy=multi-user.target") {
		t.Fatalf("enable did not add wanted target: %q", got)
	}
}

func TestDeleteUnit(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "DELETE", "/api/units/system/jellyfin.container", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "jellyfin.container")); !os.IsNotExist(err) {
		t.Error("unit file still on disk after DELETE")
	}
	joined := strings.Join(sysd.calls, "; ")
	if !strings.Contains(joined, "stop system jellyfin.service") || !strings.Contains(joined, "daemon-reload") {
		t.Errorf("systemd calls = %q; want stop then daemon-reload", joined)
	}
}

func TestValidateEndpoint(t *testing.T) {
	srv, _, _ := newTestServer(t, rejectValidator)
	rec, body := doJSON(t, srv, "POST", "/api/validate",
		`{"scope":"system","name":"x.container","content":"[Container]\n"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if v := body["validation"].(map[string]any); v["valid"] != false {
		t.Errorf("validation = %v", v)
	}
}

func TestPutUnitSyntaxGate(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/bad.container", `{"content": "[Container\nImage=nginx"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("syntax gate: status %d, want 422", rec.Code)
	}
	v := body["validation"].(map[string]any)
	if v["valid"] != false {
		t.Errorf("validation valid = %v, want false", v["valid"])
	}
	if v["stage"] != "syntax" {
		t.Errorf("validation stage = %v, want syntax", v["stage"])
	}
	out, _ := v["output"].(string)
	if !strings.Contains(strings.ToLower(out), "malformed") {
		t.Errorf("validation output = %q, want malformed header", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.container")); !os.IsNotExist(err) {
		t.Error("rejected unit must not be written to disk")
	}
	if len(sysd.calls) != 0 {
		t.Errorf("rejected unit must not touch systemd; calls = %v", sysd.calls)
	}
}

func TestPutUnitSyntaxGateAllowsValid(t *testing.T) {
	srv, sysd, dir := newTestServer(t, okValidator)
	content := "[Container]\nImage=docker.io/library/nginx:latest\n"
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/web.container", fmt.Sprintf(`{"content": %q, "restart": false}`, content))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid content: status %d: %s", rec.Code, rec.Body.String())
	}
	if body["validation"] != nil {
		if v, ok := body["validation"].(map[string]any); ok && v["valid"] == false {
			t.Errorf("valid content rejected: %v", v)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "web.container")); err != nil {
		t.Fatalf("valid unit not written: %v", err)
	}
	joined := strings.Join(sysd.calls, "; ")
	if !strings.Contains(joined, "daemon-reload") {
		t.Errorf("valid save must trigger daemon-reload; calls = %q", joined)
	}
}

func TestValidateSyntaxGate(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, body := doJSON(t, srv, "POST", "/api/validate", `{"scope":"system","name":"x.container","content":"Image=nginx"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	v := body["validation"].(map[string]any)
	if v["valid"] != false {
		t.Errorf("validation = %v, want valid=false", v)
	}
	if v["stage"] != "syntax" {
		t.Errorf("stage = %v, want syntax", v["stage"])
	}
	if !strings.Contains(strings.ToLower(v["output"].(string)), "outside") {
		t.Errorf("output = %q, want outside of any section", v["output"])
	}
}

func TestPutUnitGeneratorRejectionStage(t *testing.T) {
	srv, _, _ := newTestServer(t, rejectValidator)
	rec, body := doJSON(t, srv, "PUT", "/api/units/system/bad2.container", `{"content": "[Container]\nImage=nginx\n"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	v := body["validation"].(map[string]any)
	if v["valid"] != false {
		t.Errorf("valid = %v, want false", v["valid"])
	}
	if v["stage"] != "generator" {
		t.Errorf("stage = %v, want generator", v["stage"])
	}
}

func TestReadOnlyShadowedUnit(t *testing.T) {
	primary := t.TempDir()
	secondary := t.TempDir()
	if err := os.WriteFile(filepath.Join(secondary, "vendored.container"), []byte("[Container]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{primary, secondary}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
	})
	rec, _ := doJSON(t, srv, "PUT", "/api/units/system/vendored.container", `{"content":"[Container]\n"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("PUT to read-only dir: status %d, want 409", rec.Code)
	}
	rec, _ = doJSON(t, srv, "DELETE", "/api/units/system/vendored.container", "")
	if rec.Code != http.StatusConflict {
		t.Errorf("DELETE in read-only dir: status %d, want 409", rec.Code)
	}
}

func TestUIIsServed(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	rec, _ := doJSON(t, srv, "GET", "/", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Rookery") {
		t.Errorf("GET /: status %d", rec.Code)
	}
}

// ROOK-008: cheap action response must not call Podman.
type countingPodman struct {
	containersCalls int
	statsCalls      int
	inspectCalls    int
}

func (f *countingPodman) Info(context.Context) (*podman.Info, error) { return &podman.Info{}, nil }
func (f *countingPodman) Containers(context.Context) ([]podman.ContainerSummary, error) {
	f.containersCalls++
	return nil, nil
}
func (f *countingPodman) Stats(context.Context) ([]podman.ContainerStats, error) {
	f.statsCalls++
	return nil, nil
}
func (f *countingPodman) InspectContainer(context.Context, string) ([]byte, error) {
	f.inspectCalls++
	return []byte(`[]`), nil
}
func (f *countingPodman) StopContainer(context.Context, string) error            { return nil }
func (f *countingPodman) ImageDigests(context.Context, string) ([]string, error) { return nil, nil }
func (f *countingPodman) PullImage(context.Context, string) error                { return nil }

func TestActionCheapResponseNoPodmanCalls(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "web.container"), []byte("[Container]\nImage=example.test/web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{
		"web.service": {Load: "loaded", Active: "active", Sub: "running"},
	}}
	pod := &countingPodman{}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}}},
		Systemd:  sysd,
		Validate: okValidator,
		Podman:   pod,
		Version:  "test",
	})
	// Action path must be runtime-free.
	rec, _ := doJSON(t, srv, "POST", "/api/units/system/web.container/action", `{"action":"restart"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("action status %d", rec.Code)
	}
	if pod.containersCalls != 0 || pod.statsCalls != 0 || pod.inspectCalls != 0 {
		t.Fatalf("action path invoked podman: containers=%d stats=%d inspect=%d", pod.containersCalls, pod.statsCalls, pod.inspectCalls)
	}
	// GET path must still enrich via runtime (if podman available) — not asserted here but verify it doesn't panic.
	rec, _ = doJSON(t, srv, "GET", "/api/units/system/web.container", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status %d", rec.Code)
	}
}

func TestActionStatusAfterTransition(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "web.container"), []byte("[Container]\nImage=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{
		"web.service": {Load: "loaded", Active: "inactive", Sub: "dead"},
	}}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}}},
		Systemd:  sysd,
		Validate: okValidator,
		Version:  "test",
	})
	rec, body := doJSON(t, srv, "POST", "/api/units/system/web.container/action", `{"action":"start"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("start status %d", rec.Code)
	}
	if len(sysd.calls) != 1 || sysd.calls[0] != "start system web.service" {
		t.Fatalf("calls = %v, want [start system web.service]", sysd.calls)
	}
	if body["unit"] == nil {
		t.Fatalf("response missing unit")
	}
	// The cheap response must still be used for other verbs.
	rec, body = doJSON(t, srv, "POST", "/api/units/system/web.container/action", `{"action":"stop"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status %d", rec.Code)
	}
	if body["unit"] == nil {
		t.Fatalf("response missing unit")
	}
}

func TestFourKindLifecycleActions(t *testing.T) {
	tests := []struct {
		name    string
		service string
	}{
		{"rook.container", "rook.service"},
		{"rook.pod", "rook-pod.service"},
		{"rook.network", "rook-network.service"},
		{"rook.volume", "rook-volume.service"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.name), []byte("[Container]\nImage=example.test/rook\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{
				tc.service: {Load: "loaded", Active: "active", Sub: "running"},
			}}
			srv := New(Options{
				Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{dir}}},
				Systemd:  sysd,
				Validate: okValidator,
				Version:  "test",
			})
			// start maps to correct service
			rec, _ := doJSON(t, srv, "POST", "/api/units/system/"+tc.name+"/action", `{"action":"start"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("start status %d", rec.Code)
			}
			if sysd.calls[0] != "start system "+tc.service {
				t.Fatalf("start call = %q, want start system %s", sysd.calls[0], tc.service)
			}
			// enable writes WantedBy and daemon-reloads
			sysd.calls = nil
			rec, _ = doJSON(t, srv, "POST", "/api/units/system/"+tc.name+"/action", `{"action":"enable"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("enable status %d: %s", rec.Code, rec.Body.String())
			}
			data, _ := os.ReadFile(filepath.Join(dir, tc.name))
			if !strings.Contains(string(data), "WantedBy=multi-user.target") {
				t.Fatalf("enable content = %q", string(data))
			}
			if len(sysd.calls) == 0 || sysd.calls[0] != "daemon-reload system " {
				t.Fatalf("enable calls = %v, want daemon-reload first", sysd.calls)
			}
			// disable strips all four keys
			sysd.calls = nil
			rec, _ = doJSON(t, srv, "POST", "/api/units/system/"+tc.name+"/action", `{"action":"disable"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("disable status %d", rec.Code)
			}
			data, _ = os.ReadFile(filepath.Join(dir, tc.name))
			for _, key := range []string{"WantedBy=", "RequiredBy=", "Alias=", "UpheldBy="} {
				if strings.Contains(string(data), key) {
					t.Fatalf("disable still contains %q: %q", key, string(data))
				}
			}
		})
	}
}

func TestSetInstallEnabledStripsUpheldBy(t *testing.T) {
	content := "[Install]\nWantedBy=default.target\nUpheldBy=default.target\nAlias=foo.service\nRequiredBy=multi-user.target\n"
	got := setInstallEnabled(content, false, "multi-user.target")
	for _, key := range []string{"WantedBy=", "RequiredBy=", "Alias=", "UpheldBy="} {
		if strings.Contains(got, key) {
			t.Fatalf("disable kept %q: %q", key, got)
		}
	}
}

func TestActionEnableDisableReadOnlyConflict(t *testing.T) {
	primary := t.TempDir()
	secondary := t.TempDir()
	if err := os.WriteFile(filepath.Join(secondary, "vendored.container"), []byte("[Container]\nImage=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{primary, secondary}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
	})
	rec, _ := doJSON(t, srv, "POST", "/api/units/system/vendored.container/action", `{"action":"enable"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("enable read-only: status %d, want 409", rec.Code)
	}
	rec, _ = doJSON(t, srv, "POST", "/api/units/system/vendored.container/action", `{"action":"disable"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("disable read-only: status %d, want 409", rec.Code)
	}
}

func TestRootlessEnableUsesDefaultTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.container"), []byte("[Container]\nImage=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sysd := &fakeSystemd{states: map[string]systemd.UnitStatus{}}
	srv := New(Options{
		Areas:    []Area{{Label: "alice", Scope: systemd.Scope{User: "alice"}, Dirs: []string{dir}}},
		Systemd:  sysd,
		Validate: okValidator,
		Version:  "test",
	})
	rec, _ := doJSON(t, srv, "POST", "/api/units/alice/app.container/action", `{"action":"enable"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable status %d: %s", rec.Code, rec.Body.String())
	}
	data, _ := os.ReadFile(filepath.Join(dir, "app.container"))
	if !strings.Contains(string(data), "WantedBy=default.target") {
		t.Fatalf("rootless enable content = %q, want default.target", string(data))
	}
	// also start should be scoped to user
	sysd.calls = nil
	rec, _ = doJSON(t, srv, "POST", "/api/units/alice/app.container/action", `{"action":"start"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("start status %d", rec.Code)
	}
	if len(sysd.calls) == 0 || !strings.Contains(sysd.calls[0], "alice") {
		t.Fatalf("rootless start call = %v, want alice scope", sysd.calls)
	}
}
