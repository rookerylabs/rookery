package appdb

import "database/sql"

type UserTOTP struct {
	Username  string
	SecretB32 string
	Enabled   bool
	CreatedAt string
	EnabledAt string
}

func GetUserTOTP(db *sql.DB, username string) (UserTOTP, bool, error) {
	var row UserTOTP
	var enabled int
	err := db.QueryRow(`SELECT username, secret_b32, enabled, created_at, enabled_at FROM user_totp WHERE username = ?`, username).
		Scan(&row.Username, &row.SecretB32, &enabled, &row.CreatedAt, &row.EnabledAt)
	if err == sql.ErrNoRows {
		return UserTOTP{}, false, nil
	}
	row.Enabled = enabled != 0
	return row, err == nil, err
}

func PutUserTOTP(db *sql.DB, username, secretB32 string, enabled bool) error {
	en := 0
	enabledAtExpr := "''"
	if enabled {
		en = 1
		enabledAtExpr = "CURRENT_TIMESTAMP"
	}
	_, err := db.Exec(`INSERT INTO user_totp(username, secret_b32, enabled, enabled_at) VALUES (?, ?, ?, `+enabledAtExpr+`)
ON CONFLICT(username) DO UPDATE SET secret_b32 = excluded.secret_b32, enabled = excluded.enabled, enabled_at = `+enabledAtExpr,
		username, secretB32, en)
	return err
}

func EnableUserTOTP(db *sql.DB, username string) error {
	_, err := db.Exec(`UPDATE user_totp SET enabled = 1, enabled_at = CURRENT_TIMESTAMP WHERE username = ?`, username)
	return err
}

func DeleteUserTOTP(db *sql.DB, username string) error {
	_, err := db.Exec(`DELETE FROM user_totp WHERE username = ?`, username)
	return err
}

// AgentNode is a runtime-configured rookery-agent persisted in rookery.db.
type AgentNode struct {
	Alias     string `json:"alias"`
	URL       string `json:"url"`
	Token     string `json:"-"`
	CAPEM     string `json:"-"`
	HasToken  bool   `json:"hasToken"`
	HasCA     bool   `json:"hasCa"`
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

func ListAgentNodes(db *sql.DB) ([]AgentNode, error) {
	rows, err := db.Query(`SELECT alias, url, token, ca_pem, created_at, updated_at FROM agent_nodes ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentNode
	for rows.Next() {
		var n AgentNode
		if err := rows.Scan(&n.Alias, &n.URL, &n.Token, &n.CAPEM, &n.CreatedAt, &n.UpdatedAt); err != nil {
			return nil, err
		}
		n.HasToken = n.Token != ""
		n.HasCA = n.CAPEM != ""
		out = append(out, n)
	}
	return out, rows.Err()
}

func PutAgentNode(db *sql.DB, alias, url, token, caPEM string) error {
	_, err := db.Exec(`INSERT INTO agent_nodes(alias, url, token, ca_pem, updated_at) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(alias) DO UPDATE SET url = excluded.url, token = excluded.token, ca_pem = excluded.ca_pem, updated_at = CURRENT_TIMESTAMP`,
		alias, url, token, caPEM)
	return err
}

func DeleteAgentNode(db *sql.DB, alias string) error {
	_, err := db.Exec(`DELETE FROM agent_nodes WHERE alias = ?`, alias)
	return err
}
