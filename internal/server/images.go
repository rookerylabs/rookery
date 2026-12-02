package server

import (
	"context"
	"net/http"
)

// imagesAPI is the optional slice of the Podman client that stale-image
// management needs; asserted at runtime so test fakes stay small.
type imagesAPI interface {
	StaleImages(ctx context.Context) (count int, size int64, err error)
	PruneImages(ctx context.Context) (int64, error)
	PruneAllImages(ctx context.Context) (count int, reclaimed int64, err error)
}

func (s *Server) imagesClient(w http.ResponseWriter) (imagesAPI, bool) {
	ip, ok := s.pod.(imagesAPI)
	if !ok || s.pod == nil {
		httpError(w, http.StatusServiceUnavailable, "podman API socket not available")
		return nil, false
	}
	return ip, true
}

func (s *Server) handleStaleImages(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.imagesClient(w)
	if !ok {
		return
	}
	count, size, err := ip.StaleImages(r.Context())
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": count, "bytes": size})
}

func (s *Server) handlePruneImages(w http.ResponseWriter, r *http.Request) {
	// ?all=true prunes every unused image (the "prune unused" button) across
	// every scope: local stores natively, agent scopes by deleting each image
	// the agent reports unused (the agent API has no prune endpoint); the
	// default stays dangling-only so the stale-image button is unchanged.
	// ?node=<id> limits the sweep to one node.
	if r.URL.Query().Get("all") == "true" {
		var count int
		var reclaimed int64
		node := r.URL.Query().Get("node")
		scopeErrors := map[string]string{}
		for _, area := range s.areasSnapshot() {
			if node != "" && areaNodeID(area) != node {
				continue
			}
			switch {
			case area.ViaAgent():
				pr, err := area.Agent.PruneImages(r.Context(), area.AgentScope, true)
				if err == nil {
					count += len(pr.Deleted)
					reclaimed += pr.ReclaimedBytes
					continue
				}
				// Fallback for older pre-v0.5.0 agents without /v1/images/prune.
				res, listErr := area.Agent.Resources(r.Context(), area.AgentScope)
				if listErr != nil {
					scopeErrors[area.Label] = err.Error()
					continue
				}
				for _, rr := range res {
					if rr.Kind != "image" || rr.Used {
						continue
					}
					if delErr := area.Agent.DeleteResource(r.Context(), area.AgentScope, "image", rr.Name); delErr != nil {
						scopeErrors[area.Label] = delErr.Error()
						continue
					}
					count++
				}
			case !area.Remote() && (area.Scope.IsSystem() || area.LocalRootless()):
				lp, ok := s.localBackend(area).(imagesAPI)
				if !ok {
					continue
				}
				n, b, err := lp.PruneAllImages(r.Context())
				if err != nil {
					scopeErrors[area.Label] = err.Error()
					continue
				}
				count += n
				reclaimed += b
			}
		}
		s.audit(r, "images.prune", "all", map[string]any{"all": true, "removed": count})
		s.broadcastEvent("resources.changed", map[string]any{"kind": "image", "action": "prune"})
		writeJSON(w, http.StatusOK, map[string]any{"reclaimedBytes": reclaimed, "removed": count, "scopeErrors": scopeErrors})
		return
	}
	node := r.URL.Query().Get("node")
	if node != "" {
		var reclaimed int64
		var removed int
		scopeErrors := map[string]string{}
		for _, area := range s.areasSnapshot() {
			if areaNodeID(area) != node {
				continue
			}
			if area.ViaAgent() {
				pr, err := area.Agent.PruneImages(r.Context(), area.AgentScope, false)
				if err != nil {
					scopeErrors[area.Label] = err.Error()
					continue
				}
				removed += len(pr.Deleted)
				reclaimed += pr.ReclaimedBytes
			} else if lp, ok := s.localBackend(area).(imagesAPI); ok {
				b, err := lp.PruneImages(r.Context())
				if err != nil {
					scopeErrors[area.Label] = err.Error()
					continue
				}
				reclaimed += b
			}
		}
		s.audit(r, "images.prune", "dangling:"+node, map[string]any{"reclaimedBytes": reclaimed, "removed": removed})
		s.broadcastEvent("resources.changed", map[string]any{"kind": "image", "action": "prune"})
		writeJSON(w, http.StatusOK, map[string]any{"reclaimedBytes": reclaimed, "removed": removed, "scopeErrors": scopeErrors})
		return
	}
	ip, ok := s.imagesClient(w)
	if !ok {
		return
	}
	reclaimed, err := ip.PruneImages(r.Context())
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, "images.prune", "dangling", map[string]any{"reclaimedBytes": reclaimed})
	s.broadcastEvent("resources.changed", map[string]any{"kind": "image", "action": "prune"})
	writeJSON(w, http.StatusOK, map[string]any{"reclaimedBytes": reclaimed})
}
