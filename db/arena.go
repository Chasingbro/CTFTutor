package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Cyber Arena attempt 持久层（计划 §3.4）。attempt 是比赛级会话，一次 attempt
// 服务多个任务；任务只通过题卡 arena 段引用 attempt_db_id。
const (
	ArenaAttemptActive = "active"
	ArenaAttemptClosed = "closed"

	// TaskScopeSourceArena 标记「由平台 attempt 响应声明」的范围行。
	TaskScopeSourceArena = "arena-attempt"
)

var (
	// ErrArenaAttemptClosed 表示 attempt 已进入终态。终态之后任何新的范围登记都必须
	// 失败，否则 close 收回的授权可以被重试重新挂回来。
	ErrArenaAttemptClosed = errors.New("arena attempt 已关闭")

	// ErrArenaScopeConflict 表示同一个 (task,kind,domain,net) 已被其它来源或其它
	// attempt 占用。uq_task_scope_v2 不含 source/attempt_id，静默 DO NOTHING 会把
	// 本次 attempt 的来源关联吞掉，之后收回别处又会连带删掉这一行。
	ErrArenaScopeConflict = errors.New("task scope 已被其它来源占用")

	// ErrArenaTaskRebindForbidden 表示任务已绑定到另一个 attempt。改绑需要同事务
	// 收回旧 attempt 的范围行，本轮不做；绑定事务整体回滚，题卡保持原值。
	ErrArenaTaskRebindForbidden = errors.New("任务已绑定其它 arena attempt，本轮不支持改绑")

	// ErrArenaSourceMismatch 表示建题写入的来源段（比赛/题号/unique_code）与本次
	// 绑定请求或目标 attempt 的身份不一致。绑定会照原样把它记进题卡并据目标 attempt
	// 登记 scope，来源与实际上下文矛盾的题卡不能生成。
	ErrArenaSourceMismatch = errors.New("题卡来源与绑定 attempt 不一致")

	// ErrArenaTaskNotFound 表示待绑定的任务不存在或已软删。
	ErrArenaTaskNotFound = errors.New("任务不存在")
)

// ArenaBinding 是一条「把任务题卡 arena 段指向本次 attempt」的绑定请求。
type ArenaBinding struct {
	TaskID      int64
	ChallengeID string
	UniqueCode  string
}

// ArenaBindingPlan 是 create 的本地落地批次：题卡写入与范围登记必须同事务提交，
// 任一条失败整批回滚，避免留下「题卡指向 attempt 但没有对应授权」的残留。
type ArenaBindingPlan struct {
	AttemptID int64
	Bindings  []ArenaBinding
	Hosts     []string
	// Validate 在任务行锁内复核调用方对该任务的权限；nil 表示不校验。
	Validate func(taskID int64) error
}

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

// ArenaAttemptWindow 是调度侧的 attempt 窗口视图。Remaining 为 nil 表示
// expires_at 缺失（窗口不可验证，按「装不下一次尝试」处理）；剩余秒数由数据库
// 时钟算出，避免宿主时钟偏移把未过期判成过期。
type ArenaAttemptWindow struct {
	Status    string
	ExpiresAt *time.Time
	Remaining *float64
}

// ArenaAttemptWindow 读取 attempt 的调度窗口（建批之后的运行期复核用）。
func (d *DB) ArenaAttemptWindow(attemptID int64) (ArenaAttemptWindow, error) {
	var (
		w   ArenaAttemptWindow
		exp sql.NullTime
		rem sql.NullFloat64
	)
	err := d.QueryRow(`SELECT status, expires_at, EXTRACT(EPOCH FROM (expires_at - now()))
FROM arena_attempts WHERE id=$1`, attemptID).Scan(&w.Status, &exp, &rem)
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("arena attempt #%d 不存在", attemptID)
	}
	if err != nil {
		return w, err
	}
	if exp.Valid {
		t := exp.Time
		w.ExpiresAt = &t
	}
	if rem.Valid {
		v := rem.Float64
		w.Remaining = &v
	}
	return w, nil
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

// lockArenaAttemptTx 在事务内锁住 attempt 行并确认它仍是 active，返回它的比赛 id。
// 行锁让「登记范围」与「关闭并收回」互斥，消除 close 先删完、在途请求后写入的窗口；
// 比赛 id 与状态同一次读取，绑定用它核验来源身份而不必另开查询。
func lockArenaAttemptTx(tx *sql.Tx, attemptID int64) (string, error) {
	var status, competitionID string
	err := tx.QueryRow(`SELECT status, competition_id FROM arena_attempts WHERE id=$1 FOR UPDATE`, attemptID).
		Scan(&status, &competitionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("arena attempt #%d 不存在", attemptID)
	}
	if err != nil {
		return "", err
	}
	if status != ArenaAttemptActive {
		return "", ErrArenaAttemptClosed
	}
	return competitionID, nil
}

