package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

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
)

const draftAssistantSystemPrompt = `你是题目信息整理助手。只根据用户提供的信息和图片说明整理题目草稿；缺失字段就提问；绝不执行任务、绝不读取本机文件/URL、绝不索要凭据或平台 token。只输出 JSON：
{"assistant_text":"...", "questions":["..."], "proposed_patch":{"name":"","description":"","goal":"","category":"","difficulty":"","connection_info":""}}
proposed_patch 只许出现这些键；不确定的字段不要输出。没有合适内容时 proposed_patch 为 {}。`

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
	Text     string   `json:"text"`
	Revision int64    `json:"revision"`
	ImageIDs []string `json:"image_ids"`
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
	case text == "":
		writeErr(w, 400, "text 不能为空")
		return
	case utf8.RuneCountInString(text) > draftAssistantTextMaxRunes:
		writeErr(w, 400, "text 不能超过 4000 个字符")
		return
	}
	// 图片通道由后续任务接入；现在显式拒绝，避免把未实现的输入当成文字处理。
	if len(req.ImageIDs) > 0 {
		writeErr(w, 400, "图片通道尚未启用")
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

	// 用户发言先落库：LLM 挂掉时也能看到自己说过什么，重试不必重打。
	if _, err := s.m.pg.AddChallengeDraftMessage(id, v.ID, "user", text); err != nil {
		writeDraftStoreErr(w, err)
		return
	}

	prov, _, ok := s.globalProvider()
	if !ok {
		writeErr(w, 503, "未配置 LLM，无法使用填题助手；请先在 LLM 设置里配置模型")
		return
	}

	history, err := s.m.pg.ListChallengeDraftMessages(id, v.ID)
	if err != nil {
		writeErr(w, 500, "读取草稿对话失败: "+err.Error())
		return
	}
	msg, _, _, err := prov.Complete(r.Context(), llm.CompletionRequest{
		System:    []string{draftAssistantSystemPrompt},
		Messages:  draftAssistantHistory(history, draftAssistantHistoryLimit),
		MaxTokens: draftAssistantMaxTokens,
	})
	if err != nil {
		writeErr(w, 502, "LLM 调用失败: "+err.Error())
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
	if _, err := s.m.pg.AddChallengeDraftMessage(id, v.ID, "assistant", reply.AssistantText); err != nil {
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
