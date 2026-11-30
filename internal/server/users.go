package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rookerylabs/rookery/internal/userstore"
)

// usersAvailable gates account management: it needs a store on disk, and
// non-GET is already admin-only via ServeHTTP.
func (s *Server) usersAvailable(w http.ResponseWriter) bool {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no user store configured (running with a legacy -password only)")
		return false
	}
	return true
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	sess, _ := s.session(r)
	me := ""
	if sess != nil {
		me = sess.user
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": s.users.List(), "me": me})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	var req struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Role == "" {
		req.Role = userstore.RoleViewer
	}
	if err := s.users.CreateWithProfile(userstore.User{Name: req.Username, Email: req.Email, Role: req.Role}, req.Password); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, "user.create", req.Username, map[string]any{"role": req.Role, "emailSet": req.Email != ""})
	writeJSON(w, http.StatusOK, map[string]any{"created": req.Username, "role": req.Role})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	name := r.PathValue("name")
	if err := s.users.Delete(name); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.sess.revokeUser(name, "")
	s.audit(r, "user.delete", name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) handlePatchUser(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	var req struct {
		Email *string `json:"email"`
		Role  string  `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	name := r.PathValue("name")
	current, ok := s.users.Get(name)
	if !ok {
		httpError(w, http.StatusBadRequest, "no such user "+name)
		return
	}
	if req.Role == "" {
		req.Role = current.Role
	}
	email := current.Email
	if req.Email != nil {
		email = *req.Email
	}
	if err := s.users.Update(name, email, req.Role); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Role != current.Role {
		s.sess.revokeUser(name, "")
	}
	s.audit(r, "user.update", name, map[string]any{"role": req.Role, "emailSet": email != ""})
	writeJSON(w, http.StatusOK, map[string]any{"updated": name})
}

func (s *Server) handleSetUserPassword(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	name := r.PathValue("name")
	if err := s.users.SetPassword(name, req.Password); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.sess.revokeUser(name, "")
	s.audit(r, "user.password", name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"updated": name})
}

func (s *Server) handleChangeMyPassword(w http.ResponseWriter, r *http.Request) {
	if !s.usersAvailable(w) {
		return
	}
	sess, ok := s.session(r)
	if !ok {
		httpError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if strings.HasPrefix(sess.user, "token:") {
		httpError(w, http.StatusForbidden, "API tokens cannot change user passwords")
		return
	}
	ip := clientIP(r)
	if !s.loginLimiter.allow("pw:" + ip) {
		httpError(w, http.StatusTooManyRequests, "too many password change attempts; try again later")
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if _, valid := s.users.VerifyUser(sess.user, req.CurrentPassword); !valid {
		s.loginLimiter.recordFailure("pw:" + ip)
		httpError(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	if err := s.users.SetPassword(sess.user, req.NewPassword); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.loginLimiter.reset("pw:" + ip)
	currentToken := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		currentToken = c.Value
	}
	s.sess.revokeUser(sess.user, currentToken)
	s.audit(r, "user.password.self", sess.user, nil)
	writeJSON(w, http.StatusOK, map[string]any{"updated": sess.user})
}
