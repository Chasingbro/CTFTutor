package db

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// 任务复盘 T1：运行选择、证据冻结与不可变报告。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T1。
//
// 证据来源刻意独立于 tasks / agent_sessions / evaluation_attempts 等既有账本：
// 这些账本由解题、扫描或进攻运行器写入，不能证明「普通文档 / 防御质检」发生过。
// 首版没有可信的生产运行来源，因此 task_retro_evidence_runs 只有本文件的夹具
// 写入函数 SeedDocumentQAEvidenceRun，没有任何 HTTP 入口；生产接线须另立任务
// 并重新评审来源可信度，不能在这里回落到通用任务/会话记录。

const (
	// TaskRetroSourceDocumentQA 是首版唯一允许的证据来源类型。
	TaskRetroSourceDocumentQA = "document_qa"

	// TaskRetroEvidenceSchemaV1 是唯一允许被投影成证据的结构化摘要版本。
	TaskRetroEvidenceSchemaV1 = "docqa.v1"

	TaskRetroOutcomePass    = "pass"
	TaskRetroOutcomeFail    = "fail"
	TaskRetroOutcomeMissing = "missing"

	TaskRetroRunRunning   = "running"
	TaskRetroRunSucceeded = "succeeded"
	TaskRetroRunFailed    = "failed"
	TaskRetroRunCanceled  = "canceled"

	// 选择读回时的来源状态。只有 ok 表示冻结内容仍与源记录一致。
	TaskRetroSourceOK          = "ok"
	TaskRetroSourceChanged     = "changed"
	TaskRetroSourceUnavailable = "unavailable"
	TaskRetroSourceMissing     = "missing"
)

var (
	// ErrTaskRetroRunInvalid 表示夹具写入的运行字段自相矛盾（状态与结束时间不符）。
	ErrTaskRetroRunInvalid = errors.New("任务复盘证据运行字段不合法")
	// ErrTaskRetroRunNotEligible 表示运行归属与任务归属不一致，不能作为该任务的证据。
	ErrTaskRetroRunNotEligible = errors.New("任务复盘证据运行不属于该任务")
)

// taskRetroReportRevisionLock 串行化同一数据库上的报告写入，保证
// (owner_id, revision) 单调且无竞争；报告生成本身是低频操作。
const taskRetroReportRevisionLock = 7337741003

// TaskRetroEvidenceRun 是一条普通文档 / 防御质检运行的可回查记录。
//
// Summary 是投影后的类型化字段，未知字段（含嵌套对象里的未知字段）在这里
// 已经被丢弃；任何 HTTP 响应与报告快照都只能看到它。RawSummary 是库里的原始
// 摘要，只参与来源指纹计算，永远不进入 JSON 输出。
type TaskRetroEvidenceRun struct {
	ID         int64                 `json:"id"`
	TaskID     int64                 `json:"task_id"`
	OwnerID    int64                 `json:"owner_id"`
	SourceKind string                `json:"source_kind"`
	Status     string                `json:"status"`
	StartedAt  time.Time             `json:"started_at"`
	EndedAt    *time.Time            `json:"ended_at"`
	Summary    *TaskRetroSafeSummary `json:"summary,omitempty"`
	RawSummary json.RawMessage       `json:"-"`
}

// 摘要投影的边界。超出边界或不符合 docqa.v1 的摘要整体作废，不截断成看起来
// 仍像证据的内容；宁可让调用方走「先补证据」。
const (
	taskRetroMaxSummaryChecks    = 24
	taskRetroMaxSummaryArtifacts = 24
	taskRetroMaxSummaryAmbiguity = 8
	taskRetroMaxSummaryTokenLen  = 64
	taskRetroMaxSummaryCount     = 10000
)

// taskRetroOrdinaryCheckKinds 限定检查项类型只能是普通文档质检的类型。
// 进攻、CTF 解题或技能优化类证据不属于本来源，投影时整条摘要作废。
var taskRetroOrdinaryCheckKinds = map[string]bool{
	"structure":    true,
	"links":        true,
	"safety":       true,
	"content":      true,
	"format":       true,
	"metadata":     true,
	"instructions": true,
}

