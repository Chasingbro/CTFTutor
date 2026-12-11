package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Cyber Arena attempt 持久层（计划 §3.4）。attempt 是比赛级会话，一次 attempt
// 服务多个任务；任务只通过题卡 arena 段引用 attempt_db_id。
const (
	ArenaAttemptActive = "active"
	ArenaAttemptClosed = "closed"

	// TaskScopeSourceArena 标记「由平台 attempt 响应声明」的范围行。
	TaskScopeSourceArena = "arena-attempt"
)

// ArenaParticipant 是 arena_participants 的一行：per-competition 报名缓存。
type ArenaParticipant struct {
	ID            int64     `json:"id"`
	AccountID     int64     `json:"account_id"`
	CompetitionID string    `json:"competition_id"`
	ParticipantID string    `json:"participant_id"`
	Name          string    `json:"name,omitempty"`
	Status        string    `json:"status,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// ArenaAttempt 是 arena_attempts 的一行。AccessRaw 必须是脱敏后的快照
// （端点与类型，不含 WireGuard 私钥 / SOCKS5 密码）；SolverTokenRef 存凭据引用，
// token 正文只在运行期注入，永不回显。
type ArenaAttempt struct {
	ID             int64           `json:"id"`
	AccountID      int64           `json:"account_id"`
	CompetitionID  string          `json:"competition_id"`
	ParticipantID  string          `json:"participant_id,omitempty"`
	AttemptRef     string          `json:"attempt_ref"`
	Mode           string          `json:"mode,omitempty"`
	Status         string          `json:"status"`
	ExpiresAt      *time.Time      `json:"expires_at,omitempty"`
	AccessRaw      json.RawMessage `json:"access_raw,omitempty"`
	SolverTokenRef string          `json:"-"`
	CreatedAt      time.Time       `json:"created_at"`
	ClosedAt       *time.Time      `json:"closed_at,omitempty"`
}

const arenaAttemptCols = `id, account_id, competition_id, participant_id, attempt_ref,
	mode, status, expires_at, access_raw, solver_token_ref, created_at, closed_at`

func scanArenaAttempt(row interface{ Scan(...any) error }) (ArenaAttempt, error) {
	var (
		a      ArenaAttempt
		exp    sql.NullTime
		closed sql.NullTime
		raw    []byte
	)
	err := row.Scan(&a.ID, &a.AccountID, &a.CompetitionID, &a.ParticipantID, &a.AttemptRef,
		&a.Mode, &a.Status, &exp, &raw, &a.SolverTokenRef, &a.CreatedAt, &closed)
	if err != nil {
		return ArenaAttempt{}, err
	}
	if exp.Valid {
		t := exp.Time
		a.ExpiresAt = &t
	}
	if closed.Valid {
		t := closed.Time
		a.ClosedAt = &t
	}
	if len(raw) > 0 {
		a.AccessRaw = append(json.RawMessage(nil), raw...)
	}
	return a, nil
}

// UpsertParticipant 缓存一次报名结果（幂等）：同账号同比赛只留一行，
// participant_id 变化时覆盖，register 重试不会出错。
func (d *DB) UpsertParticipant(accountID int64, competitionID, participantID, name, status string) (ArenaParticipant, error) {
	if accountID <= 0 || strings.TrimSpace(competitionID) == "" || strings.TrimSpace(participantID) == "" {
		return ArenaParticipant{}, errors.New("arena participant: account_id / competition_id / participant_id 均不能为空")
	}
	var p ArenaParticipant
	err := d.QueryRow(`INSERT INTO arena_participants(account_id, competition_id, participant_id, name, status)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (account_id, competition_id) DO UPDATE SET
    participant_id = EXCLUDED.participant_id,
    name           = EXCLUDED.name,
    status         = EXCLUDED.status
RETURNING id, account_id, competition_id, participant_id, name, status, created_at`,
		accountID, competitionID, participantID, name, status).
		Scan(&p.ID, &p.AccountID, &p.CompetitionID, &p.ParticipantID, &p.Name, &p.Status, &p.CreatedAt)
	return p, err
}

// GetParticipant 读取缓存；未报名返回 sql.ErrNoRows。
func (d *DB) GetParticipant(accountID int64, competitionID string) (ArenaParticipant, error) {
	var p ArenaParticipant
	err := d.QueryRow(`SELECT id, account_id, competition_id, participant_id, name, status, created_at
FROM arena_participants WHERE account_id=$1 AND competition_id=$2`, accountID, competitionID).
		Scan(&p.ID, &p.AccountID, &p.CompetitionID, &p.ParticipantID, &p.Name, &p.Status, &p.CreatedAt)
	return p, err
}

// InsertAttempt 落一条 attempt 行。幂等键是 (account_id, competition_id, attempt_ref)：
// 重复创建读回既有行，已关闭的 attempt 不会被重新激活。
func (d *DB) InsertAttempt(a ArenaAttempt) (ArenaAttempt, error) {
	if a.AccountID <= 0 || strings.TrimSpace(a.CompetitionID) == "" || strings.TrimSpace(a.AttemptRef) == "" {
		return ArenaAttempt{}, errors.New("arena attempt: account_id / competition_id / attempt_ref 均不能为空")
	}
	status := a.Status
	if status == "" {
		status = ArenaAttemptActive
	}
	if status != ArenaAttemptActive {
		return ArenaAttempt{}, fmt.Errorf("arena attempt: 新建行只允许 active 状态，收到 %q", status)
	}
	raw := a.AccessRaw
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	row := d.QueryRow(`INSERT INTO arena_attempts
    (account_id, competition_id, participant_id, attempt_ref, mode, status, expires_at, access_raw, solver_token_ref)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9)
