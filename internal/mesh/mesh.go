// Package mesh discovers overlay VPN networks and peers for Rookery across
// Tailscale / Headscale, NetBird, and ZeroTier — combining local host
// detection with optional remote control-plane API connectors (Headscale,
// NetBird Management API, and ZeroTier Central / self-hosted controllers).
package mesh

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	ProviderTailscale = "tailscale"
	ProviderHeadscale = "headscale"
	ProviderNetBird   = "netbird"
	ProviderZeroTier  = "zerotier"

	maxAPIResponseBytes = 4 << 20
	localCmdTimeout     = 2 * time.Second
	apiTimeout          = 8 * time.Second
)

// Config holds optional remote mesh control-plane API credentials.
type Config struct {
	HeadscaleURL      string
	HeadscaleAPIKey   string
	NetBirdURL        string
	NetBirdAPIKey     string
	ZeroTierURL       string
	ZeroTierAPIKey    string
	ZeroTierNetworkID string
}

// Peer is one reachable machine discovered on a mesh overlay network.
type Peer struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Hostname      string   `json:"hostname,omitempty"`
	DNSName       string   `json:"dnsName,omitempty"`
	IP            string   `json:"ip"`
	IPs           []string `json:"ips,omitempty"`
	Provider      string   `json:"provider"`
	Source        string   `json:"source"` // "local" | "api"
	OS            string   `json:"os,omitempty"`
	Online        bool     `json:"online"`
	LastSeen      string   `json:"lastSeen,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Self          bool     `json:"self,omitempty"`
	Managed       bool     `json:"managed,omitempty"`
	ManagedNodeID string   `json:"managedNodeId,omitempty"`
}

// ProviderStatus summarizes one detected local mesh daemon or configured API source.
type ProviderStatus struct {
	Provider   string `json:"provider"`
	Source     string `json:"source"` // "local" | "api"
	Connected  bool   `json:"connected"`
	SelfIP     string `json:"selfIp,omitempty"`
	SelfName   string `json:"selfName,omitempty"`
	ControlURL string `json:"controlUrl,omitempty"`
	NetworkID  string `json:"networkId,omitempty"`
	PeerCount  int    `json:"peerCount"`
	Error      string `json:"error,omitempty"`
}

// Snapshot is the aggregated view served by GET /api/mesh.
type Snapshot struct {
	Providers []ProviderStatus `json:"providers"`
	Peers     []Peer           `json:"peers"`
}

// Discover gathers local overlay status and queries any configured remote
// Headscale, NetBird, or ZeroTier APIs. Missing tools are skipped silently;
// configured API errors are surfaced on ProviderStatus.Error rather than
// failing the whole call.
func Discover(ctx context.Context, cfg Config) Snapshot {
	var snap Snapshot
	seen := map[string]int{}
	addPeers := func(list []Peer) {
		for _, p := range list {
			if p.IP == "" {
				continue
			}
			key := p.Provider + "|" + p.IP
			if idx, ok := seen[key]; ok {
				// Prefer richer API record or online state.
				cur := &snap.Peers[idx]
				if p.Online {
					cur.Online = true
				}
				if cur.Name == "" || (p.Source == "api" && p.Name != "") {
					cur.Name = p.Name
				}
				if cur.DNSName == "" && p.DNSName != "" {
					cur.DNSName = p.DNSName
				}
				if cur.OS == "" && p.OS != "" {
					cur.OS = p.OS
				}
				if len(cur.Tags) == 0 && len(p.Tags) > 0 {
					cur.Tags = p.Tags
				}
				if cur.LastSeen == "" && p.LastSeen != "" {
					cur.LastSeen = p.LastSeen
				}
				continue
			}
			seen[key] = len(snap.Peers)
			snap.Peers = append(snap.Peers, p)
		}
	}

	// Local host daemons.
	if st, peers, ok := DetectTailscale(ctx); ok {
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}
	if st, peers, ok := DetectNetBird(ctx); ok {
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}
	if st, peers, ok := DetectZeroTier(ctx); ok {
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}

	// Configured remote APIs.
	if strings.TrimSpace(cfg.HeadscaleURL) != "" && strings.TrimSpace(cfg.HeadscaleAPIKey) != "" {
		st, peers := FetchHeadscale(ctx, cfg.HeadscaleURL, cfg.HeadscaleAPIKey)
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}
	if strings.TrimSpace(cfg.NetBirdAPIKey) != "" {
		st, peers := FetchNetBird(ctx, cfg.NetBirdURL, cfg.NetBirdAPIKey)
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}
	if strings.TrimSpace(cfg.ZeroTierAPIKey) != "" && strings.TrimSpace(cfg.ZeroTierNetworkID) != "" {
		st, peers := FetchZeroTier(ctx, cfg.ZeroTierURL, cfg.ZeroTierAPIKey, cfg.ZeroTierNetworkID)
		snap.Providers = append(snap.Providers, st)
		addPeers(peers)
	}

	sort.Slice(snap.Peers, func(i, j int) bool {
		if snap.Peers[i].Online != snap.Peers[j].Online {
			return snap.Peers[i].Online
		}
		if snap.Peers[i].Provider != snap.Peers[j].Provider {
			return snap.Peers[i].Provider < snap.Peers[j].Provider
		}
		return strings.ToLower(snap.Peers[i].Name) < strings.ToLower(snap.Peers[j].Name)
	})
	if snap.Providers == nil {
		snap.Providers = []ProviderStatus{}
	}
	if snap.Peers == nil {
		snap.Peers = []Peer{}
	}
	return snap
}

func newHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return &http.Client{
		Timeout:   apiTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func validateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("URL scheme must be http or https")
	}
	if u.Host == "" {
		return "", fmt.Errorf("URL must include a host")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func sanitizedEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ROOKERY_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func runLocal(ctx context.Context, name string, args ...string) ([]byte, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, localCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, p, args...)
	cmd.Env = sanitizedEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

func stripCIDR(ip string) string {
	ip = strings.TrimSpace(ip)
	if idx := strings.IndexByte(ip, '/'); idx > 0 {
		return ip[:idx]
	}
	return ip
}

func firstIPv4OrFirst(ips []string) string {
	for _, raw := range ips {
		ip := stripCIDR(raw)
		if ip != "" && !strings.Contains(ip, ":") {
			return ip
		}
	}
	for _, raw := range ips {
		if ip := stripCIDR(raw); ip != "" {
			return ip
		}
	}
	return ""
}

// ---- Local: Tailscale / Headscale ------------------------------------------

// DetectTailscale inspects a local tailscaled client via `tailscale status --json`.
// It automatically labels self-hosted control servers as "headscale".
func DetectTailscale(ctx context.Context) (ProviderStatus, []Peer, bool) {
	out, err := runLocal(ctx, "tailscale", "status", "--json")
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return ProviderStatus{}, nil, false
	}
	st, peers, err := ParseTailscaleStatus(out)
	if err != nil {
		return ProviderStatus{Provider: ProviderTailscale, Source: "local", Error: err.Error()}, nil, true
	}
	return st, peers, true
}

func isHeadscaleControlURL(controlURL string) bool {
	if strings.TrimSpace(controlURL) == "" {
		return false
	}
	u, err := url.Parse(controlURL)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host != "controlplane.tailscale.com" && !strings.HasSuffix(host, ".tailscale.com")
}

// ParseTailscaleStatus parses `tailscale status --json` output.
func ParseTailscaleStatus(data []byte) (ProviderStatus, []Peer, error) {
	type tsPeer struct {
		ID           string   `json:"ID"`
		HostName     string   `json:"HostName"`
		DNSName      string   `json:"DNSName"`
		OS           string   `json:"OS"`
		TailscaleIPs []string `json:"TailscaleIPs"`
		Online       bool     `json:"Online"`
		LastSeen     string   `json:"LastSeen"`
		Tags         []string `json:"Tags"`
	}
	var raw struct {
		BackendState   string            `json:"BackendState"`
		Self           *tsPeer           `json:"Self"`
		Peer           map[string]tsPeer `json:"Peer"`
		CurrentTailnet *struct {
			Name           string `json:"Name"`
			MagicDNSSuffix string `json:"MagicDNSSuffix"`
		} `json:"CurrentTailnet"`
		ControlURL string `json:"ControlURL"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ProviderStatus{}, nil, err
	}
	provider := ProviderTailscale
	if isHeadscaleControlURL(raw.ControlURL) {
		provider = ProviderHeadscale
	}
	st := ProviderStatus{
		Provider:   provider,
		Source:     "local",
		Connected:  strings.EqualFold(raw.BackendState, "Running"),
		ControlURL: raw.ControlURL,
	}
	var peers []Peer
	if raw.Self != nil {
		st.SelfIP = firstIPv4OrFirst(raw.Self.TailscaleIPs)
		st.SelfName = strings.TrimSuffix(raw.Self.DNSName, ".")
		if st.SelfName == "" {
			st.SelfName = raw.Self.HostName
		}
	}
	for k, p := range raw.Peer {
		ip := firstIPv4OrFirst(p.TailscaleIPs)
		if ip == "" {
			continue
		}
		id := p.ID
		if id == "" {
			id = k
		}
		name := p.HostName
		dns := strings.TrimSuffix(p.DNSName, ".")
		if name == "" {
			name = dns
		}
		peers = append(peers, Peer{
			ID:       id,
			Name:     name,
			Hostname: p.HostName,
			DNSName:  dns,
			IP:       ip,
			IPs:      p.TailscaleIPs,
			Provider: provider,
			Source:   "local",
			OS:       p.OS,
			Online:   p.Online,
			LastSeen: p.LastSeen,
			Tags:     p.Tags,
		})
	}
	st.PeerCount = len(peers)
	return st, peers, nil
}

