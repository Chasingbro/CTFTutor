package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
)

// Cyber Arena attempt HTTP 层（计划 §3.4 / §4）。
//
// 可见性：五个入口一律 owner-only（含账号创建者在内的非 owner 全部 404）；
// 不可见与不存在同样 404，避免用编号探测他人 attempt。
//
// create 的固定顺序：绑定预检（任务存在 + 调用方可访问，零平台副作用）→
// register（幂等，命中缓存不打平台）→ create attempt → 读接入信息 → 落库 →
// 同一本地事务里绑定题卡并登记平台声明的端点。接入信息读不到时不落库：重试会
// 因平台 409 读回同一个 attempt，不会多烧配额。

type arenaBindingReq struct {
	TaskID      int64  `json:"task_id"`
	ChallengeID string `json:"challenge_id"`
	UniqueCode  string `json:"unique_code"`
}

type arenaCreateAttemptReq struct {
	AccountID     int64             `json:"account_id"`
	CompetitionID string            `json:"competition_id"`
	Mode          string            `json:"mode"`
	Name          string            `json:"name"`
	Email         string            `json:"email"`
	Bindings      []arenaBindingReq `json:"bindings"`
}

func registerArenaAttemptRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/arena/attempts", s.arenaAttemptList)
	mux.HandleFunc("POST /api/arena/attempts", s.arenaAttemptCreate)
	mux.HandleFunc("POST /api/arena/attempts/{id}/environment/{action}", s.arenaAttemptEnvironment)
	mux.HandleFunc("POST /api/arena/attempts/{id}/close", s.arenaAttemptClose)
	mux.HandleFunc("POST /api/arena/attempts/{id}/scope/revoke", s.arenaAttemptScopeRevoke)
	mux.HandleFunc("POST /api/arena/attempts/{id}/evaluations", s.arenaAttemptBatchCreate)
	mux.HandleFunc("POST /api/arena/attempts/{id}/interactive/start", s.arenaAttemptInteractiveStart)
	mux.HandleFunc("POST /api/arena/attempts/{id}/interactive/stop", s.arenaAttemptInteractiveStop)
}

// arenaOwnerOnly 要求调用者是 owner：非 owner 一律 404，不用 403 暴露编号存在。
// created_by 不构成可操作权——账号创建者被降级成 coach/trainee 后同样必须拒绝，
// 且拒绝发生在任何查询与平台调用之前。
func (s *Server) arenaOwnerOnly(w http.ResponseWriter, r *http.Request) bool {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return false
	}
	if !v.isOwner() {
		writeErr(w, http.StatusNotFound, "平台账号不存在")
		return false
	}
	return true
}

// arenaAccountVisible 校验平台账号对 owner 可见，不可见按 404 处理。
func (s *Server) arenaAccountVisible(w http.ResponseWriter, r *http.Request, accountID int64) bool {
	if !s.arenaOwnerOnly(w, r) {
		return false
	}
	if accountID <= 0 {
		writeErr(w, http.StatusBadRequest, "account_id 必须为正整数")
		return false
	}
	if _, err := s.m.pg.PlatformAccountByID(accountID); err != nil {
		writeErr(w, http.StatusNotFound, "平台账号不存在")
		return false
	}
	return true
}

// arenaAttemptForRequest 解析路径里的 attempt 并校验账号可见性。
func (s *Server) arenaAttemptForRequest(w http.ResponseWriter, r *http.Request) (db.ArenaAttempt, bool) {
	if !s.arenaOwnerOnly(w, r) {
		return db.ArenaAttempt{}, false
	}
	id, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return db.ArenaAttempt{}, false
	}
	att, err := s.m.pg.GetAttempt(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "attempt 不存在")
		return db.ArenaAttempt{}, false
	}
	if !s.arenaAccountVisible(w, r, att.AccountID) {
		return db.ArenaAttempt{}, false
	}
	return att, true
}

