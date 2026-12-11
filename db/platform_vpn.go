package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// VPN 连接状态（设计稿 §5 生命周期状态机）。
const (
	VPNStateStopped  = "stopped"
	VPNStateStarting = "starting"
	VPNStateRunning  = "running"
	VPNStateDegraded = "degraded"
	VPNStateError    = "error"
)

// VPNConnection 是 vpn_connections 的一行。
// 双层白名单中的「连接级」：AllowedCIDRs 是隧道承载网段（创建时人工确认），
// 不是任务级许可——任务级仍走 task_scope 精确 host，ScopeGuard 三处闸门不动。
// ConfigRef 是 secrets/vpn/<id>/ 文件引用，凭据正文永不入库、永不序列化
// （对齐 PlatformAccount.CredentialRef 的 json:"-" 纪律）。
type VPNConnection struct {
	ID              int64      `json:"id"`
	AccountID       int64      `json:"account_id"`
	Kind            string     `json:"kind"`
	Label           string     `json:"label"`
	ConfigRef       string     `json:"-"`
	AllowedCIDRs    []string   `json:"allowed_cidrs"`
	Status          string     `json:"status"`
	SocksAddr       string     `json:"socks_addr"`
	ContainerName   string     `json:"-"`
	LastErrorCode   string     `json:"last_error_code"`
	LastHandshakeAt *time.Time `json:"last_handshake_at"`
	Refcount        int        `json:"refcount"`
	SplitTunnel     bool       `json:"split_tunnel"`
	ProbeTarget     string     `json:"probe_target"`
	Ephemeral       bool       `json:"ephemeral,omitempty"`
	BoundTaskID     int64      `json:"bound_task_id,omitempty"`
	// ArenaAttemptID 非零表示这是 Arena attempt 专属的一次性通道（Task 8）：
	// 同一平台账号可有多条，生命周期由 attempt close 收口而不是任务生命周期。
	ArenaAttemptID int64     `json:"arena_attempt_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

const vpnSelectCols = `id,account_id,kind,label,config_ref,array_to_string(allowed_cidrs,','),
	status,socks_addr,container_name,last_error_code,last_handshake_at,refcount,split_tunnel,probe_target,ephemeral,COALESCE(bound_task_id,0),COALESCE(arena_attempt_id,0),created_at,updated_at`

type vpnScanner interface{ Scan(...any) error }

func scanVPN(s vpnScanner) (VPNConnection, error) {
	var c VPNConnection
	var cidrCSV string
	err := s.Scan(&c.ID, &c.AccountID, &c.Kind, &c.Label, &c.ConfigRef, &cidrCSV,
		&c.Status, &c.SocksAddr, &c.ContainerName, &c.LastErrorCode, &c.LastHandshakeAt,
		&c.Refcount, &c.SplitTunnel, &c.ProbeTarget, &c.Ephemeral, &c.BoundTaskID,
		&c.ArenaAttemptID, &c.CreatedAt, &c.UpdatedAt)
	if cidrCSV != "" {
		c.AllowedCIDRs = strings.Split(cidrCSV, ",")
	} else {
		c.AllowedCIDRs = []string{}
	}
	return c, err
}

func (d *DB) CreateVPNConnection(accountID int64, kind, label, configRef string, cidrs []string, createdBy int64) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO vpn_connections(account_id,kind,label,config_ref,allowed_cidrs,created_by)
		VALUES ($1,$2,$3,$4,COALESCE(string_to_array(NULLIF($5,''),','),'{}'),NULLIF($6,0)) RETURNING id`,
		accountID, kind, label, configRef, strings.Join(cidrs, ","), createdBy).Scan(&id)
	return id, err
}

