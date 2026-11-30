package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	papi "github.com/rookerylabs/rookery-agent-api"
	"github.com/rookerylabs/rookery/internal/agent"
	"github.com/rookerylabs/rookery/internal/hostinfo"
	"github.com/rookerylabs/rookery/internal/quadlet"
	"github.com/rookerylabs/rookery/internal/systemd"
)

var fakeValidateResult *papi.ValidateResult

func fakeAgentNoValidate(t *testing.T, token string, units []papi.Unit, notFound bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET "+papi.PathScopes, guard(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(papi.HostInfo{Host: "pi", AgentVersion: "test", WireVersion: papi.Version, Scopes: []papi.Scope{{ID: "tobagin", Label: "tobagin", User: "tobagin", ContainersTotal: len(units)}}})
	}))
	mux.HandleFunc("GET "+papi.PathUnits, guard(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(units) }))
	mux.HandleFunc("GET "+papi.PathContainers, guard(func(w http.ResponseWriter, _ *http.Request) {
		cs := make([]papi.Container, 0, len(units))
		for _, u := range units {
			cs = append(cs, papi.Container{ID: u.Name, Names: []string{u.Name}, Labels: map[string]string{"PODMAN_SYSTEMD_UNIT": u.Service}})
		}
		_ = json.NewEncoder(w).Encode(cs)
	}))
	mux.HandleFunc("GET "+papi.PathStats, guard(func(w http.ResponseWriter, _ *http.Request) {
		st := make([]papi.Stat, 0, len(units))
		for _, u := range units {
			st = append(st, papi.Stat{ID: u.Name, Name: u.Name, CPUPct: 5, MemBytes: 1 << 20})
		}
		_ = json.NewEncoder(w).Encode(st)
	}))
	mux.HandleFunc("GET "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[Container]\nImage=example.com/" + r.PathValue("name") + "\n"))
	}))
	mux.HandleFunc("GET "+papi.PathUnitsPrefix+"{name}/logs", guard(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("line one\nline two\n")) }))
	mux.HandleFunc("PUT "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotWrite = written{name: r.PathValue("name"), content: string(b), scope: r.URL.Query().Get(papi.ScopeParam)}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("DELETE "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		gotWrite = written{deleted: r.PathValue("name"), scope: r.URL.Query().Get(papi.ScopeParam)}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST "+papi.PathUnitsPrefix+"{name}/{action}", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("action") == "validate" {
			if notFound {
				http.NotFound(w, r)
				return
			}
			// Mirror what a real pre-validate agent does: its catch-all
			// {action} route rejects the unknown verb with 400 "unknown action"
			// (writeJSONStatus(http.StatusBadRequest, ActionResult)) — it is NOT
			// a 404, so the control-plane fallback must recognize this shape.
			res := papi.ActionResult{Unit: r.PathValue("name"), Action: "validate", Error: "unknown action"}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(res)
			return
		}
		gotAction = recorded{name: r.PathValue("name"), action: r.PathValue("action"), scope: r.URL.Query().Get(papi.ScopeParam)}
		_ = json.NewEncoder(w).Encode(papi.ActionResult{Unit: gotAction.name, Action: gotAction.action, OK: true})
	}))
	mux.HandleFunc("POST "+papi.PathDaemonReload, guard(func(w http.ResponseWriter, r *http.Request) {
		agentCalls = append(agentCalls, "daemon-reload "+r.URL.Query().Get(papi.ScopeParam))
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET "+papi.PathMetrics, guard(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(papi.HostMetrics{Hostname: "pi", Kernel: "6.8.0", Load1: 1.23, Cores: 4, CPUPct: 42, MemTotalKB: 8000000, MemAvailKB: 4000000, UptimeSeconds: 12345, DiskTotalBytes: 100 << 30, DiskAvailBytes: 40 << 30, NetRxBytesSec: 1.5e6, NetTxBytesSec: 0.5e6})
	}))
	return httptest.NewServer(mux)
}