// TaskRetroSafeSummary 是证据摘要唯一允许对外的形状：只有 docqa.v1 的类型化
// 字段，全部有界。字段集合由测试锁定，UI 与报告快照直接消费。
type TaskRetroSafeSummary struct {
	SchemaVersion   string                 `json:"schema_version"`
	TemplateID      string                 `json:"template_id"`
	TemplateVersion string                 `json:"template_version"`
	Family          string                 `json:"family"`
	SampleID        string                 `json:"sample_id"`
	QueryStatus     int                    `json:"query_status"`
	Acceptance      *TaskRetroAcceptance   `json:"acceptance,omitempty"`
	Checks          []TaskRetroCheck       `json:"checks"`
	Artifacts       []TaskRetroArtifact    `json:"artifacts,omitempty"`
	Holdout         *TaskRetroHoldout      `json:"holdout,omitempty"`
	Instructions    *TaskRetroInstructions `json:"instructions,omitempty"`
}

type TaskRetroAcceptance struct {
	Total  int `json:"total"`
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

type TaskRetroCheck struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
}

type TaskRetroArtifact struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type TaskRetroHoldout struct {
	Family   string `json:"family"`
	SampleID string `json:"sample_id"`
}

// TaskRetroInstructions 是普通文档验收指令的可信版本，以及运行显式登记的
// 歧义读法。没有这份结构化登记就不存在提示词候选。
type TaskRetroInstructions struct {
	ID          string               `json:"id"`
	Version     string               `json:"version"`
	Ambiguities []TaskRetroAmbiguity `json:"ambiguities,omitempty"`
}

type TaskRetroAmbiguity struct {
	CheckID  string `json:"check_id"`
	ReadingA string `json:"reading_a"`
	ReadingB string `json:"reading_b"`
}

// ProjectTaskRetroSummary 把原始摘要投影成有界的安全结构。只接受完整的
// docqa.v1 普通文档质检证据；其他形状（旧占位摘要、越界标识符、非普通文档
// 检查项类型、歧义读法缺一或重复）返回 nil，调用方必须按「证据不可用」处理，
// 不能回落到原文。
func ProjectTaskRetroSummary(raw json.RawMessage) *TaskRetroSafeSummary {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil
	}
	var doc TaskRetroSafeSummary
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	if doc.SchemaVersion != TaskRetroEvidenceSchemaV1 {
		return nil
	}
	for _, token := range []string{doc.TemplateID, doc.TemplateVersion, doc.Family, doc.SampleID} {
		if !taskRetroSafeToken(token) {
			return nil
		}
	}
	if doc.QueryStatus < 100 || doc.QueryStatus > 599 {
		return nil
	}
	if doc.Acceptance != nil &&
		(!taskRetroBoundedCount(doc.Acceptance.Total) ||
			!taskRetroBoundedCount(doc.Acceptance.Passed) ||
			!taskRetroBoundedCount(doc.Acceptance.Failed)) {
		return nil
	}
	if len(doc.Checks) > taskRetroMaxSummaryChecks || len(doc.Artifacts) > taskRetroMaxSummaryArtifacts {
		return nil
	}
	seen := make(map[string]bool, len(doc.Checks))
	for _, c := range doc.Checks {
		if !taskRetroSafeToken(c.ID) || seen[c.ID] || !taskRetroOrdinaryCheckKinds[c.Kind] {
			return nil
		}
		seen[c.ID] = true
		switch c.Outcome {
		case TaskRetroOutcomePass, TaskRetroOutcomeFail, TaskRetroOutcomeMissing:
		default:
			return nil
		}
	}
	for _, a := range doc.Artifacts {
		if !taskRetroSafeToken(a.Kind) || !taskRetroSafeToken(a.ID) {
			return nil
		}
	}
	if doc.Holdout != nil &&
		(!taskRetroSafeToken(doc.Holdout.Family) || !taskRetroSafeToken(doc.Holdout.SampleID)) {
		return nil
	}
	if doc.Instructions != nil {
		if !taskRetroSafeToken(doc.Instructions.ID) || !taskRetroSafeToken(doc.Instructions.Version) ||
			len(doc.Instructions.Ambiguities) > taskRetroMaxSummaryAmbiguity {
			return nil
		}
		ambiguous := make(map[string]bool, len(doc.Instructions.Ambiguities))
		for _, a := range doc.Instructions.Ambiguities {
			if !taskRetroSafeToken(a.CheckID) || ambiguous[a.CheckID] ||
				!taskRetroSafeToken(a.ReadingA) || !taskRetroSafeToken(a.ReadingB) ||
				a.ReadingA == a.ReadingB {
				return nil
			}
			ambiguous[a.CheckID] = true
		}
	}
	if doc.Checks == nil {
		doc.Checks = []TaskRetroCheck{}
	}
	if doc.Artifacts == nil {
		doc.Artifacts = []TaskRetroArtifact{}
	}
	if doc.Instructions != nil && doc.Instructions.Ambiguities == nil {
		doc.Instructions.Ambiguities = []TaskRetroAmbiguity{}
	}
	return &doc
}

