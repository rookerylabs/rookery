package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	api "github.com/rookerylabs/rookery-agent-api"
	"github.com/rookerylabs/rookery/internal/agent"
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
	ID           string            `json:"id"`
	Kind         string            `json:"kind,omitempty"` // "local" | "ssh" | "agent"
	Address      string            `json:"address,omitempty"`
	AgentURL     string            `json:"agentUrl,omitempty"`
	AgentVersion string            `json:"agentVersion,omitempty"`
	LastSeen     string            `json:"lastSeen,omitempty"`
	Runtime      bool              `json:"runtime,omitempty"`
	Mesh         []api.MeshStatus  `json:"mesh,omitempty"`
	Local        bool              `json:"local"`
	Scopes       []NodeScope       `json:"scopes"`
	Labels       []string          `json:"labels"`
	UnitDirs     []string          `json:"unitDirs"`
	Units        int               `json:"units"`
	Running      int               `json:"running"`
	Failed       int               `json:"failed"`
	Unknown      int               `json:"unknown"`
	Rootful      NodeCounts        `json:"rootful"`
	Rootless     NodeCounts        `json:"rootless"`
	Metrics      *hostinfo.Metrics `json:"metrics,omitempty"`
	Errors       []string          `json:"errors,omitempty"`
	Color        string            `json:"color,omitempty"`
	Display      string            `json:"displayName,omitempty"`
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
	runtimeAgents := map[string]bool{}
	if s.users != nil {
		if list, err := appdb.ListAgentNodes(s.users.DB()); err == nil {
			for _, a := range list {
				runtimeAgents[a.Alias] = true
			}
		}
	}
	index := map[string]int{}
	var nodes []NodeInventory
	for _, area := range s.areasSnapshot() {
		id := areaNodeID(area)
		i, ok := index[id]
		if !ok {
			kind := "local"
			addr := area.Scope.SSH
			agentURL := ""
			isRuntime := false
			switch {
			case area.Remote():
				kind = "ssh"
				isRuntime = !s.remotesLocked()
			case area.ViaAgent():
				kind = "agent"
				agentURL = area.Agent.BaseURL()
				addr = agentURL
				isRuntime = runtimeAgents[id]
			}
			// Agent-backed areas are not ssh-remote, but they are their own
			// host — never the local node.
			nodes = append(nodes, NodeInventory{
				ID:       id,
				Kind:     kind,
				Address:  addr,
				AgentURL: agentURL,
				Runtime:  isRuntime,
				Local:    !area.Remote() && !area.ViaAgent(),
			})
			i = len(nodes) - 1
			index[id] = i
			switch {
			case area.Remote():
				if m, err := rhost.Metrics(r.Context(), area.Scope.SSH); err == nil {
					nodes[i].Metrics = &m
					nodes[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
				}
			case area.ViaAgent():
				// The agent runs on the node's host and serves its own host
				// metrics (host-level, same for every scope it manages).
				if hm, err := area.Agent.Metrics(r.Context()); err == nil {
					m := agentHostMetrics(hm)
					nodes[i].Metrics = &m
					nodes[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
				}
				if hi, err := area.Agent.Scopes(r.Context()); err == nil {
					nodes[i].AgentVersion = hi.AgentVersion
					nodes[i].Mesh = hi.Mesh
					nodes[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
				}
			default:
				m := hostinfo.Read()
				nodes[i].Metrics = &m
				nodes[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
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

func (s *Server) handleNodeSSHFingerprint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Target = strings.TrimSpace(req.Target)
	if err := rhost.ValidateTarget(req.Target); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	host, keys, err := rhost.ScanHostKeys(r.Context(), req.Target)
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "fingerprints": keys})
}

func areasForAgentInfo(alias string, cli *agent.Client, info api.HostInfo) []Area {
	areas := make([]Area, 0, len(info.Scopes))
	for _, sc := range info.Scopes {
		area := Area{
			Label:      alias + "." + sc.ID,
			NodeID:     alias,
			Agent:      cli,
			AgentScope: sc.ID,
		}
		if !sc.System {
			area.Scope = systemd.Scope{User: sc.User}
		}
		areas = append(areas, area)
	}
	return areas
}

func (s *Server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	var req struct {
		Kind          string `json:"kind"` // "ssh" (default) | "agent"
		ID            string `json:"id"`
		Target        string `json:"target"`
		URL           string `json:"url"`
		Token         string `json:"token"`
		CAPEM         string `json:"caPem"`
		AcceptHostKey string `json:"acceptHostKey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "ssh"
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		httpError(w, http.StatusBadRequest, "id is required")
		return
	}
	if !nodeIDRe.MatchString(req.ID) {
		httpError(w, http.StatusBadRequest, "invalid node id")
		return
	}

	if kind == "agent" {
		rawURL := strings.TrimSpace(req.URL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(req.Target)
		}
		if u, err := url.Parse(rawURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			httpError(w, http.StatusBadRequest, "agent url must be a valid http:// or https:// address")
			return
		}
		tok := strings.TrimSpace(req.Token)
		effectiveTok := tok
		if effectiveTok == "" {
			effectiveTok = s.defaultAgentToken
		}
		if effectiveTok == "" {
			httpError(w, http.StatusBadRequest, "agent token is required (no default -agent-token configured)")
			return
		}
		tlsOpts := s.agentTLS
		if strings.TrimSpace(req.CAPEM) != "" {
			tlsOpts.CAPEM = req.CAPEM
		}
		cli, err := agent.NewWithTLS(rawURL, effectiveTok, tlsOpts)
		if err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
		probeCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		info, err := cli.Scopes(probeCtx)
		cancel()
		if err != nil {
			httpError(w, http.StatusBadGateway, "agent probe failed: "+err.Error())
			return
		}
		newAreas := areasForAgentInfo(req.ID, cli, info)
		if len(newAreas) == 0 {
			httpError(w, http.StatusBadGateway, "agent returned no scopes")
			return
		}
		s.areasMu.Lock()
		for _, existing := range s.areas {
			if areaNodeID(existing) == req.ID {
				s.areasMu.Unlock()
				httpError(w, http.StatusConflict, "node id already exists")
				return
			}
		}
		prevAreas := append([]Area(nil), s.areas...)
		s.areas = append(append([]Area{}, s.areas...), newAreas...)
		s.areasMu.Unlock()
		if err := appdb.PutAgentNode(s.users.DB(), req.ID, rawURL, tok, strings.TrimSpace(req.CAPEM)); err != nil {
			s.areasMu.Lock()
			s.areas = prevAreas
			s.areasMu.Unlock()
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.audit(r, "node.add", req.ID, map[string]any{"kind": "agent", "url": rawURL, "scopes": len(newAreas)})
		s.broadcastEvent("nodes.changed", map[string]any{"node": req.ID, "action": "add", "kind": "agent"})
		writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
		return
	}

	if kind != "ssh" {
		httpError(w, http.StatusBadRequest, "kind must be ssh or agent")
		return
	}
	if s.remotesLocked() {
		httpError(w, http.StatusConflict, "remote nodes are locked by flag or environment configuration")
		return
	}
	req.Target = strings.TrimSpace(req.Target)
	if req.Target == "" {
		httpError(w, http.StatusBadRequest, "id and target are required")
		return
	}
	if err := rhost.ValidateTarget(req.Target); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.AcceptHostKey) != "" {
		if err := rhost.PinHostKey(req.Target, req.AcceptHostKey); err != nil {
			httpError(w, http.StatusBadRequest, "pin SSH host key: "+err.Error())
			return
		}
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
	s.audit(r, "node.add", area.NodeID, map[string]any{"kind": "ssh", "target": req.Target, "scope": area.Label})
	s.broadcastEvent("nodes.changed", map[string]any{"node": area.NodeID, "action": "add"})
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
}

func (s *Server) handleRefreshNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var cli *agent.Client
	for _, area := range s.areasSnapshot() {
		if area.ViaAgent() && areaNodeID(area) == id {
			cli = area.Agent
			break
		}
	}
	if cli == nil {
		httpError(w, http.StatusNotFound, "unknown agent node")
		return
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	info, err := cli.Scopes(probeCtx)
	cancel()
	if err != nil {
		httpError(w, http.StatusBadGateway, "agent refresh failed: "+err.Error())
		return
	}
	fresh := areasForAgentInfo(id, cli, info)
	s.areasMu.Lock()
	next := make([]Area, 0, len(s.areas)+len(fresh))
	for _, a := range s.areas {
		if a.ViaAgent() && areaNodeID(a) == id {
			continue
		}
		next = append(next, a)
	}
	next = append(next, fresh...)
	s.areas = next
	s.areasMu.Unlock()
	s.audit(r, "node.refresh", id, map[string]any{"scopes": len(fresh), "agentVersion": info.AgentVersion})
	s.broadcastEvent("nodes.changed", map[string]any{"node": id, "action": "refresh"})
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	id := r.PathValue("id")
	// Check if id is a runtime DB-managed agent node first.
	isRuntimeAgent := false
	if list, err := appdb.ListAgentNodes(s.users.DB()); err == nil {
		for _, a := range list {
			if a.Alias == id {
				isRuntimeAgent = true
				break
			}
		}
	}
	if isRuntimeAgent {
		s.areasMu.Lock()
		next := make([]Area, 0, len(s.areas))
		for _, area := range s.areas {
			if area.ViaAgent() && areaNodeID(area) == id {
				continue
			}
			next = append(next, area)
		}
		s.areas = next
		s.areasMu.Unlock()
		if err := appdb.DeleteAgentNode(s.users.DB(), id); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.audit(r, "node.delete", id, map[string]any{"kind": "agent"})
		s.broadcastEvent("nodes.changed", map[string]any{"node": id, "action": "delete", "kind": "agent"})
		writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeInventory(r)})
		return
	}
	if s.remotesLocked() {
		httpError(w, http.StatusConflict, "remote nodes are locked by flag or environment configuration")
		return
	}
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
