package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/norma/skill"
)

// 任务复盘 T3：只读技能目录与真实调用观测。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T3。
//
// 观测面刻意独立于 skill_usage 旧账本：旧表在调用前记 found，既不能区分
// 成功/失败，也没有实际装载版本，无法支撑「本报告选中运行」的统计。新表同样
// 没有任何 HTTP 写入口——首版生产采集未接线，只有夹具函数能写入，因此真实
// 路径的统计必然是「未观测」。接入生产采集须另立任务并重新评审来源可信度。

const (
	TaskRetroSkillStatusSucceeded = "succeeded"
	TaskRetroSkillStatusFailed    = "failed"

	// 采集完成度：complete 只来自可核对的运行采集完成记录。
	TaskRetroSkillCoverageComplete = "complete"
	TaskRetroSkillCoveragePartial  = "partial"

	// 观测三态。未观测与部分观测都不能把「零调用」当作事实。
	TaskRetroObservationComplete   = "complete"
	TaskRetroObservationPartial    = "partial"
	TaskRetroObservationUnobserved = "unobserved"

	// 首版没有可复用的验收结果，调用效果只能标未验证。
	TaskRetroSkillEffectUnverified = "观察到调用，效果未验证"

	// 生产采集接线状态：本版本只有夹具能写入观测。
	TaskRetroSkillObservationModeFixture = "fixture_only"
	TaskRetroSkillObservationLimitation  = "生产运行未接入技能调用采集；统计只可能来自夹具观测，实际路径标未观测"
)

var (
	// ErrTaskRetroSkillInvocationInvalid 表示事件字段自相矛盾或缺失。
	ErrTaskRetroSkillInvocationInvalid = errors.New("任务复盘技能调用事件字段不合法")
	// ErrTaskRetroSkillInvocationConflict 表示同一运行同一调用 ID 的重复上报
	// 携带了不同的技能、版本或结果；已冻结的记录不能被改写。
	ErrTaskRetroSkillInvocationConflict = errors.New("同一调用 ID 的上报内容与已冻结记录不一致")
	// ErrTaskRetroSkillCoverageConflict 表示同一运行的完成度记录被改成别的值。
	ErrTaskRetroSkillCoverageConflict = errors.New("同一运行的采集完成度不可改写")
	// ErrTaskRetroSkillRunNotEligible 表示运行不属于该任务/该用户、不是文档质检
	// 来源，或尚未结束，不能作为观测统计的依据。
	ErrTaskRetroSkillRunNotEligible = errors.New("任务复盘技能观测运行不属于该任务或该用户")
	// ErrTaskRetroSkillNoRuns 表示统计没有指定任何运行。
	ErrTaskRetroSkillNoRuns = errors.New("任务复盘技能统计至少需要一个运行")
)

// TaskRetroSkillRevision 用实际装载的 SKILL.md 内容算版本指纹。
// 目录展示与调用事件共用同一算法，报告才能按「技能 + 版本」去重比较。
func TaskRetroSkillRevision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// TaskRetroSkillInvocation 是一条已完成的技能调用事件。
// 只有维度字段：没有参数、提示词或轨迹正文，调用效果也不在这里判定。
type TaskRetroSkillInvocation struct {
	RunID         int64
	TaskID        int64
	OwnerID       int64
	InvocationID  string
	SkillID       string
	SkillRevision string
	Status        string
}

// TaskRetroSkillRunRef 指向复盘报告冻结的一条运行。
type TaskRetroSkillRunRef struct {
	RunID  int64
	TaskID int64
}

// TaskRetroSkillUsageSkill 是一个技能在某个装载版本下的调用计数。
// HitTasks 只统计成功调用覆盖到的任务：失败不算命中。
type TaskRetroSkillUsageSkill struct {
	SkillID       string `json:"skill_id"`
	SkillRevision string `json:"skill_revision"`
	Successes     int    `json:"successes"`
	Failures      int    `json:"failures"`
	HitTasks      int    `json:"hit_tasks"`
}

