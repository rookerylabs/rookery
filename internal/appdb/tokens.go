package appdb

import (
	"database/sql"
	"encoding/json"
	"time"
)

type APIToken struct {
	IDHash     string   `json:"-"`
	Name       string   `json:"name"`
	Role       string   `json:"role"`
	Nodes      []string `json:"nodes,omitempty"`
	ExpiresAt  string   `json:"expiresAt,omitempty"`
	LastUsedAt string   `json:"lastUsedAt,omitempty"`
	CreatedAt  string   `json:"createdAt,omitempty"`
}

func PutAPIToken(db *sql.DB, hash, name, role string, expiresAt time.Time, nodes ...[]string) error {
	exp := ""
	if !expiresAt.IsZero() {
		exp = expiresAt.UTC().Format(time.RFC3339Nano)
	}
	var nodeList []string
	if len(nodes) > 0 && len(nodes[0]) > 0 {
		nodeList = nodes[0]
	} else {
		nodeList = []string{}
	}
	rawNodes, err := json.Marshal(nodeList)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO api_tokens(id_hash, name, role, expires_at, nodes_json) VALUES (?, ?, ?, ?, ?)`, hash, name, role, exp, string(rawNodes))
	return err
}

func decodeNodesJSON(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
}

func GetAPIToken(db *sql.DB, hash string) (APIToken, bool, error) {
	var tok APIToken
	var nodesJSON string
	err := db.QueryRow(`SELECT id_hash, name, role, expires_at, last_used_at, created_at, nodes_json FROM api_tokens WHERE id_hash = ?`, hash).
		Scan(&tok.IDHash, &tok.Name, &tok.Role, &tok.ExpiresAt, &tok.LastUsedAt, &tok.CreatedAt, &nodesJSON)
	if err == sql.ErrNoRows {
		return APIToken{}, false, nil
	}
	tok.Nodes = decodeNodesJSON(nodesJSON)
	return tok, err == nil, err
}

func TouchAPIToken(db *sql.DB, hash string) error {
	_, err := db.Exec(`UPDATE api_tokens SET last_used_at = CURRENT_TIMESTAMP WHERE id_hash = ?`, hash)
	return err
}

func ListAPITokens(db *sql.DB) ([]APIToken, error) {
	rows, err := db.Query(`SELECT id_hash, name, role, expires_at, last_used_at, created_at, nodes_json FROM api_tokens ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var tok APIToken
		var nodesJSON string
		if err := rows.Scan(&tok.IDHash, &tok.Name, &tok.Role, &tok.ExpiresAt, &tok.LastUsedAt, &tok.CreatedAt, &nodesJSON); err != nil {
			return nil, err
		}
		tok.Nodes = decodeNodesJSON(nodesJSON)
		out = append(out, tok)
	}
	return out, rows.Err()
}

func DeleteAPIToken(db *sql.DB, name string) error {
	_, err := db.Exec(`DELETE FROM api_tokens WHERE name = ?`, name)
	return err
}
