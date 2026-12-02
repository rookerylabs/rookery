package server

import (
	"archive/tar"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rookerylabs/rookery/internal/appdb"
	"github.com/rookerylabs/rookery/internal/quadlet"
)

const (
	maxBackupFiles      = 500
	maxBackupEntryBytes = 32 << 20
	maxBackupTotalBytes = 64 << 20
)

var allowedRestoreColumns = map[string][]string{
	"users":             {"username", "email", "role", "salt", "hash", "must_change_password", "must_set_email", "created_at", "updated_at"},
	"user_totp":         {"username", "secret_b32", "enabled", "created_at", "enabled_at"},
	"agent_nodes":       {"alias", "url", "token", "ca_pem", "created_at", "updated_at"},
	"settings":          {"key", "value_json", "source", "updated_at"},
	"setting_overrides": {"key", "value_json", "source", "locked", "updated_at"},
	"node_metadata":     {"node_id", "labels_json", "color", "display_name", "updated_at"},
	"policy_waivers":    {"key", "reason", "created_by", "created_at"},
	"audit_events":      {"id", "actor", "action", "target", "detail_json", "created_at"},
}

func snapshotAppDB(db *sql.DB) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "rookery-backup-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	snapPath := filepath.Join(tmpDir, "rookery.db")
	// VACUUM INTO produces a consistent, WAL-checkpointed snapshot file.
	if _, err := db.Exec(`VACUUM INTO ?`, snapPath); err != nil {
		return nil, err
	}
	if err := os.Chmod(snapPath, 0o600); err != nil {
		return nil, err
	}
	// Strip ephemeral sessions from the backup archive.
	if snapDB, err := appdb.Open(snapPath); err == nil {
		_, _ = snapDB.Exec(`DELETE FROM sessions`)
		_, _ = snapDB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		_ = snapDB.Close()
	}
	return os.ReadFile(snapPath)
}

type backupManifest struct {
	CreatedAt string            `json:"createdAt"`
	Version   string            `json:"version"`
	Nodes     []NodeInventory   `json:"nodes"`
	Files     []string          `json:"files"`
	SHA256    map[string]string `json:"sha256,omitempty"`
	Signature string            `json:"signature,omitempty"`
}

func (s *Server) backupHMACKey() []byte {
	if s.users != nil && s.users.DB() != nil {
		if sec, err := appdb.GetOrCreateServerSecret(s.users.DB(), "backup_hmac"); err == nil && len(sec) >= 32 {
			return sec
		}
	}
	return s.shareSecret
}

func manifestSignature(key []byte, m backupManifest) string {
	if len(key) < 32 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("rookery-backup-v1\n"))
	mac.Write([]byte(m.CreatedAt + "\n" + m.Version + "\n"))
	files := append([]string(nil), m.Files...)
	sort.Strings(files)
	for _, f := range files {
		mac.Write([]byte(f + "=" + m.SHA256[f] + "\n"))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyBackupSignature(m backupManifest) string {
	if m.Signature == "" {
		return "unsigned"
	}
	want := manifestSignature(s.backupHMACKey(), m)
	if want == "" {
		return "unverified"
	}
	gotBytes, err1 := hex.DecodeString(m.Signature)
	wantBytes, err2 := hex.DecodeString(want)
	if err1 == nil && err2 == nil && hmac.Equal(gotBytes, wantBytes) {
		return "verified"
	}
	return "different_instance"
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	name := "rookery-backup-" + time.Now().UTC().Format("20060102T150405Z") + ".tar.gz"
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)

	gz := gzip.NewWriter(w)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	manifest := backupManifest{CreatedAt: time.Now().UTC().Format(time.RFC3339), Version: s.version, Nodes: s.nodeInventory(r), SHA256: map[string]string{}}
	if s.users != nil && s.users.DB() != nil {
		if data, err := snapshotAppDB(s.users.DB()); err == nil {
			p := "rookery/rookery.db"
			if err := writeTarFile(tw, p, data, 0o600); err == nil {
				manifest.Files = append(manifest.Files, p)
				manifest.SHA256[p] = sha256Hex(data)
			}
		}
	}
	for _, area := range s.areasSnapshot() {
		if area.ViaAgent() {
			units, err := area.Agent.Units(r.Context(), area.AgentScope)
			if err != nil {
				continue
			}
			for _, u := range units {
				data, err := area.Agent.UnitFile(r.Context(), area.AgentScope, u.Name)
				if err != nil || data == nil {
					continue
				}
				p := path.Join("quadlets", safePathPart(area.Label), u.Name)
				if err := writeTarFile(tw, p, data, 0o644); err == nil {
					manifest.Files = append(manifest.Files, p)
					manifest.SHA256[p] = sha256Hex(data)
				}
			}
			continue
		}
		found, err := discoverArea(r.Context(), area)
		if err != nil {
			continue
		}
		for _, d := range found {
			if d.data == nil {
				continue
			}
			p := path.Join("quadlets", safePathPart(area.Label), d.unit.Name)
			if err := writeTarFile(tw, p, d.data, 0o644); err == nil {
				manifest.Files = append(manifest.Files, p)
				manifest.SHA256[p] = sha256Hex(d.data)
			}
		}
	}
	manifest.Signature = manifestSignature(s.backupHMACKey(), manifest)
	data, _ := json.MarshalIndent(manifest, "", "  ")
	_ = writeTarFile(tw, "manifest.json", append(data, '\n'), 0o644)
	s.audit(r, "backup.download", "backup", map[string]any{"files": len(manifest.Files)})
}