// fakeAgent serves the multi-scope rookery-agent API for one scope ("tobagin"),
// so the connector can be exercised without a live podman.
func fakeAgent(t *testing.T, token string, units []papi.Unit) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET "+papi.PathScopes, guard(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(papi.HostInfo{
			Host: "pi", AgentVersion: "test", WireVersion: papi.Version,
			Scopes: []papi.Scope{{ID: "tobagin", Label: "tobagin", User: "tobagin", ContainersTotal: len(units)}},
		})
	}))
	mux.HandleFunc("GET "+papi.PathUnits, guard(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(units)
	}))
	mux.HandleFunc("GET "+papi.PathContainers, guard(func(w http.ResponseWriter, _ *http.Request) {
		cs := make([]papi.Container, 0, len(units))
		for _, u := range units {
			cs = append(cs, papi.Container{ID: u.Name, Names: []string{u.Name}, Labels: map[string]string{"PODMAN_SYSTEMD_UNIT": u.Service}})
		}
		_ = json.NewEncoder(w).Encode(cs)
	}))
	mux.HandleFunc("GET "+papi.PathStats, guard(func(w http.ResponseWriter, _ *http.Request) {
		st := make([]papi.Stat, 0, len(units))
		for _, u := range units {
			st = append(st, papi.Stat{ID: u.Name, Name: u.Name, CPUPct: 5, MemBytes: 1 << 20})
		}
		_ = json.NewEncoder(w).Encode(st)
	}))
	mux.HandleFunc("GET "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[Container]\nImage=example.com/" + r.PathValue("name") + "\n"))
	}))
	mux.HandleFunc("GET "+papi.PathUnitsPrefix+"{name}/logs", guard(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("line one\nline two\n"))
	}))
	mux.HandleFunc("PUT "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotWrite = written{name: r.PathValue("name"), content: string(b), scope: r.URL.Query().Get(papi.ScopeParam)}
		agentCalls = append(agentCalls, "write "+gotWrite.scope+" "+gotWrite.name)
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("DELETE "+papi.PathUnitsPrefix+"{name}/file", guard(func(w http.ResponseWriter, r *http.Request) {
		gotWrite = written{deleted: r.PathValue("name"), scope: r.URL.Query().Get(papi.ScopeParam)}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST "+papi.PathUnitsPrefix+"{name}/{action}", guard(func(w http.ResponseWriter, r *http.Request) {
		if failAgentAction != nil {
			http.Error(w, failAgentAction.Error(), http.StatusInternalServerError)
			return
		}
		gotAction = recorded{name: r.PathValue("name"), action: r.PathValue("action"), scope: r.URL.Query().Get(papi.ScopeParam)}
		agentCalls = append(agentCalls, "action "+gotAction.scope+" "+gotAction.name+" "+gotAction.action)
		_ = json.NewEncoder(w).Encode(papi.ActionResult{Unit: gotAction.name, Action: gotAction.action, OK: true})
	}))
	mux.HandleFunc("POST "+papi.PathDaemonReload, guard(func(w http.ResponseWriter, r *http.Request) {
		scope := r.URL.Query().Get(papi.ScopeParam)
		agentCalls = append(agentCalls, "daemon-reload "+scope)
		if failDaemonReload != nil {
			http.Error(w, failDaemonReload.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST "+papi.PathUnitsPrefix+"{name}/validate", guard(func(w http.ResponseWriter, _ *http.Request) {
		if fakeValidateResult != nil {
			_ = json.NewEncoder(w).Encode(*fakeValidateResult)
			return
		}
		_ = json.NewEncoder(w).Encode(papi.ValidateResult{Available: true, Valid: true})
	}))
	mux.HandleFunc("GET "+papi.PathMetrics, guard(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(papi.HostMetrics{
			Hostname:       "pi",
			Kernel:         "6.8.0",
			Load1:          1.23,
			Cores:          4,
			CPUPct:         42,
			MemTotalKB:     8000000,
			MemAvailKB:     4000000,
			UptimeSeconds:  12345,
			DiskTotalBytes: 100 << 30,
			DiskAvailBytes: 40 << 30,
			NetRxBytesSec:  1.5e6,
			NetTxBytesSec:  0.5e6,
		})
	}))
	return httptest.NewServer(mux)
}

type written struct{ name, content, deleted, scope string }
type recorded struct{ name, action, scope string }

var (
	gotWrite         written
	gotAction        recorded
	agentCalls       []string
	failAgentAction  error
	failDaemonReload error
)

func validStub(context.Context, bool, string, string) (quadlet.ValidationResult, error) {
	return quadlet.ValidationResult{Valid: true}, nil
}

// agentArea builds an area wired to ts, serving the "tobagin" user scope.
func agentArea(ts *httptest.Server, token string) Area {
	return Area{
		Label:      "pi.tobagin",
		NodeID:     "pi",
		Scope:      systemd.Scope{User: "tobagin"},
		Agent:      agent.New(ts.URL, token),
		AgentScope: "tobagin",
	}
}

func TestNodeInventoryViaAgent(t *testing.T) {
	units := []papi.Unit{
		{Name: "ntfy.container", Service: "ntfy.service", Status: papi.Status{Load: "loaded", Active: "active"}},
		{Name: "kuma.container", Service: "kuma.service", Status: papi.Status{Load: "loaded", Active: "active"}},
		{Name: "broken.container", Service: "broken.service", Status: papi.Status{Load: "loaded", Active: "failed"}},
	}
	ts := fakeAgent(t, "tok", units)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	nodes := s.nodeInventory(httptest.NewRequest(http.MethodGet, "/", nil))
	if len(nodes) != 1 {
		t.Fatalf("got %d nodes, want 1", len(nodes))
	}
	n := nodes[0]
	if n.ID != "pi" {
		t.Errorf("node id = %q, want pi", n.ID)
	}
	if n.Units != 3 || n.Running != 2 || n.Failed != 1 {
		t.Errorf("counts = units:%d running:%d failed:%d, want 3/2/1", n.Units, n.Running, n.Failed)
	}
	if n.Rootless.Units != 3 || n.Rootful.Units != 0 {
		t.Errorf("bucket = rootless:%d rootful:%d, want 3/0", n.Rootless.Units, n.Rootful.Units)
	}
}

func TestListUnitsViaAgent(t *testing.T) {
	units := []papi.Unit{{Name: "ntfy.container", Kind: "container", Service: "ntfy.service", Status: papi.Status{Load: "loaded", Active: "active", Sub: "running"}}}
	ts := fakeAgent(t, "tok", units)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	w := httptest.NewRecorder()
	s.handleListUnits(w, httptest.NewRequest(http.MethodGet, "/api/units", nil))
	var body struct {
		Units []unitJSON `json:"units"`
	}
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Units) != 1 {
		t.Fatalf("got %d units, want 1", len(body.Units))
	}
	u := body.Units[0]
	if u.Name != "ntfy.container" || u.Active != "active" || u.Scope != "pi.tobagin" || u.ReadOnly {
		t.Errorf("agent unit mapped wrong: %+v", u)
	}
	if u.Stats == nil || u.Stats.CPUPct != 5 {
		t.Errorf("agent unit stats not attached: %+v", u.Stats)
	}
}