// arenaAttemptLockKeyBase 是 attempt 级互斥的键空间基址；实际键 = base + attempt id。
// 与其它 advisory lock 键空间（schema 迁移、技能提案、执行环境）互不重叠。
const arenaAttemptLockKeyBase = int64(0x4172_6e54) // "ArnT"

// LockArenaAttempt 用 PostgreSQL 会话级 advisory lock 串行化同一 attempt 的
// 准备/启动/关闭：进程内互斥只能同实例生效，跨实例部署下 start 与 close 会各自
// 通过预检再各自落地。锁钉在单独 checkout 的连接上，release 必须由同一个会话执行。
// 调用方在返回的释放函数上 defer 一次即可（连接关闭也会释放锁）。
func (d *DB) LockArenaAttempt(ctx context.Context, attemptID int64) (func(), error) {
	if attemptID <= 0 {
		return func() {}, nil
	}
	conn, err := d.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	key := arenaAttemptLockKeyBase + attemptID
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("arena attempt lock: %w", err)
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, key)
		_ = conn.Close()
	}, nil
}

// CloseAttempt 把 attempt 置为终态并删除它登记过的范围行，返回删除行数。
// 状态更新与范围删除必须同锁同事务：否则 close 与在途的范围登记交错时，
// 终态 attempt 下会残留平台声明地址的授权。幂等：已关闭的行保持原 closed_at。
func (d *DB) CloseAttempt(id int64) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	err = tx.QueryRow(`SELECT status FROM arena_attempts WHERE id=$1 FOR UPDATE`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("arena attempt #%d 不存在", id)
	}
	if err != nil {
		return 0, err
	}
	if status != ArenaAttemptClosed {
		if _, err := tx.Exec(`UPDATE arena_attempts
SET status=$2, closed_at=COALESCE(closed_at, now())
WHERE id=$1`, id, ArenaAttemptClosed); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`DELETE FROM task_scope WHERE attempt_id=$1 AND source=$2`,
		id, TaskScopeSourceArena)
	if err != nil {
		return 0, err
	}
	revoked, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return revoked, nil
}

// AddArenaScope 把平台声明的靶场地址登记到任务范围（source='arena-attempt'）。
// host 允许裸域名/裸 IP/CIDR；带端口的 host:port 只取 host。返回是否新增一行。
func (d *DB) AddArenaScope(taskID, attemptID int64, host string) (bool, error) {
	added, err := d.AddArenaScopes([]int64{taskID}, attemptID, []string{host})
	if err != nil {
		return false, err
	}
	return added > 0, nil
}

