// Package server — WebSocket channel for Rookery SPA.
// Single endpoint GET /api/ws, JSON envelope protocol with keepalive.
package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// WsEnvelope is the JSON envelope for all WS messages.
type WsEnvelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

const (
	wsReadLimit = 64 * 1024 // 64 KiB inbound
	maxWSConns  = 64
)

// wsHub fans server-side change notifications out to connected WebSocket
// clients without ever blocking API mutation handlers.
type wsHub struct {
	mu      sync.RWMutex
	clients map[chan WsEnvelope]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{clients: map[chan WsEnvelope]struct{}{}}
}

func (h *wsHub) register() chan WsEnvelope {
	ch := make(chan WsEnvelope, 16)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *wsHub) unregister(ch chan WsEnvelope) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *wsHub) broadcast(eventType string, data any) {
	if h == nil {
		return
	}
	var raw json.RawMessage
	if data != nil {
		raw = mustMarshal(data)
	}
	env := WsEnvelope{Type: eventType, Data: raw}
	h.mu.RLock()
	for ch := range h.clients {
		select {
		case ch <- env:
		default:
			// Drop if client buffer is full; periodic polling catches up.
		}
	}
	h.mu.RUnlock()
}

func (s *Server) broadcastEvent(eventType string, data any) {
	if s.wsHub != nil {
		s.wsHub.broadcast(eventType, data)
	}
}

// handleWS upgrades GET /api/ws to a WebSocket. Auth is already enforced
// by Server.ServeHTTP (authRequired / readOnlyAllowed). This handler must
// be registered as "GET /api/ws" so the existing gate applies unchanged.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// CSWSH guard: reject cross-origin browser requests, allow non-browser
	// clients with no Origin header.
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !originHostMatches(u.Host, r.Host) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
	}

	if s.wsConns.Add(1) > maxWSConns {
		s.wsConns.Add(-1)
		httpError(w, http.StatusServiceUnavailable, "too many open websocket connections")
		return
	}
	defer s.wsConns.Add(-1)

	// Accept the upgrade. Use InsecureSkipVerify is false — we validate origin above.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// 64 KiB read limit enforced after accept as well.
	})
	if err != nil {
		return
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	// Enforce inbound limit.
	c.SetReadLimit(wsReadLimit)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Writer serialization.
	var writeMu sync.Mutex
	writeJSON := func(env WsEnvelope) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		// Use a short write timeout per message.
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, mustMarshal(env))
	}

	// hello immediately after upgrade.
	helloData, _ := json.Marshal(map[string]string{"version": s.version})
	if err := writeJSON(WsEnvelope{Type: "hello", Data: helloData}); err != nil {
		return
	}

	// Register for server-side change broadcasts.
	events := s.wsHub.register()
	defer s.wsHub.unregister(events)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case env := <-events:
				if err := writeJSON(env); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Keepalive: periodic websocket pings (30s) + session liveness check.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.authConfigured() && !s.authenticated(r) && !s.shareAccess(r) {
					c.Close(websocket.StatusPolicyViolation, "session expired")
					cancel()
					return
				}
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := c.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Message registry — small in-file map so later slices add types.
	handlers := map[string]func(json.RawMessage) WsEnvelope{
		"ping": func(data json.RawMessage) WsEnvelope {
			// echo data back in pong
			return WsEnvelope{Type: "pong", Data: data}
		},
	}

	// Read loop: 60s read deadline is implicit via Ping/Pong handling in the library;
	// we just block on Read and handle messages.
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			// Normal close or context canceled — exit.
			return
		}
		// Parse envelope.
		var env WsEnvelope
		if err := json.Unmarshal(msg, &env); err != nil {
			// Malformed JSON -> error envelope then close with 1003 (unsupported data)
			errData, _ := json.Marshal(map[string]string{"message": "malformed JSON: " + err.Error()})
			_ = writeJSON(WsEnvelope{Type: "error", Data: errData})
			c.Close(websocket.StatusUnsupportedData, "malformed JSON")
			return
		}
		if env.Type == "" {
			errData, _ := json.Marshal(map[string]string{"message": "missing message type"})
			_ = writeJSON(WsEnvelope{Type: "error", Data: errData})
			c.Close(websocket.StatusUnsupportedData, "missing type")
			return
		}
		if h, ok := handlers[env.Type]; ok {
			resp := h(env.Data)
			if err := writeJSON(resp); err != nil {
				return
			}
			continue
		}
		// Unknown type -> error envelope, keep connection open.
		errData, _ := json.Marshal(map[string]string{"message": "unknown message type: " + env.Type})
		if err := writeJSON(WsEnvelope{Type: "error", Data: errData}); err != nil {
			return
		}
	}
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func splitHostOnly(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"))
}

func originHostMatches(originHost, requestHost string) bool {
	oh := strings.ToLower(strings.TrimSpace(originHost))
	rh := strings.ToLower(strings.TrimSpace(requestHost))
	if oh == "" || rh == "" {
		return false
	}
	if oh == rh {
		return true
	}
	// Only tolerate differing ports on loopback hosts (local dev servers);
	// non-loopback hosts must match host and port strictly to prevent cross-port CSWSH.
	ohHost := splitHostOnly(oh)
	rhHost := splitHostOnly(rh)
	if ohHost == "" || ohHost != rhHost {
		return false
	}
	if ohHost == "localhost" {
		return true
	}
	if ip := net.ParseIP(ohHost); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}