// taskRetroSafeToken 限制可进入展示串的标识符：短、小写 ASCII、无空格与引号。
// 凭据、路径或自由文本因此无法通过投影进入报告。
func taskRetroSafeToken(s string) bool {
	if s == "" || len(s) > taskRetroMaxSummaryTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && c != '.' && c != '-' && c != '_' {
			return false
		}
		if i == 0 && !alnum {
			return false
		}
	}
	return true
}

func taskRetroBoundedCount(n int) bool {
	return n >= 0 && n <= taskRetroMaxSummaryCount
}

// TaskRetroRunFinished 报告运行是否已结束。未结束（running 或无结束时间）的运行
// 不能被当作可复盘的已结束运行。
func TaskRetroRunFinished(status string, endedAt *time.Time) bool {
	if endedAt == nil {
		return false
	}
	switch status {
	case TaskRetroRunSucceeded, TaskRetroRunFailed, TaskRetroRunCanceled:
		return true
	default:
		return false
	}
}

type taskRetroDigestPayload struct {
	TaskID     int64      `json:"task_id"`
	OwnerID    int64      `json:"owner_id"`
	SourceKind string     `json:"source_kind"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	Summary    string     `json:"summary"`
}

// taskRetroCanonicalSummary 把摘要原文折成稳定且保真的字符串：
// 合法 JSON 保留数字原文（float64 会折叠 2^53 相邻整数），键序归一；
// 缺失与非法原文各自带前缀区分，不能落到同一个空值。
func taskRetroCanonicalSummary(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "absent"
	}
	invalid := func() string {
		sum := sha256.Sum256(raw)
		return "invalid:" + hex.EncodeToString(sum[:])
	}
	if !json.Valid(raw) {
		return invalid()
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return invalid()
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return invalid()
	}
	return "json:" + string(canonical)
}

// SourceDigest 冻结证据内容的指纹。源记录被改写后指纹不匹配，读回时可以把
// 来源标为 changed，而已生成报告保存的快照不受影响。指纹始终按原始摘要计算，
// 因此即使改动只涉及被投影丢弃的未知字段，来源也会被标为已变更。
func (r TaskRetroEvidenceRun) SourceDigest() string {
	payload, err := json.Marshal(taskRetroDigestPayload{
		TaskID: r.TaskID, OwnerID: r.OwnerID, SourceKind: r.SourceKind, Status: r.Status,
		StartedAt: r.StartedAt, EndedAt: r.EndedAt, Summary: taskRetroCanonicalSummary(r.RawSummary),
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// TaskRetroSelection 是 POST /api/task-retros 的一条请求选择。
// RunID 为 nil 表示该任务没有可选运行；服务端决定它是否真的缺证据。
type TaskRetroSelection struct {
	TaskID int64  `json:"task_id"`
	RunID  *int64 `json:"run_id"`
}

// TaskRetroRunEvidence 是报告里冻结的运行摘要副本。只保存投影后的安全字段。
type TaskRetroRunEvidence struct {
	SourceKind string                `json:"source_kind"`
	Status     string                `json:"status"`
	StartedAt  time.Time             `json:"started_at"`
	EndedAt    *time.Time            `json:"ended_at"`
	Summary    *TaskRetroSafeSummary `json:"summary,omitempty"`
}

// TaskRetroReportSelection 是报告里不可变的一条选择快照。
// SourceState / SourceDigest 是生成时冻结的值；读回时服务端按当前证据重算
// SourceState，但 evidence 与 digest 保持生成时的内容。
type TaskRetroReportSelection struct {
	TaskID       int64                 `json:"task_id"`
	RunID        *int64                `json:"run_id"`
	SourceState  string                `json:"source_state"`
	SourceDigest string                `json:"source_digest,omitempty"`
	Evidence     *TaskRetroRunEvidence `json:"evidence,omitempty"`
}

// FinishedRunSelection 冻结一条已结束运行的证据快照。
func FinishedRunSelection(run TaskRetroEvidenceRun) TaskRetroReportSelection {
	runID := run.ID
	return TaskRetroReportSelection{
		TaskID:       run.TaskID,
		RunID:        &runID,
		SourceState:  TaskRetroSourceOK,
		SourceDigest: run.SourceDigest(),
		Evidence: &TaskRetroRunEvidence{
			SourceKind: run.SourceKind,
			Status:     run.Status,
			StartedAt:  run.StartedAt,
			EndedAt:    run.EndedAt,
			Summary:    run.Summary,
		},
	}
}

// MissingEvidenceSelection 记录「该任务没有可选的已结束运行」。
func MissingEvidenceSelection(taskID int64) TaskRetroReportSelection {
	return TaskRetroReportSelection{TaskID: taskID, SourceState: TaskRetroSourceMissing}
}

// TaskRetroReport 是一份不可变复盘报告。revision 在 owner 内单调递增，
// 重新生成写新行，不覆盖旧行。
type TaskRetroReport struct {
	ID         int64                      `json:"id"`
	OwnerID    int64                      `json:"owner_id"`
	Revision   int                        `json:"revision"`
	CreatedAt  time.Time                  `json:"created_at"`
	Selections []TaskRetroReportSelection `json:"selections"`
	Decisions  json.RawMessage            `json:"decisions"`
	Patterns   json.RawMessage            `json:"patterns"`
	Candidates json.RawMessage            `json:"candidates"`
	SkillUsage json.RawMessage            `json:"skill_usage"`
}

// CreateTaskRetroReportReq 由服务端在完成归属与终态校验后传入。
type CreateTaskRetroReportReq struct {
	OwnerID    int64
	Selections []TaskRetroReportSelection
	Decisions  json.RawMessage
	Patterns   json.RawMessage
	Candidates json.RawMessage
	SkillUsage json.RawMessage
}

const taskRetroEvidenceRunCols = `id,task_id,owner_id,source_kind,status,started_at,ended_at,summary`

func scanTaskRetroEvidenceRun(scan func(...any) error) (TaskRetroEvidenceRun, error) {
	var (
		r   TaskRetroEvidenceRun
		raw []byte
	)
	if err := scan(&r.ID, &r.TaskID, &r.OwnerID, &r.SourceKind, &r.Status, &r.StartedAt, &r.EndedAt, &raw); err != nil {
		return r, err
	}
	r.RawSummary = json.RawMessage(raw)
	r.Summary = ProjectTaskRetroSummary(r.RawSummary)
	return r, nil
}

// SeedDocumentQAEvidenceRun 是证据库唯一的写入入口，供测试夹具使用。
// 没有 HTTP 或生产代码调用它：生产来源接入前，任何「运行」都必须由夹具显式
// 构造，不能从任务/会话记录反推。ownerID 必须与任务归属一致。
func (d *DB) SeedDocumentQAEvidenceRun(taskID, ownerID int64, status string,
	startedAt time.Time, endedAt *time.Time, summary json.RawMessage) (int64, error) {
	if taskID <= 0 || ownerID <= 0 {
		return 0, ErrTaskRetroRunInvalid
	}
	switch status {
	case TaskRetroRunRunning:
		if endedAt != nil {
			return 0, ErrTaskRetroRunInvalid
		}
	case TaskRetroRunSucceeded, TaskRetroRunFailed, TaskRetroRunCanceled:
		if endedAt == nil {
			return 0, ErrTaskRetroRunInvalid
		}
	default:
		return 0, ErrTaskRetroRunInvalid
	}
	if len(summary) == 0 {
		summary = json.RawMessage(`{}`)
	}

	var taskOwner sql.NullInt64
	if err := d.QueryRow(`SELECT owner_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).
		Scan(&taskOwner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrTaskRetroRunNotEligible
		}
		return 0, err
	}
	// 与 canAccessTask 的旧数据语义一致：未设归属的历史任务按 id=1 的 owner 处理。
	effectiveOwner := int64(1)
	if taskOwner.Valid && taskOwner.Int64 > 0 {
		effectiveOwner = taskOwner.Int64
	}
	if effectiveOwner != ownerID {
		return 0, ErrTaskRetroRunNotEligible
	}

	var id int64
	err := d.QueryRow(`INSERT INTO task_retro_evidence_runs(task_id,owner_id,source_kind,status,started_at,ended_at,summary)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
		taskID, ownerID, TaskRetroSourceDocumentQA, status, startedAt, endedAt, summary).Scan(&id)
	return id, err
}

// FinishedDocumentQARuns 返回该任务、该 owner 下已结束的文档质检运行，最新在前。
func (d *DB) FinishedDocumentQARuns(taskID, ownerID int64) ([]TaskRetroEvidenceRun, error) {
	rows, err := d.Query(`SELECT `+taskRetroEvidenceRunCols+` FROM task_retro_evidence_runs
		WHERE task_id=$1 AND owner_id=$2 AND source_kind=$3
		  AND status <> $4 AND ended_at IS NOT NULL
		ORDER BY ended_at DESC, id DESC`,
		taskID, ownerID, TaskRetroSourceDocumentQA, TaskRetroRunRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskRetroEvidenceRun{}
	for rows.Next() {
		run, err := scanTaskRetroEvidenceRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// TaskRetroEvidenceRunByID 读取单条证据运行；不存在时返回 (nil,nil)。
func (d *DB) TaskRetroEvidenceRunByID(id int64) (*TaskRetroEvidenceRun, error) {
	run, err := scanTaskRetroEvidenceRun(d.QueryRow(`SELECT `+taskRetroEvidenceRunCols+`
		FROM task_retro_evidence_runs WHERE id=$1`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// TaskRetroEvidenceRunsByIDs 批量读取来源运行，用于读回报告时标注来源是否
// 仍可用、是否已变更。缺失的 id 不出现在结果里。
func (d *DB) TaskRetroEvidenceRunsByIDs(ids []int64) (map[int64]TaskRetroEvidenceRun, error) {
	out := map[int64]TaskRetroEvidenceRun{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := d.Query(`SELECT `+taskRetroEvidenceRunCols+`
		FROM task_retro_evidence_runs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		run, err := scanTaskRetroEvidenceRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out[run.ID] = run
	}
	return out, rows.Err()
}

