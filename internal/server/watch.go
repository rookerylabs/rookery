package server

import (
	"context"
	"fmt"
	"time"

	"github.com/rookerylabs/rookery/internal/quadlet"
)

// WatchFailures polls every area's unit states and calls notify when a
// unit transitions into or out of "failed". The first poll only takes a
// baseline — restarting Rookery must not re-announce a long-dead unit.
func (s *Server) WatchFailures(ctx context.Context, interval time.Duration, notify func(title, message string)) {
	s.WatchFailuresWithCooldown(ctx, interval, 0, notify)
}

func (s *Server) WatchFailuresWithCooldown(ctx context.Context, interval, cooldown time.Duration, notify func(title, message string)) {
	prev := map[string]string{}
	lastAlert := map[string]time.Time{}
	first := true
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.pollFailures(ctx, prev, first, cooldown, lastAlert, notify)
		first = false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) pollFailures(ctx context.Context, prev map[string]string, baseline bool, cooldown time.Duration, lastAlert map[string]time.Time, notify func(title, message string)) {
	checkState := func(areaLabel, unitName, state string, exitCode, restarts int) {
		key := areaLabel + "/" + unitName
		was := prev[key]
		prev[key] = state
		if baseline {
			return
		}
		if state != was && was != "" {
			s.broadcastEvent("units.changed", map[string]any{"scope": areaLabel, "unit": unitName, "state": state})
		}
		switch {
		case state == "failed" && was != "failed" && was != "":
			if cooldown > 0 && time.Since(lastAlert[key]) < cooldown {
				return
			}
			lastAlert[key] = time.Now()
			msg := fmt.Sprintf("%s (scope %s) failed", unitName, areaLabel)
			if exitCode != 0 {
				msg += fmt.Sprintf(" — exit code %d", exitCode)
			}
			if restarts > 0 {
				msg += fmt.Sprintf(", %d restarts", restarts)
			}
			notify("Rookery: unit failed", msg)
		case state == "active" && was == "failed":
			notify("Rookery: unit recovered", fmt.Sprintf("%s (scope %s) is running again", unitName, areaLabel))
		}
	}
	for _, area := range s.areasSnapshot() {
		if area.ViaAgent() {
			units, err := area.Agent.Units(ctx, area.AgentScope)
			if err != nil {
				continue
			}
			for _, u := range units {
				checkState(area.Label, u.Name, u.Status.Active, u.Status.ExitCode, u.Status.Restarts)
			}
			continue
		}
		found, err := discoverArea(ctx, area)
		if err != nil {
			continue // an unreachable scope is not a unit failure
		}
		services := make([]string, len(found))
		for i, d := range found {
			services[i], _ = quadlet.ServiceName(d.unit.Name)
		}
		statuses, err := s.sysd.Status(ctx, area.Scope, services)
		if err != nil {
			continue
		}
		for i, d := range found {
			if i >= len(statuses) {
				break
			}
			checkState(area.Label, d.unit.Name, statuses[i].Active, statuses[i].ExitCode, statuses[i].Restarts)
		}
	}
}
