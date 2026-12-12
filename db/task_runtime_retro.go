package db

// 任务运行复盘（计划 2026-12-11-task-retro-center，6A）。
//
// 证据只来自 db/task_audit.go 写入的 task_runtime_audit ledger：本文件只读已提交
// 的规则/计数/证据编号与覆盖状态，不扫描 activity，不读命令、工具输出、题面、
// 凭据，也不纳入模型排序列。ledger 的 count 是最近一次观察窗口内的计数，不是
// 历史累计；覆盖不足只标注为未知，绝不当作「确认无异常」。快照在创建事务内
// 一次读成，任务资格（owner / status / paused / deleted_at）与证据来自同一事务，
// 并在事务内对 tasks 行加共享锁，保证插入前状态不会被并发恢复/删除改写。
//
// 报告不可变：写入后只有建议的人工采纳/验证状态可条件更新，快照内容不改写。
// 同一 (task_id, evidence_digest) 唯一，重复或并发创建返回同一报告；证据内容、
// 状态、覆盖率或规则版本变化会得到新的摘要与新的报告版本。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	// 证据状态：available=至少有一条已持久化证据；insufficient=无证据，禁止确定诊断。
	RuntimeRetroEvidenceAvailable    = "available"
	RuntimeRetroEvidenceInsufficient = "insufficient"

	// 资格原因：与跨端契约一致。
	RuntimeRetroReasonPaused   = "paused"
	RuntimeRetroReasonTerminal = "terminal"
	RuntimeRetroReasonRunning  = "running"
	RuntimeRetroReasonNotFound = "not_found"

	// 创建结果：created=新报告；existing=同一快照已有报告。
	RuntimeRetroOutcomeCreated  = "created"
	RuntimeRetroOutcomeExisting = "existing"

	// 建议状态：采纳与验证分开，必须先采纳才能验证。
	RuntimeRetroAdoptionPending  = "pending"
	RuntimeRetroAdoptionAdopted  = "adopted"
	RuntimeRetroAdoptionRejected = "rejected"

	RuntimeRetroVerificationUnverified = "unverified"
	RuntimeRetroVerificationVerified   = "verified"
	RuntimeRetroVerificationFailed     = "failed"

	// 建议更新结果。
	RuntimeRetroUpdateUpdated  = "updated"
	RuntimeRetroUpdateNotFound = "not_found"
	RuntimeRetroUpdateConflict = "conflict"
)

var (
	// ErrRuntimeRetroNotFound 表示任务不存在、已删除或不属于该用户（对外统一 404）。
	ErrRuntimeRetroNotFound = errors.New("runtime retro task not found")
	// ErrRuntimeRetroIneligible 表示任务未暂停且未进入生命周期终态。
	ErrRuntimeRetroIneligible = errors.New("runtime retro task is not paused or terminal")
)

// TaskRuntimeRetroGate 是任务资格快照（只读 tasks 元数据，不读活动内容）。
type TaskRuntimeRetroGate struct {
	TaskID   int64
	OwnerID  int64
	Status   string
	Paused   bool
	Eligible bool
	Reason   string
}

// RuntimeRetroEvidence 是快照内的一条证据。
//
// EvidenceID 是任务内稳定的分类身份（ledger.evidence_id），Category 是封闭规则
// 类别（rule_id）。EventID 只在该证据确有原始事件（ledger.source_event_id>0）
// 时非空；observation_gap 等没有具体来源的证据必须是 null，不得拿 ledger 行号
// 或其它内部主键冒充事件编号。
type RuntimeRetroEvidence struct {
	EventID    *int64 `json:"event_id"`
	EvidenceID string `json:"evidence_id"`
	Category   string `json:"category"`
	Count      int    `json:"count"`
}

// RuntimeRetroRecommendation 是一条服务端固定白名单建议及其人工标注状态。
type RuntimeRetroRecommendation struct {
	Key               string `json:"key"`
	Title             string `json:"title"`
	Action            string `json:"action"`
	Verification      string `json:"verification"`
	AdoptionState     string `json:"adoption_state"`
	VerificationState string `json:"verification_state"`
}

// RuntimeRetroSummary 是列表项。
type RuntimeRetroSummary struct {
	ID            int64
	TaskID        int64
	CreatedAt     time.Time
	EvidenceState string
}