func taskRetroJSONArray(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`[]`)
	}
	return raw
}

// CreateTaskRetroReport 追加一份不可变报告。revision 在 owner 内单调递增；
// 任何一次生成都写新行，旧报告的 id、revision 与内容保持不变。
func (d *DB) CreateTaskRetroReport(req CreateTaskRetroReportReq) (*TaskRetroReport, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, taskRetroReportRevisionLock); err != nil {
		return nil, err
	}
	var revision int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(revision),0)+1 FROM task_retro_reports WHERE owner_id=$1`,
		req.OwnerID).Scan(&revision); err != nil {
		return nil, err
	}
	selections, err := json.Marshal(req.Selections)
	if err != nil {
		return nil, err
	}
	decisions := taskRetroJSONArray(req.Decisions)
	patterns := taskRetroJSONArray(req.Patterns)
	candidates := taskRetroJSONArray(req.Candidates)
	skillUsage := taskRetroJSONArray(req.SkillUsage)

	var id int64
	var createdAt time.Time
	if err := tx.QueryRow(`INSERT INTO task_retro_reports(owner_id,revision,selections,decisions,patterns,candidates,skill_usage)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id,created_at`,
		req.OwnerID, revision, selections, decisions, patterns, candidates, skillUsage).Scan(&id, &createdAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &TaskRetroReport{
		ID: id, OwnerID: req.OwnerID, Revision: revision, CreatedAt: createdAt,
		Selections: req.Selections, Decisions: decisions, Patterns: patterns,
		Candidates: candidates, SkillUsage: skillUsage,
	}, nil
}

// TaskRetroReportByID 按 owner 读取报告；不存在或属于他人时返回 (nil,nil)，
// HTTP 层统一映射成 404。
func (d *DB) TaskRetroReportByID(ownerID, id int64) (*TaskRetroReport, error) {
	var (
		report                                             TaskRetroReport
		selections, decisions, patterns, candidates, skill []byte
	)
	err := d.QueryRow(`SELECT id,owner_id,revision,selections,decisions,patterns,candidates,skill_usage,created_at
		FROM task_retro_reports WHERE id=$1 AND owner_id=$2`, id, ownerID).
		Scan(&report.ID, &report.OwnerID, &report.Revision, &selections, &decisions, &patterns,
			&candidates, &skill, &report.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(selections, &report.Selections); err != nil {
		return nil, err
	}
	// 早于摘要投影的历史行可能带着原文摘要；读回时按版本丢弃，不让旧行
	// 把非 docqa.v1 内容带回响应。
	for i := range report.Selections {
		ev := report.Selections[i].Evidence
		if ev == nil || ev.Summary == nil {
			continue
		}
		if ev.Summary.SchemaVersion != TaskRetroEvidenceSchemaV1 {
			ev.Summary = nil
		}
	}
	report.Decisions = decisions
	report.Patterns = patterns
	report.Candidates = candidates
	report.SkillUsage = skill
	return &report, nil
}
