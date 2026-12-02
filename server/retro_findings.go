package server

// reviewer 输出（benchmark harness P4-2）：一次评审只有一份严格 JSON 数组，
// 每个元素是一条可落地建议。解析是整批的唯一闸口——模型输出不可信，宁可整批
// 失败（上层回 502、不落提案），也不把残缺建议写进技能库。
//
// 上限 3 条：一次复盘容易堆出互相冲突的改动，超过部分按输出顺序丢弃，
// 保序是为了让「先给的证据最强的建议」优先进入后续门禁。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// retroMaxFindings 同时是 prompt 的上限声明与解析后的保留条数。
const retroMaxFindings = 3

// retroEdit 指向要改的技能文件与章节；patch 是建议改动正文，由后续应用脚本落盘。
type retroEdit struct {
	Skill   string `json:"skill"`
	Section string `json:"section"`
	Patch   string `json:"patch"`
}

type retroFinding struct {
	Pattern            string    `json:"pattern"`
	Category           string    `json:"category"`
	EvidenceAttemptIDs []int64   `json:"evidence_attempt_ids"`
	CounterEvidence    string    `json:"counter_evidence"`
	Edit               retroEdit `json:"edit"`
	Confidence         float64   `json:"confidence"`
	RerunTaskIDs       []int64   `json:"rerun_task_ids"`
}

// retroFindingWire 是解码用的影子结构：confidence 用指针才能区分「没写」与
// 「显式写 0」——0 是合法低置信度，缺字段说明模型没按契约输出，两者不能混为一谈。
type retroFindingWire struct {
	Pattern            string    `json:"pattern"`
	Category           string    `json:"category"`
	EvidenceAttemptIDs []int64   `json:"evidence_attempt_ids"`
	CounterEvidence    string    `json:"counter_evidence"`
	Edit               retroEdit `json:"edit"`
	Confidence         *float64  `json:"confidence"`
	RerunTaskIDs       []int64   `json:"rerun_task_ids"`
}

// finding 把影子结构转成冻结结构并校验：先查结构，再查 confidence 是否存在。
func (w retroFindingWire) finding() (retroFinding, error) {
	f := retroFinding{
		Pattern:            w.Pattern,
		Category:           w.Category,
		EvidenceAttemptIDs: w.EvidenceAttemptIDs,
		CounterEvidence:    w.CounterEvidence,
		Edit:               w.Edit,
		RerunTaskIDs:       w.RerunTaskIDs,
	}
	if w.Confidence != nil {
		f.Confidence = *w.Confidence
	}
	if err := validateRetroFinding(f); err != nil {
		return retroFinding{}, err
	}
	if w.Confidence == nil {
		return retroFinding{}, errors.New("confidence missing")
	}
	return f, nil
}

// parseRetroFindings 只接受单个 JSON 数组：顶层是对象、数组后还有内容、零条
// 发现都算整批失败。未知字段不报错——多出来的键不是承诺字段，按契约字段取值
// 即可，没必要为此丢掉整批建议。
//
// 先截断到前 retroMaxFindings 条再校验：第 4 条之后本来就会被丢弃，不该因为它
// 残缺而让前 3 条可用建议整批失败。
func parseRetroFindings(raw string) ([]retroFinding, error) {
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	var wire []retroFindingWire
	if err := dec.Decode(&wire); err != nil {
		return nil, fmt.Errorf("评审输出不是 JSON 数组: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("评审输出在 JSON 数组之后还有多余内容")
	}
	if len(wire) == 0 {
		return nil, errors.New("评审输出没有任何发现")
	}
	if len(wire) > retroMaxFindings {
		wire = wire[:retroMaxFindings]
	}
	out := make([]retroFinding, 0, len(wire))
	for i, w := range wire {
		f, err := w.finding()
		if err != nil {
			return nil, fmt.Errorf("第 %d 条发现不合法: %w", i+1, err)
		}
		out = append(out, f)
	}
	return out, nil
}

// validateRetroFinding 只查「后续流程会直接依赖」的字段：没有 pattern/edit.skill
// 的建议无法定位或无法应用；confidence 越界说明模型没按契约输出。
// 证据编号可以不填（模型确实可能找不到对应尝试），但填了就必须是正 id。
func validateRetroFinding(f retroFinding) error {
	switch {
	case strings.TrimSpace(f.Pattern) == "":
		return errors.New("pattern 为空")
	case strings.TrimSpace(f.Category) == "":
		return errors.New("category 为空")
	case strings.TrimSpace(f.Edit.Skill) == "":
		return errors.New("edit.skill 为空")
	case f.Confidence < 0 || f.Confidence > 1:
		return fmt.Errorf("confidence=%v 超出 0–1", f.Confidence)
	}
	for _, id := range f.EvidenceAttemptIDs {
		if id <= 0 {
			return fmt.Errorf("evidence_attempt_ids 含非正编号 %d", id)
		}
	}
	for _, id := range f.RerunTaskIDs {
		if id <= 0 {
			return fmt.Errorf("rerun_task_ids 含非正编号 %d", id)
		}
	}
	return nil
}
