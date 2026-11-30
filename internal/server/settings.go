package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rookerylabs/rookery/internal/alert"
	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/rhost"
	"github.com/rookerylabs/rookery/internal/userstore"
)

type SettingItem struct {
	Key             string `json:"key"`
	Label           string `json:"label"`
	Value           any    `json:"value"`
	Source          string `json:"source"`
	Locked          bool   `json:"locked"`
	Editable        bool   `json:"editable"`
	RestartRequired bool   `json:"restartRequired"`
}

func (s *Server) handleAlertTest(w http.ResponseWriter, r *http.Request) {
	if s.alertTest == nil {
		httpError(w, http.StatusServiceUnavailable, "failure alerts are not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.alertTest(ctx); err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, "alerts.test", "alerts", nil)
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}

type SettingGroup struct {
	Name  string        `json:"name"`
	Items []SettingItem `json:"items"`
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"groups": s.effectiveSettings()})
}

func validateSettingValue(key string, value any) error {
	switch key {
	case "remotes":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("remotes must be a string")
		}
		for _, entry := range strings.Split(str, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			alias, target, hasAlias := strings.Cut(entry, "=")
			if hasAlias {
				alias = strings.TrimSpace(alias)
				target = strings.TrimSpace(target)
				if !nodeIDRe.MatchString(alias) {
					return fmt.Errorf("invalid remote alias %q", alias)
				}
			} else {
				target = entry
			}
			if err := rhost.ValidateTarget(target); err != nil {
				return err
			}
		}
	case "oidcDefaultRole":
		str, ok := value.(string)
		if !ok || (str != "" && str != userstore.RoleAdmin && str != userstore.RoleViewer) {
			return fmt.Errorf("oidcDefaultRole must be admin or viewer")
		}
	case "sessionTTL":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("sessionTTL must be a duration string")
		}
		if d, err := time.ParseDuration(strings.TrimSpace(str)); err != nil || d <= 0 {
			return fmt.Errorf("sessionTTL must be a positive duration")
		}
	case "alerts":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("alerts must be a string")
		}
		if strings.TrimSpace(str) != "" {
			if _, err := alert.Parse(str); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		httpError(w, http.StatusServiceUnavailable, "no app database configured")
		return
	}
	var req struct {
		Settings map[string]any `json:"settings"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	allowed := map[string]SettingItem{}
	s.settingsMu.RLock()
	for _, g := range s.settings {
		for _, item := range g.Items {
			if item.Editable && !item.Locked {
				allowed[item.Key] = item
			}
		}
	}
	s.settingsMu.RUnlock()
	for key, value := range req.Settings {
		if _, ok := allowed[key]; !ok {
			httpError(w, http.StatusBadRequest, key+" is read-only")
			return
		}
		if err := validateSettingValue(key, value); err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	tx, err := s.users.DB().Begin()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	for key, value := range req.Settings {
		data, err := json.Marshal(value)
		if err != nil {
			httpError(w, http.StatusBadRequest, "invalid value for "+key)
			return
		}
		if _, err := tx.Exec(`INSERT INTO settings(key, value_json, source, updated_at) VALUES (?, ?, 'db', CURRENT_TIMESTAMP)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, source = 'db', updated_at = CURRENT_TIMESTAMP`, key, string(data)); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	keys := make([]string, 0, len(req.Settings))
	for key := range req.Settings {
		keys = append(keys, key)
	}
	s.audit(r, "settings.update", "settings", map[string]any{"keys": keys})
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "restartRequired": true, "groups": s.effectiveSettings()})
}

func (s *Server) effectiveSettings() []SettingGroup {
	s.settingsMu.RLock()
	groups := make([]SettingGroup, len(s.settings))
	copy(groups, s.settings)
	for i := range groups {
		groups[i].Items = append([]SettingItem(nil), s.settings[i].Items...)
	}
	s.settingsMu.RUnlock()
	if s.users != nil {
		if stored, err := appdb.GetSettings(s.users.DB()); err == nil {
			byKey := map[string]appdb.Setting{}
			for _, st := range stored {
				byKey[st.Key] = st
			}
			for gi := range groups {
				for ii := range groups[gi].Items {
					item := &groups[gi].Items[ii]
					st, ok := byKey[item.Key]
					if !ok || item.Locked {
						continue
					}
					var v any
					if err := json.Unmarshal(st.Value, &v); err == nil {
						item.Value = v
						item.Source = st.Source
						item.Locked = st.Locked
					}
				}
			}
		}
	}
	for gi := range groups {
		for ii := range groups[gi].Items {
			item := &groups[gi].Items[ii]
			if item.Key == "alerts" {
				if raw, ok := item.Value.(string); ok {
					item.Value = alert.RedactSpec(raw)
				}
			}
		}
	}
	return groups
}
