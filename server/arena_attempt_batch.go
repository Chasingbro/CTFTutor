package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/probe"
)

// Arena 评测批次（计划 §3.6）：runtime_kind='arena' 的批次复用
// evaluation_batches / evaluation_items / evaluation_attempts 三表，绑定一条平台
// attempt，题项来源于该 attempt 下已绑定的题卡。批次内部调度与收敛在
// server/benchmark_scheduler.go（advanceArenaEvaluation），这里只做创建与快照冻结。

// arenaBatchCreateReq 是「从 attempt 建评测批次」的入参。最大并发/尝试次数沿用
// CLI 批次的上限，避免同一批次把平台环境并发拉满。
type arenaBatchCreateReq struct {
	Title                 string  `json:"title"`
	TaskIDs               []int64 `json:"task_ids"`
	MaxConcurrency        int     `json:"max_concurrency"`
	MaxAttempts           int     `json:"max_attempts"`
	AttemptTimeoutSeconds int     `json:"attempt_timeout_seconds"`
	BatchSeconds          int     `json:"batch_seconds"`
	RequestID             string  `json:"request_id"`
}

// arenaItemChallengeError 表示题项快照缺少可驱动的 challenge 引用。
var errArenaItemChallengeMissing = errors.New("题卡缺少 arena challenge_id，无法驱动环境")

