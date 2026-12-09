package server

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/db"
)

// shouldRunProbeTool reports whether this task is a CTF task (solve or coach).
// Checked again inside the handler: bundles are cached, task mode may change.
func (s *Server) shouldRunProbeTool(task *Task) bool {
	if task == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	_, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(task.ID))
	if err != nil {
		return false
	}
	return mode == challengeModeSolve || mode == challengeModeCoach
}

// runProbeTool is the in-process replacement for calling the probe HTTP API with
// a token. It runs one checkpoint through the deterministic probe engine and
// returns pass/fail. flag_match observes only a hash prefix and length, never
// the plaintext flag.
func (s *Server) runProbeTool(task *Task) actool.CoreTool {
	return wrTool("run_probe",
		"运行本题一个 checkpoint 的确定性探针。提交 flag_match 时把候选值放进 value。只返回是否通过；"+
			"指导模式不回显探针细节。flag 类结论必须先通过本工具，不能只凭自述上报。",
		objSchema(map[string]any{
			"probe_id": strParam("checkpoint id（见题面 checkpoint 列表）"),
			"value":    strParam("可选：flag_match 的候选 flag 明文；其他探针忽略"),
		}, "probe_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if !s.shouldRunProbeTool(task) {
				return actool.Errorf("本题不是 CTF 任务，run_probe 不可用"), nil
			}
			var args struct {
				ProbeID string `json:"probe_id"`
				Value   string `json:"value"`
			}
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			probeID := strings.TrimSpace(args.ProbeID)
			if probeID == "" {
				return actool.Errorf("probe_id 必填"), nil
			}
			taskID := mustParseInt64(task.ID)
			cps, err := s.m.pg.ListCheckpoints(taskID)
			if err != nil {
				return actool.Errorf("读取 checkpoint 失败: " + err.Error()), nil
			}
			var cp *db.Checkpoint
			for i := range cps {
				if cps[i].ID == probeID {
					cp = &cps[i]
					break
				}
			}
			if cp == nil {
				// 在线无人评测无本地 flag_match checkpoint 时，自动转发至平台 submit API。
				if probeID == "flag_match" || strings.Contains(strings.ToLower(probeID), "flag") {
					if card, _, _, merr := s.m.pg.TaskChallengeMeta(taskID); merr == nil && card.Benchmark != nil && card.Benchmark.Enabled {
						outcome, serr := s.submitBenchmarkFlag(ctx, task, "", strings.TrimSpace(args.Value))
						if serr != nil && !outcome.OK {
							return actool.Errorf(outcome.Message), nil
						}
						return jsonResult(map[string]any{
							"probe_id": probeID,
							"pass":     outcome.Correct,
							"status":   outcome.Status,
							"observed": outcome.Message,
							"score":    outcome.Score,
						})
					}
				}
				return actool.Errorf("checkpoint 不存在: " + probeID), nil
			}
			run, err := s.runCheckpoint(ctx, task, cp, strings.TrimSpace(args.Value))
			if err != nil {
				return actool.Errorf("探针执行失败: " + err.Error()), nil
			}
			out := map[string]any{
				"probe_id": probeID, "pass": run.Pass, "elapsed_ms": run.ElapsedMs,
			}
			// 与 HTTP 端点保持同一脱敏口径（challenge_api.go:290-296）：
			// 指导模式不回显细节；solve 模式将 observed/error 作为调试线索返回。
			if _, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID); mode == challengeModeCoach {
				out["observed"] = "（指导模式不回显探针细节）"
				out["error"] = ""
			} else {
				out["observed"] = run.Observed
				out["error"] = run.Error
			}
			return jsonResult(out)
		})
}
