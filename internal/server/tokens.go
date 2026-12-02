package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/userstore"
)

var tokenNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func randomBearerToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	tokens, err := appdb.ListAPITokens(s.users.DB())
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	var req struct {
		Name      string   `json:"name"`
		Role      string   `json:"role"`
		ExpiresAt string   `json:"expiresAt"`
		Nodes     []string `json:"nodes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if !tokenNameRe.MatchString(req.Name) {
		httpError(w, http.StatusBadRequest, "token name must start with alphanumeric and contain only letters, numbers, ., _, - (max 64 chars)")
		return
	}
	if req.Role == "" {
		req.Role = userstore.RoleViewer
	}
	if req.Role != userstore.RoleAdmin && req.Role != userstore.RoleViewer {
		httpError(w, http.StatusBadRequest, "role must be admin or viewer")
		return
	}
	var cleanNodes []string
	seenNode := map[string]bool{}
	for _, n := range req.Nodes {
		n = strings.TrimSpace(n)
		if n == "" || seenNode[n] {
			continue
		}
		if !nodeIDRe.MatchString(n) {
			httpError(w, http.StatusBadRequest, "invalid node id in token scope")
			return
		}
		seenNode[n] = true
		cleanNodes = append(cleanNodes, n)
	}
	var exp time.Time
	if req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			httpError(w, http.StatusBadRequest, "expiresAt must be RFC3339")
			return
		}
		if !t.After(time.Now()) {
			httpError(w, http.StatusBadRequest, "expiresAt must be in the future")
			return
		}
		exp = t
	}
	value, err := randomBearerToken()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := appdb.PutAPIToken(s.users.DB(), bearerHash(value), req.Name, req.Role, exp, cleanNodes); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, "token.create", req.Name, map[string]any{"role": req.Role, "expiresAt": req.ExpiresAt, "nodes": cleanNodes})
	writeJSON(w, http.StatusOK, map[string]any{"token": value, "name": req.Name, "role": req.Role, "nodes": cleanNodes})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	name := r.PathValue("name")
	if err := appdb.DeleteAPIToken(s.users.DB(), name); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "token.delete", name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}