func writeTarFile(tw *tar.Writer, name string, data []byte, mode int64) error {
	if err := tw.WriteHeader(&tar.Header{
		Name:    name,
		Mode:    mode,
		Size:    int64(len(data)),
		ModTime: time.Now(),
	}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

type restorePreview struct {
	Path   string `json:"path"`
	Scope  string `json:"scope,omitempty"`
	Name   string `json:"name,omitempty"`
	Action string `json:"action"`
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	dryRun := r.URL.Query().Get("dryRun") == "1"
	files, manifest, err := readBackupArchive(r.Body)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	changes, err := s.restoreChanges(r, files, manifest)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	sigStatus := s.verifyBackupSignature(manifest)
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{"dryRun": true, "signatureStatus": sigStatus, "changes": changes})
		return
	}
	if data, ok := files["rookery/rookery.db"]; ok && s.users != nil {
		if err := restoreAppDB(s.users.DB(), data); err != nil {
			httpError(w, http.StatusInternalServerError, "restore rookery.db: "+err.Error())
			return
		}
	}
	for p, data := range files {
		if !strings.HasPrefix(p, "quadlets/") {
			continue
		}
		parts := strings.Split(p, "/")
		area, ok := s.area(parts[1])
		if !ok {
			httpError(w, http.StatusBadRequest, "backup references unknown scope "+parts[1])
			return
		}
		name := parts[2]
		if area.ViaAgent() {
			vr, err := area.Agent.Validate(r.Context(), area.AgentScope, name, data)
			if err == nil && !vr.Valid {
				httpError(w, http.StatusUnprocessableEntity, "restored "+name+" did not validate")
				return
			}
			if err := area.Agent.WriteUnitFile(r.Context(), area.AgentScope, name, data); err != nil {
				httpError(w, http.StatusInternalServerError, err.Error())
				return
			}
			continue
		}
		target := joinUnitPath(area, area.Dirs[0], name)
		_, warnings, saved, err := s.applySave(r, area, name, target, string(data), false, "rookery: restore "+name)
		if err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !saved {
			httpError(w, http.StatusUnprocessableEntity, "restored "+name+" did not validate")
			return
		}
		if len(warnings) > 0 {
			s.audit(r, "restore.warning", area.Label+"/"+name, map[string]any{"warnings": warnings})
		}
	}
	s.audit(r, "backup.restore", "backup", map[string]any{"files": len(files), "changes": len(changes), "signatureStatus": sigStatus})
	s.broadcastEvent("units.changed", map[string]any{"action": "restore"})
	writeJSON(w, http.StatusOK, map[string]any{"restored": true, "signatureStatus": sigStatus, "changes": changes})
}