// arenaScopeWriteError 把 db 层的绑定/范围写入失败映射成 HTTP 状态码：
// attempt 已终态、任务已绑到别的 attempt、地址被其它来源占用都属于冲突而不是
// 服务端错误；任务不存在按 404。
func arenaScopeWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrArenaAttemptClosed):
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能再登记任务范围")
	case errors.Is(err, db.ErrArenaTaskRebindForbidden):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrArenaSourceMismatch):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrArenaScopeConflict):
		writeErr(w, http.StatusConflict, "任务范围已被其它来源占用: "+err.Error())
	case errors.Is(err, db.ErrArenaTaskNotFound):
		writeErr(w, http.StatusNotFound, "任务不存在")
	default:
		writeErr(w, http.StatusInternalServerError, "写入任务绑定失败: "+err.Error())
	}
}

// ensureArenaParticipant 先查缓存再报名：报名是幂等语义，但缓存命中不消耗限频。
func (s *Server) ensureArenaParticipant(ctx context.Context, client *arena.Client, req arenaCreateAttemptReq) (db.ArenaParticipant, error) {
	p, err := s.m.pg.GetParticipant(req.AccountID, req.CompetitionID)
	switch {
	case err == nil && p.ParticipantID != "":
		return p, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return db.ArenaParticipant{}, err
	}
	reg, err := client.RegisterParticipant(ctx, req.CompetitionID,
		platform.ParticipantRequest{Name: strings.TrimSpace(req.Name), Email: strings.TrimSpace(req.Email)})
	if err != nil {
		return db.ArenaParticipant{}, err
	}
	if reg.ID == "" {
		return db.ArenaParticipant{}, errors.New("平台未返回 participant 编号")
	}
	return s.m.pg.UpsertParticipant(req.AccountID, req.CompetitionID, reg.ID,
		firstNonEmpty(reg.Name, req.Name), reg.Status)
}