// RuntimeRetroReport 是详情快照（不可变证据 + 建议当前标注）。
type RuntimeRetroReport struct {
	ID              int64
	TaskID          int64
	CreatedAt       time.Time
	EvidenceState   string
	TaskStatus      string
	EvidenceVersion string
	Coverage        string
	WindowMinID     int64
	WindowMaxID     int64
	WindowSize      int
	WindowDigest    string
	Evidence        []RuntimeRetroEvidence
	Recommendations []RuntimeRetroRecommendation
}

// runtimeRetroSnapshot 是同一 ledger/state 查询读出的冻结快照原料。
// Version 取 state 里真实持久化的 rule_version（与 ledger 行一致），不由请求
// 时钟或常量伪造。state 记录的 task_status/task_paused 用于在创建事务内与已锁
// 任务行比对，判断这份观测是否仍对应当前任务时隙。
type runtimeRetroSnapshot struct {
	Evidence     []RuntimeRetroEvidence
	Coverage     string
	Version      string
	WindowMinID  int64
	WindowMaxID  int64
	WindowSize   int
	WindowDigest string
	HasState     bool
	StateStatus  string
	StatePaused  bool
	VersionDiff  bool // ledger 行版本与 state 版本不一致
}

// runtimeRetroTemplate 是固定白名单建议模板；按命中的证据类别输出，不自由生成。
type runtimeRetroTemplate struct {
	RuleID       string
	Key          string
	Title        string
	Action       string
	Verification string
}

// 模板措辞只描述可观察证据与防御性核查方向，不断言因果、不生成利用路径。
var runtimeRetroTemplates = []runtimeRetroTemplate{
	{
		RuleID:       TaskAuditRuleToolFailure,
		Key:          "tool_reliability",
		Title:        "工具链可靠性",
		Action:       "回看工具失败出现的阶段与可复现步骤，确认是否存在重复调用、超时或环境依赖。",
		Verification: "在同类合成任务重放该阶段，比较失败计数与耗时，确认改进可重复。",
	},
	{
		RuleID:       TaskAuditRulePermissionBlock,
		Key:          "scope_boundary",
		Title:        "授权边界与权限阻断",
		Action:       "核对被拒绝的调用是否落在任务授权范围外，确认 scope 登记与探针判断一致。",
		Verification: "用同一授权范围重放一次探针校验，确认越界目标仍被拒绝。",
	},
	{
		RuleID:       TaskAuditRuleRunInterrupted,
		Key:          "run_stability",
		Title:        "运行中断恢复",
		Action:       "记录中断发生时的运行阶段与恢复方式，检查是否有可重复的中断前兆。",
		Verification: "在隔离环境模拟同类中断，确认恢复步骤与状态对账结果一致。",
	},
	{
		RuleID:       TaskAuditRuleHighCallVolume,
		Key:          "context_economy",
		Title:        "调用与上下文开销",
		Action:       "检查是否存在重复上下文或重复思考步骤，评估可合并的观察批次。",
		Verification: "对比调整前后同类任务的调用计数，确认开销下降且结果未退化。",
	},
	{
		RuleID:       TaskAuditRuleObservationGap,
		Key:          "evidence_coverage",
		Title:        "证据覆盖缺口",
		Action:       "审计窗口被截断，部分活动未被投影；记录缺口范围，勿据此补写原始轨迹。",
		Verification: "确认后续审计轮次把覆盖状态推进为 complete 后，再复核建议依据。",
	},
}

