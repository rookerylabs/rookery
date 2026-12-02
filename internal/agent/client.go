// Package agent is the control-plane side of the rookery-agent connector: a
// thin HTTP client that reaches one per-host agent. The agent serves every
// scope on its host (system + each user), so every call names a scope; the
// control plane discovers the scopes with Scopes() and turns each into a node
// area. This is the third transport beside local (this process's own scope)
// and rhost (ssh) — the one that needs no privilege crossing, because the
// agent already runs as root inside the target host.
package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	api "github.com/rookerylabs/rookery-agent-api"
	"github.com/rookerylabs/rookery/internal/quadlet"
)

const maxAgentResponseBytes = 16 << 20 // 16 MiB cap on agent responses

// TLSOptions configures custom CA trust and/or mutual TLS client certificates
// when talking to rookery-agent over HTTPS.
type TLSOptions struct {
	CAFile   string
	CAPEM    string
	CertFile string
	KeyFile  string
}

// Client talks to one rookery-agent (one host).
type Client struct {
	base  string
	token string
	http  *http.Client
}

// BaseURL returns the configured agent base URL (without trailing slash).
func (c *Client) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.base
}

// New returns a client for the agent at baseURL (e.g. https://10.0.0.5:7666),
// authenticating with token using system TLS roots.
func New(baseURL, token string) *Client {
	c, _ := NewWithTLS(baseURL, token, TLSOptions{})
	return c
}

// NewWithTLS returns a client configured with optional custom CA roots and
// mutual TLS client credentials.
func NewWithTLS(baseURL, token string, opts TLSOptions) (*Client, error) {
	if (opts.CertFile != "") != (opts.KeyFile != "") {
		return nil, errors.New("agent TLS client cert and key must both be set")
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if opts.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(opts.CertFile, opts.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load agent client keypair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
		tlsCfg.MinVersion = tls.VersionTLS13
	}
	if opts.CAFile != "" || strings.TrimSpace(opts.CAPEM) != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if opts.CAFile != "" {
			pemBytes, err := os.ReadFile(opts.CAFile)
			if err != nil {
				return nil, fmt.Errorf("read agent CA file: %w", err)
			}
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, errors.New("parse agent CA file: no valid certificates found")
			}
		}
		if strings.TrimSpace(opts.CAPEM) != "" {
			if !pool.AppendCertsFromPEM([]byte(opts.CAPEM)) {
				return nil, errors.New("parse agent CA PEM: no valid certificates found")
			}
		}
		tlsCfg.RootCAs = pool
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		// 15s: a loaded small host (CPU steal, cold socket activation) can
		// take ~9s to answer /v1/scopes; 10s was routinely just too tight.
		http: &http.Client{
			Timeout:   15 * time.Second,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// scoped appends ?scope=<id> to a path.
func scoped(path, scope string) string {
	return path + "?" + api.ScopeParam + "=" + url.QueryEscape(scope)
}

func (c *Client) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set(api.HeaderAuth, "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("agent %s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(body))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxAgentResponseBytes)).Decode(out)
}

// Scopes discovers the host's scopes (system + each user).
func (c *Client) Scopes(ctx context.Context) (api.HostInfo, error) {
	var info api.HostInfo
	err := c.do(ctx, http.MethodGet, api.PathScopes, &info)
	return info, err
}

// Units returns a scope's Quadlet units with live systemd status.
func (c *Client) Units(ctx context.Context, scope string) ([]api.Unit, error) {
	var units []api.Unit
	err := c.do(ctx, http.MethodGet, scoped(api.PathUnits, scope), &units)
	return units, err
}

// Containers lists a scope's containers.
func (c *Client) Containers(ctx context.Context, scope string) ([]api.Container, error) {
	var cs []api.Container
	err := c.do(ctx, http.MethodGet, scoped(api.PathContainers, scope), &cs)
	return cs, err
}

// Stats returns a live resource sample per container in a scope.
func (c *Client) Stats(ctx context.Context, scope string) ([]api.Stat, error) {
	var st []api.Stat
	err := c.do(ctx, http.MethodGet, scoped(api.PathStats, scope), &st)
	return st, err
}

// Resources lists a scope's live podman networks and volumes.
func (c *Client) Resources(ctx context.Context, scope string) ([]api.Resource, error) {
	var res []api.Resource
	err := c.do(ctx, http.MethodGet, scoped(api.PathResources, scope), &res)
	return res, err
}

// Metrics returns the agent host's health snapshot (host-level, no scope).
func (c *Client) Metrics(ctx context.Context) (api.HostMetrics, error) {
	var m api.HostMetrics
	err := c.do(ctx, http.MethodGet, api.PathMetrics, &m)
	return m, err
}

// GPUs returns the agent host's GPU inventory (host-level, no scope).
func (c *Client) GPUs(ctx context.Context) ([]api.GPUDevice, error) {
	var g []api.GPUDevice
	err := c.do(ctx, http.MethodGet, api.PathGPUs, &g)
	return g, err
}

// DeleteResource removes a network/volume/image from a scope's podman store.
func (c *Client) DeleteResource(ctx context.Context, scope, kind, name string) error {
	path := scoped(api.PathResources, scope) + "&" + api.KindParam + "=" + url.QueryEscape(kind) + "&" + api.NameParam + "=" + url.QueryEscape(name)
	return c.do(ctx, http.MethodDelete, path, nil)
}

// InspectResource returns the raw podman inspect JSON for a resource in a scope.
func (c *Client) InspectResource(ctx context.Context, scope, kind, name string) ([]byte, error) {
	path := api.PathResourcesInspect + "?" + api.ScopeParam + "=" + url.QueryEscape(scope) + "&" + api.KindParam + "=" + url.QueryEscape(kind) + "&" + api.NameParam + "=" + url.QueryEscape(name)
	var raw json.RawMessage
	err := c.do(ctx, http.MethodGet, path, &raw)
	return raw, err
}