// AddArenaScopes 在同一个 attempt 行锁事务内登记多任务/多端点的范围行。
// attempt 非 active 直接返回 ErrArenaAttemptClosed；同一 key 已被其它来源或其它
// attempt 占用返回 ErrArenaScopeConflict 并整体回滚，而不是静默跳过。
func (d *DB) AddArenaScopes(taskIDs []int64, attemptID int64, hosts []string) (int, error) {
	if attemptID <= 0 {
		return 0, errors.New("arena scope: attempt_id 不能为空")
	}
	for _, taskID := range taskIDs {
		if taskID <= 0 {
			return 0, errors.New("arena scope: task_id 不能为空")
		}
	}
	if len(taskIDs) == 0 || len(hosts) == 0 {
		return 0, nil
	}
	planned, err := planArenaScopeRows(taskIDs, hosts)
	if err != nil {
		return 0, err
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := lockArenaAttemptTx(tx, attemptID); err != nil {
		return 0, err
	}
	added, err := insertArenaScopeRows(tx, planned, attemptID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return added, nil
}

// ApplyArenaBindings 是 create 的本地落地：锁 attempt 复核 active → 逐个锁住任务行
// 校验归属与改绑禁止 → 写题卡 arena 段 → 登记全部范围行，全部在同一事务里提交。
//
// 平台调用不进这个事务。任何一步失败整批回滚：范围冲突或终态拒绝之后不会留下
// 指向该 attempt 的题卡，也不会出现多任务批次只改了前几个任务的情况。
// 并发首次绑定同一任务时任务行锁把它们串行化，后到者读到已提交的 arena 段并
// 返回 ErrArenaTaskRebindForbidden，而不是两边都写成功。
func (d *DB) ApplyArenaBindings(plan ArenaBindingPlan) (int, error) {
	if plan.AttemptID <= 0 {
		return 0, errors.New("arena binding: attempt_id 不能为空")
	}
	bindings, taskIDs, err := normalizeArenaBindings(plan.Bindings)
	if err != nil {
		return 0, err
	}
	if len(bindings) == 0 {
		return 0, nil
	}
	planned, err := planArenaScopeRows(taskIDs, plan.Hosts)
	if err != nil {
		return 0, err
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	attemptCompetition, err := lockArenaAttemptTx(tx, plan.AttemptID)
	if err != nil {
		return 0, err
	}
	for _, b := range bindings {
		card, err := lockTaskChallengeCardTx(tx, b.TaskID)
		if err != nil {
			return 0, err
		}
		if plan.Validate != nil {
			if err := plan.Validate(b.TaskID); err != nil {
				return 0, err
			}
		}
		switch {
		case card.Arena == nil:
			card.Arena = &ArenaAttemptRef{
				AttemptDBID: plan.AttemptID,
				ChallengeID: strings.TrimSpace(b.ChallengeID),
				UniqueCode:  strings.TrimSpace(b.UniqueCode),
			}
			if err := setTaskChallengeCardTx(tx, b.TaskID, card); err != nil {
				return 0, err
			}
		case card.Arena.AttemptDBID == 0:
			// 建题链路（P5）先写入来源段（competition/challenge/unique_code），
			// 此时 attempt 未建。0→非0 是真正的绑定：来源必须与目标 attempt 及请求
			// 同一身份，否则题卡来源与 attempt 上下文自相矛盾（scope 也会按错误比赛
			// 登记）。冲突整批回滚，不覆盖来源去掩盖不一致。
			if err := CheckArenaSourceMatches(attemptCompetition, card.Arena, b); err != nil {
				return 0, err
			}
			card.Arena.AttemptDBID = plan.AttemptID
			if v := strings.TrimSpace(b.ChallengeID); card.Arena.ChallengeID == "" && v != "" {
				card.Arena.ChallengeID = v
			}
			if v := strings.TrimSpace(b.UniqueCode); card.Arena.UniqueCode == "" && v != "" {
				card.Arena.UniqueCode = v
			}
			if err := setTaskChallengeCardTx(tx, b.TaskID, card); err != nil {
				return 0, err
			}
		case card.Arena.AttemptDBID == plan.AttemptID:
			// 同一 attempt 重复绑定：幂等，不重写题卡。
		default:
			return 0, fmt.Errorf("%w: task #%d 已绑定 attempt #%d",
				ErrArenaTaskRebindForbidden, b.TaskID, card.Arena.AttemptDBID)
		}
	}
	added, err := insertArenaScopeRows(tx, planned, plan.AttemptID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return added, nil
}

// CheckArenaSourceMatches 核验「建题写入的来源段」与本次绑定是否同一身份：比赛、
// 题号、unique_code 任一双方已知且不等即拒绝。unique_code 只在双方都非空时比较
// （建题链路可能没取到它，单边缺失不算冲突）。
//
// 绑定在事务内复核；调用方也可以在平台调用之前先跑一遍，避免为一次注定失败的
// 绑定消耗平台副作用。预检读到的值可能在事务前被改动，事务内那次才算数。
func CheckArenaSourceMatches(attemptCompetitionID string, card *ArenaAttemptRef, b ArenaBinding) error {
	if card == nil {
		return nil
	}
	attemptComp := strings.TrimSpace(attemptCompetitionID)
	if src := strings.TrimSpace(card.CompetitionID); src != "" && attemptComp != "" && src != attemptComp {
		return fmt.Errorf("%w: task #%d 来源比赛 %q 与 attempt 比赛 %q 不一致",
			ErrArenaSourceMismatch, b.TaskID, src, attemptComp)
	}
	reqChallenge := strings.TrimSpace(b.ChallengeID)
	if src := strings.TrimSpace(card.ChallengeID); src != "" && reqChallenge != "" && src != reqChallenge {
		return fmt.Errorf("%w: task #%d 来源题号 %q 与绑定请求 %q 不一致",
			ErrArenaSourceMismatch, b.TaskID, src, reqChallenge)
	}
	srcCode, reqCode := strings.TrimSpace(card.UniqueCode), strings.TrimSpace(b.UniqueCode)
	if srcCode != "" && reqCode != "" && srcCode != reqCode {
		return fmt.Errorf("%w: task #%d 来源 unique_code 与绑定请求不一致", ErrArenaSourceMismatch, b.TaskID)
	}
	return nil
}

// normalizeArenaBindings 校验并去重绑定请求，按 task_id 升序返回：同一批次内
// 的任务行锁顺序固定，与并发批次的加锁顺序一致，避免交叉等待。
func normalizeArenaBindings(in []ArenaBinding) ([]ArenaBinding, []int64, error) {
	seen := make(map[int64]bool, len(in))
	out := make([]ArenaBinding, 0, len(in))
	for _, b := range in {
		if b.TaskID <= 0 {
			return nil, nil, errors.New("arena binding: task_id 必须为正整数")
		}
		if strings.TrimSpace(b.ChallengeID) == "" {
			return nil, nil, fmt.Errorf("arena binding: task #%d challenge_id 不能为空", b.TaskID)
		}
		if seen[b.TaskID] {
			continue
		}
		seen[b.TaskID] = true
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskID < out[j].TaskID })
	taskIDs := make([]int64, 0, len(out))
	for _, b := range out {
		taskIDs = append(taskIDs, b.TaskID)
	}
	return out, taskIDs, nil
}

// planArenaScopeRows 把 (任务 × 地址) 展开成待插入行，写入前先完成分类校验。
func planArenaScopeRows(taskIDs []int64, hosts []string) ([]arenaScopeRow, error) {
	planned := make([]arenaScopeRow, 0, len(taskIDs)*len(hosts))
	for _, taskID := range taskIDs {
		for _, host := range hosts {
			kind, domain, network, err := classifyArenaScopeHost(host)
			if err != nil {
				return nil, err
			}
			planned = append(planned, arenaScopeRow{taskID: taskID, kind: kind, domain: domain, network: network})
		}
	}
	return planned, nil
}

// insertArenaScopeRows 在已持有 attempt 行锁的事务里登记范围行：同 attempt 重复
// 登记幂等跳过，被其它来源/attempt 占用返回 ErrArenaScopeConflict（唯一索引
// 23505 归一为同一错误）。
func insertArenaScopeRows(tx *sql.Tx, planned []arenaScopeRow, attemptID int64) (int, error) {
	added := 0
	for _, row := range planned {
		var (
			existID      int64
			existSource  string
			existAttempt int64
		)
		var domainVal, netVal any
		if row.domain != "" {
			domainVal = row.domain
		}
		if row.network != "" {
			netVal = row.network
		}
		err := tx.QueryRow(`SELECT id, source, COALESCE(attempt_id,0) FROM task_scope
WHERE task_id=$1 AND kind=$2 AND domain IS NOT DISTINCT FROM $3
  AND net IS NOT DISTINCT FROM $4::cidr
FOR UPDATE`, row.taskID, row.kind, domainVal, netVal).
			Scan(&existID, &existSource, &existAttempt)
		switch {
		case err == nil:
			if existSource == TaskScopeSourceArena && existAttempt == attemptID {
				continue // 同一 attempt 重复登记：幂等，不新增行。
			}
			return 0, fmt.Errorf("%w: task #%d %s 已由 source=%s attempt=%d 占用",
				ErrArenaScopeConflict, row.taskID, row.kind, existSource, existAttempt)
		case errors.Is(err, sql.ErrNoRows):
		default:
			return 0, err
		}
		_, err = tx.Exec(`INSERT INTO task_scope(task_id, kind, domain, net, source, reason, attempt_id)
VALUES ($1,$2,$3,$4::cidr,$5,$6,$7)`,
			row.taskID, row.kind, domainVal, netVal, TaskScopeSourceArena,
			fmt.Sprintf("平台 attempt #%d 声明", attemptID), attemptID)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return 0, fmt.Errorf("%w: task #%d %s", ErrArenaScopeConflict, row.taskID, row.kind)
			}
			return 0, err
		}
		added++
	}
	return added, nil
}

// arenaScopeRow 是待插入的一行范围（已归一化的 kind/domain/net）。
type arenaScopeRow struct {
	taskID  int64
	kind    string
	domain  string
	network string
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

// TasksBoundToArenaAttemptIncludingDeleted 同 TasksBoundToArenaAttempt，但不排除
// 软删除的任务：收口按任务名兜底回收容器时，软删任务的容器名照旧有效，不能因为
// deleted_at 非空而漏掉（否则 close 会宣称成功、容器却带着出口凭据留下）。
func (d *DB) TasksBoundToArenaAttemptIncludingDeleted(attemptID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT id FROM tasks
WHERE challenge_card->'arena'->>'attempt_db_id' = $1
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
