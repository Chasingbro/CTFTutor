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
		"提交候选 flag 并运行本题全部 checkpoint 验证。工具会先用候选值跑所有 flag_match，"+
			"再确定性运行其余 checkpoint（文件/输出/谓词/端口）。只返回通过与否的 checkpoint id；"+
			"通过后服务端会自行记录验证结果。仅在本题开启自动验证时可用。",
		objSchema(map[string]any{
			"value": strParam("候选 flag 明文；省略时按探针定义里的 path 从产物文件读取"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			// 调用时再查一次库：bundle 缓存失效前也不能让旧工具越权。
			if !s.shouldSubmitFlagTool(task) {
				return actool.Errorf("本题未开启自动验证（solve + auto），submit_flag 不可用"), nil
			}
			var args struct {
				Value string `json:"value"`
			}
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			candidate := strings.TrimSpace(args.Value)
			cps, err := s.m.pg.ListCheckpoints(mustParseInt64(task.ID))
			if err != nil {
				return actool.Errorf("读取 checkpoint 失败: " + err.Error()), nil
			}
			if len(cps) == 0 {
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
