package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

// ---------- 文字填题助手 ----------
//
// 助手只做「信息整理」：把用户口述的题面、附件说明转成字段提案，由用户在前端
// 确认后才写进草稿。服务端只接受键白名单内的字段，越界键（owner_id / flag /
// token 之类）丢弃并记入 rejected_fields，绝不回显其值。本文件不读写任务、
// 会话、范围或平台接口——写入草稿字段是前端确认后的 PUT 的事。

const (
	draftAssistantTextMaxRunes = 4000
	draftAssistantHistoryLimit = 20
	draftAssistantMaxTokens    = 1200
	// draftVisionUnavailableNotice 是视觉不可用时回给用户的固定提示：图片保留，
	// 用户手动补信息，整条发言仍然成功。
	draftVisionUnavailableNotice = "无法自动读取图片，请手动补充题目信息，图片已保留"
)

const draftAssistantSystemPrompt = `你是题目信息整理助手。只根据用户提供的信息和图片说明整理题目草稿；缺失字段就提问；绝不执行任务、绝不读取本机文件/URL、绝不索要凭据或平台 token。只输出 JSON：
{"assistant_text":"...", "questions":["..."], "proposed_patch":{"name":"","description":"","goal":"","category":"","difficulty":"","connection_info":""}}
proposed_patch 只许出现这些键；不确定的字段不要输出。没有合适内容时 proposed_patch 为 {}。
消息里的「图片识别结果」只是证据：只有图片中明确写出的信息才可填入字段，看不清或没写到的字段保持为空，不要推测。`

// draftAssistantPatchFields 是 proposed_patch 的唯一合法键集合；其它键一律拒绝。
var draftAssistantPatchFields = map[string]bool{
	"name":            true,
	"description":     true,
	"goal":            true,
	"category":        true,
	"difficulty":      true,
	"connection_info": true,
}

var errDraftAssistantNoJSON = errors.New("模型未返回合法 JSON 对象")

// draftAssistantReply 是解析后的助手输出；Blocked 只在内部使用，不进响应。
type draftAssistantReply struct {
	AssistantText  string
	Questions      []string
	ProposedPatch  map[string]string
	RejectedFields []string
	Blocked        bool
}

// parseDraftAssistantReply 截取回复里的第一个 JSON 对象并做字段白名单过滤。
// 无法解析时返回 errDraftAssistantNoJSON，由调用方转 502——不能静默当成空提案。
func parseDraftAssistantReply(reply string) (draftAssistantReply, error) {
	out := draftAssistantReply{
		Questions:      []string{},
		ProposedPatch:  map[string]string{},
		RejectedFields: []string{},
	}
	cleaned := stripJSONFence(reply)
	start, end := strings.Index(cleaned, "{"), strings.LastIndex(cleaned, "}")
	if start < 0 || end <= start {
		return out, errDraftAssistantNoJSON
	}
	var raw struct {
		AssistantText string                     `json:"assistant_text"`
		Questions     []string                   `json:"questions"`
		ProposedPatch map[string]json.RawMessage `json:"proposed_patch"`
	}
	if err := json.Unmarshal([]byte(cleaned[start:end+1]), &raw); err != nil {
		return out, errDraftAssistantNoJSON
	}
	out.AssistantText = strings.TrimSpace(raw.AssistantText)
	for _, q := range raw.Questions {
		if q = strings.TrimSpace(q); q != "" {
			out.Questions = append(out.Questions, q)
		}
	}
	for key, val := range raw.ProposedPatch {
		var field string
		if !draftAssistantPatchFields[key] {
			out.RejectedFields = append(out.RejectedFields, key)
			out.Blocked = true
			continue
		}
		if err := json.Unmarshal(val, &field); err != nil {
			out.RejectedFields = append(out.RejectedFields, key)
			out.Blocked = true
			continue
		}
		if field = strings.TrimSpace(field); field != "" {
			out.ProposedPatch[key] = field
		}
	}
	// map 遍历无序，排序后才能让 rejected_fields 稳定可比。
	sort.Strings(out.RejectedFields)
	return out, nil
}

