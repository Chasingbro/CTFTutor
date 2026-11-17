package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// 草稿提交：把「预览通过的草稿」变成唯一一个任务，并把草稿冻结在该任务上。
//
// 执行顺序（不可调换）：
//  1. 事务内 SELECT ... FOR UPDATE 锁草稿，先判幂等（committed_at / task_id），
//     再校验 revision——已提交的草稿只重放，不再看 revision，否则网络重试永远
//     撞 409。
//  2. 同一事务内建 task + exploration，然后提交事务。这是唯一真源：事务失败
//     不会留下 tasks/explorations 行。
//  3. 事务外补写题卡、checkpoint、平台账本关联。任一步失败就删掉刚建的任务并
//     返回 500，草稿保持未提交，用户可以原样重试。
//  4. 最后用条件 UPDATE 写 draft.task_id/committed_at（冻结）。这一步失败同样
//     删任务，因此不存在「草稿冻结在半个任务上」的状态。
//
// 提交本身不派发、不启动环境、不登记 task_scope：远程靶机的授权检查发生在
// 派发阶段（ScopeGuard），提交对目标零副作用。

var (
	// errDraftPlatformOwnerOnly：平台来源草稿会把平台账本与本地任务绑定，
	// 只有 owner 能做。
	errDraftPlatformOwnerOnly = errors.New("平台来源草稿仅 owner 可提交")
)

// draftCommitBlocked 携带 422 需要的阻塞项；与预览共用同一批 DraftIssue。
type draftCommitBlocked struct {
	Issues []DraftIssue
}

func (e *draftCommitBlocked) Error() string { return "草稿仍有阻塞项，无法建题" }

func blockDraftCommit(field, code, msg string) error {
	return &draftCommitBlocked{Issues: []DraftIssue{{Field: field, Code: code, Message: msg}}}
}