// Action runs a lifecycle verb against a unit or service in a scope.
func (c *Client) Action(ctx context.Context, scope, unit, action string) error {
	if !api.ValidAction(action) {
		return fmt.Errorf("unknown action %q", action)
	}
	var res api.ActionResult
	if err := c.do(ctx, http.MethodPost, scoped(api.PathUnitsPrefix+url.PathEscape(unit)+"/"+url.PathEscape(action), scope), &res); err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("agent %s %s: %s", action, unit, res.Error)
	}
	return nil
}

// DaemonReload re-runs a scope's Quadlet generator.
func (c *Client) DaemonReload(ctx context.Context, scope string) error {
	return c.do(ctx, http.MethodPost, scoped(api.PathDaemonReload, scope), nil)
}

func (c *Client) raw(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set(api.HeaderAuth, "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("agent %s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(b))
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAgentResponseBytes))
}

// UnitFile returns the raw Quadlet file contents for a unit in a scope.
func (c *Client) UnitFile(ctx context.Context, scope, name string) ([]byte, error) {
	return c.raw(ctx, http.MethodGet, scoped(api.UnitFileURL(name), scope), nil)
}

// WriteUnitFile writes a unit's contents in a scope and daemon-reloads there.
func (c *Client) WriteUnitFile(ctx context.Context, scope, name string, data []byte) error {
	_, err := c.raw(ctx, http.MethodPut, scoped(api.UnitFileURL(name), scope), data)
	return err
}

// DeleteUnitFile removes a unit file in a scope and daemon-reloads there.
func (c *Client) DeleteUnitFile(ctx context.Context, scope, name string) error {
	_, err := c.raw(ctx, http.MethodDelete, scoped(api.UnitFileURL(name), scope), nil)
	return err
}

// Validate dry-runs content through the agent host's own Quadlet generator.
func (c *Client) Validate(ctx context.Context, scope, name string, content []byte) (quadlet.ValidationResult, error) {
	path := scoped(api.UnitValidateURL(name), scope)
	b, err := c.raw(ctx, http.MethodPost, path, content)
	if err != nil {
		return quadlet.ValidationResult{}, err
	}
	var res api.ValidateResult
	if err := json.Unmarshal(b, &res); err != nil {
		return quadlet.ValidationResult{}, err
	}
	return quadlet.ValidationResult{
		Available: res.Available,
		Valid:     res.Valid,
		Output:    res.Output,
		Generator: res.Generator,
		Issues:    quadlet.ParseDiagnostics(name, res.Output),
	}, nil
}

// Logs returns the journal tail for a unit in a scope.
func (c *Client) Logs(ctx context.Context, scope, name string, lines int, since string) (string, error) {
	q := url.Values{}
	q.Set(api.ScopeParam, scope)
	if lines > 0 {
		q.Set(api.LinesParam, strconv.Itoa(lines))
	}
	if since != "" {
		q.Set(api.SinceParam, since)
	}
	b, err := c.raw(ctx, http.MethodGet, api.UnitLogsURL(name)+"?"+q.Encode(), nil)
	return string(b), err
}

// UpdateUnit pulls the image referenced by name and restarts it on the agent host.
func (c *Client) UpdateUnit(ctx context.Context, scope, name string) (api.UpdateResult, error) {
	// Image pulls can take longer than the default 15s metadata timeout.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+scoped(api.UnitUpdateURL(name), scope), nil)
	if err != nil {
		return api.UpdateResult{}, err
	}
	req.Header.Set(api.HeaderAuth, "Bearer "+c.token)
	longClient := *c.http
	longClient.Timeout = 5 * time.Minute
	resp, err := longClient.Do(req)
	if err != nil {
		return api.UpdateResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return api.UpdateResult{}, fmt.Errorf("agent update %s: %s: %s", name, resp.Status, bytes.TrimSpace(b))
	}
	var res api.UpdateResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAgentResponseBytes)).Decode(&res); err != nil {
		return api.UpdateResult{}, err
	}
	return res, nil
}

// PruneImages prunes dangling (or all unused when all=true) images in a scope.
func (c *Client) PruneImages(ctx context.Context, scope string, all bool) (api.PruneResult, error) {
	path := scoped(api.PathImagesPrune, scope)
	if all {
		path += "&" + api.AllParam + "=true"
	}
	var res api.PruneResult
	err := c.do(ctx, http.MethodPost, path, &res)
	return res, err
}

// ListSecrets returns Podman secret metadata for a scope on the agent host.
func (c *Client) ListSecrets(ctx context.Context, scope string) ([]api.Secret, error) {
	var out []api.Secret
	err := c.do(ctx, http.MethodGet, scoped(api.PathSecrets, scope), &out)
	return out, err
}

// CreateSecret creates a write-only Podman secret in a scope on the agent host.
func (c *Client) CreateSecret(ctx context.Context, scope, name, value string) error {
	payload, err := json.Marshal(api.SecretCreate{Name: name, Value: value})
	if err != nil {
		return err
	}
	_, err = c.raw(ctx, http.MethodPost, scoped(api.PathSecrets, scope), payload)
	return err
}

// DeleteSecret deletes a Podman secret from a scope on the agent host.
func (c *Client) DeleteSecret(ctx context.Context, scope, name string) error {
	path := scoped(api.PathSecrets, scope) + "&" + api.NameParam + "=" + url.QueryEscape(name)
	return c.do(ctx, http.MethodDelete, path, nil)
}