// POST /api/arena/attempts
func (s *Server) arenaAttemptCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	var req arenaCreateAttemptReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	req.CompetitionID = strings.TrimSpace(req.CompetitionID)
	if req.CompetitionID == "" {
		writeErr(w, http.StatusBadRequest, "competition_id 不能为空")
		return
	}
	if !s.arenaAccountVisible(w, r, req.AccountID) {
		return
	}
	// 绑定预检：任务归属与存在性在任何平台调用之前判定。否则填一个他人/不存在
	// 的 task_id 会先打出平台副作用（报名+建 attempt）再失败。
	for _, b := range req.Bindings {
		if b.TaskID <= 0 {
			writeErr(w, http.StatusBadRequest, "task_id 必须为正整数")
			return
		}
		exists, err := s.arenaTaskExists(b.TaskID)
		if err != nil || !exists || !s.canAccessTask(r, b.TaskID) {
			writeErr(w, http.StatusNotFound, "任务不存在")
			return
		}
		if strings.TrimSpace(b.ChallengeID) == "" {
			writeErr(w, http.StatusBadRequest, "challenge_id 不能为空")
			return
		}
		// 来源身份预检：0→非0 绑定会保留建题写入的比赛/题号/unique_code，与本次
		// attempt 的比赛或请求题号冲突时注定在事务里回滚。这里先挡住，避免为一次
		// 必然失败的绑定消耗平台报名与建 attempt；事务内仍会复核，这次读不算数。
		if card, _, _, cerr := s.m.pg.TaskChallengeMeta(b.TaskID); cerr == nil &&
			card.Arena != nil && card.Arena.AttemptDBID == 0 {
			if err := db.CheckArenaSourceMatches(req.CompetitionID, card.Arena, db.ArenaBinding{
				TaskID: b.TaskID, ChallengeID: b.ChallengeID, UniqueCode: b.UniqueCode,
			}); err != nil {
				arenaScopeWriteError(w, err)
				return
			}
		}
	}
	client, _, err := s.arenaClientForAccount(req.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "构造 Arena 客户端失败: "+err.Error())
		return
	}
	ctx := r.Context()
	participant, err := s.ensureArenaParticipant(ctx, client, req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "Arena 报名失败: "+err.Error())
		return
	}
	att, err := client.CreateAttempt(ctx, req.CompetitionID,
		platform.CreateAttemptRequest{ParticipantID: participant.ParticipantID})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "创建 Arena attempt 失败: "+err.Error())
		return
	}
	if strings.TrimSpace(att.ID) == "" {
		writeErr(w, http.StatusBadGateway, "Arena 创建 attempt 未返回编号")
		return
	}
	// 平台对同一 (账号,比赛) 的重复 create 读回同一个 attempt：落到既有终态行时
	// 直接拒绝，不再读接入信息、不绑题卡、不登记范围。
	if existing, gerr := s.m.pg.GetAttemptByRef(req.AccountID, req.CompetitionID, att.ID); gerr == nil &&
		existing.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能重新绑定或登记范围")
		return
	}
	acc, err := client.GetAttemptAccess(ctx, att.ID)
	if err != nil {
		// attempt 已在平台侧创建：不落库，让重试走 409 读回，不会多烧配额。
		writeErr(w, http.StatusBadGateway, "attempt 已创建但读取接入信息失败，请重试: "+err.Error())
		return
	}
	snapshot, err := arenaAccessSnapshot(acc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成接入快照失败: "+err.Error())
		return
	}
	row, err := s.m.pg.InsertAttempt(db.ArenaAttempt{
		AccountID:     req.AccountID,
		CompetitionID: req.CompetitionID,
		ParticipantID: participant.ParticipantID,
		AttemptRef:    att.ID,
		Mode:          firstNonEmpty(att.Mode, req.Mode),
		Status:        db.ArenaAttemptActive,
		ExpiresAt:     parseArenaTime(att.ExpiresAt),
		AccessRaw:     snapshot,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存 attempt 失败: "+err.Error())
		return
	}
	if row.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能重新绑定或登记范围")
		return
	}
	// 题卡写入与范围登记在同一个本地事务里提交：范围冲突、改绑禁止或终态拒绝
	// 都会整批回滚，不会留下指向该 attempt 的题卡。平台调用已在事务之外完成，
	// 本地回滚后残留的 attempt 行按已知旁支接受（无题卡、无 scope）。
	bindings := make([]db.ArenaBinding, 0, len(req.Bindings))
	for _, b := range req.Bindings {
		bindings = append(bindings, db.ArenaBinding{
			TaskID:      b.TaskID,
			ChallengeID: b.ChallengeID,
			UniqueCode:  b.UniqueCode,
		})
	}
	hosts := arenaScopeHosts(acc)
	added, err := s.m.pg.ApplyArenaBindings(db.ArenaBindingPlan{
		AttemptID: row.ID,
		Bindings:  bindings,
		Hosts:     hosts,
		Validate: func(taskID int64) error {
			if !s.canAccessTask(r, taskID) {
				return db.ErrArenaTaskNotFound
			}
			return nil
		},
	})
	if err != nil {
		arenaScopeWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"attempt":     row,
		"scope_hosts": hosts,
		"scope_added": added,
	})
}