ON CONFLICT (account_id, competition_id, attempt_ref) DO UPDATE SET
    participant_id   = EXCLUDED.participant_id,
    mode             = EXCLUDED.mode,
    expires_at       = EXCLUDED.expires_at,
    access_raw       = EXCLUDED.access_raw,
    solver_token_ref = EXCLUDED.solver_token_ref
RETURNING `+arenaAttemptCols,
		a.AccountID, a.CompetitionID, a.ParticipantID, a.AttemptRef, a.Mode, status, a.ExpiresAt, string(raw), a.SolverTokenRef)
	return scanArenaAttempt(row)
}

// GetAttempt 按库内主键读取；不存在返回 sql.ErrNoRows。
func (d *DB) GetAttempt(id int64) (ArenaAttempt, error) {
	return scanArenaAttempt(d.QueryRow(`SELECT `+arenaAttemptCols+` FROM arena_attempts WHERE id=$1`, id))
}

// GetAttemptByRef 按平台标识读取；不存在返回 sql.ErrNoRows。
func (d *DB) GetAttemptByRef(accountID int64, competitionID, attemptRef string) (ArenaAttempt, error) {
	return scanArenaAttempt(d.QueryRow(`SELECT `+arenaAttemptCols+` FROM arena_attempts
WHERE account_id=$1 AND competition_id=$2 AND attempt_ref=$3`, accountID, competitionID, attemptRef))
}

// ListAttemptsByAccount 列一个平台账号下的全部 attempt（新→旧）。
func (d *DB) ListAttemptsByAccount(accountID int64) ([]ArenaAttempt, error) {
	rows, err := d.Query(`SELECT `+arenaAttemptCols+` FROM arena_attempts
