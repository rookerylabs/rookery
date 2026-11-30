package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rookerylabs/rookery/internal/systemd"
	"github.com/rookerylabs/rookery/internal/userstore"
	"path/filepath"
)

func newWSServer(t *testing.T, opts Options) (*Server, *httptest.Server) {
	t.Helper()
	srv := New(opts)
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	return srv, hs
}

func wsURL(hs *httptest.Server) string {
	return "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/ws"
}

func TestWSUnauthenticatedRejectedWhenAuthConfigured(t *testing.T) {
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Password: "hunter2",
		Version:  "test",
	})
	hs := httptest.NewServer(srv)
	defer hs.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("unauthenticated dial should fail")
	}
	// When auth is configured, unauthenticated upgrade should be 401, not 101
	if resp != nil && resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want 401 (resp %#v err %v)", resp.StatusCode, resp, err)
	}
	// Also verify plain HTTP fetch returns 401 JSON without upgrade
	rec, body := doJSON(t, srv, "GET", "/api/ws", "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/ws status %d, want 401", rec.Code)
	}
	if body["error"] == nil {
		t.Errorf("expected JSON error body")
	}
}

func TestWSHelloOnConnect(t *testing.T) {
	srv, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "v9.9.9",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	// Read hello
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read hello: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal hello: %v data %s", err, data)
	}
	if env.Type != "hello" {
		t.Fatalf("type %q, want hello", env.Type)
	}
	var hello map[string]string
	if err := json.Unmarshal(env.Data, &hello); err != nil {
		t.Fatalf("hello data: %v", err)
	}
	if hello["version"] != "v9.9.9" {
		t.Errorf("version %q, want v9.9.9", hello["version"])
	}
	_ = srv
}

func TestWSPingPong(t *testing.T) {
	_, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	// consume hello
	_, _, _ = c.Read(ctx)

	// send ping with data
	payload, _ := json.Marshal(map[string]int{"n": 42})
	if err := c.Write(ctx, websocket.MessageText, mustMarshal(WsEnvelope{Type: "ping", Data: payload})); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read pong: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal pong: %v", err)
	}
	if env.Type != "pong" {
		t.Fatalf("type %q, want pong", env.Type)
	}
	var got map[string]int
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatalf("pong data: %v", err)
	}
	if got["n"] != 42 {
		t.Errorf("pong data n=%v, want 42", got)
	}
}

func TestWSUnknownTypeErrorKeepsOpen(t *testing.T) {
	_, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	_, _, _ = c.Read(ctx) // hello

	if err := c.Write(ctx, websocket.MessageText, mustMarshal(WsEnvelope{Type: "bogus"})); err != nil {
		t.Fatalf("write bogus: %v", err)
	}
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read error envelope: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Type != "error" {
		t.Fatalf("type %q, want error", env.Type)
	}
	if !strings.Contains(string(env.Data), "unknown message type") {
		t.Errorf("error data %s, want unknown message type", env.Data)
	}
	// Connection still usable: ping->pong
	if err := c.Write(ctx, websocket.MessageText, mustMarshal(WsEnvelope{Type: "ping"})); err != nil {
		t.Fatalf("write ping after error: %v", err)
	}
	_, data, err = c.Read(ctx)
	if err != nil {
		t.Fatalf("read pong after error: %v", err)
	}
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "pong" {
		t.Fatalf("pong after error: %v %s", err, data)
	}
}

func TestWSMalformedJSONCloses(t *testing.T) {
	_, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	_, _, _ = c.Read(ctx) // hello

	if err := c.Write(ctx, websocket.MessageText, []byte("{ not json")); err != nil {
		t.Fatalf("write malformed: %v", err)
	}
	// Server should send error envelope then close with 1003. Client read should get error envelope first, then close.
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read error envelope after malformed: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "error" {
		t.Fatalf("expected error envelope, got %v %s", err, data)
	}
	// Next read should be close error
	_, _, err = c.Read(ctx)
	if err == nil {
		t.Fatalf("expected close after malformed JSON")
	}
	if wsClose := websocket.CloseStatus(err); wsClose != websocket.StatusUnsupportedData {
		t.Errorf("close status %v, want %v", wsClose, websocket.StatusUnsupportedData)
	}
}

func TestWSOriginRejected(t *testing.T) {
	srv, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Browser-like request with Origin different host -> should be rejected
	header := http.Header{}
	header.Set("Origin", "https://evil.example.com")
	_, resp, err := websocket.Dial(ctx, wsURL(hs), &websocket.DialOptions{HTTPHeader: header})
	if err == nil {
		t.Fatalf("evil origin dial should fail")
	}
	if resp != nil && resp.StatusCode != http.StatusForbidden {
		t.Errorf("evil origin status %d, want 403", resp.StatusCode)
	}
	_ = srv
	// Same-host origin should be allowed (browser on same host)
	header2 := http.Header{}
	// Use hs URL host as allowed origin
	// hs.URL is like http://127.0.0.1:xxxxx
	u := strings.TrimPrefix(hs.URL, "http://")
	u = strings.TrimPrefix(u, "https://")
	origin := "http://" + u
	header2.Set("Origin", origin)
	c, _, err := websocket.Dial(ctx, wsURL(hs), &websocket.DialOptions{HTTPHeader: header2})
	if err != nil {
		t.Fatalf("same-origin dial failed: %v resp %v err %v", err, resp, origin)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read hello same-origin: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
		t.Fatalf("hello same-origin: %v %s", err, data)
	}
}

