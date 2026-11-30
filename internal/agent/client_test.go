package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientEscapesUnitPathsAndBlocksRedirects(t *testing.T) {
	var seenURI string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/scopes" {
			http.Redirect(w, r, "http://127.0.0.1:1/evil", http.StatusFound)
			return
		}
		seenURI = r.URL.RequestURI()
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hs.Close()

	cli := New(hs.URL, "test-token")
	ctx := context.Background()

	// Redirects must not be followed.
	if _, err := cli.Scopes(ctx); err == nil {
		t.Fatal("Scopes followed HTTP redirect, want error")
	}

	// Path escaping prevents query/fragment injection in unit names.
	if err := cli.Action(ctx, "system", "app.container?scope=other#x", "restart"); err != nil {
		t.Fatalf("Action failed: %v", err)
	}
	if !strings.Contains(seenURI, "app.container%3Fscope=other%23x") || !strings.HasSuffix(seenURI, "?scope=system") {
		t.Errorf("unit name not properly path-escaped: %q", seenURI)
	}
}