// TaskRetroSkillUsage 是一份按选中运行汇总的调用统计。
// SelectedRuns / CompleteRuns / PartialRuns / UnobservedRuns 与 State 共同
// 决定这些数字能不能当作结论：只有 State=complete 时，零调用才等于确认零调用。
type TaskRetroSkillUsage struct {
	SelectedRuns   int                        `json:"selected_runs"`
	CompleteRuns   int                        `json:"complete_runs"`
	PartialRuns    int                        `json:"partial_runs"`
	UnobservedRuns int                        `json:"unobserved_runs"`
	State          string                     `json:"state"`
	Successes      int                        `json:"successes"`
	Failures       int                        `json:"failures"`
	HitTasks       int                        `json:"hit_tasks"`
	Effectiveness  string                     `json:"effectiveness,omitempty"`
	Skills         []TaskRetroSkillUsageSkill `json:"skills"`
}

// TaskRetroSkillCatalogEntry 是目录中一个明确纳入范围的正式技能。
type TaskRetroSkillCatalogEntry struct {
	SkillID     string `json:"skill_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Revision    string `json:"revision"`
}

const taskRetroSkillMaxIDLen = 128

func validTaskRetroSkillField(v string) bool {
	return v != "" && len(v) <= taskRetroSkillMaxIDLen
}

// checkTaskRetroSkillRun 校验运行归属与来源；拒绝时统一返回 ErrTaskRetroSkillRunNotEligible，
// 不区分「不存在」与「不属于你」，避免泄漏存在性。
func (d *DB) checkTaskRetroSkillRun(runID, taskID, ownerID int64, requireFinished bool) error {
	if runID <= 0 || taskID <= 0 || ownerID <= 0 {
		return ErrTaskRetroSkillRunNotEligible
	}
	var (
		runTask, runOwner int64
		sourceKind, state string
		endedAt           sql.NullTime
	)
	err := d.QueryRow(`SELECT task_id,owner_id,source_kind,status,ended_at
		FROM task_retro_evidence_runs WHERE id=$1`, runID).
		Scan(&runTask, &runOwner, &sourceKind, &state, &endedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTaskRetroSkillRunNotEligible
	}
	if err != nil {
		return err
	}
	if runTask != taskID || runOwner != ownerID || sourceKind != TaskRetroSourceDocumentQA {
		return ErrTaskRetroSkillRunNotEligible
	}
	if requireFinished {
		var ended *time.Time
		if endedAt.Valid {
			t := endedAt.Time
			ended = &t
		}
		if !TaskRetroRunFinished(state, ended) {
			return ErrTaskRetroSkillRunNotEligible
		}
	}
	return nil
}

// RecordDocumentQASkillInvocation 是调用事件唯一的写入入口，供测试夹具使用。
// 同一运行 + 同一调用 ID 幂等：重复上报返回原行；载荷与首次不同则拒绝，
// 保证实际装载版本与结果记录后不可改写。没有 HTTP 或生产代码调用它。
func (d *DB) RecordDocumentQASkillInvocation(inv TaskRetroSkillInvocation) (int64, bool, error) {
	switch {
	case !validTaskRetroSkillField(inv.InvocationID),
		!validTaskRetroSkillField(inv.SkillID),
		!validTaskRetroSkillField(inv.SkillRevision):
		return 0, false, ErrTaskRetroSkillInvocationInvalid
	}
	switch inv.Status {
	case TaskRetroSkillStatusSucceeded, TaskRetroSkillStatusFailed:
	default:
		return 0, false, ErrTaskRetroSkillInvocationInvalid
	}
	if err := d.checkTaskRetroSkillRun(inv.RunID, inv.TaskID, inv.OwnerID, false); err != nil {
		return 0, false, err
	}

	var id int64
	err := d.QueryRow(`INSERT INTO task_retro_skill_invocations
			(run_id,task_id,owner_id,invocation_id,skill_id,skill_revision,status)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (run_id, invocation_id) DO NOTHING
		RETURNING id`,
		inv.RunID, inv.TaskID, inv.OwnerID, inv.InvocationID, inv.SkillID, inv.SkillRevision, inv.Status).
		Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}

	var (
		storedID       int64
		storedSkill    string
		storedRevision string
		storedStatus   string
	)
	if err := d.QueryRow(`SELECT id,skill_id,skill_revision,status FROM task_retro_skill_invocations
		WHERE run_id=$1 AND invocation_id=$2`, inv.RunID, inv.InvocationID).
		Scan(&storedID, &storedSkill, &storedRevision, &storedStatus); err != nil {
		return 0, false, err
	}
	if storedSkill != inv.SkillID || storedRevision != inv.SkillRevision || storedStatus != inv.Status {
		return 0, false, ErrTaskRetroSkillInvocationConflict
	}
	return storedID, false, nil
}

// RecordDocumentQASkillCoverage 记录一次运行的采集完成度，唯一入口同样是夹具。
// coverage=complete 是「零调用」结论的唯一来源；partial 表示已知采集缺口。
func (d *DB) RecordDocumentQASkillCoverage(runID, taskID, ownerID int64, coverage string) error {
	switch coverage {
	case TaskRetroSkillCoverageComplete, TaskRetroSkillCoveragePartial:
	default:
		return ErrTaskRetroSkillInvocationInvalid
	}
	if err := d.checkTaskRetroSkillRun(runID, taskID, ownerID, false); err != nil {
		return err
	}

	var stored string
	err := d.QueryRow(`INSERT INTO task_retro_skill_coverage(run_id,task_id,owner_id,coverage)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (run_id) DO NOTHING
		RETURNING coverage`, runID, taskID, ownerID, coverage).Scan(&stored)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := d.QueryRow(`SELECT coverage FROM task_retro_skill_coverage WHERE run_id=$1`, runID).
		Scan(&stored); err != nil {
		return err
	}
	if stored != coverage {
		return ErrTaskRetroSkillCoverageConflict
	}
	return nil
}

// DocumentQASkillUsage 汇总一组选中运行的调用观测。refs 对应报告的运行选择；
// 重复运行去重，任意一条不属于该用户/该任务/文档质检来源/未结束，整次统计拒绝。
func (d *DB) DocumentQASkillUsage(ownerID int64, refs []TaskRetroSkillRunRef) (*TaskRetroSkillUsage, error) {
	runIDs := make([]int64, 0, len(refs))
	seen := make(map[int64]bool, len(refs))
	for _, ref := range refs {
		if seen[ref.RunID] {
			continue
		}
		seen[ref.RunID] = true
		if err := d.checkTaskRetroSkillRun(ref.RunID, ref.TaskID, ownerID, true); err != nil {
			return nil, err
		}
		runIDs = append(runIDs, ref.RunID)
	}
	if len(runIDs) == 0 {
		return nil, ErrTaskRetroSkillNoRuns
	}
	sort.Slice(runIDs, func(i, j int) bool { return runIDs[i] < runIDs[j] })

	usage := &TaskRetroSkillUsage{SelectedRuns: len(runIDs), Skills: []TaskRetroSkillUsageSkill{}}

	coverage, err := d.taskRetroSkillCoverage(runIDs)
	if err != nil {
		return nil, err
	}
	events, err := d.taskRetroSkillEvents(ownerID, runIDs)
	if err != nil {
		return nil, err
	}

	type skillKey struct{ skillID, revision string }
	type skillAgg struct {
		successes, failures int
		hitTasks            map[int64]bool
	}
	byKey := map[skillKey]*skillAgg{}
	hasEvents := map[int64]bool{}
	hitTasks := map[int64]bool{}

	for _, ev := range events {
		hasEvents[ev.runID] = true
		key := skillKey{skillID: ev.skillID, revision: ev.revision}
		agg := byKey[key]
		if agg == nil {
			agg = &skillAgg{hitTasks: map[int64]bool{}}
			byKey[key] = agg
		}
		if ev.status == TaskRetroSkillStatusSucceeded {
			agg.successes++
			agg.hitTasks[ev.taskID] = true
			hitTasks[ev.taskID] = true
			usage.Successes++
		} else {
			agg.failures++
			usage.Failures++
		}
	}

	keys := make([]skillKey, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].skillID != keys[j].skillID {
			return keys[i].skillID < keys[j].skillID
		}
		return keys[i].revision < keys[j].revision
	})
	for _, k := range keys {
		agg := byKey[k]
		usage.Skills = append(usage.Skills, TaskRetroSkillUsageSkill{
			SkillID: k.skillID, SkillRevision: k.revision,
			Successes: agg.successes, Failures: agg.failures, HitTasks: len(agg.hitTasks),
		})
	}

	// 三态：完整覆盖才支持「零调用」；缺覆盖但有事件、或覆盖标 partial 都只是部分观测。
	for _, runID := range runIDs {
		state, hasCoverage := coverage[runID]
		switch {
		case hasCoverage && state == TaskRetroSkillCoverageComplete:
			usage.CompleteRuns++
		case hasCoverage || hasEvents[runID]:
			usage.PartialRuns++
		default:
			usage.UnobservedRuns++
		}
	}
	usage.HitTasks = len(hitTasks)
	switch {
	case usage.CompleteRuns == usage.SelectedRuns:
		usage.State = TaskRetroObservationComplete
	case usage.CompleteRuns > 0 || usage.PartialRuns > 0:
		usage.State = TaskRetroObservationPartial
	default:
		usage.State = TaskRetroObservationUnobserved
	}
	if usage.Successes > 0 {
		// 没有可比的验收结果：只陈述观察到调用，不判断技能是否有效。
		usage.Effectiveness = TaskRetroSkillEffectUnverified
	}
	return usage, nil
}

// taskRetroSkillCoverage 读取选中运行的采集完成度。
func (d *DB) taskRetroSkillCoverage(runIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	rows, err := d.Query(`SELECT run_id,coverage FROM task_retro_skill_coverage WHERE run_id = ANY($1)`, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var runID int64
		var state string
		if err := rows.Scan(&runID, &state); err != nil {
			return nil, err
		}
		out[runID] = state
	}
	return out, rows.Err()
}

type taskRetroSkillEvent struct {
	runID, taskID             int64
	skillID, revision, status string
}

// taskRetroSkillEvents 读取选中运行的调用事件，只限本 owner。
func (d *DB) taskRetroSkillEvents(ownerID int64, runIDs []int64) ([]taskRetroSkillEvent, error) {
	rows, err := d.Query(`SELECT run_id,task_id,skill_id,skill_revision,status
		FROM task_retro_skill_invocations
		WHERE run_id = ANY($1) AND owner_id=$2
		ORDER BY skill_id, skill_revision, id`, runIDs, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []taskRetroSkillEvent{}
	for rows.Next() {
		var ev taskRetroSkillEvent
		if err := rows.Scan(&ev.runID, &ev.taskID, &ev.skillID, &ev.revision, &ev.status); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// TaskRetroSkillCatalog 只读显式范围目录。available=false 表示范围目录未接线
// （生产现状），此时返回空目录且不创建任何路径：不扫描共享技能根，也不把候选
// 当作正式技能。散装 .md 技能与技能库根目录共用 Dir，没有独立身份，不进入目录。
func TaskRetroSkillCatalog(root string) ([]TaskRetroSkillCatalogEntry, bool, error) {
	dir := strings.TrimSpace(root)
	entries := []TaskRetroSkillCatalogEntry{}
	if dir == "" {
		return entries, false, nil
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return entries, false, nil
	case err != nil:
		return nil, false, err
	case !info.IsDir():
		return entries, false, nil
	}

	reg, err := skill.LoadDir(dir)
	if err != nil {
		return nil, false, err
	}
	rootClean := filepath.Clean(dir)
	for _, sk := range reg.List() {
		if sk.Dir == "" {
			continue
		}
		skillDir := filepath.Clean(sk.Dir)
		// 只读范围目录内的技能目录：散装 .md 技能的 Dir 就是根目录本身，
		// 没有独立身份，也不允许读到范围之外的路径。
		rel, relErr := filepath.Rel(rootClean, skillDir)
		if relErr != nil || rel == "." || rel == ".." ||
			strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
		if err != nil {
			return nil, false, fmt.Errorf("读取技能 %s 的 SKILL.md 失败: %w", filepath.Base(skillDir), err)
		}
		entries = append(entries, TaskRetroSkillCatalogEntry{
			SkillID:     filepath.Base(skillDir),
			Name:        sk.Name,
			Description: sk.Description,
			Revision:    TaskRetroSkillRevision(raw),
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].SkillID < entries[j].SkillID })
	return entries, true, nil
}
