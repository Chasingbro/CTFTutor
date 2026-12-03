package server

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/Chasingbro/ctftutor/db"
)

// 任务复盘 T2：从服务端独占的结构化证据投影生成三态决策、共同踩坑点与候选改动。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T2。
//
// 本文件是纯函数：只读 T1 冻结在报告选择里的证据投影，不查库、不调用模型、
// 不读技能目录、不发起运行。摘要必须先被 db.ProjectTaskRetroSummary 投影成
// docqa.v1 的安全字段；投影失败（旧占位摘要、越界标识符、非普通文档检查项）
// 的选择一律记为「先补证据」，既不参与归纳，也不回显原文。决策文字只由
// 允许列表内的类型化字段拼装，绝不回显摘要正文或模型建议，也不产生任何
// 执行或写回动作。

const (
	taskRetroOutcomePass    = db.TaskRetroOutcomePass
	taskRetroOutcomeFail    = db.TaskRetroOutcomeFail
	taskRetroOutcomeMissing = db.TaskRetroOutcomeMissing

	taskRetroDecisionReverify     = "reverify"
	taskRetroDecisionNeedEvidence = "need_evidence"
	taskRetroDecisionNoRerun      = "no_rerun"

	taskRetroCandidatePrompt   = "prompt"
	taskRetroCandidateTemplate = "template"
	taskRetroCandidateSkill    = "skill"

	// 决策缺项代码：没有可用运行、来源状态不是 ok、摘要无法投影成 docqa.v1。
	taskRetroMissingRun     = "run"
	taskRetroMissingSource  = "source"
	taskRetroMissingSummary = "summary_unsupported"

	// 证据摘要来自 JSONB，输出列表必须有界；标识符边界由 db 投影保证。
	taskRetroMaxRefs      = 24
	taskRetroMaxBasis     = 8
	taskRetroSkillVersion = "1"
)

const (
	taskRetroNextReverify     = "修改失败检查项对应的文档或模板步骤，保持已通过项不变，重跑后再复盘；改判条件：全部检查项通过且来源指纹一致。"
	taskRetroNextNeedEvidence = "补齐一次查询成功的普通文档质检运行后重新生成复盘；本次不据此改判。"
	taskRetroNextNoRerun      = "保持当前模板与检查项，无需重跑；改判条件：出现新的失败检查项或来源指纹变化。"
)

// 报告 DTO：decisions / patterns / candidates 的字段集合由测试锁定，UI 直接消费。

type taskRetroDecision struct {
	TaskID   int64    `json:"task_id"`
	RunID    *int64   `json:"run_id"`
	State    string   `json:"state"`
	Basis    []string `json:"basis"`
	Missing  []string `json:"missing"`
	NextStep string   `json:"next_step"`
}

type taskRetroEvidenceRef struct {
	TaskID  int64  `json:"task_id"`
	RunID   int64  `json:"run_id"`
	CheckID string `json:"check_id"`
}

type taskRetroPattern struct {
	Cause           string                 `json:"cause"`
	AffectedTasks   []int64                `json:"affected_tasks"`
	EvidenceRefs    []taskRetroEvidenceRef `json:"evidence_refs"`
	CounterExamples []taskRetroEvidenceRef `json:"counter_examples"`
}

type taskRetroCandidate struct {
	Type          string                 `json:"type"`
	TargetRef     string                 `json:"target_ref"`
	TargetVersion string                 `json:"target_version"`
	Change        string                 `json:"change"`
	EvidenceRefs  []taskRetroEvidenceRef `json:"evidence_refs"`
	Overturn      string                 `json:"overturn"`
	HoldoutRef    *taskRetroEvidenceRef  `json:"holdout_ref,omitempty"`
}

type taskRetroDecisionOutput struct {
	Decisions  json.RawMessage
	Patterns   json.RawMessage
	Candidates json.RawMessage
}

