package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 受限模型中继（计划 2026-11-23 U4 / Model Relay Contract / KTD5/KTD6/KTD7）。
//
// /worker/model 只认 aud=worker_model 的协作能力令牌；guest 发私有 completion DTO，
// 平台用 worker 快照 profile 调既有厂商 adapters，回传 DTO 事件，**不执行模型返回
// 的工具**。原始 provider key 只在平台 provider 使用，不入 guest。预算逐 attempt
// 预留/结算（db.BudgetLedger）；profile 配置摘要与快照不一致即停止旧运行（轮换）。

// ErrProfileRotated 表示当前 profile 配置摘要与 admission 快照不一致（key 轮换/
// profile 版本变化），旧运行必须停止，不静默换供应商。
var ErrProfileRotated = errors.New("worker profile rotated")

// profileConfigDigest 计算 profile 规范化配置摘要（剔除 key）：format|model|baseURL|proxy。
// admission 快照与中继轮换检查共用同一算法。
func profileConfigDigest(format, model, baseURL, proxy string) string {
	sum := sha256.Sum256([]byte(format + "|" + model + "|" + baseURL + "|" + proxy))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *Server) workerModelRelay(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if tok == "" {
		writeErr(w, 401, "缺少模型能力令牌")
		return
	}
	cap, err := s.ConsumeWorkerCapability(tok, AudWorkerModel)
	if err != nil {
		writeErr(w, 404, "模型能力令牌无效或已失效")
		return
	}
	// 多 slot 运行：executor 按 guest 帧注入 slot（能力令牌绑定运行，slot 由帧推导）。
	if raw := r.Header.Get("X-CTF-Worker-Slot"); raw != "" {
		if slot, perr := strconv.Atoi(raw); perr == nil && slot >= 0 {
			cap.Slot = slot
		}
	}
	req, err := executor.DecodeModelRequest(http.MaxBytesReader(w, r.Body, executor.MaxModelCallBytes))
	if err != nil {
		writeErr(w, 400, "模型请求协议错误")
		return
	}
	intentID, _ := strconv.ParseInt(r.URL.Query().Get("intent_id"), 10, 64)
	generation, _ := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)

	if r.URL.Query().Get("stream") == "1" {
		s.relayStream(w, r, cap, req, intentID, generation)
		return
	}
	out, relayErr := s.relayComplete(r, cap, req, intentID, generation)
	if relayErr != nil {
		s.writeModelRelayError(w, req.CallID, relayErr)
		return
	}
	frame, err := executor.EncodeModelFrame(out)
	if err != nil {
		writeErr(w, 500, "模型响应编码失败")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(frame)
}

// relayPrepare 共享校验/预留：领取 fencing → 运行/快照 → profile 轮换 → 负值重试
// provider → 预算预留。Complete 与 Stream 共用，保证两路径同一守卫。
func (s *Server) relayPrepare(cap WorkerCapability, req executor.CompletionRequestDTO, intentID, generation int64) (llm.Provider, *db.BudgetLedger, db.ModelCallRef, *db.RunModelCall, error) {
	if _, err := s.CollabService().ValidateWork(cap, intentID, generation); err != nil {
		return nil, nil, db.ModelCallRef{}, nil, err
	}
	run, err := s.m.pg.CollaborativeRunBySession(cap.SessionID)
	if err != nil || run.Strategy != db.StrategyPlannerWorker {
		return nil, nil, db.ModelCallRef{}, nil, db.ErrRunStopped
	}
	profileID := run.WorkerProfileID
	if profileID <= 0 {
		return nil, nil, db.ModelCallRef{}, nil, db.ErrRunStopped
	}
	p, err := s.m.pg.ProfileByID(profileID)
	if err != nil || p == nil {
		return nil, nil, db.ModelCallRef{}, nil, db.ErrRunStopped
	}
	if run.WorkerSnapshot.ConfigDigest != "" &&
		profileConfigDigest(p.Format, p.Model, p.BaseURL, p.Proxy) != run.WorkerSnapshot.ConfigDigest {
		return nil, nil, db.ModelCallRef{}, nil, ErrProfileRotated
	}
	prov, cfg, ok := s.collabProviderForProfile(profileID)
	if !ok {
		return nil, nil, db.ModelCallRef{}, nil, db.ErrRunStopped
	}
	ledger := db.NewBudgetLedger(s.m.pg, int64(cfg.ContextWindowK)*1024)
	ref := db.ModelCallRef{SessionID: cap.SessionID, Epoch: cap.Epoch, WorkerSlot: cap.Slot, CallID: req.CallID, AttemptNo: req.AttemptNo}
	call, err := ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: ref, Role: "worker", IntentID: intentID, ProfileID: profileID,
		MaxOutputTokens: int64(req.MaxTokens),
	})
	if err != nil {
		return nil, nil, db.ModelCallRef{}, nil, err
	}
	if call.Status == "settled" || call.Status == "unsettled_released" {
		return nil, nil, db.ModelCallRef{}, nil, errOutcomeUnknown
	}
	return prov, ledger, ref, call, nil
}

