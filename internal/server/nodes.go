package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	api "github.com/rookerylabs/rookery-agent-api"
	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/hostinfo"
	"github.com/rookerylabs/rookery/internal/quadlet"
	"github.com/rookerylabs/rookery/internal/rhost"
	"github.com/rookerylabs/rookery/internal/systemd"
)

var (
	nodeIDRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	nodeColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

func (s *Server) hasNode(id string) bool {
	for _, area := range s.areasSnapshot() {
		if areaNodeID(area) == id {
			return true
		}
	}
	return false
}

type NodeScope struct {
	Label  string `json:"label"`
	User   string `json:"user,omitempty"`
	System bool   `json:"system"`
	Kind   string `json:"kind"`
}

type NodeCounts struct {
	Units   int `json:"units"`
	Running int `json:"running"`
	Failed  int `json:"failed"`
	Unknown int `json:"unknown"`
}

type NodeInventory struct {
	ID       string            `json:"id"`
	Address  string            `json:"address,omitempty"`
	Local    bool              `json:"local"`
	Scopes   []NodeScope       `json:"scopes"`
	Labels   []string          `json:"labels"`
	UnitDirs []string          `json:"unitDirs"`
	Units    int               `json:"units"`
	Running  int               `json:"running"`
	Failed   int               `json:"failed"`
	Unknown  int               `json:"unknown"`
	Rootful  NodeCounts        `json:"rootful"`
	Rootless NodeCounts        `json:"rootless"`
	Metrics  *hostinfo.Metrics `json:"metrics,omitempty"`
	Errors   []string          `json:"errors,omitempty"`
	Color    string            `json:"color,omitempty"`
	Display  string            `json:"displayName,omitempty"`
}

type NodeGroup struct {
	Label   string   `json:"label"`
	Nodes   []string `json:"nodes"`
	Units   int      `json:"units"`
	Running int      `json:"running"`
	Failed  int      `json:"failed"`
	Unknown int      `json:"unknown"`
}

func (s *Server) nodeInventory(r *http.Request) []NodeInventory {
	index := map[string]int{}
	var nodes []NodeInventory
	for _, area := range s.areasSnapshot() {
		id := areaNodeID(area)
		i, ok := index[id]
		if !ok {
			// Agent-backed areas are not ssh-remote, but they are their own
			// host — never the local node.
			nodes = append(nodes, NodeInventory{ID: id, Address: area.Scope.SSH, Local: !area.Remote() && !area.ViaAgent()})
			i = len(nodes) - 1
			index[id] = i
			switch {
			case area.Remote():
				if m, err := rhost.Metrics(r.Context(), area.Scope.SSH); err == nil {
					nodes[i].Metrics = &m
				}
			case area.ViaAgent():
				// The agent runs on the node's host and serves its own host
				// metrics (host-level, same for every scope it manages).
				if hm, err := area.Agent.Metrics(r.Context()); err == nil {
					m := agentHostMetrics(hm)
					nodes[i].Metrics = &m
				}
			default:
				m := hostinfo.Read()
				nodes[i].Metrics = &m
			}
		}
		node := &nodes[i]
		if node.Address == "" && area.Scope.SSH != "" {
			node.Address = area.Scope.SSH
		}
		scopeKind := "rootless"
		counts := &node.Rootless
		if area.Scope.IsSystem() {
			scopeKind = "rootful"
			counts = &node.Rootful
		}
		node.Scopes = append(node.Scopes, NodeScope{Label: area.Label, User: area.Scope.User, System: area.Scope.IsSystem(), Kind: scopeKind})
		node.UnitDirs = append(node.UnitDirs, area.Dirs...)

		// Agent-backed areas return units with status already attached in one
		// call — no separate discover + systemctl show. Count straight from it.
		if area.ViaAgent() {
			units, err := area.Agent.Units(r.Context(), area.AgentScope)
			if err != nil {
				node.Errors = append(node.Errors, area.Label+": "+err.Error())
				continue
			}
			node.Units += len(units)
			counts.Units += len(units)
			for _, u := range units {
				switch u.Status.Active {
				case "active":
					node.Running++
					counts.Running++
				case "failed":
					node.Failed++
					counts.Failed++
				default:
					if u.Status.Load == "unknown" {
						node.Unknown++
						counts.Unknown++
					}
				}
			}
			continue
		}

		found, err := discoverArea(r.Context(), area)
		if err != nil {
			node.Errors = append(node.Errors, area.Label+": "+err.Error())
			continue
		}
		node.Units += len(found)
		counts.Units += len(found)
		services := make([]string, len(found))
		for i, d := range found {
			services[i], _ = quadlet.ServiceName(d.unit.Name)
		}
		statuses, err := s.sysd.Status(r.Context(), area.Scope, services)
		if err != nil {
			node.Unknown += len(found)
			counts.Unknown += len(found)
			node.Errors = append(node.Errors, area.Label+": "+err.Error())
			continue
		}
		for _, st := range statuses {
			switch st.Active {
			case "active":
				node.Running++
				counts.Running++
			case "failed":
				node.Failed++
				counts.Failed++
			default:
				if st.Load == "unknown" {
					node.Unknown++
					counts.Unknown++
				}
			}
		}
	}
	if s.users == nil {
		return nodes
	}
	meta, err := appdb.GetNodeMetadata(s.users.DB())
	if err != nil {
		return nodes
	}
	for i := range nodes {
		if m, ok := meta[nodes[i].ID]; ok {
			nodes[i].Labels = m.Labels
			nodes[i].Color = m.Color
			nodes[i].Display = m.DisplayName
		}
	}
	return nodes
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r), "license": s.licenseStatus()})
}

