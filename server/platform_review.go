package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
	"github.com/Chasingbro/ctftutor/platform/gateway"
)

func (s *Server) loadSubmissionForManager(w http.ResponseWriter, r *http.Request) (db.PlatformSubmission, bool) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "提交 id 无效")
		return db.PlatformSubmission{}, false
	}
	sub, err := s.m.pg.PlatformSubmissionByID(id)
	if err != nil {
		writeErr(w, 404, "提交记录不存在")
		return db.PlatformSubmission{}, false
	}
	if !s.isChallengeManager(r, sub.TaskID) {
		writeErr(w, 404, "任务不存在")
		return db.PlatformSubmission{}, false
	}
	return sub, true
}

// GET /api/platform/submissions/{id}/reveal —— 明文只经响应返回，no-store，不写日志。
func (s *Server) pgPlatformReveal(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	sub, ok := s.loadSubmissionForManager(w, r)
	if !ok {
		return
	}
	switch sub.State {
	case db.SubStateIntent, db.SubStateApproved, db.SubStateUnknown:
	default:
		writeErr(w, 409, "终态提交不可查看 flag")
		return
	}
	if sub.FlagEnc == "" {
		writeErr(w, 409, "没有可查看的 flag")
		return
	}
	box, err := s.platformBox()
	if err != nil {
		writeErr(w, 500, "凭据不可用")
		return
	}
	flag, err := box.Decrypt(sub.FlagEnc)
	if err != nil {
		writeErr(w, 500, "flag 解密失败")
		return
	}
	v, _ := viewerFrom(r)
	_ = s.m.pg.InsertPlatformAudit("flag_revealed", v.ID, "submission", sub.ID, "{}")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"flag": flag, "state": sub.State})
}

// POST /api/platform/submissions/{id}/approve —— 状态机见 spec §5.4/§7.5.4。
func (s *Server) pgPlatformApprove(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.submitEnabled() {
		writeErr(w, 503, "平台提交已关闭")
		return
	}
	sub, ok := s.loadSubmissionForManager(w, r)
	if !ok {
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
		writeErr(w, 400, "需要 confirm=true")
		return
	}
	switch sub.State {
	case db.SubStateSubmitted, db.SubStateRejected, db.SubStateCanceled:
		writeJSON(w, 200, s.maskedSubmission(sub)) // 终态幂等，不重发
		return
	case db.SubStateUnknown:
		writeErr(w, 409, "状态未知，请先对账或人工标记")
		return
	case db.SubStateIntent, db.SubStateApproved:
	default:
		writeErr(w, 409, "当前状态不可提交")
		return
	}
	first := sub.State == db.SubStateIntent
	v, _ := viewerFrom(r)
	if err := s.m.pg.MarkSubmitting(sub.ID, first, v.ID); err != nil {
		writeErr(w, 409, "提交状态已变化，请刷新")
		return
	}
	box, err := s.platformBox()
	if err != nil {
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: "credential_unavailable"})
		writeErr(w, 500, "凭据不可用")
		return
	}
	flag, err := box.Decrypt(sub.FlagEnc)
	if err != nil {
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: "decrypt_failed"})
		writeErr(w, 500, "flag 解密失败")
		return
	}
	pc, err := s.m.pg.PlatformChallengeByID(sub.PlatformChallenge)
	if err != nil {
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: "challenge_missing"})
		writeErr(w, 500, "平台题映射缺失")
		return
	}
	// spec §7.4.5：平台要求靶机运行中才允许提交时，先校验环境状态与有效期。
	var ch ctf2.Challenge
	_ = json.Unmarshal(pc.RawPayload, &ch)
	if ch.RequiresRunningTargetForSubmit {
		running := pc.EnvironmentStatus == "running"
		expired := pc.EnvironmentExpiresAt != nil && time.Now().After(*pc.EnvironmentExpiresAt)
		if !running || expired {
			_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: "environment_not_running"})
			writeErr(w, 409, "本题提交前需要运行中的靶机环境，请先启动或续期环境")
			return
		}
	}
	cli, _, err := s.platformClientFor(pc.AccountID)
	if err != nil {
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: "account_unavailable"})
		writeErr(w, 400, err.Error())
		return
	}
	var res platform.SubmitResult
	err = s.withPlatformGateway(r.Context(), pc.AccountID, "user_post_submit", cli, func() error {
		var e error
		res, e = cli.SubmitFlag(r.Context(), pc.PracticeGroundID, pc.ChallengeID, flag, sub.SubFlagID)
		return e
	})
	flag = "" // 明文不再使用

	if err == nil {
		state := db.SubStateRejected
		if res.Accepted {
			state = db.SubStateSubmitted
		}
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{
			State: state, PlatformSubmissionID: res.SubmissionID, Attempt: res.Attempt,
			Accepted: res.Accepted, IsSolved: res.IsSolved, ResetFail: true,
		})
		if state == db.SubStateSubmitted {
			_ = s.m.pg.InsertPlatformAudit("submission_result", v.ID, "submission", sub.ID, `{"state":"submitted"}`)
		} else {
			_ = s.m.pg.InsertPlatformAudit("submission_result", v.ID, "submission", sub.ID, `{"state":"rejected"}`)
		}
		fresh, _ := s.m.pg.PlatformSubmissionByID(sub.ID)
		writeJSON(w, 200, s.maskedSubmission(fresh))
		return
	}

	// ctf2 的 APIError 只有字段，spec/agenthub 的实现 gateway.StatusError；两者都要分流，
	// 不能让 spec 适配器的 401/400 退化成 transport_error。
	var ae *ctf2.APIError
	var se gateway.StatusError
	status, retryAfter, ok := 0, 0, false
	switch {
	case errors.As(err, &ae):
		status, retryAfter, ok = ae.HTTPStatus, ae.RetryAfterMs, true
	case errors.As(err, &se):
		status, retryAfter, ok = se.HTTPStatus(), se.RetryAfterMs(), true
	}
	if ok {
		code := platformErrCode(err)
		switch {
		case status == 401 || status == 403:
			_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: code})
			writeErr(w, 409, "平台拒绝凭据/权限，请检查账号后重试")
		case status == 400:
			_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateApproved, ErrorCode: code})
			writeErr(w, 400, "平台拒绝该提交（字段错误），可修正后重试: "+code)
		default:
			s.applyRetryOutcome(w, r, sub, code, retryAfter)
		}
		return
	}
	// 传输层错误（超时等）按 5xx 处理
	s.applyRetryOutcome(w, r, sub, "transport_error", 0)
}

