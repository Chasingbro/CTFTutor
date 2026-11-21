package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Windows 本机连接器的持久化合同（计划 2026-11-20 U1）。
//
// 纪律：
//   - 长期 token 与短时配对码都只以 sha256 摘要落库，明文只在生成/兑换响应里出现一次；
//     HashConnectorSecret 是唯一的摘要入口，db 层不接受明文 token。
//   - 所有列表/撤销/绑定都带 owner 过滤；跨 owner 一律「不存在」，不区分「无权」。
//   - 配对码单次兑换：状态机 pending → redeemed，重复兑换返回 ErrPairingConsumed。
//   - 撤销只改 status，保留摘要与 hint 作审计线索；鉴权由调用方检查 status。

var (
	ErrConnectorNotFound  = errors.New("连接器不存在")
	ErrPairingInvalid     = errors.New("配对请求无效或已过期")
	ErrPairingConsumed    = errors.New("配对请求已被兑换")
	ErrPairingFingerprint = errors.New("部署指纹不匹配")
	ErrConnectorNotBound  = errors.New("连接未绑定该连接器")
)

// HashConnectorSecret 把 token/配对码转成落库摘要。调用方不得把明文传进 db 层。
func HashConnectorSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// SecretHint 只暴露末 4 位，供列表定位；不足 4 位时整体打码。
func SecretHint(secret string) string {
	if len(secret) > 4 {
		return secret[len(secret)-4:]
	}
	if secret == "" {
		return ""
	}
	return "****"
}

// ---------- 设备 ----------

type AgentConnector struct {
	ID                    int64      `json:"id"`
	OwnerID               int64      `json:"owner_id"`
	Label                 string     `json:"label"`
	Hostname              string     `json:"hostname"`
	OS                    string     `json:"os"`
	Version               string     `json:"version"`
	DeploymentFingerprint string     `json:"deployment_fingerprint"`
	TokenSHA256           string     `json:"-"` // 只存摘要，不进任何浏览器 DTO
	TokenHint             string     `json:"token_hint"`
	Status                string     `json:"status"`
	LastSeenAt            *time.Time `json:"last_seen_at"`
	RevokedAt             *time.Time `json:"revoked_at"`
	CreatedAt             time.Time  `json:"created_at"`
}

type AgentConnectorUpsert struct {
	OwnerID               int64
	Label                 string
	Hostname              string
	OS                    string
	Version               string
	DeploymentFingerprint string
	TokenSHA256           string
	TokenHint             string
}