// ---- Local: NetBird --------------------------------------------------------

// DetectNetBird inspects a local NetBird daemon via `netbird status --json`.
func DetectNetBird(ctx context.Context) (ProviderStatus, []Peer, bool) {
	out, err := runLocal(ctx, "netbird", "status", "--json")
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return ProviderStatus{}, nil, false
	}
	st, peers, err := ParseNetBirdStatus(out)
	if err != nil {
		return ProviderStatus{Provider: ProviderNetBird, Source: "local", Error: err.Error()}, nil, true
	}
	return st, peers, true
}

// ParseNetBirdStatus parses `netbird status --json` output.
func ParseNetBirdStatus(data []byte) (ProviderStatus, []Peer, error) {
	var raw struct {
		NetBirdIP  string `json:"netbirdIp"`
		FQDN       string `json:"fqdn"`
		Management struct {
			URL       string `json:"url"`
			Connected bool   `json:"connected"`
		} `json:"management"`
		Peers struct {
			Total     int `json:"total"`
			Connected int `json:"connected"`
			Details   []struct {
				FQDN      string `json:"fqdn"`
				NetBirdIP string `json:"netbirdIp"`
				Status    string `json:"status"`
				LastSeen  string `json:"lastSeen"`
			} `json:"details"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ProviderStatus{}, nil, err
	}
	st := ProviderStatus{
		Provider:   ProviderNetBird,
		Source:     "local",
		Connected:  raw.Management.Connected,
		SelfIP:     stripCIDR(raw.NetBirdIP),
		SelfName:   strings.TrimSuffix(raw.FQDN, "."),
		ControlURL: raw.Management.URL,
	}
	var peers []Peer
	for _, p := range raw.Peers.Details {
		ip := stripCIDR(p.NetBirdIP)
		if ip == "" {
			continue
		}
		fqdn := strings.TrimSuffix(p.FQDN, ".")
		name := fqdn
		if short, _, ok := strings.Cut(fqdn, "."); ok && short != "" {
			name = short
		}
		peers = append(peers, Peer{
			ID:       ip,
			Name:     name,
			Hostname: name,
			DNSName:  fqdn,
			IP:       ip,
			IPs:      []string{ip},
			Provider: ProviderNetBird,
			Source:   "local",
			Online:   strings.EqualFold(p.Status, "Connected"),
			LastSeen: p.LastSeen,
		})
	}
	st.PeerCount = len(peers)
	if st.PeerCount == 0 && raw.Peers.Total > 0 {
		st.PeerCount = raw.Peers.Total
	}
	return st, peers, nil
}

// ---- Local: ZeroTier -------------------------------------------------------

// DetectZeroTier inspects a local ZeroTier One node via `zerotier-cli -j listnetworks`
// (or the local daemon API at 127.0.0.1:9993 when authtoken.secret is readable).
func DetectZeroTier(ctx context.Context) (ProviderStatus, []Peer, bool) {
	out, err := runLocal(ctx, "zerotier-cli", "-j", "listnetworks")
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		out, err = fetchLocalZeroTierAPI(ctx)
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			return ProviderStatus{}, nil, false
		}
	}
	st, err := ParseZeroTierLocalNetworks(out)
	if err != nil {
		return ProviderStatus{Provider: ProviderZeroTier, Source: "local", Error: err.Error()}, nil, true
	}
	return st, nil, true
}

func fetchLocalZeroTierAPI(ctx context.Context) ([]byte, error) {
	tokenBytes, err := os.ReadFile(filepath.Join("/var/lib/zerotier-one", "authtoken.secret"))
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(string(tokenBytes))
	if token == "" {
		return nil, fmt.Errorf("empty zerotier authtoken")
	}
	cctx, cancel := context.WithTimeout(ctx, localCmdTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "http://127.0.0.1:9993/network", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ZT1-Auth", token)
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("zerotier local API: %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
}

// ParseZeroTierLocalNetworks parses `zerotier-cli -j listnetworks` / `/network` JSON.
func ParseZeroTierLocalNetworks(data []byte) (ProviderStatus, error) {
	var nets []struct {
		ID                string   `json:"id"`
		Nwid              string   `json:"nwid"`
		Name              string   `json:"name"`
		Status            string   `json:"status"`
		AssignedAddresses []string `json:"assignedAddresses"`
	}
	if err := json.Unmarshal(data, &nets); err != nil {
		return ProviderStatus{}, err
	}
	st := ProviderStatus{Provider: ProviderZeroTier, Source: "local"}
	for _, n := range nets {
		netID := n.ID
		if netID == "" {
			netID = n.Nwid
		}
		if st.NetworkID == "" {
			st.NetworkID = netID
		}
		if st.SelfName == "" {
			st.SelfName = n.Name
		}
		if strings.EqualFold(n.Status, "OK") {
			st.Connected = true
			if ip := firstIPv4OrFirst(n.AssignedAddresses); ip != "" && st.SelfIP == "" {
				st.SelfIP = ip
			}
		}
	}
	return st, nil
}

// ---- Remote APIs: Headscale, NetBird, ZeroTier -----------------------------

// FetchHeadscale lists nodes from a self-hosted Headscale control server
// (`GET <baseURL>/api/v1/node` with `Authorization: Bearer <apiKey>`).
func FetchHeadscale(ctx context.Context, baseURL, apiKey string) (ProviderStatus, []Peer) {
	st := ProviderStatus{Provider: ProviderHeadscale, Source: "api", ControlURL: strings.TrimSpace(baseURL)}
	base, err := validateBaseURL(baseURL)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/node", nil)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	if resp.StatusCode != http.StatusOK {
		st.Error = fmt.Sprintf("headscale API returned %s", resp.Status)
		return st, nil
	}
	peers, err := ParseHeadscaleNodes(body)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	st.Connected = true
	st.PeerCount = len(peers)
	return st, peers
}

// ParseHeadscaleNodes parses Headscale `/api/v1/node` (v0.23+ `nodes` and v0.22 `machines`).
func ParseHeadscaleNodes(data []byte) ([]Peer, error) {
	type hsNode struct {
		ID          json.RawMessage `json:"id"`
		Name        string          `json:"name"`
		GivenName   string          `json:"givenName"`
		IPAddresses []string        `json:"ipAddresses"`
		Online      bool            `json:"online"`
		LastSeen    string          `json:"lastSeen"`
		ForcedTags  []string        `json:"forcedTags"`
		ValidTags   []string        `json:"validTags"`
	}
	var raw struct {
		Nodes    []hsNode `json:"nodes"`
		Machines []hsNode `json:"machines"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	list := raw.Nodes
	if len(list) == 0 {
		list = raw.Machines
	}
	peers := make([]Peer, 0, len(list))
	for _, n := range list {
		ip := firstIPv4OrFirst(n.IPAddresses)
		if ip == "" {
			continue
		}
		name := n.GivenName
		if name == "" {
			name = n.Name
		}
		id := strings.Trim(string(n.ID), `"`)
		tags := append([]string(nil), n.ForcedTags...)
		for _, t := range n.ValidTags {
			tags = append(tags, t)
		}
		peers = append(peers, Peer{
			ID:       id,
			Name:     name,
			Hostname: n.Name,
			IP:       ip,
			IPs:      n.IPAddresses,
			Provider: ProviderHeadscale,
			Source:   "api",
			Online:   n.Online,
			LastSeen: n.LastSeen,
			Tags:     tags,
		})
	}
	return peers, nil
}

// FetchNetBird lists peers from NetBird Cloud or a self-hosted NetBird Management
// server (`GET <baseURL>/api/peers` with `Authorization: Token <apiKey>`).
func FetchNetBird(ctx context.Context, baseURL, apiKey string) (ProviderStatus, []Peer) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.netbird.io"
	}
	st := ProviderStatus{Provider: ProviderNetBird, Source: "api", ControlURL: strings.TrimSpace(baseURL)}
	base, err := validateBaseURL(baseURL)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/peers", nil)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	req.Header.Set("Authorization", "Token "+strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	if resp.StatusCode != http.StatusOK {
		st.Error = fmt.Sprintf("netbird API returned %s", resp.Status)
		return st, nil
	}
	peers, err := ParseNetBirdAPIPeers(body)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	st.Connected = true
	st.PeerCount = len(peers)
	return st, peers
}

