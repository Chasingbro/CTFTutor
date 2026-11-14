package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

type MCPGrant struct {
	ID          int64
	Name        string
	TokenSHA256 string
	OwnerID     int64
	Scopes      []string
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
}

func (d *DB) CreateMCPGrant(name, tokenSHA string, ownerID int64, scopes []string, expiresAt *time.Time) (int64, error) {
	scopeText := strings.Join(scopes, ",")
	var id int64
	err := d.QueryRow(`INSERT INTO mcp_grants(name, token_sha256, owner_id, scopes, expires_at)
		VALUES ($1,$2,$3,string_to_array(NULLIF($4,''),','),$5) RETURNING id`,
		name, tokenSHA, ownerID, scopeText, expiresAt).Scan(&id)
	return id, err
}

func (d *DB) ListMCPGrants() ([]MCPGrant, error) {
	rows, err := d.Query(`SELECT id,name,token_sha256,owner_id,array_to_string(scopes,','),expires_at,revoked_at
		FROM mcp_grants ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPGrant{}
	for rows.Next() {
		var g MCPGrant
		var scopeCSV string
		if err := rows.Scan(&g.ID, &g.Name, &g.TokenSHA256, &g.OwnerID, &scopeCSV, &g.ExpiresAt, &g.RevokedAt); err != nil {
			return nil, err
		}
		if scopeCSV != "" {
			g.Scopes = strings.Split(scopeCSV, ",")
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (d *DB) GrantByTokenHash(hash string) (MCPGrant, error) {
	var g MCPGrant
	var scopeCSV string
	err := d.QueryRow(`SELECT id,name,token_sha256,owner_id,array_to_string(scopes,','),expires_at,revoked_at
		FROM mcp_grants WHERE token_sha256=$1`, hash).
		Scan(&g.ID, &g.Name, &g.TokenSHA256, &g.OwnerID, &scopeCSV, &g.ExpiresAt, &g.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	if scopeCSV != "" {
		g.Scopes = strings.Split(scopeCSV, ",")
	}
	return g, err
}

func (d *DB) RevokeMCPGrant(id int64) (bool, error) {
	res, err := d.Exec(`UPDATE mcp_grants SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (d *DB) TouchMCPGrant(id int64) {
	_, _ = d.Exec(`UPDATE mcp_grants SET last_used_at=now() WHERE id=$1`, id)
}

func (d *DB) RecordGrantCall(grantID int64, tool, argsSHA string, ok bool, errCode string, elapsedMs int) {
	status := "error"
	if ok {
		status = "ok"
	}
	_, _ = d.Exec(`INSERT INTO mcp_grant_calls(grant_id, tool, args_sha256, status, error_code, elapsed_ms)
		VALUES ($1,$2,$3,$4,$5,$6)`, grantID, tool, argsSHA, status, errCode, elapsedMs)
}