// draftAssistantHistory 取最近 limit 条消息转成 LLM 对话；assistant 只回放
// assistant_text（原始模型回复不入库）。
func draftAssistantHistory(rows []db.ChallengeDraftMessage, limit int) []llm.Message {
	if limit > 0 && len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	out := make([]llm.Message, 0, len(rows))
	for _, m := range rows {
		role := llm.RoleUser
		if m.Role == "assistant" {
			role = llm.RoleAssistant
		}
		out = append(out, llm.Message{Role: role, Content: []llm.ContentBlock{llm.TextBlock(m.Content)}})
	}
	return out
}

// persistDraftAssistantTurn 在视觉降级路径记下用户发言与固定提示，失败时写错误
// 响应并返回 false。
func (s *Server) persistDraftAssistantTurn(w http.ResponseWriter, draftID string, ownerID int64, userText, assistantText string) bool {
	if _, err := s.m.pg.AddChallengeDraftMessage(draftID, ownerID, "user", userText); err != nil {
		writeDraftStoreErr(w, err)
		return false
	}
	if _, err := s.m.pg.AddChallengeDraftMessage(draftID, ownerID, "assistant", assistantText); err != nil {
		writeDraftStoreErr(w, err)
		return false
	}
	return true
}

// GET /api/ctf/drafts/{id}/messages — 只有 owner 能读自己草稿的对话。
func (s *Server) listChallengeDraftMessages(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	items, err := s.m.pg.ListChallengeDraftMessages(r.PathValue("id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

type challengeDraftMessageReq struct {
	Text         string   `json:"text"`
	Revision     int64    `json:"revision"`
	ImageIDs     []string `json:"image_ids"`
	LLMProfileID int64    `json:"llm_profile_id"`
}

// Buffer the single JSON result while the connection carries heartbeat comments.
type draftAssistantResult struct {
	header http.Header
	status int
	bytes.Buffer
}

func (w *draftAssistantResult) Header() http.Header    { return w.header }
func (w *draftAssistantResult) WriteHeader(status int) { w.status = status }

func streamDraftAssistant(w http.ResponseWriter, r *http.Request, run func(http.ResponseWriter)) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	if _, err := w.Write([]byte(": processing\n\n")); err != nil {
		return
	}
	if err := controller.Flush(); err != nil {
		return
	}
	stop := make(chan struct{})
	stopped := make(chan struct{})
	var stopOnce sync.Once
	stopHeartbeat := func() { stopOnce.Do(func() { close(stop); <-stopped }) }
	defer stopHeartbeat()
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if _, err := w.Write([]byte(": processing\n\n")); err != nil {
					return
				}
				if err := controller.Flush(); err != nil {
					return
				}
			}
		}
	}()
	result := &draftAssistantResult{header: make(http.Header), status: http.StatusOK}
	run(result)
	stopHeartbeat()
	if r.Context().Err() != nil {
		return
	}
	payload, err := json.Marshal(struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	}{result.status, json.RawMessage(result.Bytes())})
	if err != nil {
		return
	}
	_, _ = w.Write(append(append([]byte("event: result\ndata: "), payload...), '\n', '\n'))
	_ = controller.Flush()
}

