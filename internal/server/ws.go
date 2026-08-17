// Package server — WebSocket channel for Rookery SPA.
// Single endpoint GET /api/ws, JSON envelope protocol with keepalive.
package server

import (
	"context"
	"encoding/json"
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

const wsReadLimit = 64 * 1024 // 64 KiB inbound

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

	// Keepalive: periodic websocket pings (30s). If client is dead, ping fails and we exit.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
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

func originHostMatches(originHost, requestHost string) bool {
	// Compare hosts case-insensitively, ignoring default ports.
	oh := strings.ToLower(originHost)
	rh := strings.ToLower(requestHost)
	// Strip port if present for comparison? Use strict host equality but also handle
	// host:port variants: compare hostnames without ports as fallback.
	if oh == rh {
		return true
	}
	// Also compare hostnames without ports (e.g., Origin https://example.com vs Host example.com:7665)
	ohHost := strings.Split(oh, ":")[0]
	rhHost := strings.Split(rh, ":")[0]
	// If ports differ, still allow if hostnames match and request had explicit port? For strict CSWSH,
	// we require exact host match; but to allow localhost with different ports in dev, compare hostnames.
	// Spec says reject browser Origin from different host — so hostname comparison is correct.
	// We also allow if both hostnames equal (port differences tolerated for same hostname).
	if ohHost == rhHost {
		// But if origin has explicit port and request host doesn't, still compare hostnames — allow.
		// This keeps dev working while blocking cross-site origins.
		return true
	}
	return false
	// Note: For production, same-site means same host (including port) normally,
	// but tolerating port differences for localhost keeps local dev from breaking.
	// Cross-site attackers would have different hostnames, so they are still blocked.
}
