// Package main compiles Rookery's pure-Go Quadlet converter (podman run,
// Docker Compose, and podman inspect JSON) to WebAssembly for zero-backend
// browser embedding on the Rookery website.
package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rookerylabs/rookery/internal/convert"
)

type wasmResponse struct {
	Units []convert.GeneratedUnit `json:"units,omitempty"`
	Error string                  `json:"error,omitempty"`
}

// ConvertJSON converts input of kind ("run", "compose", or "inspect") into
// Quadlet unit files and returns a JSON payload suitable for JS consumers.
func ConvertJSON(kind, input string) string {
	var resp wasmResponse
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "run", "podman-run", "docker-run":
		u, err := convert.FromRunCommand(input)
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.Units = []convert.GeneratedUnit{u}
		}
	case "compose", "docker-compose":
		units, err := convert.FromCompose(input)
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.Units = units
		}
	case "inspect":
		u, err := convert.FromInspect([]byte(input))
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.Units = []convert.GeneratedUnit{u}
		}
	default:
		resp.Error = fmt.Sprintf("unknown convert kind %q (use run, compose, or inspect)", kind)
	}
	b, _ := json.Marshal(resp)
	return string(b)
}
