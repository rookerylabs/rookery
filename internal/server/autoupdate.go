package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

type autoUpdateEntry struct {
	Unit      string `json:"unit"`
	Container string `json:"container,omitempty"`
	Image     string `json:"image,omitempty"`
	Policy    string `json:"policy,omitempty"`
	Updated   string `json:"updated,omitempty"`
}

func (s *Server) handleAutoUpdate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	timerActive := "unknown"
	timerEnabled := "unknown"
	nextElapse := ""
	if p, err := exec.LookPath("systemctl"); err == nil {
		args := []string{"show", "podman-auto-update.timer", "--property=ActiveState,UnitFileState,NextElapseUSecRealtime"}
		if os.Geteuid() != 0 {
			args = append([]string{"--user"}, args...)
		}
		cmd := exec.CommandContext(ctx, p, args...)
		if out, err := cmd.Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
				if !ok {
					continue
				}
				switch k {
				case "ActiveState":
					timerActive = v
				case "UnitFileState":
					timerEnabled = v
				case "NextElapseUSecRealtime":
					nextElapse = v
				}
			}
		}
	}

	var entries []autoUpdateEntry
	var dryRunErr string
	if p, err := exec.LookPath("podman"); err == nil {
		dryCtx, dryCancel := context.WithTimeout(ctx, 6*time.Second)
		defer dryCancel()
		cmd := exec.CommandContext(dryCtx, p, "auto-update", "--dry-run", "--format", "json")
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if dryCtx.Err() == context.DeadlineExceeded {
				dryRunErr = "podman auto-update dry-run timed out waiting for registries"
			} else {
				dryRunErr = strings.TrimSpace(stderr.String())
				if dryRunErr == "" {
					dryRunErr = err.Error()
				}
			}
		} else if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
			var raw []struct {
				Unit          string `json:"Unit"`
				ContainerName string `json:"ContainerName"`
				Image         string `json:"Image"`
				Policy        string `json:"Policy"`
				Updated       string `json:"Updated"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &raw); err == nil {
				for _, item := range raw {
					entries = append(entries, autoUpdateEntry{
						Unit:      item.Unit,
						Container: item.ContainerName,
						Image:     item.Image,
						Policy:    item.Policy,
						Updated:   item.Updated,
					})
				}
			}
		}
	}
	if entries == nil {
		entries = []autoUpdateEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"timer": map[string]any{
			"active":     timerActive,
			"enabled":    timerEnabled,
			"nextElapse": nextElapse,
		},
		"units": entries,
		"error": dryRunErr,
	})
}
