package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// AgentConnection 是 agent_connections 的一行；凭据与可注入环境永不序列化。
type AgentConnection struct {
	ID              int64      `json:"id"`
	Label           string     `json:"label"`
	AdapterKind     string     `json:"adapter_kind"`
	BaseURL         string     `json:"base_url"`
	Model           string     `json:"model"`
	CredentialEnc   string     `json:"-"`
	CredentialRef   string     `json:"-"`
	CredentialHint  string     `json:"-"`
	IsLocalEndpoint bool       `json:"is_local_endpoint"`
	Template        []byte     `json:"-"`
	Command         string     `json:"command"`
	Workdir         string     `json:"workdir"`
	EnvJSON         string     `json:"-"`
	TimeoutMs       int        `json:"timeout_ms"`
	BypassPerms     bool       `json:"bypass_perms"`
	MCPTokenEnc     string     `json:"-"`
	Status          string     `json:"status"`
	LastErrorCode   string     `json:"last_error_code"`
	LastCheckAt     *time.Time `json:"last_check_at"`
	CreatedAt       time.Time  `json:"created_at"`
	CreatedBy       int64      `json:"created_by"`
	// 执行位置与配置来源（计划 KTD3）；存量行是 server_local + client。
	ExecutionLocation  string `json:"execution_location"`
	ConnectorID        *int64 `json:"connector_id"`
	DiscoveredClientID *int64 `json:"discovered_client_id"`
	ConfigSource       string `json:"config_source"`
	LLMProfileID       *int64 `json:"llm_profile_id"`
	// 归属与连接级授权（计划 U4/U6 平台侧）：owner_id 决定 windows 连接对谁可见，
	// authorization_status 只有 pending/authorized/revoked；Authorized 是给前端的派生布尔。
	OwnerID             *int64     `json:"owner_id"`
	AuthorizationStatus string     `json:"authorization_status"`
	Authorized          bool       `json:"authorized"`
	AuthorizedAt        *time.Time `json:"authorized_at"`
	AuthorizedBy        *int64     `json:"authorized_by"`
}

// 连接级授权状态。server_local 行一律 authorized（存量语义不变）。
const (
	ConnectionAuthPending    = "pending"
	ConnectionAuthAuthorized = "authorized"
	ConnectionAuthRevoked    = "revoked"
)

// IsIsolatedExecutionLocation 报告执行位置是否由隔离执行器承载（container/linux_vm）。
// 这两个位置与 windows_connector 一样绑定他人可执行的环境，不能按 server_local 共享。
func IsIsolatedExecutionLocation(loc string) bool {
	return loc == "container" || loc == "linux_vm"
}

// AgentConnectionVisibleTo 判断连接是否对该用户可见/可操作。
// server_local 保持旧可见性（owner 角色内共享），windows_connector 与隔离执行位置
// 只对 owner_id 可见；调用方对不可见一律回 404，不用 403 暴露他人连接的存在。
func AgentConnectionVisibleTo(c AgentConnection, viewerID int64) bool {
	if c.ExecutionLocation != "windows_connector" && !IsIsolatedExecutionLocation(c.ExecutionLocation) {
		return true
	}
	return c.OwnerID != nil && viewerID > 0 && *c.OwnerID == viewerID
}

type AgentConnectionRow struct {
	ID              int64  `json:"id"`
	Label           string `json:"label"`
	AdapterKind     string `json:"adapter_kind"`
	BaseURL         string `json:"base_url"`
	Model           string `json:"model"`
	CredentialHint  string `json:"credential_hint"`
	IsLocalEndpoint bool   `json:"is_local_endpoint"`
	Command         string `json:"command"`
	Workdir         string `json:"workdir"`
	TimeoutMs       int    `json:"timeout_ms"`
	BypassPerms     bool   `json:"bypass_perms"`
	Status          string `json:"status"`
	LastErrorCode   string `json:"last_error_code"`

	ExecutionLocation  string `json:"execution_location"`
	ConnectorID        *int64 `json:"connector_id"`
	DiscoveredClientID *int64 `json:"discovered_client_id"`
	ConfigSource       string `json:"config_source"`
	LLMProfileID       *int64 `json:"llm_profile_id"`

	OwnerID             *int64     `json:"owner_id"`
	AuthorizationStatus string     `json:"authorization_status"`
	Authorized          bool       `json:"authorized"`
	AuthorizedAt        *time.Time `json:"authorized_at"`
}

