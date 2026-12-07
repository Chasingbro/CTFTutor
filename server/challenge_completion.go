package server

import (
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// ctfCompletionAllowed 报告任务“正常收尾”是否已有可验证证据。只有 solve 任务
// 受约束：必须有已验证 flag，或所有已定义 checkpoint 的最新探针都通过；否则
// 不得落 done——CTF 题不能用正常退出冒充解出。非 solve 任务与查询失败保持原行为。
//
// 候选 flag 人工验证优先于本地探针：pending 表示人还没验，rejected 表示人已判
// 未通过。两种状态都不得判完成，即使旧 verified flag 或旧探针通过仍在。
func (e *Engine) ctfCompletionAllowed(taskID string) (bool, string) {
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil {
		return true, ""
	}
	card, mode, _, err := e.m.pg.TaskChallengeMeta(id)
	if err != nil {
		return true, ""
	}
	if blocked, state, berr := e.m.pg.TaskFlagReviewBlocksDone(id); berr == nil && blocked {
		switch mode {
		case challengeModeSolve, challengeModeCoach:
			if state == db.FlagReviewPending {
				return false, "候选 flag 待人工平台验证，暂不能标记完成"
			}
			return false, "最近一次候选 flag 被人工判定未通过，请按反馈继续解题"
		}
	}
	if mode != challengeModeSolve {
		return true, ""
	}
	if strings.TrimSpace(card.VerifiedFlag) != "" {
		return true, ""
	}
	cps, err := e.m.pg.ListCheckpoints(id)
	if err != nil || len(cps) == 0 {
		return false, "没有可验证的完成条件：请补充 flag 或 checkpoint 后再继续"
	}
	latest, err := e.m.pg.LatestProbePass(id)
	if err != nil {
		return true, ""
	}
	for _, cp := range cps {
		pass, seen := latest[cp.ID]
		if !seen || !pass {
			return false, "checkpoint 尚未全部通过，任务不能标记完成"
		}
	}
	return true, ""
}
