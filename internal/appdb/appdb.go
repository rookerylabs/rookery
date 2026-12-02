// Package appdb owns Rookery's local SQLite database schema.
package appdb

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const CurrentSchema = 9

// Open opens rookery.db and applies all schema migrations.
func Open(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Pre-create with 0600 so the file is never world-readable even briefly.
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600); err != nil {
		return nil, err
	} else {
		_ = f.Close()
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// GetOrCreateServerSecret returns a persistent 32-byte random secret stored in
// rookery.db under the given name, creating it on first use.
func GetOrCreateServerSecret(db *sql.DB, name string) ([]byte, error) {
	var raw string
	err := db.QueryRow(`SELECT value_hex FROM server_secrets WHERE name = ?`, name).Scan(&raw)
	if err == nil {
		b, decErr := hex.DecodeString(raw)
		if decErr == nil && len(b) >= 32 {
			return b, nil
		}
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	_, err = db.Exec(`INSERT INTO server_secrets(name, value_hex) VALUES (?, ?)
ON CONFLICT(name) DO NOTHING`, name, hex.EncodeToString(buf))
	if err != nil {
		return nil, err
	}
	if err := db.QueryRow(`SELECT value_hex FROM server_secrets WHERE name = ?`, name).Scan(&raw); err != nil {
		return nil, err
	}
	return hex.DecodeString(raw)
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
		return err
	}
	version := 0
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return err
	}
	for version < CurrentSchema {
		next := version + 1
		if err := applyMigration(db, next); err != nil {
			return fmt.Errorf("migration %d: %w", next, err)
		}
		version = next
	}
	return nil
}

func applyMigration(db *sql.DB, version int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch version {
	case 1:
		if _, err := tx.Exec(`CREATE TABLE users (
	username TEXT PRIMARY KEY,
	email TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL CHECK (role IN ('admin', 'viewer')),
	salt TEXT NOT NULL,
	hash TEXT NOT NULL,
	must_change_password INTEGER NOT NULL DEFAULT 0,
	must_set_email INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE UNIQUE INDEX users_email_unique ON users(lower(email)) WHERE email <> ''`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE settings (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'db',
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE setting_overrides (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	source TEXT NOT NULL,
	locked INTEGER NOT NULL DEFAULT 1,
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	case 2:
		if _, err := tx.Exec(`CREATE TABLE node_metadata (
	node_id TEXT PRIMARY KEY,
	labels_json TEXT NOT NULL DEFAULT '[]',
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	case 3:
		if _, err := tx.Exec(`CREATE TABLE audit_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '',
	detail_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX audit_events_created_at_idx ON audit_events(created_at DESC, id DESC)`); err != nil {
			return err
		}
	case 4:
		if _, err := tx.Exec(`CREATE TABLE policy_waivers (
	key TEXT PRIMARY KEY,
	reason TEXT NOT NULL DEFAULT '',
	created_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	case 5:
		if _, err := tx.Exec(`CREATE TABLE sessions (
	id_hash TEXT PRIMARY KEY,
	username TEXT NOT NULL,
	role TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX sessions_username_idx ON sessions(username)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX sessions_expires_at_idx ON sessions(expires_at)`); err != nil {
			return err
		}
	case 6:
		if _, err := tx.Exec(`CREATE TABLE api_tokens (
	id_hash TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	role TEXT NOT NULL CHECK (role IN ('admin', 'viewer')),
	expires_at TEXT NOT NULL DEFAULT '',
	last_used_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	case 7:
		for _, stmt := range []string{
			`ALTER TABLE node_metadata ADD COLUMN color TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE node_metadata ADD COLUMN display_name TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
	case 8:
		if _, err := tx.Exec(`CREATE TABLE server_secrets (
	name TEXT PRIMARY KEY,
	value_hex TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	case 9:
		if _, err := tx.Exec(`ALTER TABLE api_tokens ADD COLUMN nodes_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE user_totp (
	username TEXT PRIMARY KEY,
	secret_b32 TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	enabled_at TEXT NOT NULL DEFAULT ''
)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE agent_nodes (
	alias TEXT PRIMARY KEY,
	url TEXT NOT NULL,
	token TEXT NOT NULL DEFAULT '',
	ca_pem TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown schema version %d", version)
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, version); err != nil {
		return err
	}
	return tx.Commit()
}