func TestAgentStatsEndpoint(t *testing.T) {
	units := []papi.Unit{{Name: "ntfy.container", Service: "ntfy.service", Status: papi.Status{Active: "active"}}}
	ts := fakeAgent(t, "tok", units)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	w := httptest.NewRecorder()
	s.handleStats(w, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	var body struct {
		Stats map[string]unitStats `json:"stats"`
	}
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if st, ok := body.Stats["pi.tobagin/ntfy.container"]; !ok || st.CPUPct != 5 {
		t.Errorf("handleStats agent entry missing/wrong: %+v", body.Stats)
	}
}

func TestAgentActionRoutesToAgent(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotAction = recorded{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"restart"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "ntfy.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if gotAction.action != "restart" || gotAction.name != "ntfy.container" || gotAction.scope != "tobagin" {
		t.Errorf("agent got %+v, want name=ntfy.container action=restart scope=tobagin", gotAction)
	}
}

func TestGetUnitViaAgent(t *testing.T) {
	units := []papi.Unit{{Name: "ntfy.container", Kind: "container", Service: "ntfy.service", Status: papi.Status{Active: "active"}}}
	ts := fakeAgent(t, "tok", units)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "ntfy.container")
	w := httptest.NewRecorder()
	s.handleGetUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	var body struct {
		Unit    unitJSON `json:"unit"`
		Content string   `json:"content"`
	}
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Content, "Image=example.com/ntfy.container") || body.Unit.Active != "active" {
		t.Errorf("unit not from agent: %+v content=%q", body.Unit, body.Content)
	}
}