WHERE account_id=$1 ORDER BY id DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArenaAttempt{}
	for rows.Next() {
		a, err := scanArenaAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UpdateAttemptAccess 覆盖脱敏后的接入快照（环境起停后刷新端点）。
func (d *DB) UpdateAttemptAccess(id int64, raw []byte) error {
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	_, err := d.Exec(`UPDATE arena_attempts SET access_raw=$2::jsonb WHERE id=$1`, id, string(raw))
	return err
}

// CloseAttempt 把 attempt 置为终态。幂等：已关闭的行保持原 closed_at。
func (d *DB) CloseAttempt(id int64) error {
	_, err := d.Exec(`UPDATE arena_attempts
SET status=$2, closed_at=COALESCE(closed_at, now())
WHERE id=$1`, id, ArenaAttemptClosed)
	return err
}

// AddArenaScope 把平台声明的靶场地址登记到任务范围（source='arena-attempt'）。
// host 允许裸域名/裸 IP/CIDR；带端口的 host:port 只取 host。返回是否新增一行。
func (d *DB) AddArenaScope(taskID, attemptID int64, host string) (bool, error) {
	if taskID <= 0 || attemptID <= 0 {
		return false, errors.New("arena scope: task_id / attempt_id 均不能为空")
	}
	kind, domain, network, err := classifyArenaScopeHost(host)
	if err != nil {
		return false, err
	}
	var domainVal, netVal any
	if domain != "" {
		domainVal = domain
	}
	if network != "" {
		netVal = network
	}
	res, err := d.Exec(`INSERT INTO task_scope(task_id, kind, domain, net, source, reason, attempt_id)
VALUES ($1,$2,$3,$4::cidr,$5,$6,$7)
ON CONFLICT DO NOTHING`,
		taskID, kind, domainVal, netVal, TaskScopeSourceArena,
		fmt.Sprintf("平台 attempt #%d 声明", attemptID), attemptID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// classifyArenaScopeHost 把平台下发的地址映射成 task_scope 的 kind/domain/net。
func classifyArenaScopeHost(host string) (kind, domain, network string, err error) {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return "", "", "", errors.New("arena scope: 地址为空")
	}
	if strings.Contains(h, "/") {
		if _, _, perr := net.ParseCIDR(h); perr != nil {
			return "", "", "", fmt.Errorf("arena scope: 无效 CIDR %q", host)
		}
		return "cidr", "", h, nil
	}
	h = stripHostPort(h)
	if ip := net.ParseIP(h); ip != nil {
		cidr := ipToHostCIDR(h)
		if cidr == "" {
			return "", "", "", fmt.Errorf("arena scope: 无效 IP %q", host)
		}
		return "ip", "", cidr, nil
	}
	d := DomainKey(h)
	if d == "" {
		return "", "", "", fmt.Errorf("arena scope: 无效地址 %q", host)
	}
	return "subdomain", d, "", nil
}

// RevokeArenaScope 按 attempt 收回它登记过的全部范围行，返回删除行数。
func (d *DB) RevokeArenaScope(attemptID int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM task_scope WHERE attempt_id=$1 AND source=$2`,
		attemptID, TaskScopeSourceArena)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListArenaScopes 列 attempt 登记过的范围行（管理界面回显与测试用）。
func (d *DB) ListArenaScopes(attemptID int64) ([]TaskScope, error) {
	rows, err := d.Query(`SELECT id, task_id, kind, COALESCE(domain,''), COALESCE(net::text,''),
       source, COALESCE(reason,'')
FROM task_scope WHERE attempt_id=$1 AND source=$2 ORDER BY id`, attemptID, TaskScopeSourceArena)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskScope{}
	for rows.Next() {
		var t TaskScope
		if err := rows.Scan(&t.ID, &t.TaskID, &t.Kind, &t.Domain, &t.Net, &t.Source, &t.Reason); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TasksBoundToArenaAttempt 列题卡 arena 段引用该 attempt 的存活任务。
func (d *DB) TasksBoundToArenaAttempt(attemptID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT id FROM tasks
WHERE deleted_at IS NULL AND challenge_card->'arena'->>'attempt_db_id' = $1
ORDER BY id`, strconv.FormatInt(attemptID, 10))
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
