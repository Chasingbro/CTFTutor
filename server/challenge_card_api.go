package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// GET /api/tasks/{id}/challenge-card — 题目详情页的一次性聚合读取。
// 学员拿到脱敏后的 card、checkpoint 视图与提示历史；管理者的额外信息是 probe 原文。
func (s *Server) getChallengeCard(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	manager := s.isChallengeManager(r, taskID)

	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 500, "读取题目元数据失败: "+err.Error())
		return
	}
	if mode == "" {
		mode = "pentest"
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	latest, err := s.m.pg.LatestProbePass(taskID)
	if err != nil {
		writeErr(w, 500, "读取探针状态失败: "+err.Error())
		return
	}
	gate, err := s.hintGateForTask(task)
	if err != nil {
		writeErr(w, 500, "读取提示状态失败: "+err.Error())
		return
	}
	views := make([]map[string]any, 0, len(cps))
	for _, cp := range cps {
		pass, seen := latest[cp.ID]
		views = append(views, checkpointView(cp, pass, seen, manager))
	}
	scope := make([]db.TaskScope, 0)
	if as := s.m.Assets(); as != nil {
		if rows, err := as.ListTaskScopeWithSources(taskID); err == nil {
			scope = rows
		}
	}
	// flag 哈希对所有人隐藏：has_flag 已足以提示「本题是否已设 flag」。
	// 解法备注与 flag 过滤器只给管理者，checkpoint 的 probe 原文与 scope 行同理。
	if card.VerifyMode == "" {
		card.VerifyMode = verifyModeManual
	}
	viewCard := redactChallengeCard(card, manager)
	out := map[string]any{
		"task":        taskDTO(task, s.resolvedTaskStatus(task)),
		"challenge":   viewCard,
		"mode":        mode,
		"can_manage":  manager,
		"has_flag":    card.FlagHash != "",
		"scope":       scope,
		"checkpoints": views,
		"hint_gate":   gate.summary(),
		"hints":       s.hintHistory(task),
	}
	writeJSON(w, 200, out)
}

// mergeChallengeCard 把请求里「非零值」覆盖到旧卡上。零值代表「本次不改」，
// 与 SetTaskChallengeMeta 的 nil=不改保持同一语义。服务端管理的字段
// （origin / shortest_path_source / dispatched_* / verified_flag）永不接受客户端输入。
func mergeChallengeCard(old, in db.ChallengeCard, mode string) (db.ChallengeCard, error) {
	out := old
	if in.Category != "" {
		out.Category = in.Category
	}
	if in.Difficulty != "" {
		out.Difficulty = in.Difficulty
	}
	if in.HintBudget > 0 {
		out.HintBudget = in.HintBudget
	}
	if in.ShortestPath > 0 {
		out.ShortestPath = in.ShortestPath
	}
	if in.FlagRegex != "" {
		out.FlagRegex = in.FlagRegex
	}
	if in.Notes != "" {
		out.Notes = in.Notes
	}
	// ConnectionInfo 建题后不可改，调用方在合并前已校验；这里刻意不覆盖。
	if in.Attachments != nil {
		out.Attachments = in.Attachments
	}
	if in.HintMode != "" {
		if !validHintMode(in.HintMode) {
			return out, fmt.Errorf("hint_mode 只能是 teaching / hints-only / competition")
		}
		if mode != challengeModeCoach {
			return out, fmt.Errorf("hint_mode 仅 coach 模式可设置")
		}
		out.HintMode = in.HintMode
	}
	if mode != challengeModeCoach {
		out.HintMode = ""
	} else if out.HintMode == "" {
		out.HintMode = hintModeTeaching
	}
	if in.FlagHash != "" {
		if !validFlagHash(in.FlagHash) {
			return out, fmt.Errorf("flag_hash 必须是 64 位小写十六进制")
		}
		// 重发同一哈希不是「换 flag」，不能顺手作废 writeup 依赖的已验证明文。
		if in.FlagHash != old.FlagHash {
			out.VerifiedFlag = ""
		}
		out.FlagHash = in.FlagHash
	}
	if out.HintBudget <= 0 {
		out.HintBudget = 5
	}
	return out, nil
}

