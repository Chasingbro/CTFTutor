package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

var (
	errNotPlatformTask = errors.New("该任务不是平台题")
	errProposeInvalid  = errors.New("提交候选参数无效")
)

// proposePlatformIntent 是 worker 工具与人工 API 的共用核心：只落 intent，
// 不调用平台。value 明文只进入内存与 flag_enc。
func (s *Server) proposePlatformIntent(task *Task, value, subFlagID, source string, requestedBy int64) (db.PlatformSubmission, bool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return db.PlatformSubmission{}, false, errProposeInvalid
	}
	taskID := mustParseInt64(task.ID)
	// transcript 写入侧全路径脱敏（spec §7.5.8 + 017 T2）：
	// 无论首次创建、重复候选（created==false）还是失败路径（err!=nil），返回前一律抹掉明文。
	defer func() {
		if redactErr := s.redactTranscriptValue(task.ExpID, value); redactErr != nil {
			logf("transcript redact failed task=%d: %v", taskID, redactErr)
		}
	}()
	pc, found, err := s.m.pg.PlatformChallengeByTask(taskID)
	if err != nil {
		return db.PlatformSubmission{}, false, err
	}
	if !found {
		return db.PlatformSubmission{}, false, errNotPlatformTask
	}
	var ch ctf2.Challenge
	_ = json.Unmarshal(pc.RawPayload, &ch)
	subFlagID = strings.TrimSpace(subFlagID)
	if pc.SuiteMode != "single" || len(ch.SubFlags) > 0 {
		if subFlagID != "" {
			ok := false
			for _, sf := range ch.SubFlags {
				if sf.ID == subFlagID {
					ok = true
					break
				}
			}
			if !ok {
				return db.PlatformSubmission{}, false, errProposeInvalid
			}
		} else if pc.SuiteMode == "all" || pc.SuiteMode == "any" {
			return db.PlatformSubmission{}, false, errProposeInvalid
		}
	}
	box, err := s.platformBox()
	if err != nil {
		return db.PlatformSubmission{}, false, err
	}
	hmac := box.FlagHMAC(value)
	idem := sha256.Sum256([]byte(strconv.FormatInt(taskID, 10) + "|" + pc.ChallengeID + "|" + subFlagID + "|" + hmac))
	enc, err := box.Encrypt(value)
	if err != nil {
		return db.PlatformSubmission{}, false, err
	}
	sub, created, err := s.m.pg.IdempotentPropose(db.PlatformSubmission{
		TaskID: taskID, PlatformChallenge: pc.ID, SubFlagID: subFlagID,
		FlagHMAC: hmac, FlagEnc: enc, State: db.SubStateIntent, Source: source,
		RequestedBy: requestedBy, IdempotencyKey: hex.EncodeToString(idem[:]),
	})
	if err != nil {
		return sub, false, err
	}
	return sub, created, nil
}

// redactTranscriptValue 把本 exploration 所有 transcript 中出现的 flag 明文替换为 <redacted>。
// 注意：norma 的 Store 不提供写入钩子，这里在工具返回前做同文件原子重写；下一轮
// append 发生在此之后，正常时序下不会丢记录（R8 裁定）。
func (s *Server) redactTranscriptValue(expID int64, value string) error {
	if expID <= 0 || value == "" {
		return nil
	}
	base := filepath.Join(s.m.dir, "transcripts")
	prefix := "exp" + strconv.FormatInt(expID, 10) + "-"
	var paths []string
	if matches, err := filepath.Glob(filepath.Join(base, prefix+"*.jsonl")); err == nil {
		paths = append(paths, matches...)
	}
	if matches, err := filepath.Glob(filepath.Join(base, "exp"+strconv.FormatInt(expID, 10), "subagents", "agent-*.jsonl")); err == nil {
		paths = append(paths, matches...)
	}
	needle := []byte(value)
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(data, needle) {
			continue
		}
		out := bytes.ReplaceAll(data, needle, []byte("<redacted>"))
		tmp := p + ".redact.tmp"
		if err := os.WriteFile(tmp, out, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			return err
		}
	}
	return nil
}

