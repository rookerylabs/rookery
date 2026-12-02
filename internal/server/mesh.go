package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/mesh"
)

const (
	settingHeadscaleURL      = "mesh.headscale.url"
	settingHeadscaleAPIKey   = "mesh.headscale.apiKey"
	settingNetBirdURL        = "mesh.netbird.url"
	settingNetBirdAPIKey     = "mesh.netbird.apiKey"
	settingZeroTierURL       = "mesh.zerotier.url"
	settingZeroTierAPIKey    = "mesh.zerotier.apiKey"
	settingZeroTierNetworkID = "mesh.zerotier.networkId"
)

func (s *Server) effectiveMeshConfig() mesh.Config {
	cfg := s.meshCfg
	if s.users == nil {
		return cfg
	}
	rows, err := appdb.GetSettings(s.users.DB())
	if err != nil {
		return cfg
	}
	saved := map[string]string{}
	for _, row := range rows {
		var str string
		if err := json.Unmarshal(row.Value, &str); err == nil {
			saved[row.Key] = str
		}
	}
	pick := func(cur, key string) string {
		if strings.TrimSpace(cur) != "" {
			return cur
		}
		if v, ok := saved[key]; ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	cfg.HeadscaleURL = pick(cfg.HeadscaleURL, settingHeadscaleURL)
	cfg.HeadscaleAPIKey = pick(cfg.HeadscaleAPIKey, settingHeadscaleAPIKey)
	cfg.NetBirdURL = pick(cfg.NetBirdURL, settingNetBirdURL)
	cfg.NetBirdAPIKey = pick(cfg.NetBirdAPIKey, settingNetBirdAPIKey)
	cfg.ZeroTierURL = pick(cfg.ZeroTierURL, settingZeroTierURL)
	cfg.ZeroTierAPIKey = pick(cfg.ZeroTierAPIKey, settingZeroTierAPIKey)
	cfg.ZeroTierNetworkID = pick(cfg.ZeroTierNetworkID, settingZeroTierNetworkID)
	return cfg
}

func (s *Server) meshConfigSummary(cfg mesh.Config) map[string]any {
	return map[string]any{
		"headscale": map[string]any{
			"url":        cfg.HeadscaleURL,
			"configured": cfg.HeadscaleURL != "" && cfg.HeadscaleAPIKey != "",
			"hasApiKey":  cfg.HeadscaleAPIKey != "",
			"locked":     s.meshCfg.HeadscaleAPIKey != "" || s.meshCfg.HeadscaleURL != "",
		},
		"netbird": map[string]any{
			"url":        cfg.NetBirdURL,
			"configured": cfg.NetBirdAPIKey != "",
			"hasApiKey":  cfg.NetBirdAPIKey != "",
			"locked":     s.meshCfg.NetBirdAPIKey != "" || s.meshCfg.NetBirdURL != "",
		},
		"zerotier": map[string]any{
			"url":        cfg.ZeroTierURL,
			"networkId":  cfg.ZeroTierNetworkID,
			"configured": cfg.ZeroTierAPIKey != "" && cfg.ZeroTierNetworkID != "",
			"hasApiKey":  cfg.ZeroTierAPIKey != "",
			"locked":     s.meshCfg.ZeroTierAPIKey != "" || s.meshCfg.ZeroTierNetworkID != "",
		},
	}
}

func extractNodeHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if strings.Contains(addr, "://") {
		if u, err := url.Parse(addr); err == nil {
			return strings.ToLower(u.Hostname())
		}
	}
	if idx := strings.LastIndexByte(addr, '@'); idx >= 0 {
		addr = addr[idx+1:]
	}
	if idx := strings.IndexByte(addr, ':'); idx >= 0 && !strings.HasPrefix(addr, "[") {
		addr = addr[:idx]
	}
	return strings.ToLower(strings.Trim(addr, "[]"))
}