// AgentConnUpsert 是连接的创建/更新载荷；CLI 型只需 Label/AdapterKind/Command。
// TimeoutMs/BypassPerms 用指针区分「未传」（nil=保留/取默认）与显式零值。
// Windows 连接（U3 起）用 ConnectorID/DiscoveredClientID/ConfigSource/LLMProfileID
// 显式标注执行位置；留空即旧语义 server_local + client。
type AgentConnUpsert struct {
	Label              string
	AdapterKind        string
	BaseURL            string
	Model              string
	CredentialEnc      string
	CredentialRef      string
	CredentialHint     string
	IsLocalEndpoint    bool
	Template           string
	Command            string
	Workdir            string
	EnvJSON            string
	TimeoutMs          *int
	BypassPerms        *bool
	CreatedBy          int64
	ExecutionLocation  string
	ConnectorID        *int64
	DiscoveredClientID *int64
	ConfigSource       string
	LLMProfileID       *int64
	// AuthorizationStatus 留空即 authorized（server_local/旧路径语义）；只有 Windows
	// 快速添加写 pending，之后必须由 owner 显式确认。
	AuthorizationStatus string
}

func (d *DB) CreateAgentConnection(u AgentConnUpsert) (int64, error) {
	if u.Template == "" {
		u.Template = "{}"
	}
	if u.EnvJSON == "" {
		u.EnvJSON = "{}"
	}
	timeoutMs := 0
	if u.TimeoutMs != nil {
		timeoutMs = *u.TimeoutMs
	}
	// 设计默认 true（headless claude 不跳权限会卡在交互确认）。
	bypassPerms := true
	if u.BypassPerms != nil {
		bypassPerms = *u.BypassPerms
	}
	var id int64
	err := d.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, base_url, model, credential_enc, credential_ref, credential_hint,
			is_local_endpoint, template, command, workdir, env_json, timeout_ms, bypass_perms, created_by,
			execution_location, connector_id, discovered_client_id, config_source, llm_profile_id, owner_id,
			authorization_status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,NULLIF($15,0),
			COALESCE(NULLIF($16,''),'server_local'),$17,$18,COALESCE(NULLIF($19,''),'client'),$20,
			NULLIF($15,0),COALESCE(NULLIF($21,''),'authorized')) RETURNING id`,
		u.Label, u.AdapterKind, u.BaseURL, u.Model, u.CredentialEnc, u.CredentialRef, u.CredentialHint,
		u.IsLocalEndpoint, u.Template, u.Command, u.Workdir, u.EnvJSON, timeoutMs, bypassPerms, u.CreatedBy,
		u.ExecutionLocation, u.ConnectorID, u.DiscoveredClientID, u.ConfigSource, u.LLMProfileID,
		u.AuthorizationStatus).Scan(&id)
	return id, err
}

const agentConnectionCols = `id,label,adapter_kind,base_url,model,credential_enc,credential_ref,credential_hint,
	is_local_endpoint,template,command,workdir,env_json,timeout_ms,bypass_perms,mcp_token_enc,
	status,last_error_code,last_check_at,created_at,COALESCE(created_by,0),
	execution_location,connector_id,discovered_client_id,config_source,llm_profile_id,
	owner_id,authorization_status,authorized_at,authorized_by`

func scanAgentConnection(sc interface{ Scan(...any) error }) (AgentConnection, error) {
	var c AgentConnection
	err := sc.Scan(&c.ID, &c.Label, &c.AdapterKind, &c.BaseURL, &c.Model, &c.CredentialEnc, &c.CredentialRef, &c.CredentialHint,
		&c.IsLocalEndpoint, &c.Template, &c.Command, &c.Workdir, &c.EnvJSON, &c.TimeoutMs, &c.BypassPerms, &c.MCPTokenEnc,
		&c.Status, &c.LastErrorCode, &c.LastCheckAt, &c.CreatedAt, &c.CreatedBy,
		&c.ExecutionLocation, &c.ConnectorID, &c.DiscoveredClientID, &c.ConfigSource, &c.LLMProfileID,
		&c.OwnerID, &c.AuthorizationStatus, &c.AuthorizedAt, &c.AuthorizedBy)
	c.Authorized = c.AuthorizationStatus == ConnectionAuthAuthorized
	return c, err
}

func (d *DB) AgentConnectionByID(id int64) (AgentConnection, error) {
	return scanAgentConnection(d.QueryRow(`SELECT `+agentConnectionCols+` FROM agent_connections WHERE id=$1`, id))
}

// SetAgentConnectionBinding 是执行位置与配置来源的唯一写入点：绑定/解绑连接器、
// 发现项与 LLM profile 都走这里，避免通用 UpdateAgentConnection 覆盖语义。
// configSource='llm_profile' 时 profileID 必须非空，反向必须为空（DB 约束兜底）。
func (d *DB) SetAgentConnectionBinding(id int64, executionLocation string, connectorID, discoveredClientID, profileID *int64, configSource string) error {
	if executionLocation == "" {
		executionLocation = "server_local"
	}
	if configSource == "" {
		configSource = "client"
	}
	if configSource != "llm_profile" {
		profileID = nil
	}
	_, err := d.Exec(`UPDATE agent_connections
		SET execution_location=$2, connector_id=$3, discovered_client_id=$4, config_source=$5, llm_profile_id=$6
		WHERE id=$1`, id, executionLocation, connectorID, discoveredClientID, configSource, profileID)
	return err
}

// AgentConnectionCount 供 platformBox 判断 master.key 是否可以新建
// （agenthub 与 CTF2 账号共用同一主密钥）。只统计真有凭据的行——
// CLI 型/seed 行没有密文，不能触发「密钥丢失」的灾难分支。
func (d *DB) AgentConnectionCount() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM agent_connections
		WHERE credential_enc <> '' OR credential_ref <> ''`).Scan(&n)
	return n, err
}