func buildTaskRetroDecisions(selections []db.TaskRetroReportSelection) (taskRetroDecisionOutput, error) {
	decisions := make([]taskRetroDecision, 0, len(selections))
	observations := make([]taskRetroObservation, 0, len(selections))
	for _, sel := range selections {
		decision, observation := taskRetroSelectionDecision(sel)
		decisions = append(decisions, decision)
		if observation != nil {
			observations = append(observations, *observation)
		}
	}

	patterns := buildTaskRetroPatterns(observations)
	candidates := buildTaskRetroCandidates(observations)

	decisionsRaw, err := marshalTaskRetroJSON(decisions)
	if err != nil {
		return taskRetroDecisionOutput{}, err
	}
	patternsRaw, err := marshalTaskRetroJSON(patterns)
	if err != nil {
		return taskRetroDecisionOutput{}, err
	}
	candidatesRaw, err := marshalTaskRetroJSON(candidates)
	if err != nil {
		return taskRetroDecisionOutput{}, err
	}
	return taskRetroDecisionOutput{Decisions: decisionsRaw, Patterns: patternsRaw, Candidates: candidatesRaw}, nil
}

// taskRetroSelectionDecision 对每条选择都给出一条决策：没有运行、来源不可用或
// 摘要无法投影成 docqa.v1 时是「先补证据」。这些选择不进入归纳；只有投影
// 成功且不缺证据的观察才参与踩坑点与候选。
func taskRetroSelectionDecision(sel db.TaskRetroReportSelection) (taskRetroDecision, *taskRetroObservation) {
	decision := taskRetroDecision{TaskID: sel.TaskID, Basis: []string{}, Missing: []string{}}
	if sel.RunID != nil {
		runID := *sel.RunID
		decision.RunID = &runID
	}
	var observation *taskRetroObservation
	switch {
	case sel.RunID == nil || sel.Evidence == nil:
		decision.State = taskRetroDecisionNeedEvidence
		decision.Missing = []string{taskRetroMissingRun}
	case sel.SourceState != db.TaskRetroSourceOK:
		decision.State = taskRetroDecisionNeedEvidence
		decision.Missing = []string{taskRetroMissingSource}
	case sel.Evidence.Summary == nil:
		decision.State = taskRetroDecisionNeedEvidence
		decision.Missing = []string{taskRetroMissingSummary}
	default:
		doc := sel.Evidence.Summary
		state, basis, missing := classifyTaskRetroEvidence(doc)
		decision.State, decision.Basis, decision.Missing = state, basis, missing
		observation = &taskRetroObservation{
			TaskID: sel.TaskID, RunID: *sel.RunID,
			TemplateID: doc.TemplateID, TemplateVersion: doc.TemplateVersion,
			Family: doc.Family, SampleID: doc.SampleID, Holdout: doc.Holdout,
			Instructions: doc.Instructions,
			Outcomes:     taskRetroOutcomes(doc),
			Complete:     state != taskRetroDecisionNeedEvidence,
		}
	}
	decision.NextStep = taskRetroNextStep(decision.State)
	return decision, observation
}