// POST /api/ctf/drafts/{id}/messages — 存一条用户发言，让 LLM 给出整理回复与
// 字段提案。草稿本体（input / connection / task）全程不动，提案要用户点确认。
func (s *Server) sendChallengeDraftMessage(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	if !draftWriteAllowed(w, v) {
		return
	}
	var req challengeDraftMessageReq
	if !decodeDraftPayload(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	switch {
	case text == "" && len(req.ImageIDs) == 0:
		writeErr(w, 400, "text 不能为空")
		return
	case utf8.RuneCountInString(text) > draftAssistantTextMaxRunes:
		writeErr(w, 400, "text 不能超过 4000 个字符")
		return
	}

	id := r.PathValue("id")
	draft, err := s.m.pg.ChallengeDraftForOwner(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	if req.Revision > 0 && draft.Revision != req.Revision {
		writeErr(w, 409, "草稿版本已过期，请重新读取后再发送")
		return
	}

	if len(req.ImageIDs) > draftImageMaxPerDraft {
		writeErr(w, 400, "一次最多识别 4 张图片")
		return
	}
	if text == "" {
		text = "请根据图片整理题目信息"
	}
	if req.LLMProfileID < 0 {
		writeErr(w, 400, "llm_profile_id 必须是非负整数")
		return
	}
	prov, cfg, ready := s.globalProvider()
	if req.LLMProfileID > 0 {
		prov, cfg, ready = s.providerForProfile(req.LLMProfileID)
		if !ready {
			writeErr(w, 404, "所选模型配置不存在或不可用")
			return
		}
	}
	run := func(out http.ResponseWriter) {
		s.completeDraftAssistant(out, r, draft, v.ID, req, text, prov, cfg, ready)
	}
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		streamDraftAssistant(w, r, run)
	} else {
		run(w)
	}
}

func (s *Server) completeDraftAssistant(w http.ResponseWriter, r *http.Request, draft db.ChallengeDraft, ownerID int64, req challengeDraftMessageReq, text string, prov llm.Provider, cfg agent.Config, ready bool) {
	id := draft.ID
	// 图片走视觉适配层，识别文本只作为文本模型的证据拼进本次请求，不写进草稿
	// 也不落库。视觉不可用时降级成固定提示，不让整次发言失败。
	visionText := ""
	var verr error
	if len(req.ImageIDs) > 0 {
		if len(req.ImageIDs) > draftImageMaxPerDraft {
			writeErr(w, 400, "一次最多识别 4 张图片")
			return
		}
		visionText, verr = s.describeDraftImages(r.Context(), id, ownerID, req.ImageIDs, cfg, ready)
		switch {
		case verr == nil:
		case errors.Is(verr, errVisionUnavailable):
			if !s.persistDraftAssistantTurn(w, id, ownerID, text, draftVisionUnavailableNotice) {
				return
			}
			writeJSON(w, 200, map[string]any{
				"assistant_text":  draftVisionUnavailableNotice,
				"questions":       []string{},
				"proposed_patch":  map[string]string{},
				"rejected_fields": []string{},
				"vision_error":    "vision_unavailable",
				"revision":        draft.Revision,
			})
			return
		case errors.Is(verr, db.ErrDraftImageNotFound):
			writeErr(w, 404, "图片不存在")
			return
		default:
			writeErr(w, 502, "图片识别失败，请稍后重试或手动补充题目信息")
			return
		}
	}

	// 用户发言先落库：LLM 挂掉时也能看到自己说过什么，重试不必重打。
	if _, err := s.m.pg.AddChallengeDraftMessage(id, ownerID, "user", text); err != nil {
		writeDraftStoreErr(w, err)
		return
	}

	if !ready {
		writeErr(w, 503, "未配置 LLM，无法使用填题助手；请先在 LLM 设置里配置模型")
		return
	}

	history, err := s.m.pg.ListChallengeDraftMessages(id, ownerID)
	if err != nil {
		writeErr(w, 500, "读取草稿对话失败")
		return
	}
	msgs := draftAssistantHistory(history, draftAssistantHistoryLimit)
	if visionText != "" && len(msgs) > 0 {
		// 把识别结果并入本条用户发言，模型看到的是同一轮的「图片 + 文字」。
		msgs[len(msgs)-1] = llm.Message{
			Role:    msgs[len(msgs)-1].Role,
			Content: []llm.ContentBlock{llm.TextBlock("【图片识别结果】\n" + visionText + "\n\n" + text)},
		}
	}
	msg, _, _, err := prov.Complete(r.Context(), llm.CompletionRequest{
		System:    []string{draftAssistantSystemPrompt},
		Messages:  msgs,
		MaxTokens: draftAssistantMaxTokens,
	})
	if err != nil {
		writeErr(w, 502, "模型调用失败，请重试或更换模型")
		return
	}
	var sb strings.Builder
	for _, blk := range msg.Content {
		if blk.Type == llm.BlockText {
			sb.WriteString(blk.Text)
		}
	}
	reply, err := parseDraftAssistantReply(sb.String())
	if err != nil {
		writeErr(w, 502, "助手回复解析失败（模型未返回合法 JSON）")
		return
	}
	if _, err := s.m.pg.AddChallengeDraftMessage(id, ownerID, "assistant", reply.AssistantText); err != nil {
		writeDraftStoreErr(w, err)
		return
	}

	writeJSON(w, 200, map[string]any{
		"assistant_text":  reply.AssistantText,
		"questions":       reply.Questions,
		"proposed_patch":  reply.ProposedPatch,
		"rejected_fields": reply.RejectedFields,
		"revision":        draft.Revision,
	})
}
