package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/coach"
)

const diagnosisReviewTimeout = 20 * time.Second

var flagShape = regexp.MustCompile(`(?i)\b(flag|ctf|[a-z0-9]+ctf)\{[^}\n]{1,200}\}`)

type diagnosisReviewOutput struct {
	Type        string `json:"type"`
	Advice      string `json:"advice"`
	CitationSeq int64  `json:"citation_seq"`
}

const diagnosisReviewSystem = `你是 CTF 教练。只输出一个 JSON 对象，不要 Markdown 代码块、不要解释：
{"type":"T|K|R|X","advice":"不超过 200 字的中文建议","citation_seq":<轨迹编号>}
type 只能是 T/K/R/X；citation_seq 必须来自给定轨迹；禁止输出 flag 或任何 flag 形态字符串。`

// parseDiagnosisReview validates an LLM review against the same trace the rules
// saw. It never invents evidence: the citation must be an existing activity id.
func parseDiagnosisReview(raw string, trace []coach.Activity) (coach.Diagnosis, error) {
	var out diagnosisReviewOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &out); err != nil {
		return coach.Diagnosis{}, fmt.Errorf("复核输出不是 JSON: %w", err)
	}
	typ := coach.BottleneckType(strings.ToUpper(strings.TrimSpace(out.Type)))
	switch typ {
	case coach.TypeT, coach.TypeK, coach.TypeR, coach.TypeX:
	default:
		return coach.Diagnosis{}, fmt.Errorf("复核类型必须是 T/K/R/X")
	}
	advice := strings.TrimSpace(out.Advice)
	if advice == "" || utf8.RuneCountInString(advice) > 200 {
		return coach.Diagnosis{}, fmt.Errorf("复核建议为空或超过 200 字")
	}
	if flagShape.MatchString(advice) {
		return coach.Diagnosis{}, fmt.Errorf("复核建议包含 flag 形态字符串")
	}
	for _, a := range trace {
		if a.Seq == out.CitationSeq {
			return coach.Diagnosis{
				Type:   typ,
				Label:  typ.Label(),
				Advice: advice,
				Evidence: []coach.Evidence{{
					Seq:    out.CitationSeq,
					Reason: "LLM 复核依据",
				}},
			}, nil
		}
	}
	return coach.Diagnosis{}, fmt.Errorf("citation_seq %d 不在轨迹中", out.CitationSeq)
}

// POST /api/tasks/{id}/diagnosis/review — 仅对规则无法归类的卡点做一次 LLM 复核。
// 输出不落库、不进 CCI；调用方每次请求都会产生一次模型开销。
func (s *Server) taskDiagnosisReview(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	trace := s.coachTrace(task)
	base := s.diagnoseTask(task)
	if base.Type != coach.TypeUnknown {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":     "当前卡点已由规则判定，无需 LLM 复核",
			"diagnosis": base,
		})
		return
	}
	lines := make([]string, 0, 80)
	for _, a := range trace {
		if len(lines) >= 80 {
			break
		}
		marker := ""
		if a.IsError {
			marker = " [error]"
		}
		lines = append(lines, fmt.Sprintf("#%d %s%s %s", a.Seq, a.Tool, marker, truncateRunes(a.Summary, 120)))
	}
	user := "轨迹（#id 为活动编号）：\n" + strings.Join(lines, "\n")
	if reason := base.Evidence; len(reason) > 0 {
		user += "\n\n规则兜底理由：" + reason[0].Reason
	}
	if len(base.Remaining) > 0 {
		user += "\n未通过 checkpoint：" + strings.Join(base.Remaining, ", ")
	}

	rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "coach"}
	ctx, cancel := context.WithTimeout(r.Context(), diagnosisReviewTimeout)
	defer cancel()
	msg, _, _, err := rt.Complete(ctx, llm.CompletionRequest{
		System:    []string{diagnosisReviewSystem},
		Messages:  []llm.Message{llm.UserText(user)},
		MaxTokens: 400,
		Thinking:  "disabled",
	})
	if err != nil {
		log.Printf("[diagnosis] task %s 复核失败: %v", task.ID, err)
		writeErr(w, hintLLMStatus(err), "LLM 复核失败: "+err.Error())
		return
	}
	review, err := parseDiagnosisReview(msg.Text(), trace)
	if err != nil {
		// 原始输出可能回显题面或 flag，只记录长度与解析错误。
		log.Printf("[diagnosis] task %s 复核输出不可用（%d 字符）: %v", task.ID, utf8.RuneCountInString(msg.Text()), err)
		writeErr(w, http.StatusBadGateway, "复核输出不可用")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reviewed": true, "diagnosis": review, "base": base,
	})
}