// buildArenaEvaluationSnapshot 冻结一道 arena 题的题项快照。
//
// 与 buildEvaluationSnapshot 的差别只在授权口径：arena 题目的靶场地址来自平台
// attempt 响应（AGENTS.md 合规边界「平台声明」层），因此不要求回环地址，改为要求
// 该任务已登记本 attempt 声明的范围行——地址必须是平台说过的那一个。
// probe 判据不放宽：仍要求 solve + 自动验证 + 全部 checkpoint 走 flag_match。
func (s *Server) buildArenaEvaluationSnapshot(taskID, attemptID int64) (db.EvaluationItemSnapshot, error) {
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		return db.EvaluationItemSnapshot{}, errors.New("模板题不存在")
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	if mode != challengeModeSolve {
		return db.EvaluationItemSnapshot{}, errors.New("模板题必须是 solve 模式")
	}
	if card.VerifyMode != verifyModeAuto {
		return db.EvaluationItemSnapshot{}, errors.New("模板题需使用自动验证，人工验证无法在无人值守下判定")
	}
	if card.Arena == nil || card.Arena.AttemptDBID != attemptID {
		return db.EvaluationItemSnapshot{}, errors.New("题目未绑定本次 arena attempt")
	}
	challengeID := strings.TrimSpace(card.Arena.ChallengeID)
	if challengeID == "" {
		return db.EvaluationItemSnapshot{}, errArenaItemChallengeMissing
	}
	if _, ok, err := s.m.pg.PlatformChallengeByTask(taskID); err == nil && ok {
		return db.EvaluationItemSnapshot{}, errors.New("平台在线题暂不支持评测（账本按单题绑定，需独立设计）")
	}
	rows, err := s.m.pg.ListArenaScopes(attemptID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	declared := false
	for _, sc := range rows {
		if sc.TaskID == taskID {
			declared = true
			break
		}
	}
	if !declared {
		return db.EvaluationItemSnapshot{}, errors.New("题目地址未由平台 attempt 声明，不能入 arena 批次")
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	if len(cps) == 0 {
		return db.EvaluationItemSnapshot{}, errors.New("模板题没有可判定的 checkpoint")
	}
	for _, cp := range cps {
		switch checkpointProbeType(cp) {
		case probe.TypeFlagMatch:
		default:
			return db.EvaluationItemSnapshot{}, errors.New("checkpoint " + cp.ID + " 的首版评测不支持该探针类型")
		}
	}
	snap := db.EvaluationItemSnapshot{
		SourceTaskID: taskID, Name: task.Name, Description: task.Description, Goal: task.Goal,
		Mode: mode, VerifyMode: card.VerifyMode, Category: card.Category, Difficulty: card.Difficulty,
		ConnectionInfo: card.ConnectionInfo, Checkpoints: cps, Attachments: card.Attachments,
		Arena: &db.EvaluationArenaRef{
			AttemptDBID: attemptID, ChallengeID: challengeID, UniqueCode: card.Arena.UniqueCode,
		},
	}
	// scope 不冻结：平台声明地址按 attempt 收回，复制进派生任务会把授权变成
	// 不随 attempt 关闭而消失的普通行（close 只删带 attempt_id 的行）。题项环境
	// 启动时再由调度器按本 attempt 重新登记。
	raw, err := json.Marshal(snap)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	// 与 CLI 批次同一算法：快照正文的 sha256 是冻结证据，改动即需重建批次。
	sum := sha256.Sum256(raw)
	snap.SnapshotSHA256 = hex.EncodeToString(sum[:])
	return snap, nil
}

// POST /api/arena/attempts/{id}/evaluations — 从 attempt 建 arena 评测批次。
//
// 窗口不足不拒绝创建：批次照常落库但 status='blocked'（block_reason 写明剩余
// 窗口），这样用户能在列表里看到「为什么不能跑」而不是一个消失的请求。
func (s *Server) arenaAttemptBatchCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	var req arenaBatchCreateReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if len(req.TaskIDs) == 0 || len(req.TaskIDs) > 100 {
		writeErr(w, http.StatusBadRequest, "task_ids 必须为 1–100 道题")
		return
	}
	if req.MaxConcurrency <= 0 {
		req.MaxConcurrency = 1
	}
	if req.MaxConcurrency > 3 {
		writeErr(w, http.StatusBadRequest, "max_concurrency 上限 3")
		return
	}
	if req.MaxAttempts <= 0 {
		req.MaxAttempts = 1
	}
	if req.MaxAttempts > 2 {
		writeErr(w, http.StatusBadRequest, "max_attempts 上限 2")
		return
	}
	if req.AttemptTimeoutSeconds <= 0 || req.AttemptTimeoutSeconds > 86400 {
		writeErr(w, http.StatusBadRequest, "attempt_timeout_seconds 必须是 1–86400")
		return
	}
	if req.BatchSeconds <= 0 || req.BatchSeconds > 604800 {
		writeErr(w, http.StatusBadRequest, "batch_seconds 必须是 1–604800")
		return
	}
	if att.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能建评测批次")
		return
	}
	snaps := make([]db.EvaluationItemSnapshot, 0, len(req.TaskIDs))
	for _, taskID := range req.TaskIDs {
		if !s.canAccessTask(r, taskID) {
			writeErr(w, http.StatusNotFound, "模板题不存在")
			return
		}
		snap, err := s.buildArenaEvaluationSnapshot(taskID, att.ID)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "题目 "+strconv.FormatInt(taskID, 10)+" 不能入批："+err.Error())
			return
		}
		snaps = append(snaps, snap)
	}
	v, _ := viewerFrom(r)
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: v.ID, Title: strings.TrimSpace(req.Title), RuntimeKind: db.RuntimeKindArena,
		MaxConcurrency: req.MaxConcurrency, MaxAttempts: req.MaxAttempts,
		AttemptTimeoutSeconds: req.AttemptTimeoutSeconds, BatchSeconds: req.BatchSeconds,
		// strategy 列受既有 CHECK（planner_worker / direct_cli）约束，本轮不动它：
		// arena 批次沿用 direct_cli（同样没有本机账本），真正的分流看 runtime_kind。
		RequestID: strings.TrimSpace(req.RequestID), Strategy: executor.StrategyDirectCLI,
		ArenaAttemptID: att.ID, Items: snaps,
	})
	if err != nil {
		if errors.Is(err, db.ErrArenaAttemptClosed) {
			writeErr(w, http.StatusConflict, "attempt 已关闭，不能建评测批次")
			return
		}
		writeErr(w, http.StatusInternalServerError, "创建批次失败: "+err.Error())
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取批次失败: "+err.Error())
		return
	}
	// 幂等重放会返回原批次，可能已经处于待清理：响应与列表/详情共用展示映射，
	// 不把内部 marker 裸串交给调用方。
	view := evaluationBatchForAPI(batch)
	writeJSON(w, http.StatusCreated, map[string]any{
		"batch_id": batchID, "status": view.Status, "block_reason": view.BlockReason,
		"cleanup_pending": view.CleanupPending,
	})
}

// normalizeArenaAttemptReport 是 platform.AttemptReport → 本地指标口径的唯一映射点。
// **P1 待校准**：平台 report 的字段名/单位（分数是比例还是整数、solved 与
// challenges 是否一一对应）未经真实平台确认，计划 §3.6 要求实测后固化；
// 换字段只改这里，DB 与读接口按 db.ArenaReportMetrics 的本地形状工作。
func normalizeArenaAttemptReport(rep platform.AttemptReport) db.ArenaReportMetrics {
	out := db.ArenaReportMetrics{
		Score: rep.Score, MaxScore: rep.MaxScore, Solved: rep.Solved, Total: rep.Total,
		Challenges: make([]db.ArenaChallengeMetrics, 0, len(rep.Challenges)),
	}
	for _, ch := range rep.Challenges {
		out.Challenges = append(out.Challenges, db.ArenaChallengeMetrics{
			ChallengeID: ch.ChallengeID, Name: ch.Name, Solved: ch.Solved, Points: ch.Points,
		})
	}
	return out
}