func (s *Server) nodeGroups(r *http.Request) []NodeGroup {
	byLabel := map[string]*NodeGroup{}
	for _, node := range s.nodeInventory(r) {
		labels := node.Labels
		if len(labels) == 0 {
			labels = []string{"unlabeled"}
		}
		for _, label := range labels {
			g := byLabel[label]
			if g == nil {
				g = &NodeGroup{Label: label}
				byLabel[label] = g
			}
			g.Nodes = append(g.Nodes, node.ID)
			g.Units += node.Units
			g.Running += node.Running
			g.Failed += node.Failed
			g.Unknown += node.Unknown
		}
	}
	out := make([]NodeGroup, 0, len(byLabel))
	for _, group := range byLabel {
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

func (s *Server) handleNodeGroups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"groups": s.nodeGroups(r)})
}

func (s *Server) handleNodeLabels(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		httpError(w, http.StatusBadRequest, "missing node id")
		return
	}
	if !s.hasNode(id) {
		httpError(w, http.StatusNotFound, "unknown node")
		return
	}
	var req struct {
		Labels []string `json:"labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := appdb.PutNodeLabels(s.users.DB(), id, req.Labels); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "node.labels", id, map[string]any{"labels": req.Labels})
	s.broadcastEvent("nodes.changed", map[string]any{"node": id, "action": "labels"})
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "nodes": s.nodeInventory(r)})
}

func (s *Server) handleNodeAppearance(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		httpError(w, http.StatusBadRequest, "missing node id")
		return
	}
	if !s.hasNode(id) {
		httpError(w, http.StatusNotFound, "unknown node")
		return
	}
	var req struct {
		Color       string `json:"color"`
		DisplayName string `json:"displayName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	color := strings.TrimSpace(req.Color)
	if color != "" && !nodeColorRe.MatchString(color) {
		httpError(w, http.StatusBadRequest, "color must be a 6-digit hex value like #12ab34")
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if err := appdb.PutNodeAppearance(s.users.DB(), id, color, displayName); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "node.appearance", id, map[string]any{"color": color, "displayName": displayName})
	s.broadcastEvent("nodes.changed", map[string]any{"node": id, "action": "appearance"})
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "nodes": s.nodeInventory(r)})
}

