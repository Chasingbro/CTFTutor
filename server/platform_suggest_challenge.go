package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
)

// ---------- LLM 一句话找题（P4） ----------
//
// 防幻觉三措施：① 只把真实题库清单喂给 LLM；② 返回的 remote_key 必须在
// 白名单内（FilterSuggestCandidates 纯函数）；③ 没有合适题目时返回空数组是
// 合法结果，不逼模型硬选。

const suggestChallengeSystemPrompt = `你是 CTF 题库检索助手。用户会描述想找的题，下面给出真实题库清单（JSON 数组）。
你的任务：只从清单里挑最多 5 道最匹配的题，输出 JSON 数组（只输出 JSON，不要其他文字）：
[{"remote_key": "清单里的 key", "reason": "一句话中文理由"}]
没有合适的题就输出 []。绝不编造清单外的 remote_key。`

// SuggestPick 是 LLM 选的候选项。
type SuggestPick struct {
	RemoteKey string `json:"remote_key"`
	Reason    string `json:"reason,omitempty"`
}

// FilterSuggestCandidates 纯函数白名单过滤：丢掉清单外 key、去重、保持顺序。
func FilterSuggestCandidates(llmOut []SuggestPick, realKeys map[string]bool) []SuggestPick {
	if len(llmOut) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := []SuggestPick{}
	for _, p := range llmOut {
		key := strings.TrimSpace(p.RemoteKey)
		if key == "" || !realKeys[key] || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, SuggestPick{RemoteKey: key, Reason: strings.TrimSpace(p.Reason)})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// suggestChallenges 拉真实题库（≤500）→ LLM 挑选 → 白名单过滤 → 补标题。
// 返回 (items, truncated, error)。
func (s *Server) suggestChallenges(ctx context.Context, cli platform.PlatformClient, accountID int64,
	ground, sourceKind, text string) ([]map[string]any, bool, error) {
	prov, _, ok := s.globalProvider()
	if !ok {
		return nil, false, errNoLLM
	}
	const maxCatalog = 500
	var all []platform.Challenge
	page := 1
	truncated := false
	for len(all) < maxCatalog {
		var cp platform.ChallengePage
		err := s.withPlatformGateway(ctx, accountID, "user_get_practice_challenges", cli, func() error {
			var e error
			cp, e = cli.ListChallenges(ctx, ground, platform.ChallengeQuery{Page: page, Limit: 100})
			return e
		})
		if err != nil {
			return nil, false, err
		}
		all = append(all, cp.Items...)
		if cp.TotalPage > 0 && page >= cp.TotalPage {
			break
		}
		if len(cp.Items) == 0 {
			break
		}
		page++
	}
	if len(all) > maxCatalog {
		all = all[:maxCatalog]
		truncated = true
	}

	adapterKey := cli.AdapterKey()
	realKeys := map[string]bool{}
	byKey := map[string]platform.Challenge{}
	catalog := make([]map[string]any, 0, len(all))
	for _, ch := range all {
		key := db.RemoteKey(adapterKey, accountID, sourceKind, ground, ch.ID)
		realKeys[key] = true
		byKey[key] = ch
		catalog = append(catalog, map[string]any{
			"remote_key": key, "title": ch.Name, "category": ch.Category,
			"difficulty": ch.Difficulty, "points": ch.Points,
		})
	}
	catJSON, _ := json.Marshal(catalog)
	sys := suggestChallengeSystemPrompt + "\n\n题库清单：\n" + string(catJSON)
	reqMsg := llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock(text)}}
	msg, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
		System: []string{sys}, Messages: []llm.Message{reqMsg}, MaxTokens: 1200,
	})
	if err != nil {
		return nil, false, err
	}
	var sb strings.Builder
	for _, blk := range msg.Content {
		if blk.Type == llm.BlockText {
			sb.WriteString(blk.Text)
		}
	}
	var picks []SuggestPick
	reply := strings.TrimSpace(sb.String())
	reply = strings.TrimPrefix(reply, "```json")
	reply = strings.TrimPrefix(reply, "```")
	reply = strings.TrimSuffix(reply, "```")
	start, end := strings.Index(reply, "["), strings.LastIndex(reply, "]")
	if start < 0 || end <= start {
		return nil, truncated, errSuggestNoJSON
	}
	if err := json.Unmarshal([]byte(reply[start:end+1]), &picks); err != nil {
		return nil, truncated, errSuggestNoJSON
	}
	filtered := FilterSuggestCandidates(picks, realKeys)
	items := make([]map[string]any, 0, len(filtered))
	for _, p := range filtered {
		ch := byKey[p.RemoteKey]
		items = append(items, map[string]any{
			"remote_key": p.RemoteKey, "title": ch.Name, "category": ch.Category,
			"difficulty": ch.Difficulty, "points": ch.Points, "reason": p.Reason,
		})
	}
	if truncated {
		return items, true, nil
	}
	return items, false, nil
}

var (
	errNoLLM         = errors.New("未配置 LLM，无法使用一句话找题")
	errSuggestNoJSON = errors.New("模型未返回合法 JSON 数组")
)

// POST /api/platform/challenges/suggest — 一句话找题。
func (s *Server) pgPlatformChallengeSuggest(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	if !s.pullEnabled() {
		writeErr(w, 503, "拉题功能未启用")
		return
	}
	var req struct {
		AccountID int64  `json:"account_id"`
		Ground    string `json:"ground"`
		Text      string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	text := strings.TrimSpace(req.Text)
	if req.AccountID <= 0 {
		writeErr(w, 400, "account_id 必填")
		return
	}
	if text == "" || len(text) > 2000 {
		writeErr(w, 400, "text 必填且不超过 2000 字")
		return
	}
	cli, acct, err := s.platformClientFor(req.AccountID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	adapterKey := s.adapterKeyFor(acct)
	sourceKind := "practice"
	if adapterKey != "ctf2" {
		sourceKind = "collection"
	}
	if strings.TrimSpace(req.Ground) == "" && sourceKind != "collection" {
		writeErr(w, 400, "该适配器需要提供 ground（练习场/集合 id）")
		return
	}
	items, truncated, err := s.suggestChallenges(r.Context(), cli, req.AccountID, req.Ground, sourceKind, text)
	if err != nil {
		if errors.Is(err, errNoLLM) {
			writeErr(w, 503, err.Error())
			return
		}
		if errors.Is(err, errSuggestNoJSON) {
			writeErr(w, 502, "找题失败: "+err.Error())
			return
		}
		writeErr(w, 502, "拉取题库失败: "+platformErrCode(err))
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "truncated": truncated})
}