// relayComplete 执行一次受预算约束的 Complete 调用。
func (s *Server) relayComplete(r *http.Request, cap WorkerCapability, req executor.CompletionRequestDTO, intentID, generation int64) (executor.CompleteResponseDTO, error) {
	prov, ledger, ref, _, err := s.relayPrepare(cap, req, intentID, generation)
	if err != nil {
		return executor.CompleteResponseDTO{}, err
	}
	msg, stopReason, usage, callErr := prov.Complete(r.Context(), completionRequestFromDTO(req))
	if callErr != nil {
		// 上游失败：保留预留交宽限回收，不立即释放。
		return executor.CompleteResponseDTO{}, errUpstream
	}
	// 仅可信 usage 结算；无 usage 保留预留交宽限回收，不零结算。
	if usage.InputTokens > 0 || usage.OutputTokens > 0 {
		_, _ = ledger.Settle(ref, db.ModelCallUsage{
			InputTokens: int64(usage.InputTokens), OutputTokens: int64(usage.OutputTokens),
			CacheReadTokens: int64(usage.CacheReadTokens), CacheWriteTokens: int64(usage.CacheWriteTokens),
		}, stopReason)
	}
	return completeResponseToDTO(req.CallID, msg, stopReason, usage), nil
}

// relayStream 执行受预算约束的 Stream 调用，按 SSE 逐帧回传 DTO（seq 单调）。
// 客户端断开（r.Context 取消）即取消上游；usage 到达结算；上游错误保留预留交宽限回收。
// 中继只转发事件，不执行模型返回的工具。
func (s *Server) relayStream(w http.ResponseWriter, r *http.Request, cap WorkerCapability, req executor.CompletionRequestDTO, intentID, generation int64) {
	prov, ledger, ref, _, err := s.relayPrepare(cap, req, intentID, generation)
	if err != nil {
		s.writeModelRelayError(w, req.CallID, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "流式响应不支持")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	var seq int64
	var lastUsage llm.Usage
	var stopReason string
	writeEvent := func(dto executor.StreamEventDTO) bool {
		frame, encErr := executor.EncodeModelFrame(dto)
		if encErr != nil {
			return false
		}
		if _, wErr := w.Write(append(append([]byte("data: "), frame...), '\n', '\n')); wErr != nil {
			return false // 客户端断开：停止转发，上游随 r.Context 取消。
		}
		flusher.Flush()
		return true
	}

	for ev, streamErr := range prov.Stream(r.Context(), completionRequestFromDTO(req)) {
		if streamErr != nil {
			// 在途断流：保留预留交宽限回收，不立即释放。
			writeEvent(executor.StreamEventDTO{
				ProtocolVersion: executor.ModelProtocolVersion, CallID: req.CallID, Seq: seq + 1,
				Type: executor.ModelEventError, Error: &executor.ModelErrorDTO{Code: executor.ModelErrorUpstream, Message: executor.ModelErrorUpstream},
			})
			return
		}
		if ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 {
			lastUsage = ev.Usage
		}
		if ev.StopReason != "" {
			stopReason = ev.StopReason
		}
		dto, ok := streamEventToDTO(req.CallID, ev, &seq)
		if !ok {
			continue // 空增量等不构成合法 DTO 帧，跳过。
		}
		if !writeEvent(dto) {
			return
		}
	}
	// 流正常结束：结算可信 usage；无 usage 保留预留交宽限回收（ReleaseStaleReserved）。
	if lastUsage.InputTokens > 0 || lastUsage.OutputTokens > 0 {
		_, _ = ledger.Settle(ref, db.ModelCallUsage{
			InputTokens: int64(lastUsage.InputTokens), OutputTokens: int64(lastUsage.OutputTokens),
			CacheReadTokens: int64(lastUsage.CacheReadTokens), CacheWriteTokens: int64(lastUsage.CacheWriteTokens),
		}, stopReason)
	}
}

// streamEventToDTO 把 norma 流事件转成 DTO 帧并推进单调 seq；不合法/空帧返回 false。
func streamEventToDTO(callID string, ev llm.StreamEvent, seq *int64) (executor.StreamEventDTO, bool) {
	dto := executor.StreamEventDTO{ProtocolVersion: executor.ModelProtocolVersion, CallID: callID, Type: string(ev.Type)}
	switch ev.Type {
	case llm.SETextDelta, llm.SEThinkingDelta, llm.SEThinkingSignature, llm.SEToolInputJSON:
		if ev.Text == "" {
			return dto, false
		}
		dto.Text = ev.Text
	case llm.SEToolUseStart:
		dto.ToolID, dto.ToolName = ev.ToolID, ev.ToolName
	case llm.SEMessageDelta:
		dto.StopReason = ev.StopReason
		if ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 {
			dto.Usage = usageToDTO(ev.Usage)
		}
	case llm.SEMessageStart:
		if ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 {
			dto.Usage = usageToDTO(ev.Usage)
		}
	case llm.SEMessageStop:
	default:
		return dto, false
	}
	*seq++
	dto.Seq = *seq
	if err := dto.Validate(); err != nil {
		*seq--
		return dto, false
	}
	return dto, true
}

func usageToDTO(u llm.Usage) *executor.ModelUsageDTO {
	return &executor.ModelUsageDTO{
		InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
		CacheReadTokens: int64(u.CacheReadTokens), CacheWriteTokens: int64(u.CacheWriteTokens),
	}
}

var (
	errOutcomeUnknown = errors.New("outcome_unknown")
	errUpstream       = errors.New("model_upstream_error")
)

func (s *Server) writeModelRelayError(w http.ResponseWriter, callID string, err error) {
	code := executor.ModelErrorUpstream
	switch {
	case errors.Is(err, db.ErrModelBudgetExhausted):
		code = executor.ModelErrorBudget
	case errors.Is(err, errOutcomeUnknown):
		code = executor.ModelErrorOutcomeUnknown
	case errors.Is(err, db.ErrStaleAssignment), errors.Is(err, db.ErrRunStopped), errors.Is(err, ErrProfileRotated):
		code = executor.ModelErrorCanceled
	}
	// 脱敏：不回 SQL/路径/key/提示正文。
	dto := executor.StreamEventDTO{
		ProtocolVersion: executor.ModelProtocolVersion,
		CallID:          callID,
		Seq:             1,
		Type:            "error",
		Error:           &executor.ModelErrorDTO{Code: code, Message: code},
	}
	frame, _ := executor.EncodeModelFrame(dto)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(frame)
}

// completionRequestFromDTO 把私有 DTO 转成 norma 请求（不含 URL/key/headers）。
func completionRequestFromDTO(req executor.CompletionRequestDTO) llm.CompletionRequest {
	out := llm.CompletionRequest{
		System:      req.System,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Stop:        req.Stop,
		Thinking:    req.Thinking,
	}
	for _, m := range req.Messages {
		out.Messages = append(out.Messages, llm.Message{Role: llm.Role(m.Role), Content: blocksFromDTO(m.Content)})
	}
	for _, t := range req.Tools {
		var schema map[string]any
		if len(t.InputSchema) > 0 {
			_ = json.Unmarshal(t.InputSchema, &schema)
		}
		out.Tools = append(out.Tools, llm.ToolSchema{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	return out
}

func blocksFromDTO(in []executor.ModelContentBlockDTO) []llm.ContentBlock {
	var out []llm.ContentBlock
	for _, b := range in {
		out = append(out, llm.ContentBlock{
			Type: llm.BlockType(b.Type), Text: b.Text, Thinking: b.Thinking, Signature: b.Signature,
			ID: b.ToolID, Name: b.ToolName, Input: b.ToolInput,
			ToolUseID: b.ToolUseID, Content: blocksFromDTO(b.Content), IsError: b.IsError,
		})
	}
	return out
}

func completeResponseToDTO(callID string, msg llm.Message, stopReason string, usage llm.Usage) executor.CompleteResponseDTO {
	return executor.CompleteResponseDTO{
		ProtocolVersion: executor.ModelProtocolVersion,
		CallID:          callID,
		Message:         executor.ModelMessageDTO{Role: string(msg.Role), Content: blocksToDTO(msg.Content)},
		FinishReason:    stopReason,
		Usage: executor.ModelUsageDTO{
			InputTokens: int64(usage.InputTokens), OutputTokens: int64(usage.OutputTokens),
			CacheReadTokens: int64(usage.CacheReadTokens), CacheWriteTokens: int64(usage.CacheWriteTokens),
		},
	}
}

func blocksToDTO(in []llm.ContentBlock) []executor.ModelContentBlockDTO {
	var out []executor.ModelContentBlockDTO
	for _, b := range in {
		out = append(out, executor.ModelContentBlockDTO{
			Type: string(b.Type), Text: b.Text, Thinking: b.Thinking, Signature: b.Signature,
			ToolID: b.ID, ToolName: b.Name, ToolInput: b.Input,
			ToolUseID: b.ToolUseID, Content: blocksToDTO(b.Content), IsError: b.IsError,
		})
	}
	return out
}

