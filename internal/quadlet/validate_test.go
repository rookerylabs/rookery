package quadlet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeGenerator(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-gen")
	// body is shell script content; make it executable
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidateEndToEnd(t *testing.T) {
	orig := GeneratorCandidates
	defer func() { GeneratorCandidates = orig }()

	t.Run("reject 5.x", func(t *testing.T) {
		tmp := t.TempDir()
		gen := writeFakeGenerator(t, tmp, `echo "/tmp/rookery-validate-xyz/x.container:5:4: Invalid key Bogus in section Container"
exit 1`)
		GeneratorCandidates = []string{gen}
		res, err := Validate(context.Background(), false, "x.container", "[Container]\nImage=x\nBogus=yes\n")
		if err != nil {
			t.Fatalf("unexpected err %v", err)
		}
		if res.Available != true || res.Valid != false {
			t.Fatalf("expected invalid, got %+v", res)
		}
		if !strings.Contains(res.Output, "Invalid key Bogus") {
			t.Fatalf("output missing, got %q", res.Output)
		}
		if len(res.Issues) != 1 || res.Issues[0].Line != 5 || res.Issues[0].Col != 4 {
			t.Fatalf("issues wrong %+v", res.Issues)
		}
		if res.Issues[0].Message != "Invalid key Bogus in section Container" {
			t.Fatalf("message wrong %q", res.Issues[0].Message)
		}
	})

	t.Run("accept", func(t *testing.T) {
		tmp := t.TempDir()
		gen := writeFakeGenerator(t, tmp, `exit 0`)
		GeneratorCandidates = []string{gen}
		res, err := Validate(context.Background(), false, "x.container", "[Container]\nImage=x\n")
		if err != nil {
			t.Fatalf("unexpected err %v", err)
		}
		if !res.Valid || !res.Available {
			t.Fatalf("expected valid, got %+v", res)
		}
		if len(res.Issues) != 0 {
			t.Fatalf("expected no issues, got %+v", res.Issues)
		}
	})

	t.Run("no generator", func(t *testing.T) {
		GeneratorCandidates = []string{"/nonexistent/path/quadlet"}
		res, err := Validate(context.Background(), false, "x.container", "content")
		if err != nil {
			t.Fatalf("unexpected err %v", err)
		}
		if res.Available != false || res.Valid != true {
			t.Fatalf("expected unavailable valid, got %+v", res)
		}
	})

	t.Run("user scope argv and delivery", func(t *testing.T) {
		tmp := t.TempDir()
		argsFile := filepath.Join(tmp, "args")
		// fake records args and checks QUADLET_UNIT_DIRS content
		script := `
echo "$*" > "` + argsFile + `"
if [ -z "$QUADLET_UNIT_DIRS" ]; then echo "no QUADLET_UNIT_DIRS"; exit 2; fi
if [ ! -f "$QUADLET_UNIT_DIRS/x.container" ]; then echo "missing file"; exit 2; fi
# verify content contains Image=x
grep -q "Image=x" "$QUADLET_UNIT_DIRS/x.container" || { echo "content mismatch"; exit 2; }
exit 0
`
		gen := writeFakeGenerator(t, tmp, script)
		GeneratorCandidates = []string{gen}
		_, err := Validate(context.Background(), true, "x.container", "[Container]\nImage=x\n")
		if err != nil {
			t.Fatalf("validate err %v", err)
		}
		args, _ := os.ReadFile(argsFile)
		argStr := string(args)
		if !strings.Contains(argStr, "-dryrun") {
			t.Fatalf("argv missing -dryrun: %q", argStr)
		}
		if !strings.Contains(argStr, "-user") {
			t.Fatalf("argv missing -user: %q", argStr)
		}
	})

	t.Run("contains dryrun even without user", func(t *testing.T) {
		tmp := t.TempDir()
		argsFile := filepath.Join(tmp, "args2")
		script := `echo "$*" > "` + argsFile + `"
exit 0`
		gen := writeFakeGenerator(t, tmp, script)
		GeneratorCandidates = []string{gen}
		_, err := Validate(context.Background(), false, "x.container", "hi")
		if err != nil {
			t.Fatalf("err %v", err)
		}
		args, _ := os.ReadFile(argsFile)
		if !strings.Contains(string(args), "-dryrun") {
			t.Fatalf("missing -dryrun %q", string(args))
		}
		if strings.Contains(string(args), "-user") {
			t.Fatalf("system scope should not have -user %q", string(args))
		}
	})
}