// CommitChallengeDraft 幂等建题。replay=true 表示草稿此前已建题，返回的是既有
// 任务；调用方不得再创建或启动任何东西。
func (s *Server) CommitChallengeDraft(ctx context.Context, draftID string, ownerID, revision int64) (int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	tx, err := s.m.pg.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	draft, err := s.m.pg.LockChallengeDraft(tx, draftID, ownerID)
	if err != nil {
		return 0, false, err
	}
	if draft.CommittedAt != nil || draft.TaskID != nil {
		// 任务被删除时外键把 task_id 置空：草稿不可复活，也不允许再建一题。
		if draft.TaskID == nil {
			return 0, false, db.ErrDraftCommitted
		}
		return *draft.TaskID, true, nil
	}
	if draft.Revision != revision {
		return 0, false, db.ErrDraftRevisionConflict
	}

	var in ChallengeDraftInput
	if len(bytes.TrimSpace(draft.Input)) > 0 {
		if err := json.Unmarshal(draft.Input, &in); err != nil {
			return 0, false, fmt.Errorf("草稿内容损坏: %w", err)
		}
	}
	if blocking, _ := validateChallengeDraft(in); len(blocking) > 0 {
		return 0, false, &draftCommitBlocked{Issues: blocking}
	}

	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = challengeModeSolve
	}
	verifyMode, err := normalizeVerifyMode(mode, in.VerifyMode)
	if err != nil {
		// 校验已经放行，走到这里只可能是字段组合被绕过，按草稿损坏处理。
		return 0, false, fmt.Errorf("草稿内容损坏: %w", err)
	}
	name := strings.TrimSpace(in.Name)
	desc := strings.TrimSpace(in.Description)
	goal := strings.TrimSpace(in.Goal)
	connInfo := normalizeConnectionInfo(in.ConnectionInfo)
	checkpoints := in.Checkpoints

	var platform *db.PlatformChallenge
	if key := strings.TrimSpace(in.PlatformRemoteKey); key != "" {
		// 平台草稿会把账本与本地任务绑定：角色取自已鉴权的会话，ctx 里没有
		// viewer 的身份一律拒绝（fail closed），不信任草稿里的任何归属字段。
		if v, ok := viewerFromContext(ctx); !ok || v.ID != ownerID || !v.isOwner() {
			return 0, false, errDraftPlatformOwnerOnly
		}
		pc, err := s.m.pg.PlatformChallengeByRemoteKey(key)
		if errors.Is(err, db.ErrNotFound) {
			return 0, false, blockDraftCommit("platform_remote_key", "not_found", "平台题目不在账本里，请重新拉题")
		}
		if err != nil {
			return 0, false, err
		}
		if pc.AlignmentStatus != "aligned" {
			return 0, false, blockDraftCommit("platform_remote_key", "not_aligned", "平台题存在未对齐字段，请先 override")
		}
		if pc.SubmissionType != "flag" {
			return 0, false, blockDraftCommit("platform_remote_key", "unsupported_submission", "v1 仅支持 flag 题")
		}
		if pc.LocalTaskID != 0 {
			// 账本已关联任务：直接重放，不再建第二个任务。
			return pc.LocalTaskID, true, nil
		}
		platform = &pc
	}

	var card db.ChallengeCard
	if platform != nil {
		card = platform.CardForCommit(mode)
		if connInfo != "" {
			card.ConnectionInfo = connInfo
		}
		card.VerifyMode = verifyMode
		// 草稿没写 checkpoint 时用平台提交态兜底，保证平台题至少有一条可判定进度。
		if len(checkpoints) == 0 {
			checkpoints = []db.Checkpoint{platform.PlatformCheckpoint()}
		}
	} else {
		category := ""
		if c, ok := canonicalCategory(in.Category); ok {
			category = c
		}
		origin := strings.TrimSpace(in.Source)
		if origin == "" {
			origin = "manual"
		}
		card = db.ChallengeCard{
			Category: category, Difficulty: strings.TrimSpace(in.Difficulty), HintBudget: 5,
			Origin: origin, ConnectionInfo: connInfo, VerifyMode: verifyMode,
			Attachments: in.AttachmentIDs,
		}
		if mode == challengeModeCoach {
			card.HintMode = hintModeTeaching
		}
	}
	if goal == "" {
		goal = draftDefaultGoal
	}
	if card.HintBudget <= 0 {
		card.HintBudget = 5
	}
	card.CheckpointTotal = len(checkpoints)
	// 靶机地址放题面最前面，但不在这里登记 scope（授权在派发阶段判定）。
	desc = injectTargetBlock(desc, card.ConnectionInfo)

	pt, err := s.m.pg.CreateTaskTx(tx, desc, goal, db.TaskCreateOptions{Name: name})
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	taskID := pt.ID

	// 事务已提交：此后任一步失败都靠删除任务补偿，草稿保持未提交可重试。
	rollback := func() {
		if _, err := s.m.DeleteTask(strconv.FormatInt(taskID, 10), DeleteTaskOptions{}); err != nil {
			log.Printf("[draft commit] 回滚任务 %d 失败: %v", taskID, err)
		}
	}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, &ownerID); err != nil {
		rollback()
		return 0, false, fmt.Errorf("写题目元数据失败: %w", err)
	}
	if len(checkpoints) > 0 {
		if err := s.m.pg.ReplaceCheckpoints(taskID, checkpoints); err != nil {
			rollback()
			return 0, false, fmt.Errorf("写 checkpoint 失败: %w", err)
		}
	}
	if platform != nil {
		claimed, cerr := s.m.pg.ClaimPlatformChallengeTask(platform.ID, taskID)
		if cerr != nil {
			rollback()
			return 0, false, fmt.Errorf("更新平台账本失败: %w", cerr)
		}
		if !claimed {
			// 另一份草稿先认领了同一平台题：撤掉刚建的任务，改为重放对方任务。
			rollback()
			cur, rerr := s.m.pg.PlatformChallengeByID(platform.ID)
			if rerr == nil && cur.LocalTaskID > 0 {
				_ = s.m.pg.SetChallengeDraftTask(draft.ID, ownerID, cur.LocalTaskID)
				return cur.LocalTaskID, true, nil
			}
			return 0, false, fmt.Errorf("平台题关联竞争失败，请重试")
		}
	}
	if err := s.m.pg.SetChallengeDraftTask(draft.ID, ownerID, taskID); err != nil {
		rollback()
		if errors.Is(err, db.ErrDraftCommitted) || errors.Is(err, db.ErrDraftRevisionConflict) {
			// 并发提交已有人先冻结草稿：本次要交出的就是对方的任务，自己刚建的
			// 那个已经在上面删掉了。
			if cur, rerr := s.m.pg.ChallengeDraftForOwner(draft.ID, ownerID); rerr == nil && cur.TaskID != nil {
				return *cur.TaskID, true, nil
			}
		}
		return 0, false, err
	}
	s.m.RegisterCreatedTask(pt)
	return taskID, false, nil
}

// POST /api/ctf/drafts/{id}/commit — 幂等建题；成功只返回 task_id，不派发。
func (s *Server) commitChallengeDraft(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	var req struct {
		Revision int64 `json:"revision"`
	}
	if !decodeDraftPayload(w, r, &req) {
		return
	}
	if req.Revision <= 0 {
		writeErr(w, 400, "revision 必须是正整数")
		return
	}

	taskID, replay, err := s.CommitChallengeDraft(r.Context(), r.PathValue("id"), v.ID, req.Revision)
	if err != nil {
		var blocked *draftCommitBlocked
		switch {
		case errors.Is(err, db.ErrDraftNotFound):
			writeErr(w, 404, "草稿不存在")
		case errors.Is(err, db.ErrDraftRevisionConflict):
			writeErr(w, 409, "草稿版本已过期，请重新读取后再提交")
		case errors.Is(err, db.ErrDraftCommitted):
			writeErr(w, 409, "草稿对应的题目已删除，请新建草稿")
		case errors.Is(err, errDraftPlatformOwnerOnly):
			writeErr(w, 403, err.Error())
		case errors.As(err, &blocked):
			writeJSON(w, 422, map[string]any{"error": blocked.Error(), "blocking_errors": blocked.Issues})
		default:
			writeErr(w, 500, "建题失败: "+err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]any{"task_id": taskID, "replay": replay, "status": "saved"})
}