func readBackupArchive(src io.Reader) (map[string][]byte, backupManifest, error) {
	gz, err := gzip.NewReader(io.LimitReader(src, maxBackupTotalBytes))
	if err != nil {
		return nil, backupManifest{}, fmt.Errorf("backup must be a tar.gz archive")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	var totalBytes int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, backupManifest{}, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if len(files) >= maxBackupFiles {
			return nil, backupManifest{}, fmt.Errorf("backup archive exceeds maximum file count (%d)", maxBackupFiles)
		}
		clean := path.Clean(h.Name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return nil, backupManifest{}, fmt.Errorf("unsafe archive path %q", h.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBackupEntryBytes+1))
		if err != nil {
			return nil, backupManifest{}, err
		}
		if int64(len(data)) > maxBackupEntryBytes {
			return nil, backupManifest{}, fmt.Errorf("archive entry %q exceeds maximum size", clean)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBackupTotalBytes {
			return nil, backupManifest{}, fmt.Errorf("backup archive exceeds maximum decompressed size (%d bytes)", maxBackupTotalBytes)
		}
		files[clean] = data
	}
	var manifest backupManifest
	data, ok := files["manifest.json"]
	if !ok {
		return nil, backupManifest{}, fmt.Errorf("manifest.json missing")
	}
	delete(files, "manifest.json")
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, backupManifest{}, fmt.Errorf("manifest.json: %w", err)
	}
	listed := map[string]bool{}
	for _, p := range manifest.Files {
		p = path.Clean(p)
		listed[p] = true
		data, ok := files[p]
		if !ok {
			return nil, backupManifest{}, fmt.Errorf("manifest lists missing file %s", p)
		}
		if manifest.SHA256 == nil || manifest.SHA256[p] == "" {
			return nil, backupManifest{}, fmt.Errorf("manifest missing sha256 checksum for %s", p)
		}
		if manifest.SHA256[p] != sha256Hex(data) {
			return nil, backupManifest{}, fmt.Errorf("checksum mismatch for %s", p)
		}
	}
	for p := range files {
		if !listed[p] {
			return nil, backupManifest{}, fmt.Errorf("archive contains file not listed in manifest: %s", p)
		}
	}
	return files, manifest, nil
}

func (s *Server) restoreChanges(r *http.Request, files map[string][]byte, manifest backupManifest) ([]restorePreview, error) {
	_ = manifest
	var changes []restorePreview
	if _, ok := files["rookery/rookery.db"]; ok {
		changes = append(changes, restorePreview{Path: "rookery/rookery.db", Action: "overwrite"})
	}
	for p, data := range files {
		if !strings.HasPrefix(p, "quadlets/") {
			continue
		}
		parts := strings.Split(p, "/")
		if len(parts) != 3 {
			return nil, fmt.Errorf("invalid quadlet path %s", p)
		}
		area, ok := s.area(parts[1])
		if !ok {
			return nil, fmt.Errorf("backup references unknown scope %s", parts[1])
		}
		name := parts[2]
		if err := quadlet.CheckName(name); err != nil {
			return nil, err
		}
		action := "add"
		if area.ViaAgent() {
			if cur, err := area.Agent.UnitFile(r.Context(), area.AgentScope, name); err == nil {
				if string(cur) == string(data) {
					action = "unchanged"
				} else {
					action = "overwrite"
				}
			}
			changes = append(changes, restorePreview{Path: p, Scope: area.Label, Name: name, Action: action})
			continue
		}
		target := joinUnitPath(area, area.Dirs[0], name)
		if cur, err := areaReadFile(r.Context(), area, target); err == nil {
			if string(cur) == string(data) {
				action = "unchanged"
			} else {
				action = "overwrite"
			}
		}
		changes = append(changes, restorePreview{Path: p, Scope: area.Label, Name: name, Action: action})
	}
	return changes, nil
}

type sqlQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func tableColumns(db sqlQuerier, table string) (map[string]bool, error) {
	// table is always from the hardcoded allowlist.
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func restoreAppDB(current *sql.DB, data []byte) error {
	tmpDir, err := os.MkdirTemp("", "rookery-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmpPath := filepath.Join(tmpDir, "restore.db")
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return err
	}
	src, err := appdb.Open(tmpPath)
	if err != nil {
		return err
	}
	defer src.Close()
	tables := []string{"users", "user_totp", "agent_nodes", "settings", "setting_overrides", "node_metadata", "policy_waivers", "audit_events"}
	tx, err := current.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, _ = tx.Exec(`DELETE FROM sessions`)
	for _, table := range tables {
		if !tableExists(src, table) || !tableExists(tx, table) {
			continue
		}
		srcCols, err := tableColumns(src, table)
		if err != nil {
			return err
		}
		curCols, err := tableColumns(tx, table)
		if err != nil {
			return err
		}
		var cols []string
		for _, col := range allowedRestoreColumns[table] {
			if srcCols[col] && curCols[col] {
				cols = append(cols, col)
			}
		}
		if len(cols) == 0 {
			continue
		}
		colList := strings.Join(cols, ",")
		rows, err := src.Query(`SELECT ` + colList + ` FROM ` + table)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
			rows.Close()
			return err
		}
		placeholders := strings.TrimRight(strings.Repeat("?,", len(cols)), ",")
		insert := `INSERT INTO ` + table + `(` + colList + `) VALUES (` + placeholders + `)`
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return err
			}
			if _, err := tx.Exec(insert, vals...); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return tx.Commit()
}

func tableExists(db sqlQuerier, table string) bool {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name)
	return err == nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func safePathPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unnamed"
	}
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	s = strings.ReplaceAll(s, "..", "_")
	return fmt.Sprintf("%s", s)
}