// GET /api/arena/attempts?account_id=N
func (s *Server) arenaAttemptList(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	accountID, err := parsePositiveID(r.URL.Query().Get("account_id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "account_id 必须为正整数")
		return
	}
	if !s.arenaAccountVisible(w, r, accountID) {
		return
	}
	rows, err := s.m.pg.ListAttemptsByAccount(accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取 attempt 失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attempts": rows})
}

// POST /api/arena/attempts/{id}/environment/{action}，body {"challenge_id": "..."}
func (s *Server) arenaAttemptEnvironment(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	action := strings.TrimSpace(r.PathValue("action"))
	if action != platform.EnvironmentStart && action != platform.EnvironmentClose {
		writeErr(w, http.StatusBadRequest, "action 只支持 start / close")
		return
	}
	var body struct {
		ChallengeID string `json:"challenge_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	challengeID := strings.TrimSpace(body.ChallengeID)
	if challengeID == "" {
		writeErr(w, http.StatusBadRequest, "challenge_id 不能为空（省略会结束整个 attempt）")
		return
	}
	// 终态 attempt 不再允许 start：环境起来后会把端点重新登记进 scope，
	// 那样 close 收回的授权就复活了。
	if action == platform.EnvironmentStart && att.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能启动环境")
		return
	}
	client, _, err := s.arenaClientForAccount(att.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "构造 Arena 客户端失败: "+err.Error())
		return
	}
	ctx := r.Context()
	env, err := client.ControlEnvironment(ctx, att.AttemptRef, challengeID, action)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "环境操作失败: "+err.Error())
		return
	}
	hosts := []string{}
	added := 0
	if action == platform.EnvironmentStart {
		// 环境起来后端点才算可用：刷新快照并把端点补进已绑定任务的 scope。
		// 端点可用之后立刻准备通道（幂等复用已登记的 sidecar/出口文件）：环境起停
		// 会重新下发端点，生产工具链要在同一时机拿到出口，而不是等 interactive 启动。
		if acc, aerr := client.GetAttemptAccess(ctx, att.AttemptRef); aerr == nil {
			if snapshot, serr := arenaAccessSnapshot(acc); serr == nil {
				_ = s.m.pg.UpdateAttemptAccess(att.ID, snapshot)
			}
			hosts = arenaScopeHosts(acc)
			if _, perr := s.prepareArenaNetwork(ctx, att, acc); perr != nil {
				writeErr(w, http.StatusBadGateway, "准备网络通道失败: "+perr.Error())
				return
			}
		}
		taskIDs, terr := s.m.pg.TasksBoundToArenaAttempt(att.ID)
		if terr != nil {
			writeErr(w, http.StatusInternalServerError, "读取绑定任务失败: "+terr.Error())
			return
		}
		added, err = s.addArenaScopes(taskIDs, att.ID, hosts)
		if err != nil {
			arenaScopeWriteError(w, err)
			return
		}
		// 通道就绪后同一时机拉起各绑定任务的工具容器（幂等）：docker_bash 从这次
		// 环境启动起就走容器出口，而不是等 interactive 或无人评测入口再补。
		for _, taskID := range taskIDs {
			if net, nerr := s.arenaNetworkForTask(ctx, taskID); nerr != nil || net.Kind() == "" {
				continue
			}
			if _, cerr := s.EnsureBenchmarkWorkerContainer(ctx, taskID, 0); cerr != nil {
				writeErr(w, http.StatusBadGateway, "准备评测工具容器失败: "+cerr.Error())
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"environment": env,
		"scope_hosts": hosts,
		"scope_added": added,
	})
}

// POST /api/arena/attempts/{id}/close
//
// 平台关闭失败也照常收口本地状态并收回范围：收回授权是安全动作，
// 不能因为一次网络错误让平台声明的地址一直挂着。失败原因放在 warning 里。
// 本地状态落定后接着拆网络通道（sidecar / 凭据文件 / interactive 容器）：
// 与 Task 6 收口链共用同一个入口，这里不另起一套回收。
func (s *Server) arenaAttemptClose(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	var warning string
	if client, _, err := s.arenaClientForAccount(att.AccountID); err != nil {
		warning = "构造 Arena 客户端失败: " + err.Error()
	} else if err := client.CloseAttempt(r.Context(), att.AttemptRef); err != nil {
		warning = "平台关闭 attempt 失败: " + err.Error()
	}
	revoked, err := s.closeArenaAttemptChain(r.Context(), att.ID)
	if err != nil {
		var netErr *arenaChannelTeardownError
		if !errors.As(err, &netErr) {
			writeErr(w, http.StatusInternalServerError, "保存关闭状态失败: "+err.Error())
			return
		}
		warning = strings.TrimSpace(warning + " " + err.Error())
	}
	out := map[string]any{"closed": true, "revoked_rows": revoked}
	if warning != "" {
		out["warning"] = warning
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/arena/attempts/{id}/scope/revoke —— 一键收回（不关 attempt）。
func (s *Server) arenaAttemptScopeRevoke(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	revoked, err := s.m.pg.RevokeArenaScope(att.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "收回任务范围失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked_rows": revoked})
}
