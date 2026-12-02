package mesh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseTailscaleAndHeadscaleStatus(t *testing.T) {
	sample := `{
		"BackendState": "Running",
		"ControlURL": "https://hs.example.org",
		"Self": {"ID": "1", "HostName": "control", "DNSName": "control.hs.internal.", "TailscaleIPs": ["100.64.0.1"]},
		"Peer": {
			"k1": {"ID": "2", "HostName": "nas", "DNSName": "nas.hs.internal.", "OS": "linux", "TailscaleIPs": ["100.64.0.2", "fd7a::2"], "Online": true, "Tags": ["tag:homelab"]}
		}
	}`
	st, peers, err := ParseTailscaleStatus([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if st.Provider != ProviderHeadscale {
		t.Fatalf("Provider = %q, want headscale", st.Provider)
	}
	if !st.Connected || st.SelfIP != "100.64.0.1" || st.SelfName != "control.hs.internal" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if len(peers) != 1 || peers[0].IP != "100.64.0.2" || !peers[0].Online || peers[0].Provider != ProviderHeadscale {
		t.Fatalf("unexpected peers: %+v", peers)
	}

	tsSample := `{"BackendState": "Running", "ControlURL": "https://controlplane.tailscale.com", "Self": {"HostName": "box", "TailscaleIPs": ["100.100.1.1"]}, "Peer": {}}`
	st2, _, err := ParseTailscaleStatus([]byte(tsSample))
	if err != nil {
		t.Fatal(err)
	}
	if st2.Provider != ProviderTailscale {
		t.Fatalf("Provider = %q, want tailscale", st2.Provider)
	}
}

func TestParseNetBirdStatus(t *testing.T) {
	sample := `{
		"netbirdIp": "100.89.0.1/16",
		"fqdn": "control.netbird.cloud",
		"management": {"url": "https://api.netbird.io:443", "connected": true},
		"peers": {
			"total": 2, "connected": 1,
			"details": [
				{"fqdn": "media.netbird.cloud", "netbirdIp": "100.89.0.10", "status": "Connected", "lastSeen": "2026-12-01T12:00:00Z"},
				{"fqdn": "backup.netbird.cloud", "netbirdIp": "100.89.0.11/16", "status": "Disconnected"}
			]
		}
	}`
	st, peers, err := ParseNetBirdStatus([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if !st.Connected || st.SelfIP != "100.89.0.1" || st.PeerCount != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}
	if len(peers) != 2 || peers[0].Name != "media" || !peers[0].Online || peers[1].IP != "100.89.0.11" || peers[1].Online {
		t.Fatalf("unexpected peers: %+v", peers)
	}
}

func TestParseZeroTierLocalNetworks(t *testing.T) {
	sample := `[{"id":"8056c2e21c000001","name":"homelab","status":"OK","assignedAddresses":["10.147.20.5/24"]}]`
	st, err := ParseZeroTierLocalNetworks([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if !st.Connected || st.SelfIP != "10.147.20.5" || st.NetworkID != "8056c2e21c000001" {
		t.Fatalf("unexpected status: %+v", st)
	}
}

func TestFetchRemoteMeshAPIs(t *testing.T) {
	// Headscale API
	hsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/node" || r.Header.Get("Authorization") != "Bearer hs-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"nodes":[{"id":"7","name":"pi5","givenName":"pi5-lab","ipAddresses":["100.64.0.7"],"online":true,"forcedTags":["tag:podman"]}]}`))
	}))
	defer hsSrv.Close()

	st, peers := FetchHeadscale(context.Background(), hsSrv.URL, "hs-secret")
	if !st.Connected || st.Error != "" || len(peers) != 1 || peers[0].Name != "pi5-lab" || peers[0].IP != "100.64.0.7" {
		t.Fatalf("Headscale failed: st=%+v peers=%+v", st, peers)
	}

	// NetBird API
	nbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/peers" || r.Header.Get("Authorization") != "Token nb-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"p1","name":"vps-eu","dns_label":"vps-eu.netbird.selfhosted","ip":"100.89.1.4","connected":true,"os":"Linux","groups":[{"name":"servers"}]}]`))
	}))
	defer nbSrv.Close()

	st, peers = FetchNetBird(context.Background(), nbSrv.URL, "nb-secret")
	if !st.Connected || st.Error != "" || len(peers) != 1 || peers[0].IP != "100.89.1.4" || len(peers[0].Tags) != 1 {
		t.Fatalf("NetBird failed: st=%+v peers=%+v", st, peers)
	}

	// ZeroTier API
	ztSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/network/8056c2e21c000001/member" || r.Header.Get("Authorization") != "token zt-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[
			{"nodeId":"abcd123456","name":"nas","online":true,"lastOnline":1733000000000,"config":{"authorized":true,"ipAssignments":["10.147.20.12"]}},
			{"nodeId":"unauth9999","name":"rogue","online":true,"config":{"authorized":false,"ipAssignments":["10.147.20.99"]}}
		]`))
	}))
	defer ztSrv.Close()

	st, peers = FetchZeroTier(context.Background(), ztSrv.URL, "zt-secret", "8056c2e21c000001")
	if !st.Connected || st.Error != "" || len(peers) != 1 || peers[0].Name != "nas" || peers[0].IP != "10.147.20.12" {
		t.Fatalf("ZeroTier failed: st=%+v peers=%+v", st, peers)
	}
}