func TestWSConcurrentConnectionsIndependent(t *testing.T) {
	_, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx := context.Background()
	c1, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer c1.Close(websocket.StatusNormalClosure, "")
	c2, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer c2.Close(websocket.StatusNormalClosure, "")

	// Both get hello
	for i, c := range []*websocket.Conn{c1, c2} {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, data, err := c.Read(rctx)
		cancel()
		if err != nil {
			t.Fatalf("c%d hello: %v", i+1, err)
		}
		var env WsEnvelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
			t.Fatalf("c%d hello wrong: %v %s", i+1, err, data)
		}
	}
	// Close c1, c2 should still work
	c1.Close(websocket.StatusNormalClosure, "")
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c2.Write(rctx, websocket.MessageText, mustMarshal(WsEnvelope{Type: "ping"})); err != nil {
		t.Fatalf("c2 ping after c1 close: %v", err)
	}
	_, data, err := c2.Read(rctx)
	if err != nil {
		t.Fatalf("c2 pong: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "pong" {
		t.Fatalf("c2 pong wrong: %v %s", err, data)
	}
}

func TestWSNoAuthOpen(t *testing.T) {
	_, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "open",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial open: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("hello open: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
		t.Fatalf("hello open wrong: %v %s", err, data)
	}
}

func TestWSViewerAndShareAndToken(t *testing.T) {
	store, err := userstore.Open(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB().Close()
	if err := store.Create("admin", "adminpass123", userstore.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("viewer", "viewerpass1", userstore.RoleViewer); err != nil {
		t.Fatal(err)
	}
	srv := New(Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
		Users:    store,
	})
	hs := httptest.NewServer(srv)
	defer hs.Close()

	// viewer session should be allowed (GET ws is readOnlyAllowed)
	viewerCookie := loginCookie(t, srv, "viewer", "viewerpass1")
	{
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, _, err := websocket.Dial(ctx, wsURL(hs), &websocket.DialOptions{
			HTTPHeader: http.Header{"Cookie": []string{"rookery_session=" + viewerCookie}},
		})
		cancel()
		if err != nil {
			t.Fatalf("viewer dial: %v", err)
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, data, err := c.Read(rctx)
		rcancel()
		if err != nil {
			t.Fatalf("viewer hello: %v", err)
		}
		var env WsEnvelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
			t.Fatalf("viewer hello wrong")
		}
		c.Close(websocket.StatusNormalClosure, "")
	}

	// share link should be allowed
	shareTok := srv.mintShare(time.Now().Add(time.Hour))
	{
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, _, err := websocket.Dial(ctx, wsURL(hs), &websocket.DialOptions{
			HTTPHeader: http.Header{"Cookie": []string{"rookery_share=" + shareTok}},
		})
		cancel()
		if err != nil {
			t.Fatalf("share dial: %v", err)
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, data, err := c.Read(rctx)
		rcancel()
		if err != nil {
			t.Fatalf("share hello: %v", err)
		}
		var env WsEnvelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
			t.Fatalf("share hello wrong")
		}
		c.Close(websocket.StatusNormalClosure, "")
	}

	// Bearer token (non-browser, no Origin) should be allowed
	// Create token as admin
	adminCookie := loginCookie(t, srv, "admin", "adminpass123")
	rec, body := doJSON(t, srv, "POST", "/api/tokens", `{"name":"ci","role":"viewer"}`)
	// need admin cookie via ServeHTTP — doJSON without cookie will fail if auth needed. Use doBytesAs
	_ = adminCookie
	_ = rec
	_ = body
	// Create token properly with admin session
	req := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"ci","role":"admin"}`))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminCookie})
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("create token: %d %s", rr.Code, rr.Body.String())
	}
	var tokBody map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &tokBody); err != nil {
		t.Fatalf("token body: %v", err)
	}
	rawToken, _ := tokBody["token"].(string)
	if rawToken == "" {
		t.Fatalf("no token returned: %v", tokBody)
	}
	{
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, _, err := websocket.Dial(ctx, wsURL(hs), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + rawToken}},
		})
		cancel()
		if err != nil {
			t.Fatalf("bearer dial: %v", err)
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, data, err := c.Read(rctx)
		rcancel()
		if err != nil {
			t.Fatalf("bearer hello: %v", err)
		}
		var env WsEnvelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "hello" {
			t.Fatalf("bearer hello wrong")
		}
		c.Close(websocket.StatusNormalClosure, "")
	}
}

func TestWSBroadcastsUnitEvents(t *testing.T) {
	srv, hs := newWSServer(t, Options{
		Areas:    []Area{{Label: "system", Scope: systemd.Scope{}, Dirs: []string{t.TempDir()}}},
		Systemd:  &fakeSystemd{},
		Validate: okValidator,
		Version:  "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURL(hs), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	// Consume initial hello envelope.
	if _, _, err := c.Read(ctx); err != nil {
		t.Fatalf("read hello: %v", err)
	}

	// Trigger a unit save via HTTP API and expect a units.changed broadcast.
	rec, _ := doJSON(t, srv, "PUT", "/api/units/system/demo.container", `{"content":"[Container]\nImage=alpine\n"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT unit failed: %d %s", rec.Code, rec.Body.String())
	}

	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	var env WsEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal broadcast: %v", err)
	}
	if env.Type != "units.changed" {
		t.Fatalf("event type = %q, want units.changed (data=%s)", env.Type, env.Data)
	}
	if !strings.Contains(string(env.Data), "demo.container") {
		t.Errorf("broadcast data %s missing unit name", env.Data)
	}
}