func (d *DB) VPNConnectionByID(id int64) (VPNConnection, error) {
	c, err := scanVPN(d.QueryRow(`SELECT `+vpnSelectCols+` FROM vpn_connections WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// CreateArenaVPNConnection 建一条 Arena attempt 专属的一次性 WireGuard 通道：
// ephemeral=true（不进通用生命周期循环的自动启停）、绑定 arena_attempt_id、
// 不绑任务（bound_task_id 留空——回收只由 attempt close 收口链负责）。
func (d *DB) CreateArenaVPNConnection(accountID, attemptID int64, label, configRef string, cidrs []string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO vpn_connections(account_id,kind,label,config_ref,allowed_cidrs,ephemeral,arena_attempt_id)
		VALUES ($1,'wireguard',$2,$3,COALESCE(string_to_array(NULLIF($4,''),','),'{}'),TRUE,$5) RETURNING id`,
		accountID, label, configRef, strings.Join(cidrs, ","), attemptID).Scan(&id)
	return id, err
}

// VPNConnectionByAccount 供出站注入按账号查连接；无连接返回 ErrNotFound（调用方据此走直连）。
// Arena attempt 专属通道不是账号级出口，必须排除：同一账号可能同时有多条 arena 通道。
func (d *DB) VPNConnectionByAccount(accountID int64) (VPNConnection, error) {
	c, err := scanVPN(d.QueryRow(`SELECT `+vpnSelectCols+` FROM vpn_connections
WHERE account_id=$1 AND arena_attempt_id IS NULL`, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (d *DB) ListVPNConnections() ([]VPNConnection, error) {
	rows, err := d.Query(`SELECT ` + vpnSelectCols + ` FROM vpn_connections WHERE ephemeral = FALSE ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VPNConnection{}
	for rows.Next() {
		c, err := scanVPN(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkVPNConnectionEphemeral 将 VPN 连接绑定为某任务的一次性临时通道。
func (d *DB) MarkVPNConnectionEphemeral(vpnID, taskID int64) error {
	_, err := d.Exec(`UPDATE vpn_connections SET ephemeral = TRUE, bound_task_id = NULLIF($2, 0) WHERE id = $1`, vpnID, taskID)
	return err
}

// ListVPNConnectionsByTask 返回绑定到指定任务的一次性 VPN 连接，供任务暂停/终态自动停毁。
func (d *DB) ListVPNConnectionsByTask(taskID int64) ([]VPNConnection, error) {
	rows, err := d.Query(`SELECT `+vpnSelectCols+` FROM vpn_connections WHERE bound_task_id = $1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VPNConnection{}
	for rows.Next() {
		c, err := scanVPN(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListVPNConnectionsByArenaAttempt 返回绑定到某 attempt 的全部一次性通道行。
// attempt close 收口用它补查「连接行已建、通道登记缺失」的残留：进程在建行与
// 登记之间退出时，只按 arena_channels 枚举会漏掉这条无主的 sidecar 与私钥。
func (d *DB) ListVPNConnectionsByArenaAttempt(attemptID int64) ([]VPNConnection, error) {
	rows, err := d.Query(`SELECT `+vpnSelectCols+` FROM vpn_connections WHERE arena_attempt_id = $1 ORDER BY id`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VPNConnection{}
	for rows.Next() {
		c, err := scanVPN(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListActiveVPNConnections 返回 running/degraded 的连接，供 traffic 按 host 选路。
func (d *DB) ListActiveVPNConnections() ([]VPNConnection, error) {
	rows, err := d.Query(`SELECT ` + vpnSelectCols + ` FROM vpn_connections WHERE status IN ('running','degraded') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VPNConnection{}
	for rows.Next() {
		c, err := scanVPN(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) UpdateVPNConnection(id int64, kind, label, configRef string, cidrs []string) error {
	_, err := d.Exec(`UPDATE vpn_connections SET kind=$2,label=$3,config_ref=$4,allowed_cidrs=COALESCE(string_to_array(NULLIF($5,''),','),'{}') WHERE id=$1`,
		id, kind, label, configRef, strings.Join(cidrs, ","))
	return err
}

func (d *DB) DeleteVPNConnection(id int64) error {
	_, err := d.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id)
	return err
}

// SetVPNConnectionStatus 更新状态与出口地址；stopped 时调用方传空 socks/container。
func (d *DB) SetVPNConnectionStatus(id int64, status, socksAddr, containerName, errCode string) error {
	_, err := d.Exec(`UPDATE vpn_connections SET status=$2,socks_addr=$3,container_name=$4,last_error_code=$5 WHERE id=$1`,
		id, status, socksAddr, containerName, errCode)
	return err
}

func (d *DB) SetVPNConnectionHandshake(id int64, at time.Time) error {
	_, err := d.Exec(`UPDATE vpn_connections SET last_handshake_at=$2 WHERE id=$1`, id, at)
	return err
}

// UpdateVPNHostMeta 更新 host 兜底模式的登记元数据（split-tunnel 声明 + 可达性探针目标）。
func (d *DB) UpdateVPNHostMeta(id int64, splitTunnel bool, probeTarget string) error {
	_, err := d.Exec(`UPDATE vpn_connections SET split_tunnel=$2,probe_target=$3 WHERE id=$1`, id, splitTunnel, probeTarget)
	return err
}

// AddVPNRefcount 增减引用计数（活跃任务绑定数），下限 0。
func (d *DB) AddVPNRefcount(id int64, delta int) error {
	_, err := d.Exec(`UPDATE vpn_connections SET refcount=GREATEST(0,refcount+$2) WHERE id=$1`, id, delta)
	return err
}

// RecomputeVPNRefcounts 按「绑定该账号 challenge 或无人评测的活跃任务数」重算每条连接的 refcount。
// 覆盖两类活跃任务（status IN ('created','running','paused')）：
//  1. 平台拉题任务：platform_submissions → platform_challenges.account_id；
//  2. 无人评测任务：tasks.challenge_card->'benchmark' 中显式绑定 vpn_connection_id 或 account_id，
//     防止长时 TSecBench 评测在 10 分钟后被 idle 回收误杀 OpenVPN 容器。
func (d *DB) RecomputeVPNRefcounts() error {
	if _, err := d.Exec(`UPDATE vpn_connections SET refcount=0`); err != nil {
		return err
	}
	_, err := d.Exec(`UPDATE vpn_connections vc SET refcount=sub.cnt
		FROM (
			SELECT vc_id, COUNT(DISTINCT task_id) AS cnt FROM (
				SELECT vc2.id AS vc_id, ps.task_id AS task_id
				FROM platform_submissions ps
				JOIN platform_challenges pc ON pc.id=ps.platform_challenge_id
				JOIN tasks t ON t.id=ps.task_id
				JOIN vpn_connections vc2 ON vc2.account_id=pc.account_id
				WHERE t.status IN ('created','running','paused')
				UNION
				SELECT vc2.id AS vc_id, t.id AS task_id
				FROM tasks t
				JOIN vpn_connections vc2 ON (
					(CASE WHEN (t.challenge_card->'benchmark'->>'vpn_connection_id') ~ '^[0-9]+$'
					      THEN (t.challenge_card->'benchmark'->>'vpn_connection_id')::bigint ELSE 0 END) = vc2.id
					OR (
						COALESCE((t.challenge_card->'benchmark'->>'vpn_connection_id'), '') IN ('', '0')
						AND (CASE WHEN (t.challenge_card->'benchmark'->>'account_id') ~ '^[0-9]+$'
						          THEN (t.challenge_card->'benchmark'->>'account_id')::bigint ELSE 0 END) = vc2.account_id
					)
				)
				WHERE t.status IN ('created','running','paused')
				  AND COALESCE(t.challenge_card->'benchmark'->>'enabled', '') = 'true'
			) refs
			GROUP BY vc_id
		) sub
		WHERE vc.id=sub.vc_id`)
	return err
}