func marshalTaskRetroJSON(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func taskRetroOutcomes(doc *db.TaskRetroSafeSummary) map[string]string {
	out := make(map[string]string, len(doc.Checks))
	for _, c := range doc.Checks {
		out[c.ID] = c.Outcome
	}
	return out
}

// classifyTaskRetroEvidence 按规则判定三态：查询不可用 / 验收条件缺失属于
// 「先补证据」，有失败检查项属于「建议复验」，全部通过才是「无需重跑」。
func classifyTaskRetroEvidence(doc *db.TaskRetroSafeSummary) (string, []string, []string) {
	basis := []string{"template:" + doc.TemplateID + "@" + doc.TemplateVersion}
	missing := []string{}

	if doc.QueryStatus != 200 {
		missing = append(missing, "query_unavailable")
		basis = append(basis, fmt.Sprintf("query:%d", doc.QueryStatus))
	}
	switch {
	case doc.Acceptance == nil:
		missing = append(missing, "acceptance")
	case doc.Acceptance.Total != len(doc.Checks) ||
		doc.Acceptance.Passed+doc.Acceptance.Failed != doc.Acceptance.Total:
		missing = append(missing, "acceptance_mismatch")
	}

	failed := 0
	for _, c := range doc.Checks {
		switch c.Outcome {
		case taskRetroOutcomeFail:
			failed++
			basis = append(basis, "check:"+c.ID+":fail")
		case taskRetroOutcomeMissing:
			missing = append(missing, "check:"+c.ID+":missing")
		}
	}
	if len(doc.Checks) == 0 {
		missing = append(missing, "checks")
	}
	if doc.Acceptance != nil && doc.Acceptance.Failed != failed {
		missing = append(missing, "acceptance_mismatch")
	}

	missing = capTaskRetroStrings(dedupTaskRetroStrings(missing), taskRetroMaxBasis)
	basis = capTaskRetroStrings(basis, taskRetroMaxBasis)
	switch {
	case len(missing) > 0:
		return taskRetroDecisionNeedEvidence, basis, missing
	case failed > 0:
		return taskRetroDecisionReverify, basis, missing
	default:
		return taskRetroDecisionNoRerun, basis, missing
	}
}

func taskRetroNextStep(state string) string {
	switch state {
	case taskRetroDecisionReverify:
		return taskRetroNextReverify
	case taskRetroDecisionNeedEvidence:
		return taskRetroNextNeedEvidence
	default:
		return taskRetroNextNoRerun
	}
}

// taskRetroObservation 是一次运行的类型化观察。Complete 只表示证据可用于归纳；
// 带 Holdout 的运行是留出验证，不进入归纳。
type taskRetroObservation struct {
	TaskID          int64
	RunID           int64
	TemplateID      string
	TemplateVersion string
	Family          string
	SampleID        string
	Holdout         *db.TaskRetroHoldout
	Instructions    *db.TaskRetroInstructions
	Outcomes        map[string]string
	Complete        bool
}

// buildTaskRetroPatterns 按失败检查项归并共同踩坑点。原因只由检查项标识表达，
// 不从摘要正文或模型建议推断根因；只参与完整证据，留出运行不进入归纳。
func buildTaskRetroPatterns(observations []taskRetroObservation) []taskRetroPattern {
	failures := map[string][]taskRetroEvidenceRef{}
	counterExamples := map[string][]taskRetroEvidenceRef{}
	for _, ob := range observations {
		if !ob.Complete || ob.Holdout != nil {
			continue
		}
		for _, checkID := range sortedTaskRetroKeys(ob.Outcomes) {
			ref := taskRetroEvidenceRef{TaskID: ob.TaskID, RunID: ob.RunID, CheckID: checkID}
			switch ob.Outcomes[checkID] {
			case taskRetroOutcomeFail:
				failures[checkID] = append(failures[checkID], ref)
			case taskRetroOutcomePass:
				counterExamples[checkID] = append(counterExamples[checkID], ref)
			}
		}
	}

	patterns := make([]taskRetroPattern, 0, len(failures))
	for _, checkID := range sortedTaskRetroKeys(failures) {
		refs := sortTaskRetroRefs(failures[checkID])
		patterns = append(patterns, taskRetroPattern{
			Cause:           "check:" + checkID,
			AffectedTasks:   taskRetroAffectedTasks(refs),
			EvidenceRefs:    capTaskRetroRefs(refs),
			CounterExamples: capTaskRetroRefs(sortTaskRetroRefs(counterExamples[checkID])),
		})
	}
	return patterns
}

// buildTaskRetroCandidates 按原因归并候选：显式登记的验收指令歧义优先提提示词；
// 同一模板的共享根因提模板候选；技能候选要求至少两个样本族与一个未参与归纳的
// 留出样本。已被提示词候选覆盖的检查项不再重复提模板或技能候选，否则同一
// 根因会得到互相矛盾的两条改动。
func buildTaskRetroCandidates(observations []taskRetroObservation) []taskRetroCandidate {
	candidates := make([]taskRetroCandidate, 0)
	promptCovered := buildTaskRetroPromptCandidates(observations, &candidates)

	failures := map[string][]taskRetroObservation{}
	holdouts := map[string][]taskRetroHoldoutRef{}
	for _, ob := range observations {
		if !ob.Complete {
			continue
		}
		for checkID, outcome := range ob.Outcomes {
			if ob.Holdout != nil {
				if outcome == taskRetroOutcomePass || outcome == taskRetroOutcomeFail {
					holdouts[checkID] = append(holdouts[checkID], taskRetroHoldoutRef{
						ref:         taskRetroEvidenceRef{TaskID: ob.TaskID, RunID: ob.RunID, CheckID: checkID},
						family:      ob.Holdout.Family,
						sampleID:    ob.Holdout.SampleID,
						ownFamily:   ob.Family,
						ownSampleID: ob.SampleID,
					})
				}
				continue
			}
			if outcome != taskRetroOutcomeFail {
				continue
			}
			failures[checkID] = append(failures[checkID], ob)
		}
	}

	templateCovered := map[string]bool{}
	for _, checkID := range sortedTaskRetroKeys(failures) {
		if promptCovered[checkID] {
			continue
		}
		group := failures[checkID]
		byTemplate := map[string][]taskRetroObservation{}
		for _, ob := range group {
			byTemplate[ob.TemplateID] = append(byTemplate[ob.TemplateID], ob)
		}
		for _, templateID := range sortedTaskRetroKeys(byTemplate) {
			templateGroup := byTemplate[templateID]
			versions := map[string]bool{}
			for _, ob := range templateGroup {
				versions[ob.TemplateVersion] = true
			}
			// 目标版本必须唯一可定位，且至少两个任务复现同一漏项。
			if len(versions) != 1 || len(templateGroup) < 2 {
				continue
			}
			version := templateGroup[0].TemplateVersion
			candidates = append(candidates, taskRetroCandidate{
				Type:          taskRetroCandidateTemplate,
				TargetRef:     "template:" + templateID + "@" + version,
				TargetVersion: version,
				Change:        "补齐模板 " + templateID + "@" + version + " 中检查项 " + checkID + " 的缺失步骤",
				EvidenceRefs:  capTaskRetroRefs(observationRefs(templateGroup, checkID)),
				Overturn:      "补齐后任一样本族该检查项仍失败，或目标模板版本变化，则撤销该候选",
			})
			templateCovered[checkID] = true
		}
	}

	for _, checkID := range sortedTaskRetroKeys(failures) {
		if promptCovered[checkID] || templateCovered[checkID] {
			continue
		}
		group := failures[checkID]
		families := map[string]bool{}
		samples := map[string]bool{}
		templates := map[string]bool{}
		for _, ob := range group {
			families[ob.Family] = true
			samples[ob.SampleID] = true
			templates[ob.TemplateID] = true
		}
		if len(families) < 2 || len(samples) < 2 || len(templates) < 2 {
			continue
		}
		holdoutRef, ok := pickTaskRetroHoldout(holdouts[checkID], families, samples)
		if !ok {
			continue
		}
		candidates = append(candidates, taskRetroCandidate{
			Type:          taskRetroCandidateSkill,
			TargetRef:     "skill:docqa-" + checkID,
			TargetVersion: taskRetroSkillVersion,
			Change:        fmt.Sprintf("新增通用文档质检技能：覆盖检查项 %s（跨 %d 个样本族）", checkID, len(families)),
			EvidenceRefs:  capTaskRetroRefs(observationRefs(group, checkID)),
			Overturn:      "留出样本未复现该缺陷，或任一样本族结果不一致，则撤销该候选",
			HoldoutRef:    &holdoutRef,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Type != candidates[j].Type {
			return candidates[i].Type < candidates[j].Type
		}
		return candidates[i].TargetRef < candidates[j].TargetRef
	})
	return candidates
}

// buildTaskRetroPromptCandidates 只为普通文档验收指令的显式歧义生成提示词候选。
// 合格反例的定义很窄：运行登记的歧义检查项在同一次运行里确实判为失败。一个
// 合格反例就够；同一指令被登记成多个版本时无法定位目标版本，宁可不提。
// 返回值是已由提示词候选覆盖的检查项，供模板与技能候选去重。
func buildTaskRetroPromptCandidates(observations []taskRetroObservation,
	out *[]taskRetroCandidate) map[string]bool {
	type promptKey struct{ instructionsID, checkID string }
	type promptGroup struct {
		versions map[string]bool
		refs     []taskRetroEvidenceRef
	}

	groups := map[promptKey]*promptGroup{}
	for _, ob := range observations {
		if !ob.Complete || ob.Holdout != nil || ob.Instructions == nil {
			continue
		}
		for _, ambiguity := range ob.Instructions.Ambiguities {
			if ob.Outcomes[ambiguity.CheckID] != taskRetroOutcomeFail {
				continue
			}
			key := promptKey{instructionsID: ob.Instructions.ID, checkID: ambiguity.CheckID}
			group := groups[key]
			if group == nil {
				group = &promptGroup{versions: map[string]bool{}}
				groups[key] = group
			}
			group.versions[ob.Instructions.Version] = true
			group.refs = append(group.refs, taskRetroEvidenceRef{
				TaskID: ob.TaskID, RunID: ob.RunID, CheckID: ambiguity.CheckID,
			})
		}
	}

	keys := make([]promptKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].instructionsID != keys[j].instructionsID {
			return keys[i].instructionsID < keys[j].instructionsID
		}
		return keys[i].checkID < keys[j].checkID
	})

	covered := map[string]bool{}
	for _, key := range keys {
		group := groups[key]
		if len(group.versions) != 1 || len(group.refs) == 0 {
			continue
		}
		var version string
		for v := range group.versions {
			version = v
		}
		*out = append(*out, taskRetroCandidate{
			Type:          taskRetroCandidatePrompt,
			TargetRef:     "prompt:" + key.instructionsID + "@" + version,
			TargetVersion: version,
			Change: "在验收指令 " + key.instructionsID + "@" + version + " 中明确检查项 " +
				key.checkID + " 的判定读法，只保留一种解释，其余检查项保持不变，重跑同一批文档后再复盘",
			EvidenceRefs: capTaskRetroRefs(sortTaskRetroRefs(group.refs)),
			Overturn:     "若明确读法后该检查项在任一样本上仍失败，或验收指令版本变化，则撤销该提示词候选",
		})
		covered[key.checkID] = true
	}
	return covered
}

