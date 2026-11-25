package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// 统一解题协作运行扩展行（计划 2026-11-23 U1 / KTD1/KTD2/KTD7/KTD10）。
// 与 agent_sessions 一对一；角色快照只存配置摘要（剔除 key），不存原始 key。
// 本文件由 U1 冻结；U2/U4 只消费，不改 schema。

// 策略常量与 executor 包对齐（避免 db 反向依赖 executor，字面值一致）。
const (
	StrategyPlannerWorker = "planner_worker"
	StrategyDirectCLI     = "direct_cli"
)

// ErrStaleAssignment 表示领取代次失效（旧 generation/旧 epoch 的迟到调用）。
var ErrStaleAssignment = errors.New("stale assignment generation")

// ErrRunStopped 表示运行已停止，拒绝新领取/写入/模型调用。
var ErrRunStopped = errors.New("collaborative run stopped")

// RoleProfileSnapshot 是 admission 解析后的角色 profile 快照（KTD7）。
// ConfigDigest 是规范化配置剔除 key 后的 sha256；用于运行期比对轮换。
type RoleProfileSnapshot struct {
	ProfileID    int64     `json:"profile_id"`
	UpdatedAt    time.Time `json:"updated_at"`
	ConfigDigest string    `json:"config_digest"`
	Format       string    `json:"format"`
	Model        string    `json:"model"`
}

// CollaborativeRun 镜像 collaborative_runs 表。
type CollaborativeRun struct {
	SessionID        int64
	Strategy         string
	PlannerProfileID int64
	PlannerSnapshot  RoleProfileSnapshot
	WorkerProfileID  int64
	WorkerSnapshot   RoleProfileSnapshot
	WorkerLimit      int
	PlanningOwner    string
	PlanningEpoch    int64
	PlanningExpiry   *time.Time
	Budget           json.RawMessage
}

// CreateCollaborativeRun 插入运行扩展行（session_id 主键，重复即冲突）。
func (d *DB) CreateCollaborativeRun(r CollaborativeRun) error {
	if r.Strategy != StrategyPlannerWorker && r.Strategy != StrategyDirectCLI {
		return errors.New("未知解题策略")
	}
	if r.WorkerLimit <= 0 {
		r.WorkerLimit = 1
	}
	ps, err := json.Marshal(r.PlannerSnapshot)
	if err != nil {
		return err
	}
	ws, err := json.Marshal(r.WorkerSnapshot)
	if err != nil {
		return err
	}
	budget := r.Budget
	if len(budget) == 0 {
		budget = json.RawMessage(`{}`)
	}
	_, err = d.Exec(`INSERT INTO collaborative_runs
		(session_id, strategy, planner_profile_id, planner_snapshot, worker_profile_id, worker_snapshot,
		 worker_limit, planning_owner, planning_epoch, planning_expiry, budget)
		VALUES ($1,$2,NULLIF($3,0),$4,NULLIF($5,0),$6,$7,$8,$9,$10,$11)`,
		r.SessionID, r.Strategy, r.PlannerProfileID, ps, r.WorkerProfileID, ws,
		r.WorkerLimit, r.PlanningOwner, r.PlanningEpoch, r.PlanningExpiry, budget)
	return err
}

// CollaborativeRunBySession 读取运行扩展行；不存在返回 sql.ErrNoRows。
func (d *DB) CollaborativeRunBySession(sessionID int64) (*CollaborativeRun, error) {
	var r CollaborativeRun
	var ps, ws []byte
	var plannerID, workerID sql.NullInt64
	err := d.QueryRow(`SELECT session_id, strategy, planner_profile_id, planner_snapshot,
		worker_profile_id, worker_snapshot, worker_limit, planning_owner, planning_epoch, planning_expiry, budget
		FROM collaborative_runs WHERE session_id=$1`, sessionID).
		Scan(&r.SessionID, &r.Strategy, &plannerID, &ps, &workerID, &ws,
			&r.WorkerLimit, &r.PlanningOwner, &r.PlanningEpoch, &r.PlanningExpiry, &r.Budget)
	if err != nil {
		return nil, err
	}
	r.PlannerProfileID = plannerID.Int64
	r.WorkerProfileID = workerID.Int64
	if err := json.Unmarshal(ps, &r.PlannerSnapshot); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(ws, &r.WorkerSnapshot); err != nil {
		return nil, err
	}
	return &r, nil
}

// AcquirePlanningLease 以 CAS 取得唯一规划租约（KTD2）。仅当当前无活跃规划租约
// （owner 空或已过期）时写入新 owner/epoch/expiry；否则返回 false。
func (d *DB) AcquirePlanningLease(sessionID int64, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	res, err := d.Exec(`UPDATE collaborative_runs
		SET planning_owner=$2, planning_epoch=$3, planning_expiry=now()+make_interval(secs => $4)
		WHERE session_id=$1 AND (planning_owner='' OR planning_expiry IS NULL OR planning_expiry < now())`,
		sessionID, owner, epoch, int(ttl.Seconds()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RenewPlanningLease 续规划租约；owner/epoch 不匹配或已过期返回 false。
func (d *DB) RenewPlanningLease(sessionID int64, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	res, err := d.Exec(`UPDATE collaborative_runs
		SET planning_expiry=now()+make_interval(secs => $4)
		WHERE session_id=$1 AND planning_owner=$2 AND planning_epoch=$3 AND planning_expiry >= now()`,
		sessionID, owner, epoch, int(ttl.Seconds()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleasePlanningLease 显式释放规划租约（取消/停止 planner 时），owner+epoch fencing
// 幂等：仅当前持有者能释放，清空 owner/epoch/expiry 使同题重派可立即重新 acquire，
// 不必等 TTL 过期。旧 holder 迟到释放不影响新 holder（owner/epoch 不匹配）。
func (d *DB) ReleasePlanningLease(sessionID int64, owner string, epoch int64) (bool, error) {
	res, err := d.Exec(`UPDATE collaborative_runs
		SET planning_owner='', planning_epoch=0, planning_expiry=NULL
		WHERE session_id=$1 AND planning_owner=$2 AND planning_epoch=$3`,
		sessionID, owner, epoch)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// CheckPlanningLeaseTx 在给定事务内校验协作运行的规划租约仍由 (owner, epoch) 持有且未过期，
// 同时核对会话仍处于活跃代次。用于绑定发起 planner 不可变运行身份的事务级写围栏（KTD2）。
func CheckPlanningLeaseTx(tx *sql.Tx, sessionID int64, owner string, epoch int64) error {
	if tx == nil || sessionID <= 0 || owner == "" || epoch <= 0 {
		return ErrRunStopped
	}
	var held bool
	err := tx.QueryRow(`SELECT cr.planning_owner=$2 AND cr.planning_epoch=$3 AND cr.planning_expiry > now()
			AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=$3
		FROM collaborative_runs cr
		JOIN agent_sessions s ON s.id=cr.session_id
		WHERE cr.session_id=$1`, sessionID, owner, epoch).Scan(&held)
	if err != nil || !held {
		return ErrRunStopped
	}
	return nil
}

// PlanningGuardFor 返回固定绑定 (sessionID, owner, epoch) 不可变身份的事务级规划守卫闭包。
func PlanningGuardFor(sessionID int64, owner string, epoch int64) func(tx *sql.Tx) error {
	return func(tx *sql.Tx) error {
		return CheckPlanningLeaseTx(tx, sessionID, owner, epoch)
	}
}