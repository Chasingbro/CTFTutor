package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// shouldSubmitFlagTool 决定 worker 是否能看到 submit_flag：只有 solve 且
// verify_mode=auto 的题才有。每次建 bundle 时读库，验证方式变更后由
// setChallengeCard 调 invalidateTaskAgents 让这里重新判断。
func (s *Server) shouldSubmitFlagTool(task *Task) bool {
	if task == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(task.ID))
	if err != nil {
		return false
	}
	return mode == challengeModeSolve && card.VerifyMode == verifyModeAuto
}

func checkpointProbeType(cp db.Checkpoint) string {
	p, err := probe.Parse(cp.Probe)
	if err != nil {
		return ""
	}
	return p.Type
}

// submitFlagTool 是自动验证模式下 worker 的提交入口：先跑所有 flag_match
// （候选值由模型传入），再按 ord 确定性跑其余 checkpoint。返回只含 pass/fail
// 的 id 列表，绝不回显 expected_sha256、observed 或候选明文。
func (s *Server) submitFlagTool(task *Task) actool.CoreTool {
	return wrTool("submit_flag",
		"提交候选 flag 并运行确定性验证。本地题会运行全部 checkpoint；在线无人评测题会自动以 15s 短超时提交到平台 submit 接口（超时自动入候选池后台退避重试）并同步解锁 report_finding。",
		objSchema(map[string]any{
			"value":       strParam("候选 flag 明文；省略时按探针定义里的 path 从产物文件读取"),
			"unique_code": strParam("在线无人评测可选：题目 unique_code（如 bctf2026-11）；省略时自动从当前意图推断"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			// 调用时再查一次库：bundle 缓存失效前也不能让旧工具越权。
			if !s.shouldSubmitFlagTool(task) {
				return actool.Errorf("本题未开启自动验证（solve + auto），submit_flag 不可用"), nil
			}
			var args struct {
				Value      string `json:"value"`
				UniqueCode string `json:"unique_code"`
			}
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			candidate := strings.TrimSpace(args.Value)
			taskID := mustParseInt64(task.ID)
			cps, err := s.m.pg.ListCheckpoints(taskID)
			if err != nil {
				return actool.Errorf("读取 checkpoint 失败: " + err.Error()), nil
			}
			if len(cps) == 0 {
				// 在线无人评测模式无本地 checkpoint：透明转发到平台 submit API（15s 短超时 + 异步退避重试）。
				if card, _, _, merr := s.m.pg.TaskChallengeMeta(taskID); merr == nil && card.Benchmark != nil && card.Benchmark.Enabled {
					outcome, serr := s.submitBenchmarkFlag(ctx, task, args.UniqueCode, candidate)
					if serr != nil && !outcome.OK {
						return actool.Errorf(outcome.Message), nil
					}
					return jsonResult(outcome)
				}
				return actool.Errorf("本题未定义 checkpoint"), nil
			}
			// flag_match 先跑：候选值只需对 flag 生效，其余 checkpoint 不读 value。
			ordered := make([]db.Checkpoint, 0, len(cps))
			for _, cp := range cps {
				if checkpointProbeType(cp) == probe.TypeFlagMatch {
					ordered = append(ordered, cp)
				}
			}
			for _, cp := range cps {
				if checkpointProbeType(cp) != probe.TypeFlagMatch {
					ordered = append(ordered, cp)
				}
			}
			passed := make([]string, 0, len(ordered))
			failed := make([]string, 0, len(ordered))
			for i := range ordered {
				run, err := s.runCheckpoint(ctx, task, &ordered[i], candidate)
				if err == nil && run.Pass {
					passed = append(passed, ordered[i].ID)
					continue
				}
				failed = append(failed, ordered[i].ID)
			}
			res, _ := jsonResult(map[string]any{
				"passed":     passed,
				"failed":     failed,
				"total":      len(ordered),
				"all_passed": len(failed) == 0,
			})
			// transcript 入参脱敏：与 propose_platform_submit 同一承诺（spec §7.5.8）。
			if candidate != "" {
				if redactErr := s.redactTranscriptValue(task.ExpID, candidate); redactErr != nil {
					logf("transcript redact failed task=%s: %v", task.ID, redactErr)
				}
				// 候选登记必须在工具结束后做：登记会暂停本题自动解题，提前做会把
				// 本次还没跑完的 checkpoint 一起取消。
				if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceSubmitFlag, candidate, nil); regErr != nil &&
					!errors.Is(regErr, db.ErrFlagReviewPending) {
					logf("flag review register failed task=%s: %v", task.ID, regErr)
				}
			}
			return res, nil
		})
}