type taskRetroHoldoutRef struct {
	ref         taskRetroEvidenceRef
	family      string
	sampleID    string
	ownFamily   string
	ownSampleID string
}

func pickTaskRetroHoldout(holdouts []taskRetroHoldoutRef, families, samples map[string]bool) (taskRetroEvidenceRef, bool) {
	sorted := make([]taskRetroHoldoutRef, len(holdouts))
	copy(sorted, holdouts)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].ref.TaskID != sorted[j].ref.TaskID {
			return sorted[i].ref.TaskID < sorted[j].ref.TaskID
		}
		return sorted[i].ref.RunID < sorted[j].ref.RunID
	})
	for _, h := range sorted {
		if families[h.family] || samples[h.sampleID] {
			continue
		}
		// 留出运行自身也不能复用归纳样本，否则不算独立留出。
		if families[h.ownFamily] || samples[h.ownSampleID] {
			continue
		}
		return h.ref, true
	}
	return taskRetroEvidenceRef{}, false
}

func observationRefs(obs []taskRetroObservation, checkID string) []taskRetroEvidenceRef {
	refs := make([]taskRetroEvidenceRef, 0, len(obs))
	for _, ob := range obs {
		refs = append(refs, taskRetroEvidenceRef{TaskID: ob.TaskID, RunID: ob.RunID, CheckID: checkID})
	}
	return sortTaskRetroRefs(refs)
}