// shouldProposePlatformTool 决定 worker 是否获得 propose 工具：平台题才有。
func (s *Server) shouldProposePlatformTool(task *Task) bool {
	if task == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	_, found, err := s.m.pg.PlatformChallengeByTask(mustParseInt64(task.ID))
	return err == nil && found
}

func (s *Server) proposePlatformSubmitTool(task *Task) actool.CoreTool {
	return wrTool("propose_platform_submit",
		"为本平台题提交 flag 候选。工具只创建待人工确认的提交意图，绝不会直接提交平台；"+
			"必须由 owner/coach 在题目详情页确认后才会真正提交。",
		objSchema(map[string]any{
			"value":       strParam("flag 明文"),
			"sub_flag_id": strParam("套题子 flag 的稳定 id（suite=all/any 时必填）"),
			"reason":      strParam("可选：候选来源与依据"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Value     string `json:"value"`
				SubFlagID string `json:"sub_flag_id"`
				Reason    string `json:"reason"`
			}
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			sub, created, err := s.proposePlatformIntent(task, args.Value, args.SubFlagID, "worker", 0)
			if errors.Is(err, db.ErrAlreadySubmitted) {
				return actool.Errorf("该 flag 已提交过，不能重复提交"), nil
			}
			if err != nil {
				return actool.Errorf("创建提交候选失败: " + err.Error()), nil
			}
			msg := "已记录，等待人工确认"
			if !created {
				msg = "已有相同的待确认候选，返回既有记录"
			}
			res, _ := jsonResult(map[string]any{"intent_id": sub.ID, "state": sub.State, "message": msg})
			return res, nil
		})
}

// ---------- 人工 API ----------

func (s *Server) pgPlatformSubmitIntent(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.submitEnabled() {
		writeErr(w, 503, "平台提交已关闭")
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.canAccessTask(r, taskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	v, _ := viewerFrom(r)
	var req struct {
		Value     string `json:"value"`
		SubFlagID string `json:"sub_flag_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	sub, created, err := s.proposePlatformIntent(task, req.Value, req.SubFlagID, "human", v.ID)
	switch {
	case errors.Is(err, db.ErrAlreadySubmitted):
		writeErr(w, 409, "该 flag 已提交")
	case errors.Is(err, errNotPlatformTask):
		writeErr(w, 400, "该任务不是平台题")
	case errors.Is(err, errProposeInvalid):
		writeErr(w, 400, "候选参数无效（检查 flag 与 sub_flag_id）")
	case err != nil:
		writeErr(w, 500, "创建候选失败: "+err.Error())
	default:
		writeJSON(w, 200, map[string]any{"intent_id": sub.ID, "state": sub.State, "created": created})
	}
}

func (s *Server) pgPlatformSubmissionList(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	v, _ := viewerFrom(r)
	if !s.canAccessTask(r, taskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	list, err := s.m.pg.ListSubmissionsForTask(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := []map[string]any{}
	for _, sub := range list {
		// trainee 只能看到自己提出的候选（spec §7.5.2）。
		if !v.isOwner() && v.Role != db.RoleCoach && sub.RequestedBy != v.ID {
			continue
		}
		out = append(out, s.maskedSubmission(sub))
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

// maskedSubmission 返回长度+前缀掩码；终态行 flag_enc 已清空，掩码为 —。
func (s *Server) maskedSubmission(sub db.PlatformSubmission) map[string]any {
	masked := "—"
	if sub.FlagEnc != "" {
		if box, err := s.platformBox(); err == nil {
			if plain, err := box.Decrypt(sub.FlagEnc); err == nil {
				prefix := plain
				if len(prefix) > 4 {
					prefix = prefix[:4]
				}
				masked = prefix + "…（" + strconv.Itoa(len(plain)) + " 字符）"
			}
		}
	}
	return map[string]any{
		"id": sub.ID, "state": sub.State, "source": sub.Source, "sub_flag_id": sub.SubFlagID,
		"requested_by": sub.RequestedBy, "masked": masked, "retry_after_ms": sub.RetryAfterMs,
		"last_error_code": sub.LastErrorCode,
	}
}