const agentConnectorCols = `id,owner_id,label,hostname,os,version,deployment_fingerprint,
	token_sha256,token_hint,status,last_seen_at,revoked_at,created_at`

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func scanAgentConnector(sc interface{ Scan(...any) error }) (*AgentConnector, error) {
	var c AgentConnector
	err := sc.Scan(&c.ID, &c.OwnerID, &c.Label, &c.Hostname, &c.OS, &c.Version, &c.DeploymentFingerprint,
		&c.TokenSHA256, &c.TokenHint, &c.Status, &c.LastSeenAt, &c.RevokedAt, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func insertAgentConnector(q rowQuerier, u AgentConnectorUpsert) (*AgentConnector, error) {
	if u.OwnerID <= 0 || strings.TrimSpace(u.TokenSHA256) == "" {
		return nil, errors.New("连接器需要 owner 与 token 摘要")
	}
	label := strings.TrimSpace(u.Label)
	if label == "" {
		label = strings.TrimSpace(u.Hostname)
	}
	if label == "" {
		label = "Windows 连接器"
	}
	out, err := scanAgentConnector(q.QueryRow(`INSERT INTO agent_connectors(
			owner_id,label,hostname,os,version,deployment_fingerprint,token_sha256,token_hint)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+agentConnectorCols,
		u.OwnerID, label, u.Hostname, u.OS, u.Version, u.DeploymentFingerprint,
		u.TokenSHA256, u.TokenHint))
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("创建连接器失败")
	}
	return out, nil
}

// CreateAgentConnector 直接登记一台连接器（配对之外的测试/运维路径）。
func (d *DB) CreateAgentConnector(u AgentConnectorUpsert) (*AgentConnector, error) {
	return insertAgentConnector(d, u)
}

func (d *DB) AgentConnectorByID(id int64) (*AgentConnector, error) {
	return scanAgentConnector(d.QueryRow(`SELECT `+agentConnectorCols+` FROM agent_connectors WHERE id=$1`, id))
}

// AgentConnectorByTokenSHA256 按摘要查设备，包含已撤销行：调用方必须自行检查
// Status，才能把「已撤销」与「未知 token」区分成可定位的非秘密原因。
func (d *DB) AgentConnectorByTokenSHA256(sha string) (*AgentConnector, error) {
	if strings.TrimSpace(sha) == "" {
		return nil, nil
	}
	return scanAgentConnector(d.QueryRow(`SELECT `+agentConnectorCols+` FROM agent_connectors WHERE token_sha256=$1`, sha))
}

func (d *DB) ListAgentConnectorsByOwner(ownerID int64) ([]AgentConnector, error) {
	rows, err := d.Query(`SELECT `+agentConnectorCols+` FROM agent_connectors WHERE owner_id=$1 ORDER BY id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentConnector{}
	for rows.Next() {
		c, err := scanAgentConnector(rows)
		if err != nil {
			return nil, err
		}
		if c != nil {
			out = append(out, *c)
		}
	}
	return out, rows.Err()
}

func (d *DB) TouchAgentConnector(id int64) error {
	_, err := d.Exec(`UPDATE agent_connectors SET last_seen_at=now() WHERE id=$1 AND status='active'`, id)
	return err
}

// RevokeAgentConnector 撤销设备；owner 不匹配时不生效（调用方按 404 处理）。
func (d *DB) RevokeAgentConnector(id, ownerID int64) (bool, error) {
	res, err := d.Exec(`UPDATE agent_connectors SET status='revoked', revoked_at=now()
		WHERE id=$1 AND owner_id=$2 AND status='active'`, id, ownerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---------- 配对 ----------

type AgentPairingRequest struct {
	ID                    int64     `json:"id"`
	OwnerID               int64     `json:"owner_id"`
	CodeSHA256            string    `json:"-"`
	DeploymentFingerprint string    `json:"deployment_fingerprint"`
	Status                string    `json:"status"`
	ExpiresAt             time.Time `json:"expires_at"`
	RedeemedConnectorID   *int64    `json:"redeemed_connector_id"`
	CreatedAt             time.Time `json:"created_at"`
}

// AgentPairingPreview 是兑换前的本机确认信息：账户 + 部署指纹 + 过期时间。
type AgentPairingPreview struct {
	PairingID             int64
	OwnerID               int64
	OwnerUsername         string
	DeploymentFingerprint string
	ExpiresAt             time.Time
}

func (d *DB) CreateAgentPairingRequest(ownerID int64, codeSHA256, fingerprint string, ttl time.Duration) (*AgentPairingRequest, error) {
	if ownerID <= 0 || strings.TrimSpace(codeSHA256) == "" {
		return nil, errors.New("配对请求需要 owner 与配对码摘要")
	}
	if ttl <= 0 {
		return nil, errors.New("配对有效期必须为正")
	}
	var p AgentPairingRequest
	err := d.QueryRow(`INSERT INTO agent_pairing_requests(owner_id,code_sha256,deployment_fingerprint,expires_at,created_by)
		VALUES ($1,$2,$3,now()+make_interval(secs => $4),$1)
		RETURNING id,owner_id,code_sha256,deployment_fingerprint,status,expires_at,redeemed_connector_id,created_at`,
		ownerID, codeSHA256, fingerprint, int(ttl.Seconds())).
		Scan(&p.ID, &p.OwnerID, &p.CodeSHA256, &p.DeploymentFingerprint, &p.Status, &p.ExpiresAt, &p.RedeemedConnectorID, &p.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// AgentPairingPreviewByCode 只对「仍未兑换且未过期」的配对码返回信息。
func (d *DB) AgentPairingPreviewByCode(codeSHA256 string) (*AgentPairingPreview, error) {
	if strings.TrimSpace(codeSHA256) == "" {
		return nil, nil
	}
	var p AgentPairingPreview
	err := d.QueryRow(`SELECT p.id,p.owner_id,u.username,p.deployment_fingerprint,p.expires_at
		FROM agent_pairing_requests p JOIN users u ON u.id=p.owner_id
		WHERE p.code_sha256=$1 AND p.status='pending' AND p.expires_at > now()`, codeSHA256).
		Scan(&p.PairingID, &p.OwnerID, &p.OwnerUsername, &p.DeploymentFingerprint, &p.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

type PairingRedeemInput struct {
	CodeSHA256            string
	DeploymentFingerprint string
	Label                 string
	Hostname              string
	OS                    string
	Version               string
	TokenSHA256           string
	TokenHint             string
}

// RedeemAgentPairingRequest 在同一个事务里锁定配对行、校验指纹、建设备并置已兑换。
// 指纹不匹配不会消耗配对码；已兑换/已撤销/过期分别返回可区分的错误。
func (d *DB) RedeemAgentPairingRequest(in PairingRedeemInput) (*AgentConnector, error) {
	if strings.TrimSpace(in.CodeSHA256) == "" || strings.TrimSpace(in.TokenSHA256) == "" {
		return nil, ErrPairingInvalid
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		reqID, ownerID int64
		fingerprint    string
		status         string
		live           bool
	)
	err = tx.QueryRow(`SELECT id,owner_id,deployment_fingerprint,status,(expires_at > now())
		FROM agent_pairing_requests WHERE code_sha256=$1 FOR UPDATE`, in.CodeSHA256).
		Scan(&reqID, &ownerID, &fingerprint, &status, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPairingInvalid
	}
	if err != nil {
		return nil, err
	}
	switch status {
	case "pending":
	case "redeemed":
		return nil, ErrPairingConsumed
	default:
		return nil, ErrPairingInvalid
	}
	if !live {
		return nil, ErrPairingInvalid
	}
	if fingerprint != "" && !strings.EqualFold(strings.TrimSpace(in.DeploymentFingerprint), strings.TrimSpace(fingerprint)) {
		return nil, ErrPairingFingerprint
	}
	conn, err := insertAgentConnector(tx, AgentConnectorUpsert{
		OwnerID:               ownerID,
		Label:                 in.Label,
		Hostname:              in.Hostname,
		OS:                    in.OS,
		Version:               in.Version,
		DeploymentFingerprint: fingerprint,
		TokenSHA256:           in.TokenSHA256,
		TokenHint:             in.TokenHint,
	})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE agent_pairing_requests
		SET status='redeemed', redeemed_at=now(), redeemed_connector_id=$2
		WHERE id=$1`, reqID, conn.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return conn, nil
}

// ---------- 发现客户端引用（内容由 U3 填充） ----------

// AgentDiscoveredClient 是一条本机发现结果。Status 是生命周期（discovered/stale/removed），
// State 是可运行性（discovered/unsupported/version_unavailable），Reason 是非秘密短原因。
type AgentDiscoveredClient struct {
	ID             int64           `json:"id"`
	ConnectorID    int64           `json:"connector_id"`
	OwnerID        int64           `json:"owner_id"`
	ClientKey      string          `json:"client_key"`
	RuntimeKind    string          `json:"runtime_kind"`
	Label          string          `json:"label"`
	Version        string          `json:"version"`
	IdentitySHA256 string          `json:"identity_sha256"`
	Argv           json.RawMessage `json:"argv"`
	Status         string          `json:"status"`
	State          string          `json:"state"`
	Reason         string          `json:"reason"`
	DiscoveredAt   time.Time       `json:"discovered_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type AgentDiscoveredClientUpsert struct {
	ConnectorID    int64
	OwnerID        int64
	ClientKey      string
	RuntimeKind    string
	Label          string
	Version        string
	IdentitySHA256 string
	Argv           string
	State          string
	Reason         string
}

const agentDiscoveredClientCols = `id,connector_id,owner_id,client_key,runtime_kind,label,version,
	identity_sha256,argv,status,state,reason,discovered_at,updated_at`

func scanAgentDiscoveredClient(sc interface{ Scan(...any) error }) (*AgentDiscoveredClient, error) {
	var c AgentDiscoveredClient
	var argv []byte
	err := sc.Scan(&c.ID, &c.ConnectorID, &c.OwnerID, &c.ClientKey, &c.RuntimeKind, &c.Label, &c.Version,
		&c.IdentitySHA256, &argv, &c.Status, &c.State, &c.Reason, &c.DiscoveredAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Argv = json.RawMessage(argv)
	return &c, nil
}

// UpsertAgentDiscoveredClient 只在连接器属于该 owner 且未撤销时写入：
// 跨 owner 伪造 client_key 不会命中任何行。state 为空按 discovered 落库（旧上报路径），
// state/reason 与 argv 一起被重投覆盖，重投同一命令不会留下过期状态。
func (d *DB) UpsertAgentDiscoveredClient(u AgentDiscoveredClientUpsert) (*AgentDiscoveredClient, error) {
	if strings.TrimSpace(u.ClientKey) == "" {
		return nil, errors.New("client_key 不能为空")
	}
	argv := strings.TrimSpace(u.Argv)
	if argv == "" {
		argv = "[]"
	}
	state := strings.TrimSpace(u.State)
	if state == "" {
		state = "discovered"
	}
	reason := strings.TrimSpace(u.Reason)
	out, err := scanAgentDiscoveredClient(d.QueryRow(`INSERT INTO agent_discovered_clients(
			connector_id,owner_id,client_key,runtime_kind,label,version,identity_sha256,argv,state,reason)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10
		WHERE EXISTS (SELECT 1 FROM agent_connectors WHERE id=$1 AND owner_id=$2 AND status='active')
		ON CONFLICT (connector_id,client_key) DO UPDATE SET
			runtime_kind=EXCLUDED.runtime_kind, label=EXCLUDED.label, version=EXCLUDED.version,
			identity_sha256=EXCLUDED.identity_sha256, argv=EXCLUDED.argv,
			state=EXCLUDED.state, reason=EXCLUDED.reason, status='discovered'
		RETURNING `+agentDiscoveredClientCols,
		u.ConnectorID, u.OwnerID, u.ClientKey, u.RuntimeKind, u.Label, u.Version, u.IdentitySHA256, argv,
		state, reason))
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrConnectorNotFound
	}
	return out, nil
}

func (d *DB) ListAgentDiscoveredClients(connectorID, ownerID int64) ([]AgentDiscoveredClient, error) {
	rows, err := d.Query(`SELECT `+agentDiscoveredClientCols+`
		FROM agent_discovered_clients WHERE connector_id=$1 AND owner_id=$2 ORDER BY client_key`,
		connectorID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentDiscoveredClient{}
	for rows.Next() {
		c, err := scanAgentDiscoveredClient(rows)
		if err != nil {
			return nil, err
		}
		if c != nil {
			out = append(out, *c)
		}
	}
	return out, rows.Err()
}

func (d *DB) AgentDiscoveredClientByID(id int64) (*AgentDiscoveredClient, error) {
	return scanAgentDiscoveredClient(d.QueryRow(`SELECT `+agentDiscoveredClientCols+`
		FROM agent_discovered_clients WHERE id=$1`, id))
}

// ---------- 单次启动记录 ----------

type AgentConnectorStart struct {
	ID             int64      `json:"id"`
	ConnectorID    int64      `json:"connector_id"`
	ConnectionID   int64      `json:"connection_id"`
	SessionID      int64      `json:"session_id"`
	TaskID         *int64     `json:"task_id"`
	OwnerID        int64      `json:"owner_id"`
	Epoch          int64      `json:"epoch"`
	Status         string     `json:"status"`
	AuthorizedAt   time.Time  `json:"authorized_at"`
	ClaimedAt      *time.Time `json:"claimed_at"`
	EndedAt        *time.Time `json:"ended_at"`
	TerminalReason string     `json:"terminal_reason"`
}

type AgentConnectorStartReq struct {
	ConnectorID  int64
	ConnectionID int64
	SessionID    int64
	TaskID       int64
	Epoch        int64
}

const agentConnectorStartCols = `id,connector_id,connection_id,session_id,task_id,owner_id,epoch,status,
	authorized_at,claimed_at,ended_at,terminal_reason`

func scanAgentConnectorStart(sc interface{ Scan(...any) error }) (*AgentConnectorStart, error) {
	var s AgentConnectorStart
	err := sc.Scan(&s.ID, &s.ConnectorID, &s.ConnectionID, &s.SessionID, &s.TaskID, &s.OwnerID, &s.Epoch, &s.Status,
		&s.AuthorizedAt, &s.ClaimedAt, &s.EndedAt, &s.TerminalReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// CreateAgentConnectorStart 登记一次启动授权。同一 (session_id, epoch) 重放返回
// 已有行而不是第二行；连接必须已绑定该连接器，否则 ErrConnectorNotBound。
func (d *DB) CreateAgentConnectorStart(req AgentConnectorStartReq) (*AgentConnectorStart, error) {
	conn, err := d.AgentConnectorByID(req.ConnectorID)
	if err != nil {
		return nil, err
	}
	if conn == nil || conn.Status != "active" {
		return nil, ErrConnectorNotFound
	}
	var bound *int64
	if err := d.QueryRow(`SELECT connector_id FROM agent_connections WHERE id=$1`, req.ConnectionID).Scan(&bound); err != nil {
		return nil, err
	}
	if bound == nil || *bound != req.ConnectorID {
		return nil, ErrConnectorNotBound
	}
	out, err := scanAgentConnectorStart(d.QueryRow(`INSERT INTO agent_connector_starts(
			connector_id,connection_id,session_id,task_id,owner_id,epoch)
		VALUES ($1,$2,$3,NULLIF($4,0),$5,$6)
		ON CONFLICT (session_id,epoch) DO NOTHING
		RETURNING `+agentConnectorStartCols,
		req.ConnectorID, req.ConnectionID, req.SessionID, req.TaskID, conn.OwnerID, req.Epoch))
	if err != nil {
		return nil, err
	}
	if out != nil {
		return out, nil
	}
	return scanAgentConnectorStart(d.QueryRow(`SELECT `+agentConnectorStartCols+`
		FROM agent_connector_starts WHERE session_id=$1 AND epoch=$2`, req.SessionID, req.Epoch))
}

func (d *DB) ListAgentConnectorStarts(connectorID, ownerID int64) ([]AgentConnectorStart, error) {
	rows, err := d.Query(`SELECT `+agentConnectorStartCols+`
		FROM agent_connector_starts WHERE connector_id=$1 AND owner_id=$2 ORDER BY id`, connectorID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentConnectorStart{}
	for rows.Next() {
		s, err := scanAgentConnectorStart(rows)
		if err != nil {
			return nil, err
		}
		if s != nil {
			out = append(out, *s)
		}
	}
	return out, rows.Err()
}

// ---------- 控制通道命令 ----------

type AgentConnectorCommand struct {
	ID          int64           `json:"id"`
	ConnectorID int64           `json:"connector_id"`
	OwnerID     int64           `json:"owner_id"`
	Kind        string          `json:"kind"`
	Payload     json.RawMessage `json:"payload"`
	Status      string          `json:"status"`
	CreatedAt   time.Time       `json:"created_at"`
	DeliveredAt *time.Time      `json:"delivered_at"`
}

const agentConnectorCommandCols = `id,connector_id,owner_id,kind,payload,status,created_at,delivered_at`

func scanAgentConnectorCommand(sc interface{ Scan(...any) error }) (*AgentConnectorCommand, error) {
	var c AgentConnectorCommand
	var payload []byte
	err := sc.Scan(&c.ID, &c.ConnectorID, &c.OwnerID, &c.Kind, &payload, &c.Status, &c.CreatedAt, &c.DeliveredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Payload = json.RawMessage(payload)
	return &c, nil
}

// EnqueueAgentConnectorCommand 只在连接器属于该 owner 且未撤销时可入队；
// payload 必须是非秘密调度参数（例如 U3 的发现请求 id）。
func (d *DB) EnqueueAgentConnectorCommand(connectorID, ownerID int64, kind, payload string) (*AgentConnectorCommand, error) {
	switch kind {
	case "discovery_request", "cancel_run", "notice":
	default:
		return nil, fmt.Errorf("未知命令类型: %s", kind)
	}
	if strings.TrimSpace(payload) == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		return nil, errors.New("命令 payload 不是合法 JSON")
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if kind == "cancel_run" {
		var run struct {
			SessionID int64 `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(payload), &run); err != nil {
			return nil, err
		}
		if run.SessionID > 0 {
			if _, err = tx.Exec(`SELECT pg_advisory_xact_lock($1)`, run.SessionID); err != nil {
				return nil, err
			}
		}
	}
	out, err := scanAgentConnectorCommand(tx.QueryRow(`INSERT INTO agent_connector_commands(connector_id,owner_id,kind,payload)
		SELECT $1,$2,$3,$4::jsonb
		WHERE EXISTS (SELECT 1 FROM agent_connectors WHERE id=$1 AND owner_id=$2 AND status='active')
		RETURNING `+agentConnectorCommandCols, connectorID, ownerID, kind, payload))
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrConnectorNotFound
	}
	return out, tx.Commit()
}

// ListAgentConnectorCommands 返回游标之后仍未 ack 的命令（含已投递未确认的），
// 这是「连接断开不丢已登记状态」的实现：重连后用最后 ack 的 id 继续领取。
func (d *DB) ListAgentConnectorCommands(connectorID, afterID int64, limit int) ([]AgentConnectorCommand, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`SELECT `+agentConnectorCommandCols+`
		FROM agent_connector_commands
		WHERE connector_id=$1 AND id>$2 AND status<>'acked'
		ORDER BY id LIMIT $3`, connectorID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentConnectorCommand{}
	for rows.Next() {
		c, err := scanAgentConnectorCommand(rows)
		if err != nil {
			return nil, err
		}
		if c != nil {
			out = append(out, *c)
		}
	}
	return out, rows.Err()
}

// FindPendingAgentConnectorCommand 返回该设备上同 kind 仍未 ack 的最新命令。
// 用于「重复点击发现」的去重：已有待投递/已投递未确认的请求时复用同一行，
// 连接器仍按 (session 无关的) 命令 id 幂等上报。
func (d *DB) FindPendingAgentConnectorCommand(connectorID, ownerID int64, kind string) (*AgentConnectorCommand, error) {
	if strings.TrimSpace(kind) == "" {
		return nil, errors.New("命令类型不能为空")
	}
	return scanAgentConnectorCommand(d.QueryRow(`SELECT `+agentConnectorCommandCols+`
		FROM agent_connector_commands
		WHERE connector_id=$1 AND owner_id=$2 AND kind=$3 AND status<>'acked'
		ORDER BY id DESC LIMIT 1`, connectorID, ownerID, kind))
}

// MarkAgentConnectorCommandsDelivered 只把 pending 行标为 delivered，不改游标语义。
func (d *DB) MarkAgentConnectorCommandsDelivered(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE agent_connector_commands SET status='delivered', delivered_at=now()
		WHERE id = ANY($1::bigint[]) AND status='pending'`, ids)
	return err
}

func (d *DB) AckAgentConnectorCommand(connectorID, commandID int64) (bool, error) {
	res, err := d.Exec(`UPDATE agent_connector_commands SET status='acked', acked_at=now()
		WHERE connector_id=$1 AND id=$2 AND status<>'acked'`, connectorID, commandID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