func TestLogsViaAgent(t *testing.T) {
	ts := fakeAgent(t, "tok", []papi.Unit{{Name: "ntfy.container", Service: "ntfy.service"}})
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}

	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "ntfy.container")
	w := httptest.NewRecorder()
	s.handleLogs(w, r)
	if !strings.Contains(w.Body.String(), "data: line one") {
		t.Errorf("agent logs not streamed as SSE: %q", w.Body.String())
	}
}

func TestPutUnitViaAgent(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	agentCalls = nil
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}

	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=example.com/web\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if gotWrite.name != "web.container" || gotWrite.scope != "tobagin" || !strings.Contains(gotWrite.content, "example.com/web") {
		t.Errorf("agent did not receive scoped write: %+v", gotWrite)
	}
}

func TestAgentPutUnitStaleBaseRejected(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	agentCalls = nil
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	// Agent's current file is "[Container]\nImage=example.com/web.container\n"; send a stale base.
	stale := "[Container]\nImage=example.com/old\n"
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=example.com/new\n","baseContent":`+quoteJSON(stale)+`}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("stale agent save: status %d, want 409", w.Code)
	}
	if gotWrite.name != "" {
		t.Errorf("stale save issued write: %+v", gotWrite)
	}
	if len(agentCalls) != 0 {
		t.Errorf("stale save issued agent calls: %v", agentCalls)
	}
	if !strings.Contains(w.Body.String(), "changed on the agent") {
		t.Errorf("body missing actionable message: %s", w.Body.String())
	}
	// Matching base succeeds.
	gotWrite = written{}
	agentCalls = nil
	cur := "[Container]\nImage=example.com/web.container\n"
	r2 := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=example.com/new\n","baseContent":`+quoteJSON(cur)+`}`))
	r2.SetPathValue("scope", "pi.tobagin")
	r2.SetPathValue("name", "web.container")
	w2 := httptest.NewRecorder()
	s.handlePutUnit(w2, r2)
	if w2.Code != http.StatusOK {
		t.Fatalf("fresh agent save: status %d, body %s", w2.Code, w2.Body.String())
	}
	if gotWrite.name != "web.container" {
		t.Errorf("fresh save did not write: %+v", gotWrite)
	}
}

func TestAgentPutUnitOrderingWriteBeforeRestart(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	gotAction = recorded{}
	agentCalls = nil
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=example.com/web\n","restart":true}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if gotWrite.name != "web.container" || gotAction.action != "restart" {
		t.Fatalf("want write then restart, got write=%+v action=%+v calls=%v", gotWrite, gotAction, agentCalls)
	}
	writeIdx, restartIdx := -1, -1
	for i, c := range agentCalls {
		if strings.HasPrefix(c, "write") && writeIdx == -1 {
			writeIdx = i
		}
		if strings.Contains(c, "restart") && restartIdx == -1 {
			restartIdx = i
		}
	}
	if writeIdx == -1 || restartIdx == -1 {
		t.Fatalf("calls = %v, want write and restart", agentCalls)
	}
	if writeIdx > restartIdx {
		t.Errorf("ordering violation: write at %d after restart at %d; calls=%v", writeIdx, restartIdx, agentCalls)
	}
}