// applyRetryOutcome：连续失败 2 次转 unknown，否则回 approved（不自动重发）。
func (s *Server) applyRetryOutcome(w http.ResponseWriter, r *http.Request, sub db.PlatformSubmission, code string, retryAfterMs int) {
	v, _ := viewerFrom(r)
	next := sub.FailCount + 1
	state := db.SubStateApproved
	if next >= 2 {
		state = db.SubStateUnknown
	}
	_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{
		State: state, ErrorCode: code, RetryAfterMs: retryAfterMs, IncrementFail: true,
	})
	detail, _ := json.Marshal(map[string]any{"state": state, "error_code": code})
	_ = s.m.pg.InsertPlatformAudit("submission_retry", v.ID, "submission", sub.ID, string(detail))
	fresh, _ := s.m.pg.PlatformSubmissionByID(sub.ID)
	writeJSON(w, 200, s.maskedSubmission(fresh))
}

// POST /api/platform/submissions/{id}/reject —— 取消候选。
func (s *Server) pgPlatformReject(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	sub, ok := s.loadSubmissionForManager(w, r)
	if !ok {
		return
	}
	if err := s.m.pg.CancelSubmission(sub.ID); err != nil {
		writeErr(w, 409, "当前状态不可取消")
		return
	}
	fresh, _ := s.m.pg.PlatformSubmissionByID(sub.ID)
	writeJSON(w, 200, s.maskedSubmission(fresh))
}

// POST /api/platform/submissions/{id}/reconcile —— Agent 不能读提交历史，
// 用题目重读的 is_solved/sub_flags 对账（spec §7.6）。不自动重发。
func (s *Server) pgPlatformReconcile(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	sub, ok := s.loadSubmissionForManager(w, r)
	if !ok {
		return
	}
	if sub.State != db.SubStateUnknown {
		writeErr(w, 409, "只有 unknown 状态需要对账")
		return
	}
	pc, err := s.m.pg.PlatformChallengeByID(sub.PlatformChallenge)
	if err != nil {
		writeErr(w, 500, "平台题映射缺失")
		return
	}
	cli, _, err := s.platformClientFor(pc.AccountID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var ch platform.Challenge
	if err := s.withPlatformGateway(r.Context(), pc.AccountID, "user_get_practice_challenge", cli, func() error {
		var e error
		ch, e = cli.ChallengeDetail(r.Context(), pc.PracticeGroundID, pc.ChallengeID)
		return e
	}); err != nil {
		writeErr(w, 502, "重读题目失败，保持 unknown: "+platformErrCode(err))
		return
	}
	solved := ch.IsSolved
	if sub.SubFlagID != "" {
		solved = false
		for _, sf := range ch.SubFlags {
			if sf.ID == sub.SubFlagID && sf.IsSolved {
				solved = true
				break
			}
		}
	}
	v, _ := viewerFrom(r)
	state, code := db.SubStateRejected, "reconcile_not_solved"
	if solved {
		state, code = db.SubStateSubmitted, ""
	}
	_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: state, ErrorCode: code, ResetFail: true})
	detail, _ := json.Marshal(map[string]any{"state": state})
	_ = s.m.pg.InsertPlatformAudit("submission_result", v.ID, "submission", sub.ID, string(detail))
	fresh, _ := s.m.pg.PlatformSubmissionByID(sub.ID)
	writeJSON(w, 200, s.maskedSubmission(fresh))
}

// POST /api/platform/submissions/{id}/manual-mark {mark: submitted|failed}
func (s *Server) pgPlatformManualMark(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	sub, ok := s.loadSubmissionForManager(w, r)
	if !ok {
		return
	}
	if sub.State != db.SubStateUnknown {
		writeErr(w, 409, "只有 unknown 状态可人工标记")
		return
	}
	var req struct {
		Mark string `json:"mark"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	v, _ := viewerFrom(r)
	switch req.Mark {
	case "submitted":
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateSubmitted, ResetFail: true})
		_ = s.m.pg.InsertPlatformAudit("manual_mark_submitted", v.ID, "submission", sub.ID, "{}")
	case "failed":
		_ = s.m.pg.ApplySubmitOutcome(sub.ID, db.SubmitOutcome{State: db.SubStateRejected, ErrorCode: "manual_mark_failed", ResetFail: true})
		_ = s.m.pg.InsertPlatformAudit("manual_mark_failed", v.ID, "submission", sub.ID, "{}")
	default:
		writeErr(w, 400, "mark 只能是 submitted/failed")
		return
	}
	fresh, _ := s.m.pg.PlatformSubmissionByID(sub.ID)
	writeJSON(w, 200, s.maskedSubmission(fresh))
}