// POST /api/tasks/{id}/challenge-card — 合并更新。派发后靶机地址与模式冻结，
// 防止「改地址后让引擎去打另一台机器」。
func (s *Server) setChallengeCard(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.ensureManager(w, r, taskID, "仅 owner / 教练可修改题目") {
		return
	}
	// 与 startTask 共用同一把每任务锁：整卡读改写期间不允许并发派发写入
	// dispatched_at / dispatched_by，否则写回会用旧卡把它们抹掉。
	unlock := s.dispatchLocks.lock(taskID)
	defer unlock()
	var req struct {
		ChallengeCard *db.ChallengeCard `json:"challenge_card,omitempty"`
		Mode          string            `json:"mode,omitempty"`
		Flag          string            `json:"flag,omitempty"`
		Checkpoints   *[]db.Checkpoint  `json:"checkpoints,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Mode != "" && !validTaskMode(req.Mode) {
		writeErr(w, 400, "mode 只能是 pentest / solve / coach")
		return
	}
	if req.Checkpoints != nil && checkpointsContainPredicate(*req.Checkpoints) && !s.ensurePredicateAuthor(w, r) {
		return
	}
	old, oldMode, oldOwner, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 500, "读取题目元数据失败: "+err.Error())
		return
	}
	if oldMode == "" {
		oldMode = "pentest"
	}
	newMode := oldMode
	if req.Mode != "" {
		newMode = req.Mode
	}
	dispatched := old.DispatchedAt != ""
	// spec §5.6：模式只允许在「未派发且从未运行」时修改。
	if newMode != oldMode && (dispatched || task.FirstRunAt != 0) {
		writeErr(w, 409, "已派发或已运行的任务不能切换模式")
		return
	}
	if oldMode == "pentest" && (req.ChallengeCard != nil || strings.TrimSpace(req.Flag) != "") {
		writeErr(w, 400, "渗透任务不能设置 challenge_card 或 flag")
		return
	}
	// spec §5.6：靶机地址建题后不可修改——换地址等于换目标，
	// 已登记的 scope 与描述里的目标块都会失效。
	if req.ChallengeCard != nil {
		if in := strings.TrimSpace(req.ChallengeCard.ConnectionInfo); in != "" && in != strings.TrimSpace(old.ConnectionInfo) {
			writeErr(w, 409, "靶机地址建题后不可修改")
			return
		}
	}

	merged := old
	if req.ChallengeCard != nil {
		merged, err = mergeChallengeCard(old, *req.ChallengeCard, newMode)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	// 验证方式与模式同生命周期：派发前可改，派发或首次运行后冻结。
	// 老卡默认 manual；切离 solve 时若旧值是 auto 则随模式回落。
	verifyModeIn := ""
	if req.ChallengeCard != nil {
		verifyModeIn = req.ChallengeCard.VerifyMode
	}
	verifyMode, err := resolveVerifyMode(newMode, old.VerifyMode, verifyModeIn)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	oldVerifyMode, _ := normalizeVerifyMode(oldMode, old.VerifyMode)
	if verifyMode != oldVerifyMode && (dispatched || task.FirstRunAt != 0) {
		writeErr(w, 409, "已派发或已运行的任务不能切换验证方式")
		return
	}
	merged.VerifyMode = verifyMode
	flagHash := merged.FlagHash
	if plain := strings.TrimSpace(req.Flag); plain != "" {
		flagHash = flagSHA256(plain)
		if flagHash != old.FlagHash {
			merged.VerifiedFlag = ""
		}
	}
	if flagHash != "" && !validFlagHash(flagHash) {
		writeErr(w, 400, "flag_hash 必须是 64 位小写十六进制")
		return
	}
	merged.FlagHash = flagHash
	if newMode != challengeModeCoach {
		merged.HintMode = ""
	}

	var nextCps *[]db.Checkpoint
	if req.Checkpoints != nil {
		list := *req.Checkpoints
		if err := validateCheckpoints(list); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		list, err = autoFlagCheckpoint(list, merged.FlagHash)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		nextCps = &list
		merged.CheckpointTotal = len(list)
	} else if merged.FlagHash != "" && merged.FlagHash != old.FlagHash {
		// 只改 flag 时也要让判定跟着换：改写已有 flag_match 的 expected_sha256，
		// 没有 flag checkpoint 则补一条。
		list, err := s.m.pg.ListCheckpoints(taskID)
		if err != nil {
			writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
			return
		}
		list, err = autoFlagCheckpoint(list, merged.FlagHash)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		nextCps = &list
		merged.CheckpointTotal = len(list)
	}
	// 先写 checkpoint 再写卡片：checkpoint 失败时卡片保持原样，不会出现
	// 「卡片说有 N 个 checkpoint、库里却是旧的」组合。
	if nextCps != nil {
		if err := s.m.pg.ReplaceCheckpoints(taskID, *nextCps); err != nil {
			writeErr(w, 500, "保存 checkpoint 失败: "+err.Error())
			return
		}
	}
	var modePtr *string
	if req.Mode != "" {
		modePtr = &newMode
	}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &merged, modePtr, oldOwner); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	// 模式或验证方式变化会改变 worker 的工具集（submit_flag 只在 solve+auto
	// 注入），旧 bundle 必须失效。
	if newMode != oldMode || verifyMode != oldVerifyMode {
		s.invalidateTaskAgents()
	}
	card, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	respCps := []db.Checkpoint{}
	if nextCps != nil {
		respCps = *nextCps
	} else if list, lerr := s.m.pg.ListCheckpoints(taskID); lerr == nil {
		respCps = list
	}
	if respCps == nil {
		respCps = []db.Checkpoint{}
	}
	// 响应不返回 flag_hash / verified_flag（spec §5.6 末条），但保留 notes 等可编辑字段。
	writeJSON(w, 200, map[string]any{"challenge_card": redactChallengeCardAfterWrite(card), "mode": mode, "checkpoints": respCps})
}