// ParseNetBirdAPIPeers parses NetBird Management API `/api/peers` JSON.
func ParseNetBirdAPIPeers(data []byte) ([]Peer, error) {
	var list []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		DNSLabel  string `json:"dns_label"`
		IP        string `json:"ip"`
		Connected bool   `json:"connected"`
		LastSeen  string `json:"last_seen"`
		OS        string `json:"os"`
		Groups    []struct {
			Name string `json:"name"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	peers := make([]Peer, 0, len(list))
	for _, p := range list {
		ip := stripCIDR(p.IP)
		if ip == "" {
			continue
		}
		var tags []string
		for _, g := range p.Groups {
			if g.Name != "" {
				tags = append(tags, g.Name)
			}
		}
		peers = append(peers, Peer{
			ID:       p.ID,
			Name:     p.Name,
			Hostname: p.Name,
			DNSName:  p.DNSLabel,
			IP:       ip,
			IPs:      []string{ip},
			Provider: ProviderNetBird,
			Source:   "api",
			OS:       p.OS,
			Online:   p.Connected,
			LastSeen: p.LastSeen,
			Tags:     tags,
		})
	}
	return peers, nil
}

// FetchZeroTier lists members of a ZeroTier network via ZeroTier Central or a
// compatible self-hosted controller (`GET <baseURL>/api/v1/network/<id>/member`).
func FetchZeroTier(ctx context.Context, baseURL, apiKey, networkID string) (ProviderStatus, []Peer) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.zerotier.com"
	}
	networkID = strings.TrimSpace(networkID)
	st := ProviderStatus{
		Provider:   ProviderZeroTier,
		Source:     "api",
		ControlURL: strings.TrimSpace(baseURL),
		NetworkID:  networkID,
	}
	base, err := validateBaseURL(baseURL)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	if networkID == "" || strings.ContainsAny(networkID, "/?# \t\r\n") {
		st.Error = "invalid ZeroTier network ID"
		return st, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/network/"+url.PathEscape(networkID)+"/member", nil)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	req.Header.Set("Authorization", "token "+strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	if resp.StatusCode != http.StatusOK {
		st.Error = fmt.Sprintf("zerotier API returned %s", resp.Status)
		return st, nil
	}
	peers, err := ParseZeroTierMembers(body)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	st.Connected = true
	st.PeerCount = len(peers)
	return st, peers
}

// ParseZeroTierMembers parses ZeroTier Central `/api/v1/network/{id}/member` JSON.
func ParseZeroTierMembers(data []byte) ([]Peer, error) {
	var list []struct {
		NodeID     string `json:"nodeId"`
		Name       string `json:"name"`
		Online     bool   `json:"online"`
		LastOnline int64  `json:"lastOnline"`
		Config     struct {
			Authorized    bool     `json:"authorized"`
			IPAssignments []string `json:"ipAssignments"`
		} `json:"config"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	peers := make([]Peer, 0, len(list))
	for _, m := range list {
		if !m.Config.Authorized {
			continue
		}
		ip := firstIPv4OrFirst(m.Config.IPAssignments)
		if ip == "" {
			continue
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = m.NodeID
		}
		lastSeen := ""
		if m.LastOnline > 0 {
			lastSeen = time.UnixMilli(m.LastOnline).UTC().Format(time.RFC3339)
		}
		peers = append(peers, Peer{
			ID:       m.NodeID,
			Name:     name,
			Hostname: name,
			IP:       ip,
			IPs:      m.Config.IPAssignments,
			Provider: ProviderZeroTier,
			Source:   "api",
			Online:   m.Online,
			LastSeen: lastSeen,
		})
	}
	return peers, nil
}
