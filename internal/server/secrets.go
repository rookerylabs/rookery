package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/rookerylabs/rookery/internal/podman"
	"github.com/rookerylabs/rookery/internal/quadlet"
)

// secretsAPI is the optional slice of the Podman client the secrets page
// needs; asserted at runtime so test fakes without it keep compiling.
type secretsAPI interface {
	Secrets(ctx context.Context) ([]podman.Secret, error)
	CreateSecret(ctx context.Context, name string, data []byte) error
	RemoveSecret(ctx context.Context, name string) error
}

var secretNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func (s *Server) secretsClient(w http.ResponseWriter) (secretsAPI, bool) {
	sp, ok := s.pod.(secretsAPI)
	if !ok || s.pod == nil {
		httpError(w, http.StatusServiceUnavailable, "podman API socket not available")
		return nil, false
	}
	return sp, true
}

// secretUsage maps secret name -> "scope/unit" references, from Secret=
// lines in local container units (a secret's value format is
// "name[,type=...,target=...]"; the name is the first comma field).
func (s *Server) secretUsage(ctx context.Context) map[string][]string {
	used := map[string][]string{}
	for _, area := range s.areasSnapshot() {
		if area.Remote() {
			continue // podman secrets are host-local
		}
		found, err := discoverArea(ctx, area)
		if err != nil {
			continue
		}
		for _, d := range found {
			if d.unit.Kind != quadlet.KindContainer || d.data == nil {
				continue
			}
			f, err := quadlet.Parse(d.data)
			if err != nil {
				continue
			}
			for _, v := range f.All("Container", "Secret") {
				name, _, _ := strings.Cut(v, ",")
				if name = strings.TrimSpace(name); name != "" {
					used[name] = append(used[name], area.Label+"/"+d.unit.Name)
				}
			}
		}
	}
	return used
}

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	if scope := r.URL.Query().Get("scope"); scope != "" {
		if area, ok := s.area(scope); ok && area.ViaAgent() {
			sec, err := area.Agent.ListSecrets(r.Context(), area.AgentScope)
			if err != nil {
				httpError(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"scope":   area.Label,
				"secrets": sec,
				"usedBy":  map[string][]string{},
			})
			return
		}
	}
	sp, ok := s.secretsClient(w)
	if !ok {
		return
	}
	secrets, err := sp.Secrets(r.Context())
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secrets": secrets,
		"usedBy":  s.secretUsage(r.Context()),
	})
}

func (s *Server) handleCreateSecret(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope string `json:"scope"`
		Name  string `json:"name"`
		Data  string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if !secretNameRe.MatchString(req.Name) {
		httpError(w, http.StatusBadRequest, "invalid secret name")
		return
	}
	if req.Data == "" {
		httpError(w, http.StatusBadRequest, "secret value must not be empty")
		return
	}
	scope := req.Scope
	if scope == "" {
		scope = r.URL.Query().Get("scope")
	}
	if scope != "" {
		if area, ok := s.area(scope); ok && area.ViaAgent() {
			if err := area.Agent.CreateSecret(r.Context(), area.AgentScope, req.Name, req.Data); err != nil {
				httpError(w, http.StatusBadGateway, err.Error())
				return
			}
			s.audit(r, "secret.create", area.Label+"/"+req.Name, nil)
			writeJSON(w, http.StatusOK, map[string]any{"created": req.Name, "scope": area.Label})
			return
		}
	}
	sp, ok := s.secretsClient(w)
	if !ok {
		return
	}
	if err := sp.CreateSecret(r.Context(), req.Name, []byte(req.Data)); err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, "secret.create", req.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"created": req.Name})
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !secretNameRe.MatchString(name) {
		httpError(w, http.StatusBadRequest, "invalid secret name")
		return
	}
	if scope := r.URL.Query().Get("scope"); scope != "" {
		if area, ok := s.area(scope); ok && area.ViaAgent() {
			if err := area.Agent.DeleteSecret(r.Context(), area.AgentScope, name); err != nil {
				httpError(w, http.StatusBadGateway, err.Error())
				return
			}
			s.audit(r, "secret.delete", area.Label+"/"+name, nil)
			writeJSON(w, http.StatusOK, map[string]any{"deleted": name, "scope": area.Label})
			return
		}
	}
	sp, ok := s.secretsClient(w)
	if !ok {
		return
	}
	if refs := s.secretUsage(r.Context())[name]; len(refs) > 0 {
		httpError(w, http.StatusConflict,
			fmt.Sprintf("secret %s is referenced by %s — remove the Secret= line first", name, strings.Join(refs, ", ")))
		return
	}
	if err := sp.RemoveSecret(r.Context(), name); err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, "secret.delete", name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}