// ListAgentConnections 列连接；windows_connector 行只返回 owner_id=viewerID 的，
// server_local 行保持旧可见性（owner 角色内共享）。viewerID 必须是已鉴权用户，
// 传 0 只会隐藏所有 Windows 行（失败即收紧，不退化成「全可见」）。
func (d *DB) ListAgentConnections(viewerID int64) ([]AgentConnectionRow, error) {
	rows, err := d.Query(`SELECT id,label,adapter_kind,base_url,model,credential_hint,is_local_endpoint,
		command,workdir,timeout_ms,bypass_perms,status,last_error_code,
		execution_location,connector_id,discovered_client_id,config_source,llm_profile_id,
		owner_id,authorization_status,authorized_at
		FROM agent_connections
		WHERE execution_location <> 'windows_connector' OR owner_id = $1
		ORDER BY id`, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentConnectionRow{}
	for rows.Next() {
		var r AgentConnectionRow
		if err := rows.Scan(&r.ID, &r.Label, &r.AdapterKind, &r.BaseURL, &r.Model, &r.CredentialHint, &r.IsLocalEndpoint,
			&r.Command, &r.Workdir, &r.TimeoutMs, &r.BypassPerms, &r.Status, &r.LastErrorCode,
			&r.ExecutionLocation, &r.ConnectorID, &r.DiscoveredClientID, &r.ConfigSource, &r.LLMProfileID,
			&r.OwnerID, &r.AuthorizationStatus, &r.AuthorizedAt); err != nil {
			return nil, err
		}
		r.Authorized = r.AuthorizationStatus == ConnectionAuthAuthorized
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateAgentConnection 覆盖字段；enc/ref/hint/template/command/workdir/env_json
// 为空串时保留旧值（由调用方先读旧行合并）。timeout_ms 与 bypass_perms 由调用方
// 显式取值（API 层用指针区分「未传」与「显式 false」）。
func (d *DB) UpdateAgentConnection(id int64, u AgentConnUpsert) error {
	enc, ref, hint, template := u.CredentialEnc, u.CredentialRef, u.CredentialHint, u.Template
	command, workdir, envJSON := u.Command, u.Workdir, u.EnvJSON
	if enc == "" || ref == "" || hint == "" || template == "" || command == "" || workdir == "" || envJSON == "" {
		old, err := d.AgentConnectionByID(id)
		if err != nil {
			return err
		}
		if enc == "" {
			enc = old.CredentialEnc
		}
		if ref == "" {
			ref = old.CredentialRef
		}
		if hint == "" {
			hint = old.CredentialHint
		}
		if template == "" {
			template = string(old.Template)
		}
		if command == "" {
			command = old.Command
		}
		if workdir == "" {
			workdir = old.Workdir
		}
		if envJSON == "" {
			envJSON = old.EnvJSON
		}
	}
	if template == "" {
		template = "{}"
	}
	if envJSON == "" {
		envJSON = "{}"
	}
	_, err := d.Exec(`UPDATE agent_connections SET label=$2, adapter_kind=$3, base_url=$4, model=$5,
		credential_enc=$6, credential_ref=$7, credential_hint=$8, is_local_endpoint=$9, template=$10,
		command=$11, workdir=$12, env_json=$13,
		timeout_ms=COALESCE($14, timeout_ms), bypass_perms=COALESCE($15, bypass_perms) WHERE id=$1`,
		id, u.Label, u.AdapterKind, u.BaseURL, u.Model, enc, ref, hint, u.IsLocalEndpoint, template,
		command, workdir, envJSON, u.TimeoutMs, u.BypassPerms)
	return err
}

func (d *DB) SetAgentConnectionCheck(id int64, status, errCode string) error {
	_, err := d.Exec(`UPDATE agent_connections SET status=$2, last_error_code=$3, last_check_at=now() WHERE id=$1`,
		id, status, errCode)
	return err
}

func (d *DB) SetAgentConnectionStatus(id int64, status string) error {
	_, err := d.Exec(`UPDATE agent_connections SET status=$2 WHERE id=$1`, id, status)
	return err
}

var ErrAgentConnectionNotFound = errors.New("连接不存在")

// FindWindowsAgentConnection 按 (连接器, 发现项, owner) 找已存在的 Windows 连接。
// 快速添加用它做幂等：同一发现项重复提交返回同一行，不会按 label 冲突失败。
func (d *DB) FindWindowsAgentConnection(connectorID, discoveredClientID, ownerID int64) (AgentConnection, bool, error) {
	c, err := scanAgentConnection(d.QueryRow(`SELECT `+agentConnectionCols+`
		FROM agent_connections
		WHERE execution_location='windows_connector' AND connector_id=$1
		  AND discovered_client_id=$2 AND owner_id=$3
		ORDER BY id LIMIT 1`, connectorID, discoveredClientID, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentConnection{}, false, nil
	}
	if err != nil {
		return AgentConnection{}, false, err
	}
	return c, true, nil
}

// AuthorizeAgentConnection 把 owner 的待授权 Windows 连接置为 authorized 并记录
// authorized_by/at。重复确认幂等：已授权时原样返回已有行，不重写时间戳。
// 跨 owner、非 Windows 连接、不存在的 id 一律返回 ErrAgentConnectionNotFound（404 语义）。
func (d *DB) AuthorizeAgentConnection(id, ownerID int64) (AgentConnection, bool, error) {
	updated, err := scanAgentConnection(d.QueryRow(`UPDATE agent_connections
		SET authorization_status='authorized', authorized_at=now(), authorized_by=$2
		WHERE id=$1 AND owner_id=$2 AND execution_location='windows_connector'
		  AND authorization_status='pending'
		RETURNING `+agentConnectionCols, id, ownerID))
	switch {
	case err == nil:
		updated.Authorized = true
		return updated, true, nil
	case !errors.Is(err, sql.ErrNoRows):
		return AgentConnection{}, false, err
	}
	cur, curErr := d.AgentConnectionByID(id)
	if curErr != nil || !AgentConnectionVisibleTo(cur, ownerID) {
		return AgentConnection{}, false, ErrAgentConnectionNotFound
	}
	return cur, false, nil
}

func (d *DB) InsertAgentConnectionRun(connID int64, operation string, httpStatus int, errorCode string, retryable bool, retryAfterMs, elapsedMs int) error {
	_, err := d.Exec(`INSERT INTO agent_connection_runs(connection_id, operation, http_status, error_code, retryable, retry_after_ms, elapsed_ms)
		VALUES (NULLIF($1,0),$2,$3,$4,$5,$6,$7)`, connID, operation, httpStatus, errorCode, retryable, retryAfterMs, elapsedMs)
	return err
}

// ---------- 会话与回合 ----------

type AgentSession struct {
	ID            int64     `json:"id"`
	ConnectionID  int64     `json:"connection_id"`
	TaskID        *int64    `json:"task_id"`
	Kind          string    `json:"kind"`
	Title         string    `json:"title"`
	ExternalKey   string    `json:"external_key"`
	Status        string    `json:"status"`
	FlagCandidate string    `json:"-"`
	FlagProbeID   *int64    `json:"-"`
	CreatedBy     int64     `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	// 运行租约：owner+epoch 标识当前执行权，用于守卫终态/回合/证据写入。
	RuntimeKind     string     `json:"runtime_kind"`
	NativeSessionID string     `json:"native_session_id"`
	ExecutionOwner  string     `json:"-"`
	LeaseEpoch      int64      `json:"-"`
	LeaseExpiresAt  *time.Time `json:"lease_expires_at"`
	TerminalReason  string     `json:"terminal_reason"`
}

type AgentSessionRow struct {
	ID             int64     `json:"id"`
	ConnectionID   int64     `json:"connection_id"`
	TaskID         *int64    `json:"task_id"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title"`
	Status         string    `json:"status"`
	FlagMatched    bool      `json:"flag_matched"`
	LastActivityAt time.Time `json:"last_activity_at"`
	CreatedAt      time.Time `json:"created_at"`
}

func (d *DB) CreateAgentSession(connID int64, taskID int64, kind, title, externalKey string, createdBy int64) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO agent_sessions(connection_id, task_id, kind, title, external_key, created_by)
		VALUES ($1,NULLIF($2,0),$3,$4,$5,NULLIF($6,0)) RETURNING id`,
		connID, taskID, kind, title, externalKey, createdBy).Scan(&id)
	return id, err
}

func (d *DB) AgentSessionByID(id int64) (AgentSession, error) {
	var s AgentSession
	err := d.QueryRow(`SELECT id,connection_id,task_id,kind,title,external_key,status,flag_candidate,flag_probe_id,
		COALESCE(created_by,0),created_at,updated_at,runtime_kind,native_session_id,
		execution_owner,lease_epoch,lease_expires_at,terminal_reason
		FROM agent_sessions WHERE id=$1`, id).
		Scan(&s.ID, &s.ConnectionID, &s.TaskID, &s.Kind, &s.Title, &s.ExternalKey, &s.Status,
			&s.FlagCandidate, &s.FlagProbeID, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt,
			&s.RuntimeKind, &s.NativeSessionID, &s.ExecutionOwner, &s.LeaseEpoch, &s.LeaseExpiresAt, &s.TerminalReason)
	return s, err
}

// ListAgentSessionsByConnection / ByTask 列会话；flag_matched 取自
// flag_probe_id 是否已裁决（探针通过时写入）。
func (d *DB) ListAgentSessionsByConnection(connID int64) ([]AgentSessionRow, error) {
	return d.scanSessionRows(`SELECT id,connection_id,task_id,kind,title,status,
		COALESCE(flag_probe_id,0) > 0, updated_at, created_at
		FROM agent_sessions WHERE connection_id=$1 ORDER BY updated_at DESC`, connID)
}

func (d *DB) ListAgentSessionsByTask(taskID int64) ([]AgentSessionRow, error) {
	return d.scanSessionRows(`SELECT id,connection_id,task_id,kind,title,status,
		COALESCE(flag_probe_id,0) > 0, updated_at, created_at
		FROM agent_sessions WHERE task_id=$1 ORDER BY updated_at DESC`, taskID)
}

func (d *DB) scanSessionRows(query string, arg int64) ([]AgentSessionRow, error) {
	rows, err := d.Query(query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentSessionRow{}
	for rows.Next() {
		var r AgentSessionRow
		if err := rows.Scan(&r.ID, &r.ConnectionID, &r.TaskID, &r.Kind, &r.Title, &r.Status,
			&r.FlagMatched, &r.LastActivityAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetAgentSessionStatus 更新状态；externalKey 非空时一并落库。
func (d *DB) SetAgentSessionStatus(id int64, status, externalKey string) error {
	if externalKey == "" {
		_, err := d.Exec(`UPDATE agent_sessions SET status=$2 WHERE id=$1`, id, status)
		return err
	}
	_, err := d.Exec(`UPDATE agent_sessions SET status=$2, external_key=$3 WHERE id=$1`, id, status, externalKey)
	return err
}

// SetAgentSessionFlagMatch 在 flag_match 探针通过后写入候选与探针结果 id。
// 候选明文只在本地 DB；API 层不回显。
func (d *DB) SetAgentSessionFlagMatch(sess AgentSession, candidate string, probeResultID int64) (bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if sess.TaskID == nil { return false, nil }
	var taskID int64
	if err = tx.QueryRow(`SELECT id FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, *sess.TaskID).Scan(&taskID); err != nil {
		if errors.Is(err, sql.ErrNoRows) { return false, nil }
		return false, err
	}
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock($1)`, sess.ID); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE agent_sessions s SET flag_candidate=$2, flag_probe_id=$3, status='done'
		WHERE s.id=$1 AND s.status IN ('open','awaiting_reply')
		AND s.execution_owner=$4 AND s.lease_epoch=$5
		AND (s.execution_owner='' OR s.lease_expires_at>clock_timestamp())
		AND NOT EXISTS (SELECT 1 FROM executor_run_starts x WHERE x.session_id=s.id AND x.epoch=s.lease_epoch
		 AND (x.status IN ('stopping','stopped','failed','revoked') OR x.stop_final_status<>''))
		AND NOT EXISTS (SELECT 1 FROM agent_connector_commands c WHERE c.kind='cancel_run'
		 AND c.payload->>'session_id'=s.id::text AND c.payload->>'epoch'=s.lease_epoch::text
		 AND c.connector_id=CASE WHEN s.execution_owner LIKE 'connector:%' THEN split_part(s.execution_owner,':',2)::bigint ELSE NULL END)
		AND EXISTS (SELECT 1 FROM probe_results p WHERE p.id=$3 AND p.task_id=s.task_id AND p.pass)`,
		sess.ID, candidate, probeResultID, sess.ExecutionOwner, sess.LeaseEpoch)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		if _, err = tx.Exec(`UPDATE tasks SET challenge_card=jsonb_set(COALESCE(challenge_card,'{}'::jsonb),'{verified_flag}',to_jsonb($2::text))
			WHERE id=(SELECT task_id FROM agent_sessions WHERE id=$1)`, sess.ID, candidate); err != nil {
			return false, err
		}
	}
	return n == 1, tx.Commit()
}

