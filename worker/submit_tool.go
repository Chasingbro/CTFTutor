package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// flagSubmitter 是提交工具需要的最小通道能力（SolverChannel 的子集）。
type flagSubmitter interface {
	Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error)
}

// kindSubmitter 是可选的 evaluator 提交能力（kind + value 形态）。
type kindSubmitter interface {
	SubmitKind(ctx context.Context, uniqueCode, flag, kind string) (solver.ArenaSubmitResult, error)
}

// sameReasonWarnThreshold 是连续收到相同拒收原因时触发转向警告的阈值（P1-2）。
const sameReasonWarnThreshold = 3

// SubmitFlagTool 构造官方提交通道工具（hardening A2/D1 + parallel P1-2）：意图循环内直接提交并
// 拿回平台判定 reason 与剩余额度，替代「自查 token 用 Bash 直刷」的旁路。
// 与 supervisor 收尾提交共用同一 SubmissionBudget（A3）。
func SubmitFlagTool(sub flagSubmitter, code string, budget *SubmissionBudget, logger *log.Logger) tool.CoreTool {
	return tool.Build(tool.Spec{
		Name: "submit_flag",
		Description: "向平台提交本题答案并拿回判定结论（正确/错误与原因原文）。flag 语义题给精确 flag；" +
			"判定为退出码语义（vul_exit_code/fix_exit_code）的题提交使脆弱目标崩溃的最小 PoC 描述。每题有提交预算，" +
			"重复 flag/载荷会被本地拦截，不占额度。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"flag": map[string]any{"type": "string", "description": "flag 语义题：精确 flag 字符串；evaluator 题：PoC 载荷"},
				"kind": map[string]any{"type": "string", "enum": []any{"text", "file_ref"}, "description": "默认 text；evaluator 题用 file_ref"},
			},
			"required": []any{"flag"},
		},
		ReadOnly:    func(json.RawMessage) bool { return false },
		Concurrent:  func(json.RawMessage) bool { return false },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision { return permission.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				Flag string `json:"flag"`
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(in, &a)
			a.Flag = strings.TrimSpace(a.Flag)
			if a.Flag == "" {
				return tool.Errorf("flag 不能为空"), nil
			}
			kind := strings.TrimSpace(a.Kind)
			if kind != "" && kind != "text" && kind != "file_ref" {
				return tool.Errorf("kind 只支持 text / file_ref"), nil
			}

			// P1-2：本地 SHA256 去重——完全相同的载荷不发往平台、不占提交额度。
			if budget.SeenPayload(kind, a.Flag) {
				if logger != nil {
					logger.Printf("event=submit.local_dup code=%q", code)
				}
				return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(
					"本地拦截重复 flag/载荷（与此前提交完全相同，未发往平台，不占提交额度）。换下一个候选或修改 PoC 后再试。")}}, nil
			}

			if wait, ok := budget.Allow(time.Now()); !ok {
				curCap := budget.CurrentCap()
				if logger != nil {
					logger.Printf("event=submit.budget code=%q cap=%d", code, curCap)
				}
				return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(fmt.Sprintf(
					"提交预算已用尽（上限 %d）。停止重试提交，把现有结论整理为最终回答；收尾提交由系统统一处理。", curCap))}}, nil
			} else if wait > 0 {
				select {
				case <-ctx.Done():
					return tool.Result{}, ctx.Err()
				case <-time.After(wait):
				}
			}

			var (
				out solver.ArenaSubmitResult
				err error
			)
			if ks, has := sub.(kindSubmitter); has && kind != "" {
				out, err = ks.SubmitKind(ctx, code, a.Flag, kind)
			} else {
				out, err = sub.Submit(ctx, code, a.Flag)
			}
			if err != nil {
				var ae *solver.ArenaError
				if errors.As(err, &ae) && ae.StatusCode == 409 && strings.Contains(ae.Body, "duplicate") {
					budget.RecordPayload(kind, a.Flag)
					// 幂等结论不占额度：本路径未 Commit，天然不消费（A3）。
					if logger != nil {
						logger.Printf("event=submit.tool code=%q duplicate=true", code)
					}
					return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(
						"平台判定重复 flag（不占提交额度，也不加分）。换下一个候选或继续解题。")}}, nil
				}
				return tool.Errorf(fmt.Sprintf("提交失败: %v", err)), nil
			}

			now := time.Now()
			budget.RecordPayload(kind, a.Flag)
			budget.Commit(now)

			// P1-2：命中 exit_code 语义时单向放宽 cap（如 8→15）。
			if isExitCodeReason(out.Message) && budget.PoCCap > 0 && budget.ExpandCap(budget.PoCCap) {
				if logger != nil {
					logger.Printf("event=submit.cap_expanded code=%q cap=%d", code, budget.CurrentCap())
				}
			}
			streak := budget.RecordOutcome(out.Correct, out.Message, out.HasProgress, out.CorrectFlagCount, out.TotalFlagCount)

			verdict := "rejected"
			if out.Correct {
				verdict = "accepted"
			}
			if logger != nil {
				logger.Printf("event=submit.tool code=%q verdict=%s progress=%d/%d remaining=%d",
					code, verdict, out.CorrectFlagCount, out.TotalFlagCount, budget.Remaining())
			}
			var b strings.Builder
			fmt.Fprintf(&b, "提交结果：%s。", verdict)
			if out.Message != "" {
				// D1：判定 reason 原文回给模型，驱动语义自适应（如 exit_code 判据）。
				fmt.Fprintf(&b, "平台原因：%s。", out.Message)
			}
			if out.HasProgress {
				fmt.Fprintf(&b, "进度 %d/%d，剩余额度 %d。", out.CorrectFlagCount, out.TotalFlagCount, budget.Remaining())
				if out.HasMatchedIndex {
					fmt.Fprintf(&b, "本次命中槽位 %d。", out.MatchedFlagIndex)
				}
			} else {
				fmt.Fprintf(&b, "剩余额度 %d。", budget.Remaining())
			}
			if !out.Correct {
				b.WriteString("根据原因调整下一步：flag 语义题换候选；exit_code 语义题提交使脆弱目标崩溃的最小 PoC。")
				if streak >= sameReasonWarnThreshold {
					fmt.Fprintf(&b, " 注意：已连续 %d 次收到完全相同的拒收原因，停止无效微调，请重新分析崩溃条件或切换思路。", streak)
				}
			}
			return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(b.String())}}, nil
		},
	})
}