func TestAgentRestartFailureDegradesToWarning(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	agentCalls = nil
	failAgentAction = io.EOF
	defer func() { failAgentAction = nil }()
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=example.com/web\n","restart":true}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	warnings, _ := body["warnings"].([]any)
	found := false
	for _, ww := range warnings {
		if strings.Contains(strings.ToLower(ww.(string)), "restart") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want restart entry", warnings)
	}
	if gotWrite.name != "web.container" {
		t.Errorf("write not persisted when restart failed: %+v", gotWrite)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDeleteUnitViaAgent(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodDelete, "/x", nil)
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleDeleteUnit(w, r)
	if w.Code != http.StatusOK || gotWrite.deleted != "web.container" || gotWrite.scope != "tobagin" {
		t.Errorf("delete not routed to agent scope: code=%d %+v", w.Code, gotWrite)
	}
}

func TestAgentEnableRewritesInstall(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"enable"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("enable status %d, body %s", w.Code, w.Body)
	}
	if !strings.Contains(gotWrite.content, "WantedBy=default.target") {
		t.Errorf("enable did not write [Install] WantedBy: %q", gotWrite.content)
	}
}

func TestNodeInventoryAgentUnreachable(t *testing.T) {
	s := &Server{areas: []Area{{
		Label: "pi.tobagin", NodeID: "pi", Scope: systemd.Scope{User: "tobagin"},
		Agent: agent.New("http://127.0.0.1:1", "tok"), AgentScope: "tobagin",
	}}}
	nodes := s.nodeInventory(httptest.NewRequest(http.MethodGet, "/", nil))
	if len(nodes) != 1 || len(nodes[0].Errors) == 0 {
		t.Fatalf("want 1 node carrying an error, got %+v", nodes)
	}
}

func TestNodeInventoryAgentMetrics(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	nodes := s.nodeInventory(httptest.NewRequest(http.MethodGet, "/", nil))
	if len(nodes) != 1 {
		t.Fatalf("got %d nodes, want 1", len(nodes))
	}
	m := nodes[0].Metrics
	if m == nil {
		t.Fatal("metrics nil, want populated")
	}
	if m.DiskTotalBytes != 100<<30 || m.DiskAvailBytes != 40<<30 {
		t.Errorf("disk = %d, %d; want %d, %d", m.DiskTotalBytes, m.DiskAvailBytes, int64(100<<30), int64(40<<30))
	}
	if m.NetRxBytesSec != 1.5e6 || m.NetTxBytesSec != 0.5e6 {
		t.Errorf("net = %v, %v; want 1.5e6, 0.5e6", m.NetRxBytesSec, m.NetTxBytesSec)
	}
	if m.Hostname != "pi" || m.Cores != 4 || m.CPUPct != 42 {
		t.Errorf("other fields not mapped: %+v", m)
	}
}

func TestAgentHostMetricsMapsAllFields(t *testing.T) {
	hm := papi.HostMetrics{
		Hostname:       "h",
		Kernel:         "k",
		Load1:          9.9,
		Cores:          8,
		CPUPct:         77,
		MemTotalKB:     111,
		MemAvailKB:     222,
		UptimeSeconds:  333,
		DiskTotalBytes: 444,
		DiskAvailBytes: 555,
		NetRxBytesSec:  666.6,
		NetTxBytesSec:  777.7,
	}
	m := agentHostMetrics(hm)
	if m.Hostname != hm.Hostname || m.Kernel != hm.Kernel || m.Load1 != hm.Load1 || m.Cores != hm.Cores || m.CPUPct != hm.CPUPct || m.MemTotalKB != hm.MemTotalKB || m.MemAvailKB != hm.MemAvailKB || m.UptimeSeconds != hm.UptimeSeconds || m.DiskTotalBytes != hm.DiskTotalBytes || m.DiskAvailBytes != hm.DiskAvailBytes || m.NetRxBytesSec != hm.NetRxBytesSec || m.NetTxBytesSec != hm.NetTxBytesSec {
		t.Fatalf("agentHostMetrics mismatch: got %+v, want %+v", m, hm)
	}
}