func sortTaskRetroRefs(refs []taskRetroEvidenceRef) []taskRetroEvidenceRef {
	out := make([]taskRetroEvidenceRef, len(refs))
	copy(out, refs)
	sort.Slice(out, func(i, j int) bool {
		if out[i].TaskID != out[j].TaskID {
			return out[i].TaskID < out[j].TaskID
		}
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		return out[i].CheckID < out[j].CheckID
	})
	return out
}

func taskRetroAffectedTasks(refs []taskRetroEvidenceRef) []int64 {
	out := make([]int64, 0, len(refs))
	seen := map[int64]bool{}
	for _, ref := range refs {
		if seen[ref.TaskID] {
			continue
		}
		seen[ref.TaskID] = true
		out = append(out, ref.TaskID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func capTaskRetroRefs(refs []taskRetroEvidenceRef) []taskRetroEvidenceRef {
	if len(refs) > taskRetroMaxRefs {
		refs = refs[:taskRetroMaxRefs]
	}
	out := make([]taskRetroEvidenceRef, len(refs))
	copy(out, refs)
	return out
}

func capTaskRetroStrings(list []string, max int) []string {
	if len(list) > max {
		list = list[:max]
	}
	out := make([]string, len(list))
	copy(out, list)
	return out
}

func dedupTaskRetroStrings(list []string) []string {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, s := range list {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func sortedTaskRetroKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
