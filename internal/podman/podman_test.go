package podman

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResourceNameValidationBlocksTraversal(t *testing.T) {
	// Unix socket sun_path is capped at 108 bytes on Linux; use a short /tmp dir.
	dir, err := os.MkdirTemp("/tmp", "rp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var seen []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})}
	go srv.Serve(ln)
	defer srv.Close()

	cli := New(sock)
	ctx := context.Background()

	badNames := []string{
		"",
		"../secrets/json",
		"foo?force=true",
		"foo#frag",
		"foo\nbar",
		"/etc/passwd",
		"foo\\bar",
	}
	for _, bad := range badNames {
		if _, err := cli.InspectNetwork(ctx, bad); err == nil {
			t.Errorf("InspectNetwork(%q) succeeded, want error", bad)
		}
		if _, err := cli.InspectVolume(ctx, bad); err == nil {
			t.Errorf("InspectVolume(%q) succeeded, want error", bad)
		}
		if _, err := cli.InspectImage(ctx, bad); err == nil {
			t.Errorf("InspectImage(%q) succeeded, want error", bad)
		}
		if err := cli.RemoveNetwork(ctx, bad); err == nil {
			t.Errorf("RemoveNetwork(%q) succeeded, want error", bad)
		}
		if err := cli.RemoveVolume(ctx, bad); err == nil {
			t.Errorf("RemoveVolume(%q) succeeded, want error", bad)
		}
		if err := cli.RemoveImage(ctx, bad); err == nil {
			t.Errorf("RemoveImage(%q) succeeded, want error", bad)
		}
	}
	if _, err := cli.InspectNetwork(ctx, "a/b"); err == nil {
		t.Error("InspectNetwork(a/b) succeeded, want error")
	}
	if _, err := cli.InspectVolume(ctx, "a/b"); err == nil {
		t.Error("InspectVolume(a/b) succeeded, want error")
	}
	if len(seen) != 0 {
		t.Fatalf("bad names hit unix socket: %v", seen)
	}

	// Valid image ref with slash and tag is path-escaped cleanly.
	if _, err := cli.InspectImage(ctx, "ghcr.io/rookerylabs/app:v1"); err != nil {
		t.Fatalf("valid InspectImage failed: %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "ghcr.io%2Frookerylabs%2Fapp:v1") {
		t.Errorf("unexpected escaped path: %v", seen)
	}
}