func TestAgentMetricsJSONTagParity(t *testing.T) {
	apiM := papi.HostMetrics{
		Hostname:       "h",
		Kernel:         "6.1",
		Load1:          1.5,
		Cores:          4,
		CPUPct:         50,
		MemTotalKB:     1000,
		MemAvailKB:     500,
		UptimeSeconds:  999,
		DiskTotalBytes: 123456789,
		DiskAvailBytes: 98765432,
		NetRxBytesSec:  1.23e6,
		NetTxBytesSec:  4.56e6,
	}
	hostM := hostinfo.Metrics{
		Hostname:       "h",
		Kernel:         "6.1",
		Load1:          1.5,
		Cores:          4,
		CPUPct:         50,
		MemTotalKB:     1000,
		MemAvailKB:     500,
		UptimeSeconds:  999,
		DiskTotalBytes: 123456789,
		DiskAvailBytes: 98765432,
		NetRxBytesSec:  1.23e6,
		NetTxBytesSec:  4.56e6,
	}
	apiJSON, err := json.Marshal(apiM)
	if err != nil {
		t.Fatal(err)
	}
	hostJSON, err := json.Marshal(hostM)
	if err != nil {
		t.Fatal(err)
	}
	if string(apiJSON) != string(hostJSON) {
		t.Fatalf("JSON tag parity failed:\n api: %s\nhost: %s", apiJSON, hostJSON)
	}
}

func TestAgentPutValidationReject(t *testing.T) {
	fakeValidateResult = &papi.ValidateResult{Available: true, Valid: false, Output: "x.container: Invalid key Bogus in section Container"}
	defer func() { fakeValidateResult = nil }()
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=x\nBogus=yes\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "x.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != 422 {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "Invalid key Bogus") {
		t.Fatalf("body missing diagnostic: %s", w.Body.String())
	}
	if gotWrite.name != "" {
		t.Fatalf("write should not be forwarded, got %+v", gotWrite)
	}
}

func TestAgentPutValidationAccept(t *testing.T) {
	fakeValidateResult = &papi.ValidateResult{Available: true, Valid: true, Output: ""}
	defer func() { fakeValidateResult = nil }()
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=x\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "x.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if gotWrite.name != "x.container" {
		t.Fatalf("write not forwarded: %+v", gotWrite)
	}
}

func TestAgentPutFallbackOldAgent(t *testing.T) {
	ts := fakeAgentNoValidate(t, "tok", nil, false)
	defer ts.Close()
	gotWrite = written{}
	// control-plane validate stub returns valid; fallback should annotate.
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=x\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "x.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	v, _ := body["validation"].(map[string]any)
	out, _ := v["output"].(string)
	if !strings.Contains(out, "upgrade agent") {
		t.Fatalf("fallback annotation missing, output %q", out)
	}
	if gotWrite.name != "x.container" {
		t.Fatalf("write not forwarded on fallback valid: %+v", gotWrite)
	}
}

func TestAgentPutFallbackOldAgentRoute404(t *testing.T) {
	// An agent with no matching route at all answers 404; same visible fallback.
	ts := fakeAgentNoValidate(t, "tok", nil, true)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=x\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "x.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	v, _ := body["validation"].(map[string]any)
	out, _ := v["output"].(string)
	if !strings.Contains(out, "upgrade agent") {
		t.Fatalf("fallback annotation missing, output %q", out)
	}
	if gotWrite.name != "x.container" {
		t.Fatalf("write not forwarded on fallback valid: %+v", gotWrite)
	}
}

func TestAgentPutValidatorUnavailable(t *testing.T) {
	fakeValidateResult = &papi.ValidateResult{Available: false, Valid: true, Output: "podman quadlet generator not found"}
	defer func() { fakeValidateResult = nil }()
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"content":"[Container]\nImage=x\n"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "x.container")
	w := httptest.NewRecorder()
	s.handlePutUnit(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	if gotWrite.name != "x.container" {
		t.Fatalf("unavailable should still write, got %+v", gotWrite)
	}
}

