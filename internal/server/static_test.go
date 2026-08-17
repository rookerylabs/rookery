package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaticServesIndexAtRoot(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `<div id="root">`) {
		t.Fatalf("index.html missing <div id=\"root\">: %q", string(body)[:500])
	}
}

func TestStaticSPAFallbackForClientRoute(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	req := httptest.NewRequest("GET", "/units/some-client-route", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /units/... status %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `<div id="root">`) {
		t.Fatalf("SPA fallback missing <div id=\"root\">")
	}
	// Should be same as root.
	req2 := httptest.NewRequest("GET", "/", nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	body2, _ := io.ReadAll(rec2.Body)
	if string(body) != string(body2) {
		t.Fatalf("fallback body differs from index")
	}
}

func TestStaticServesRealAsset(t *testing.T) {
	srv, _, _ := newTestServer(t, okValidator)
	req := httptest.NewRequest("GET", "/logo.svg", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /logo.svg status %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if len(body) == 0 {
		t.Fatal("logo.svg empty")
	}
	if !strings.Contains(string(body), "<svg") {
		t.Fatalf("logo.svg missing <svg: %q", string(body)[:200])
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "svg") {
		t.Fatalf("logo.svg Content-Type %q, want svg", ct)
	}
}