// TaskRuntimeRetroEligibility 读取任务资格快照；任务不存在或已删除返回 (nil, nil)。
// 只读 tasks 元数据列，不解锁或改动任何运行入口。
func (d *DB) TaskRuntimeRetroEligibility(ctx context.Context, taskID int64) (*TaskRuntimeRetroGate, error) {
	var owner sql.NullInt64
	g := TaskRuntimeRetroGate{TaskID: taskID}
	err := d.QueryRowContext(ctx,
		`SELECT status, paused, owner_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`,
		taskID).Scan(&g.Status, &g.Paused, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g.OwnerID = normalizeTaskOwner(owner)
	g.Eligible, g.Reason = runtimeRetroEligibility(g.Status, g.Paused)
	return &g, nil
}

// normalizeTaskOwner 与 taskOwnerID 的服务端约定一致：未设归属的历史任务按 id=1。
func normalizeTaskOwner(owner sql.NullInt64) int64 {
	if !owner.Valid || owner.Int64 <= 0 {
		return 1
	}
	return owner.Int64
}

// runtimeRetroEligibility 是纯函数：持久化暂停优先于状态；终态取 IsTerminal。
// 单个 Work 或 intent 停止不在本判定内。
func runtimeRetroEligibility(status string, paused bool) (bool, string) {
	switch {
	case paused:
		return true, RuntimeRetroReasonPaused
	case IsTerminal(status):
		return true, RuntimeRetroReasonTerminal
	default:
		return false, RuntimeRetroReasonRunning
	}
}

// CreateTaskRuntimeRetro 在一个事务内完成 资格校验 → 一致性证据读取 → 快照插入。
// 返回报告 ID 与 created（false=同一快照已存在）。同一快照重复或并发创建得到
// 同一报告；对 tasks 行加 FOR SHARE，恢复/删除会被阻塞到本事务结束。
func (d *DB) CreateTaskRuntimeRetro(ctx context.Context, taskID, viewerID int64) (int64, bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var owner sql.NullInt64
	var status string
	var paused bool
	err = tx.QueryRowContext(ctx,
		`SELECT status, paused, owner_id FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR SHARE`,
		taskID).Scan(&status, &paused, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, ErrRuntimeRetroNotFound
	}
	if err != nil {
		return 0, false, err
	}
	if normalizeTaskOwner(owner) != viewerID {
		return 0, false, ErrRuntimeRetroNotFound
	}
	if eligible, _ := runtimeRetroEligibility(status, paused); !eligible {
		return 0, false, ErrRuntimeRetroIneligible
	}

	snap, err := readRuntimeRetroEvidenceTx(ctx, tx, taskID)
	if err != nil {
		return 0, false, err
	}
	// 在已锁任务行的同一事务里核对快照元数据：state 的任务状态/暂停/规则版本
	// 必须与当前持久化值一致。缺失（旧行）或不一致 → 覆盖降级 unknown，证据
	// 仅作有来源的有界历史保留，不当作当前结论。
	consistent := snap.HasState && !snap.VersionDiff &&
		snap.StateStatus == status && snap.StatePaused == paused &&
		snap.Version == TaskAuditRuleVersion
	coverage := snap.Coverage
	if !consistent {
		coverage = TaskAuditCoverageUnknown
	}
	snap.Coverage = coverage

	evidenceState := RuntimeRetroEvidenceAvailable
	if len(snap.Evidence) == 0 {
		evidenceState = RuntimeRetroEvidenceInsufficient
	}
	digest := runtimeRetroDigest(status, evidenceState, consistent, snap)
	payload, err := json.Marshal(snap.Evidence)
	if err != nil {
		return 0, false, err
	}

	var reportID int64
	err = tx.QueryRowContext(ctx, `
INSERT INTO task_runtime_retro_reports
    (task_id, owner_id, task_status, evidence_state, evidence_version, evidence_digest,
     coverage, window_min_id, window_max_id, window_size, window_digest, evidence)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (owner_id, task_id, evidence_digest) DO NOTHING
RETURNING id`,
		taskID, viewerID, status, evidenceState, snap.Version, digest,
		coverage, snap.WindowMinID, snap.WindowMaxID, snap.WindowSize, snap.WindowDigest,
		string(payload)).Scan(&reportID)
	if errors.Is(err, sql.ErrNoRows) {
		// 并发或历史已存在同一快照：读回既有报告，不追加建议。
		if err := tx.QueryRowContext(ctx, `
SELECT id FROM task_runtime_retro_reports
WHERE owner_id=$1 AND task_id=$2 AND evidence_digest=$3`,
			viewerID, taskID, digest).Scan(&reportID); err != nil {
			return 0, false, err
		}
		if err := tx.Commit(); err != nil {
			return 0, false, err
		}
		return reportID, false, nil
	}
	if err != nil {
		return 0, false, err
	}

	for _, rec := range buildRuntimeRetroRecommendations(snap.Evidence, coverage) {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_runtime_retro_recommendations
    (report_id, rec_key, title, action, verification, adoption_state, verification_state)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			reportID, rec.Key, rec.Title, rec.Action, rec.Verification,
			RuntimeRetroAdoptionPending, RuntimeRetroVerificationUnverified); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return reportID, true, nil
}

// readRuntimeRetroEvidenceTx 在一次事务内用单条语句读取 ledger 的有序投影、
// 真实规则版本与扫描窗口身份（state 的边界/摘要）：ledger 与 state 由审计端在
// 同一事务提交，单语句保证二者来自同一可见快照，不会拼出「旧证据 + 新窗口」这种
// 从未存在的组合。只 SELECT 白名单列（不含 model_rank/model_selected），不触碰
// activity 原文，也不用请求时钟合成身份。
func readRuntimeRetroEvidenceTx(ctx context.Context, tx *sql.Tx, taskID int64) (runtimeRetroSnapshot, error) {
	snap := runtimeRetroSnapshot{Coverage: TaskAuditCoverageUnknown, Evidence: []RuntimeRetroEvidence{}}
	rows, err := tx.QueryContext(ctx, `
SELECT COALESCE(s.coverage,'unknown'), s.task_id, COALESCE(s.task_status,''), COALESCE(s.task_paused,false), COALESCE(s.rule_version,''),
       s.window_min_id, s.window_max_id, s.window_size, COALESCE(s.window_digest,''),
       e.id, e.source_event_id, e.evidence_id, e.rule_id, e.rule_version, e.count
FROM (SELECT 1) AS anchor
LEFT JOIN task_runtime_audit_state s ON s.task_id = $1
LEFT JOIN task_runtime_audit e ON e.task_id = $1
ORDER BY e.rule_id NULLS LAST, e.evidence_id, e.id`, taskID)
	if err != nil {
		return snap, err
	}
	defer rows.Close()
	for rows.Next() {
		var stateID, id, sourceEvent, count, winMin, winMax, winSize sql.NullInt64
		var stateStatus, stateRuleVersion sql.NullString
		var statePaused sql.NullBool
		var evidenceID, ruleID, ruleVersion, winDigest sql.NullString
		if err := rows.Scan(&snap.Coverage, &stateID, &stateStatus, &statePaused, &stateRuleVersion,
			&winMin, &winMax, &winSize, &winDigest,
			&id, &sourceEvent, &evidenceID, &ruleID, &ruleVersion, &count); err != nil {
			return snap, err
		}
		snap.HasState = stateID.Valid
		snap.StateStatus = stateStatus.String
		snap.StatePaused = statePaused.Bool
		snap.Version = stateRuleVersion.String
		if winMin.Valid {
			snap.WindowMinID = winMin.Int64
		}
		if winMax.Valid {
			snap.WindowMaxID = winMax.Int64
		}
		if winSize.Valid {
			snap.WindowSize = int(winSize.Int64)
		}
		snap.WindowDigest = winDigest.String
		if !id.Valid {
			continue // 无 ledger 行：保留 state 窗口身份，证据为空。
		}
		if ruleVersion.Valid && ruleVersion.String != "" && ruleVersion.String != snap.Version {
			snap.VersionDiff = true
		}
		var eventID *int64
		if sourceEvent.Valid && sourceEvent.Int64 != 0 {
			v := sourceEvent.Int64
			eventID = &v
		}
		evID := evidenceID.String
		if evID == "" {
			evID = ruleID.String
		}
		snap.Evidence = append(snap.Evidence, RuntimeRetroEvidence{
			EventID: eventID, EvidenceID: evID, Category: ruleID.String, Count: int(count.Int64),
		})
	}
	if err := rows.Err(); err != nil {
		return snap, err
	}
	return snap, nil
}

// runtimeRetroDigest 摘要真实规则版本、任务状态、证据、有效覆盖、扫描窗口身份
// 与一致性标记；不含读取时间等变动量。状态/元数据不一致导致的降级也进入摘要，
// 因此降级快照与「一致的 unknown」不会互相顶替。事件为空的证据只按 evidence_id
// 参与，不借用行号。
func runtimeRetroDigest(status, evidenceState string, consistent bool, snap runtimeRetroSnapshot) string {
	h := sha256.New()
	snapshot := "stale"
	if consistent {
		snapshot = "current"
	}
	fmt.Fprintf(h, "version=%s\nstatus=%s\nevidence=%s\ncoverage=%s\nsnapshot=%s\nwindow=%d|%d|%d|%s\n",
		snap.Version, status, evidenceState, snap.Coverage, snapshot,
		snap.WindowMinID, snap.WindowMaxID, snap.WindowSize, snap.WindowDigest)
	for _, e := range snap.Evidence {
		event := "-"
		if e.EventID != nil {
			event = strconv.FormatInt(*e.EventID, 10)
		}
		fmt.Fprintf(h, "e=%s|%s|%s|%d\n", e.EvidenceID, e.Category, event, e.Count)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// buildRuntimeRetroRecommendations 按命中的证据类别返回固定白名单建议。
//
// Count 语义：ledger 的 count 是「最近一次观察窗口内」的匹配数，不是历史累计；
// 本函数只把它当作该窗口的可观察信号，不推断跨时间趋势。模型排序列
// (model_rank/model_selected) 不参与快照或建议——建议只由确定性证据驱动。
//
// 覆盖不足（coverage=partial）或被降级为 unknown 但有历史证据时，即使 ledger
// 没落 observation_gap 行，也补一条 evidence_coverage 建议，显式标注「窗口外
// 未知 / 证据可能已陈旧」。无证据返回空：这是明确的证据不足，不等于确认没有
// 异常，也不产生任何诊断。
func buildRuntimeRetroRecommendations(evidence []RuntimeRetroEvidence, coverage string) []RuntimeRetroRecommendation {
	present := make(map[string]struct{}, len(evidence))
	for _, e := range evidence {
		present[e.Category] = struct{}{}
	}
	out := []RuntimeRetroRecommendation{}
	for _, tpl := range runtimeRetroTemplates {
		hit := false
		if _, ok := present[tpl.RuleID]; ok {
			hit = true
		} else if tpl.RuleID == TaskAuditRuleObservationGap && len(evidence) > 0 && coverage != TaskAuditCoverageComplete {
			// 覆盖 partial 或被降级为 unknown 的历史证据：沿用既有缺口语义标注。
			hit = true
		}
		if !hit {
			continue
		}
		out = append(out, RuntimeRetroRecommendation{
			Key:               tpl.Key,
			Title:             tpl.Title,
			Action:            tpl.Action,
			Verification:      tpl.Verification,
			AdoptionState:     RuntimeRetroAdoptionPending,
			VerificationState: RuntimeRetroVerificationUnverified,
		})
	}
	return out
}

// ListTaskRuntimeRetros 只返回当前用户的报告；已删除任务或任务已换归属的报告
// 不外露（报告 owner 与当前任务 owner 必须一致）。
func (d *DB) ListTaskRuntimeRetros(ctx context.Context, ownerID int64) ([]RuntimeRetroSummary, error) {
	rows, err := d.QueryContext(ctx, `
SELECT r.id, r.task_id, r.created_at, r.evidence_state
FROM task_runtime_retro_reports r
JOIN tasks t ON t.id = r.task_id AND t.deleted_at IS NULL
WHERE r.owner_id = $1
  AND COALESCE(NULLIF(t.owner_id,0),1) = $1
ORDER BY r.created_at DESC, r.id DESC
LIMIT 500`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeRetroSummary{}
	for rows.Next() {
		var s RuntimeRetroSummary
		if err := rows.Scan(&s.ID, &s.TaskID, &s.CreatedAt, &s.EvidenceState); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetTaskRuntimeRetro 读取当前用户的一份报告与建议标注；越权、缺失、任务已删
// 或任务已换归属返回 (nil, nil)。旧版本快照缺 evidence_id 时按 category 兼容补齐
// （只补读出的结构，不改写已存 JSONB）。
func (d *DB) GetTaskRuntimeRetro(ctx context.Context, reportID, viewerID int64) (*RuntimeRetroReport, error) {
	var raw []byte
	rep := RuntimeRetroReport{}
	err := d.QueryRowContext(ctx, `
SELECT r.id, r.task_id, r.created_at, r.evidence_state, r.task_status, r.evidence_version,
       r.coverage, r.window_min_id, r.window_max_id, r.window_size, r.window_digest, r.evidence
FROM task_runtime_retro_reports r
JOIN tasks t ON t.id = r.task_id AND t.deleted_at IS NULL
WHERE r.id = $1 AND r.owner_id = $2
  AND COALESCE(NULLIF(t.owner_id,0),1) = $2`, reportID, viewerID).Scan(
		&rep.ID, &rep.TaskID, &rep.CreatedAt, &rep.EvidenceState, &rep.TaskStatus,
		&rep.EvidenceVersion, &rep.Coverage,
		&rep.WindowMinID, &rep.WindowMaxID, &rep.WindowSize, &rep.WindowDigest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rep.Evidence = []RuntimeRetroEvidence{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &rep.Evidence); err != nil {
			return nil, err
		}
	}
	for i := range rep.Evidence {
		if rep.Evidence[i].EvidenceID == "" {
			rep.Evidence[i].EvidenceID = rep.Evidence[i].Category
		}
		// 旧版本对无具体来源的证据（observation_gap）曾把 ledger 行号当 event_id
		// 存进 JSONB。冻结 JSON 绝不改写；只在读回内存里正则化为 null，保持与
		// 现合约一致。现代写入本身已是 null。
		if rep.Evidence[i].Category == TaskAuditRuleObservationGap {
			rep.Evidence[i].EventID = nil
			rep.Evidence[i].EvidenceID = TaskAuditRuleObservationGap
		}
	}
	recs, err := d.runtimeRetroRecommendations(ctx, reportID)
	if err != nil {
		return nil, err
	}
	rep.Recommendations = recs
	return &rep, nil
}

func (d *DB) runtimeRetroRecommendations(ctx context.Context, reportID int64) ([]RuntimeRetroRecommendation, error) {
	rows, err := d.QueryContext(ctx, `
SELECT rec_key, title, action, verification, adoption_state, verification_state
FROM task_runtime_retro_recommendations
WHERE report_id = $1
ORDER BY id`, reportID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeRetroRecommendation{}
	for rows.Next() {
		var r RuntimeRetroRecommendation
		if err := rows.Scan(&r.Key, &r.Title, &r.Action, &r.Verification,
			&r.AdoptionState, &r.VerificationState); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateTaskRuntimeRetroRecommendation 只条件更新一条建议的人工标注。
// field 取 "adoption" 或 "verification"；调用方已校验 value 属于封闭枚举。
// 返回 updated / not_found / conflict：
//   - 验证必须先采纳；取消采纳时把验证重置为 unverified；
//   - 状态机不满足（如未采纳就验证）返回 conflict，不写任何行。
func (d *DB) UpdateTaskRuntimeRetroRecommendation(ctx context.Context, reportID, viewerID int64, key, field, value string) (string, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int64
	err = tx.QueryRowContext(ctx, `
SELECT r.id
FROM task_runtime_retro_reports r
JOIN tasks t ON t.id = r.task_id
WHERE r.id = $1 AND r.owner_id = $2
  AND t.deleted_at IS NULL
  AND COALESCE(NULLIF(t.owner_id,0),1) = $2
FOR SHARE OF r, t`, reportID, viewerID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeRetroUpdateNotFound, nil
	}
	if err != nil {
		return "", err
	}

	var res sql.Result
	switch field {
	case "adoption":
		if value == RuntimeRetroAdoptionAdopted {
			res, err = tx.ExecContext(ctx, `
UPDATE task_runtime_retro_recommendations
SET adoption_state = $3, updated_at = now()
WHERE report_id = $1 AND rec_key = $2`, reportID, key, value)
		} else {
			// pending / rejected：撤销验证，避免留下「未采纳却已验证」的标注。
			res, err = tx.ExecContext(ctx, `
UPDATE task_runtime_retro_recommendations
SET adoption_state = $3, verification_state = $4, updated_at = now()
WHERE report_id = $1 AND rec_key = $2`, reportID, key, value, RuntimeRetroVerificationUnverified)
		}
	case "verification":
		res, err = tx.ExecContext(ctx, `
UPDATE task_runtime_retro_recommendations
SET verification_state = $3, updated_at = now()
WHERE report_id = $1 AND rec_key = $2 AND adoption_state = $4`,
			reportID, key, value, RuntimeRetroAdoptionAdopted)
	default:
		return "", fmt.Errorf("unknown recommendation field %q", field)
	}
	if err != nil {
		return "", err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if affected == 0 {
		// 建议缺失 → not_found；存在但状态机不满足 → conflict。
		var recExists int64
		if err := tx.QueryRowContext(ctx, `
SELECT 1 FROM task_runtime_retro_recommendations WHERE report_id=$1 AND rec_key=$2`,
			reportID, key).Scan(&recExists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return RuntimeRetroUpdateNotFound, nil
			}
			return "", err
		}
		return RuntimeRetroUpdateConflict, nil
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return RuntimeRetroUpdateUpdated, nil
}
