package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConvertJSON(t *testing.T) {
	raw := ConvertJSON("run", "podman run -d --name web -p 8080:80 nginx:alpine")
	var resp wasmResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if len(resp.Units) != 1 || resp.Units[0].Name != "web.container" || !strings.Contains(resp.Units[0].Content, "Image=nginx:alpine") {
		t.Fatalf("unexpected units: %+v", resp.Units)
	}

	raw = ConvertJSON("compose", "services:\n  redis:\n    image: redis:7\n")
	resp = wasmResponse{}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal compose: %v", err)
	}
	if resp.Error != "" || len(resp.Units) != 1 || resp.Units[0].Name != "redis.container" {
		t.Fatalf("unexpected compose result: %+v", resp)
	}

	raw = ConvertJSON("unknown", "x")
	resp = wasmResponse{}
	_ = json.Unmarshal([]byte(raw), &resp)
	if resp.Error == "" {
		t.Fatal("expected error for unknown kind")
	}
}
