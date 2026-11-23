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
	req, err := executor.DecodeModelRequest(http.MaxBytesReader(w, r.Body, executor.MaxModelCallBytes))
	if err != nil {
		writeErr(w, 400, "模型请求协议错误")
		return
	}
	intentID, _ := strconv.ParseInt(r.URL.Query().Get("intent_id"), 10, 64)
	generation, _ := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)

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

// relayComplete 执行一次受预算约束的 Complete 调用。
func (s *Server) relayComplete(r *http.Request, cap WorkerCapability, req executor.CompletionRequestDTO, intentID, generation int64) (executor.CompleteResponseDTO, error) {
	// 校验有效意图领取（U2 fencing）：停止/旧代次拒绝。
	if _, err := s.CollabService().ValidateWork(cap, intentID, generation); err != nil {
		return executor.CompleteResponseDTO{}, err
	}
	run, err := s.m.pg.CollaborativeRunBySession(cap.SessionID)
	if err != nil || run.Strategy != db.StrategyPlannerWorker {
		return executor.CompleteResponseDTO{}, db.ErrRunStopped
	}
	profileID := run.WorkerProfileID
	if profileID <= 0 {
		return executor.CompleteResponseDTO{}, db.ErrRunStopped
	}
	// profile 轮换检查：当前配置摘要须与快照一致。
	p, err := s.m.pg.ProfileByID(profileID)
	if err != nil || p == nil {
		return executor.CompleteResponseDTO{}, db.ErrRunStopped
	}
	if run.WorkerSnapshot.ConfigDigest != "" &&
		profileConfigDigest(p.Format, p.Model, p.BaseURL, p.Proxy) != run.WorkerSnapshot.ConfigDigest {
		return executor.CompleteResponseDTO{}, ErrProfileRotated
	}

	prov, cfg, ok := s.collabProviderForProfile(profileID)
	if !ok {
		return executor.CompleteResponseDTO{}, db.ErrRunStopped
	}

	ledger := db.NewBudgetLedger(s.m.pg, int64(cfg.ContextWindowK)*1024)
	ref := db.ModelCallRef{SessionID: cap.SessionID, Epoch: cap.Epoch, WorkerSlot: cap.Slot, CallID: req.CallID, AttemptNo: req.AttemptNo}
	call, err := ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: ref, Role: "worker", IntentID: intentID, ProfileID: profileID,
		MaxOutputTokens: int64(req.MaxTokens),
	})
	if err != nil {
		return executor.CompleteResponseDTO{}, err
	}
	// 幂等命中已结算行：直接返回 outcome_unknown（无法重放历史响应）。
	if call.Status == "settled" || call.Status == "unsettled_released" {
		return executor.CompleteResponseDTO{}, errOutcomeUnknown
	}

	llmReq := completionRequestFromDTO(req)
	msg, stopReason, usage, callErr := prov.Complete(r.Context(), llmReq)
	if callErr != nil {
		// 上游失败：保留预留交给宽限回收（在途断流不按零用量释放）；脱敏错误。
		_, _ = ledger.Release(ref, "upstream_error")
		return executor.CompleteResponseDTO{}, errUpstream
	}
	dto := completeResponseToDTO(req.CallID, msg, stopReason, usage)
	_, _ = ledger.Settle(ref, db.ModelCallUsage{
		InputTokens: int64(usage.InputTokens), OutputTokens: int64(usage.OutputTokens),
		CacheReadTokens: int64(usage.CacheReadTokens), CacheWriteTokens: int64(usage.CacheWriteTokens),
	}, stopReason)
	return dto, nil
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