// CountActiveAgentSessionsPerConnection 供会话数限额（设计稿 §12）。
func (d *DB) CountActiveAgentSessionsPerConnection(connID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM agent_sessions WHERE connection_id=$1 AND status IN ('open','awaiting_reply')`, connID).Scan(&n)
	return n, err
}

type AgentTurn struct {
	ID         int64           `json:"id"`
	SessionID  int64           `json:"session_id"`
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	ToolEvents json.RawMessage `json:"tool_events"`
	ElapsedMs  int             `json:"elapsed_ms"`
	CreatedAt  time.Time       `json:"created_at"`
}

func (d *DB) InsertAgentTurn(sessionID int64, role, content string, toolEvents []byte, elapsedMs int) (int64, error) {
	if len(toolEvents) == 0 {
		toolEvents = []byte("[]")
	}
	var id int64
	err := d.QueryRow(`INSERT INTO agent_session_turns(session_id, role, content, tool_events, elapsed_ms)
		VALUES ($1,$2,$3,$4,$5) RETURNING id`, sessionID, role, content, toolEvents, elapsedMs).Scan(&id)
	return id, err
}

// ListAgentTurns 按 id 升序拉回合；sinceID > 0 时只取增量。
func (d *DB) ListAgentTurns(sessionID int64, sinceID int64, limit int) ([]AgentTurn, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := d.Query(`SELECT id,session_id,role,content,tool_events,elapsed_ms,created_at
		FROM agent_session_turns WHERE session_id=$1 AND id > $2 ORDER BY id LIMIT $3`,
		sessionID, sinceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentTurn{}
	for rows.Next() {
		var t AgentTurn
		if err := rows.Scan(&t.ID, &t.SessionID, &t.Role, &t.Content, &t.ToolEvents, &t.ElapsedMs, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListAgentTurnsBefore 按 id 倒序取 beforeID 之前的一页（beforeID=0 表示最新一页），
// 返回升序结果与是否还有更早的回合。用于长历史的游标分页。
func (d *DB) ListAgentTurnsBefore(sessionID, beforeID int64, limit int) ([]AgentTurn, bool, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := d.Query(`SELECT id,session_id,role,content,tool_events,elapsed_ms,created_at
		FROM agent_session_turns
		WHERE session_id=$1 AND ($2 = 0 OR id < $2)
		ORDER BY id DESC LIMIT $3`, sessionID, beforeID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []AgentTurn{}
	for rows.Next() {
		var t AgentTurn
		if err := rows.Scan(&t.ID, &t.SessionID, &t.Role, &t.Content, &t.ToolEvents, &t.ElapsedMs, &t.CreatedAt); err != nil {
			return nil, false, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, hasMore, nil
}

// AgentSessionChatHistory 取 user/assistant 文本回合，重建 adapter 历史。
func (d *DB) AgentSessionChatHistory(sessionID int64) ([]AgentTurn, error) {
	turns, err := d.ListAgentTurns(sessionID, 0, 500)
	if err != nil {
		return nil, err
	}
	out := make([]AgentTurn, 0, len(turns))
	for _, t := range turns {
		if t.Role == "user" || t.Role == "assistant" {
			out = append(out, t)
		}
	}
	return out, nil
}

// MarkCLISessionsInterrupted 在服务启动时把崩溃实例遗留的 cli 会话处置为
// interrupted（进程已随旧服务退出，不再有回收者）。
//
// 多实例可能共享同一个 PG：只按「cli + 活跃」清扫会误杀另一实例正在跑的题。
// 这里加 12 小时未更新的门槛——代价是崩溃实例的会话最多在 UI 上多显示 12 小时
// 「进行中」，换来不打断别的实例正在解的题。
func (d *DB) MarkCLISessionsInterrupted() error {
	_, err := d.Exec(`UPDATE agent_sessions SET status='interrupted'
		WHERE kind='cli' AND status IN ('open','awaiting_reply')
		AND updated_at < now() - interval '12 hours'`)
	return err
}

func (d *DB) CancelAgentSessionUnlessDone(id int64) (bool, error) {
	result, err := d.Exec(`UPDATE agent_sessions SET status='canceled' WHERE id=$1 AND status <> 'done'`, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// ListActiveCLISessionIDs 返回同一任务上除 exceptSessionID 外的活跃 cli 会话
// id（exceptSessionID=0 表示不排除）。旧会话的退出回调据此找出可能接管该题的
// 其它运行；返回的是 DB 行，是否真有进程存活由调用方判定——崩溃实例会留下永远
// open 的孤儿行，只按行判断会让题目永久无法结算。
func (d *DB) ListActiveCLISessionIDs(taskID, exceptSessionID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT id FROM agent_sessions
		WHERE task_id=$1 AND id<>$2 AND kind='cli' AND status IN ('open','awaiting_reply')
		ORDER BY id`, taskID, exceptSessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListDoneCLISessionsWithEvidence 返回任务上已结算（done）的 cli 会话行，供上层
// 复验它们的 checkpoint 证据。done 只说明该运行自己收尾，是否仍有完整证据必须
// 由调用方按当前 checkpoint 集合重验。
func (d *DB) ListDoneCLISessionsWithEvidence(taskID int64) ([]AgentSession, error) {
	rows, err := d.Query(`SELECT id,connection_id,task_id,kind,title,external_key,status,flag_candidate,flag_probe_id,
		COALESCE(created_by,0),created_at,updated_at,runtime_kind,native_session_id,
		execution_owner,lease_epoch,lease_expires_at,terminal_reason
		FROM agent_sessions WHERE task_id=$1 AND kind='cli' AND status='done' ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentSession{}
	for rows.Next() {
		var s AgentSession
		if err := rows.Scan(&s.ID, &s.ConnectionID, &s.TaskID, &s.Kind, &s.Title, &s.ExternalKey,
			&s.Status, &s.FlagCandidate, &s.FlagProbeID, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt,
			&s.RuntimeKind, &s.NativeSessionID, &s.ExecutionOwner, &s.LeaseEpoch, &s.LeaseExpiresAt, &s.TerminalReason); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetAgentSessionStatusIfActive 只在会话仍活跃时改状态：进程退出回调与用户
// 取消同时发生时，不把 canceled 覆盖成 failed。
func (d *DB) SetAgentSessionStatusIfActive(id int64, status string) error {
	_, err := d.Exec(`UPDATE agent_sessions SET status=$2
		WHERE id=$1 AND status IN ('open','awaiting_reply')`, id, status)
	return err
}