func TestAgentValidateEndpoint(t *testing.T) {
	fakeValidateResult = &papi.ValidateResult{Available: true, Valid: false, Output: "x.container: bad"}
	defer func() { fakeValidateResult = nil }()
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	s := &Server{areas: []Area{agentArea(ts, "tok")}, validate: validStub}
	r := httptest.NewRequest(http.MethodPost, "/api/validate", strings.NewReader(`{"scope":"pi.tobagin","name":"x.container","content":"[Container]\nImage=x\n"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.handleValidate(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	v, _ := body["validation"].(map[string]any)
	if v["output"] != "x.container: bad" {
		t.Fatalf("validate output not from agent: %+v", body)
	}
}

func TestAgentEnableTriggersDaemonReload(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	agentCalls = nil
	failDaemonReload = nil
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"enable"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("enable status %d body %s", w.Code, w.Body)
	}
	if len(agentCalls) != 2 || agentCalls[0] != "write tobagin web.container" || agentCalls[1] != "daemon-reload tobagin" {
		t.Fatalf("agent calls = %v, want write then daemon-reload", agentCalls)
	}
	if !strings.Contains(gotWrite.content, "WantedBy=default.target") {
		t.Errorf("enable write missing WantedBy: %q", gotWrite.content)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["unit"]; !ok {
		t.Fatalf("enable response missing unit")
	}
	if warns, _ := body["warnings"].([]any); len(warns) != 0 {
		t.Fatalf("warnings should be empty on success: %v", warns)
	}
}

func TestAgentEnableDaemonReloadFailureWarns(t *testing.T) {
	ts := fakeAgent(t, "tok", nil)
	defer ts.Close()
	gotWrite = written{}
	agentCalls = nil
	failDaemonReload = fmt.Errorf("reload broke")
	defer func() { failDaemonReload = nil }()
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"enable"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("enable status %d body %s", w.Code, w.Body)
	}
	// file must still be written (warnings degrade, not fail)
	if gotWrite.name != "web.container" {
		t.Fatalf("file not written despite reload failure: %+v", gotWrite)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	warns, _ := body["warnings"].([]any)
	found := false
	for _, w := range warns {
		if strings.Contains(w.(string), "daemon-reload") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %v, want daemon-reload entry", warns)
	}
}

func TestAgentDisableStripsUpheldBy(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauth", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/file") {
			_, _ = w.Write([]byte("[Install]\nWantedBy=default.target\nUpheldBy=default.target\n"))
			return
		}
		if r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			gotWrite = written{name: r.URL.Query().Get("name"), content: string(b), scope: r.URL.Query().Get(papi.ScopeParam)}
			if gotWrite.name == "" {
				gotWrite.name = "web.container"
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		}
		if strings.Contains(r.URL.Path, "daemon-reload") {
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		}
		if strings.Contains(r.URL.Path, "/units") && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]papi.Unit{})
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	gotWrite = written{}
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"disable"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("disable status %d body %s", w.Code, w.Body)
	}
	if strings.Contains(gotWrite.content, "UpheldBy=") || strings.Contains(gotWrite.content, "WantedBy=") {
		t.Fatalf("disable should strip UpheldBy and WantedBy, got %q", gotWrite.content)
	}
}

func TestAgentActionStartReturnsUnit(t *testing.T) {
	ts := fakeAgent(t, "tok", []papi.Unit{{Name: "web.container", Service: "web.service", Status: papi.Status{Load: "loaded", Active: "active"}}})
	defer ts.Close()
	agentCalls = nil
	s := &Server{areas: []Area{agentArea(ts, "tok")}}
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"action":"start"}`))
	r.SetPathValue("scope", "pi.tobagin")
	r.SetPathValue("name", "web.container")
	w := httptest.NewRecorder()
	s.handleAction(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("start status %d body %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["unit"]; !ok {
		t.Fatalf("start response missing unit; body=%v", body)
	}
	if warns, _ := body["warnings"].([]any); warns != nil && len(warns) != 0 {
		t.Fatalf("warnings should be empty: %v", warns)
	}
}