func (s *Server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	if s.remotesLocked() {
		httpError(w, http.StatusConflict, "remote nodes are locked by flag or environment configuration")
		return
	}
	var req struct {
		ID     string `json:"id"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	req.Target = strings.TrimSpace(req.Target)
	if req.ID == "" || req.Target == "" {
		httpError(w, http.StatusBadRequest, "id and target are required")
		return
	}
	if !nodeIDRe.MatchString(req.ID) {
		httpError(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if err := rhost.ValidateTarget(req.Target); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	area, err := remoteAreaFromTarget(r.Context(), req.ID, req.Target)
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.areasMu.Lock()
	for _, existing := range s.areas {
		if existing.Label == area.Label {
			s.areasMu.Unlock()
			httpError(w, http.StatusConflict, "node scope already exists")
			return
		}
	}
	prevAreas := append([]Area(nil), s.areas...)
	s.areas = append(append([]Area{}, s.areas...), area)
	s.areasMu.Unlock()
	if err := s.persistRuntimeRemotes(); err != nil {
		s.areasMu.Lock()
		s.areas = prevAreas
		s.areasMu.Unlock()
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "node.add", area.NodeID, map[string]any{"target": req.Target, "scope": area.Label})
	s.broadcastEvent("nodes.changed", map[string]any{"node": area.NodeID, "action": "add"})
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	if s.remotesLocked() {
		httpError(w, http.StatusConflict, "remote nodes are locked by flag or environment configuration")
		return
	}
	id := r.PathValue("id")
	s.areasMu.Lock()
	prevAreas := append([]Area(nil), s.areas...)
	next := make([]Area, 0, len(s.areas))
	removed := false
	for _, area := range s.areas {
		nodeID := area.NodeID
		if nodeID == "" && area.Remote() {
			nodeID = area.Scope.SSH
		}
		if area.Remote() && (nodeID == id || area.Label == id) {
			removed = true
			continue
		}
		next = append(next, area)
	}
	if !removed {
		s.areasMu.Unlock()
		httpError(w, http.StatusNotFound, "unknown editable remote node")
		return
	}
	s.areas = next
	s.areasMu.Unlock()
	if err := s.persistRuntimeRemotes(); err != nil {
		s.areasMu.Lock()
		s.areas = prevAreas
		s.areasMu.Unlock()
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "node.delete", id, nil)
	s.broadcastEvent("nodes.changed", map[string]any{"node": id, "action": "delete"})
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
}

func remoteAreaFromTarget(ctx context.Context, alias, target string) (Area, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	uid, home, remoteUser, err := rhost.Probe(ctx, target)
	if err != nil {
		return Area{}, err
	}
	nodeID := alias
	if node, scope, ok := strings.Cut(alias, "."); ok && node != "" && groupedRemoteScope(scope) {
		nodeID = node
	}
	area := Area{Label: alias, NodeID: nodeID}
	if uid == 0 {
		area.Scope = systemd.Scope{SSH: target}
		area.Dirs = quadlet.SystemDirs()
	} else {
		area.Scope = systemd.Scope{User: remoteUser, SSH: target}
		area.Dirs = quadlet.UserDirs(home)
	}
	return area, nil
}

func groupedRemoteScope(scope string) bool {
	switch scope {
	case "root", "rootful", "user", "rootless":
		return true
	}
	return false
}

func (s *Server) remotesLocked() bool {
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	for _, group := range s.settings {
		for _, item := range group.Items {
			if item.Key == "remotes" {
				return item.Locked
			}
		}
	}
	return false
}

func (s *Server) persistRuntimeRemotes() error {
	if s.users == nil {
		return fmt.Errorf("no app database configured")
	}
	var entries []string
	for _, area := range s.areasSnapshot() {
		if !area.Remote() {
			continue
		}
		entries = append(entries, area.Label+"="+area.Scope.SSH)
	}
	value := strings.Join(entries, ",")
	if err := appdb.PutSetting(s.users.DB(), "remotes", value); err != nil {
		return err
	}
	s.settingsMu.Lock()
	for gi := range s.settings {
		for ii := range s.settings[gi].Items {
			if s.settings[gi].Items[ii].Key == "remotes" {
				s.settings[gi].Items[ii].Value = value
				s.settings[gi].Items[ii].Source = "db"
				s.settings[gi].Items[ii].RestartRequired = false
			}
		}
	}
	s.settingsMu.Unlock()
	return nil
}

// agentHostMetrics maps agent API HostMetrics (≥ v0.6.0) into hostinfo.Metrics.
// It stays an explicit field copy — not a struct conversion — so any future
// field drift on either struct is a compile-visible edit.
func agentHostMetrics(hm api.HostMetrics) hostinfo.Metrics {
	return hostinfo.Metrics{
		Hostname:       hm.Hostname,
		Kernel:         hm.Kernel,
		Load1:          hm.Load1,
		Cores:          hm.Cores,
		CPUPct:         hm.CPUPct,
		MemTotalKB:     hm.MemTotalKB,
		MemAvailKB:     hm.MemAvailKB,
		UptimeSeconds:  hm.UptimeSeconds,
		DiskTotalBytes: hm.DiskTotalBytes,
		DiskAvailBytes: hm.DiskAvailBytes,
		NetRxBytesSec:  hm.NetRxBytesSec,
		NetTxBytesSec:  hm.NetTxBytesSec,
	}
}