func (s *Server) handleGetMesh(w http.ResponseWriter, r *http.Request) {
	cfg := s.effectiveMeshConfig()
	snap := mesh.Discover(r.Context(), cfg)

	// Map existing Rookery nodes (SSH host or Agent URL host) to their NodeID so
	// the UI can mark which mesh peers are already onboarded.
	hostToNode := map[string]string{}
	for _, area := range s.areasSnapshot() {
		nodeID := areaNodeID(area)
		if area.Remote() {
			if h := extractNodeHost(area.Scope.SSH); h != "" {
				hostToNode[h] = nodeID
			}
		}
		if area.ViaAgent() {
			if h := extractNodeHost(area.Agent.BaseURL()); h != "" {
				hostToNode[h] = nodeID
			}
		}
		hostToNode[strings.ToLower(nodeID)] = nodeID
	}

	for i := range snap.Peers {
		p := &snap.Peers[i]
		for _, cand := range []string{p.IP, p.DNSName, p.Hostname, p.Name} {
			if cand == "" {
				continue
			}
			if nid, ok := hostToNode[strings.ToLower(cand)]; ok {
				p.Managed = true
				p.ManagedNodeID = nid
				break
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"providers": snap.Providers,
		"peers":     snap.Peers,
		"config":    s.meshConfigSummary(cfg),
	})
}

func validateOptionalMeshURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errInvalidURL
	}
	return nil
}

var errInvalidURL = httpValidationErr("URL must be a valid http:// or https:// address")

type httpValidationErr string

func (e httpValidationErr) Error() string { return string(e) }

func (s *Server) handlePutMeshConfig(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	var req struct {
		Headscale *struct {
			URL         string `json:"url"`
			APIKey      string `json:"apiKey"`
			ClearAPIKey bool   `json:"clearApiKey"`
		} `json:"headscale"`
		NetBird *struct {
			URL         string `json:"url"`
			APIKey      string `json:"apiKey"`
			ClearAPIKey bool   `json:"clearApiKey"`
		} `json:"netbird"`
		ZeroTier *struct {
			URL         string `json:"url"`
			NetworkID   string `json:"networkId"`
			APIKey      string `json:"apiKey"`
			ClearAPIKey bool   `json:"clearApiKey"`
		} `json:"zerotier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	db := s.users.DB()
	updated := []string{}
	if req.Headscale != nil {
		if err := validateOptionalMeshURL(req.Headscale.URL); err != nil {
			httpError(w, http.StatusBadRequest, "headscale "+err.Error())
			return
		}
		if err := appdb.PutSetting(db, settingHeadscaleURL, strings.TrimSpace(req.Headscale.URL)); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.Headscale.ClearAPIKey {
			_ = appdb.PutSetting(db, settingHeadscaleAPIKey, "")
		} else if strings.TrimSpace(req.Headscale.APIKey) != "" {
			if err := appdb.PutSetting(db, settingHeadscaleAPIKey, strings.TrimSpace(req.Headscale.APIKey)); err != nil {
				httpError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		updated = append(updated, "headscale")
	}
	if req.NetBird != nil {
		if err := validateOptionalMeshURL(req.NetBird.URL); err != nil {
			httpError(w, http.StatusBadRequest, "netbird "+err.Error())
			return
		}
		if err := appdb.PutSetting(db, settingNetBirdURL, strings.TrimSpace(req.NetBird.URL)); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.NetBird.ClearAPIKey {
			_ = appdb.PutSetting(db, settingNetBirdAPIKey, "")
		} else if strings.TrimSpace(req.NetBird.APIKey) != "" {
			if err := appdb.PutSetting(db, settingNetBirdAPIKey, strings.TrimSpace(req.NetBird.APIKey)); err != nil {
				httpError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		updated = append(updated, "netbird")
	}
	if req.ZeroTier != nil {
		if err := validateOptionalMeshURL(req.ZeroTier.URL); err != nil {
			httpError(w, http.StatusBadRequest, "zerotier "+err.Error())
			return
		}
		netID := strings.TrimSpace(req.ZeroTier.NetworkID)
		if strings.ContainsAny(netID, "/?# \t\r\n") {
			httpError(w, http.StatusBadRequest, "invalid ZeroTier network ID")
			return
		}
		if err := appdb.PutSetting(db, settingZeroTierURL, strings.TrimSpace(req.ZeroTier.URL)); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := appdb.PutSetting(db, settingZeroTierNetworkID, netID); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.ZeroTier.ClearAPIKey {
			_ = appdb.PutSetting(db, settingZeroTierAPIKey, "")
		} else if strings.TrimSpace(req.ZeroTier.APIKey) != "" {
			if err := appdb.PutSetting(db, settingZeroTierAPIKey, strings.TrimSpace(req.ZeroTier.APIKey)); err != nil {
				httpError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		updated = append(updated, "zerotier")
	}
	s.audit(r, "mesh.config.update", strings.Join(updated, ","), nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"config": s.meshConfigSummary(s.effectiveMeshConfig()),
	})
}
