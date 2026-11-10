package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// 计划书 §12.3：手填为主路径，CTFd 导出 JSON 与原生 ChallengeCard JSON 为批量
// 入口。导入必须「两段式」——先 preview 解析并映射，人工确认后才 commit。
// 理由是 CTFd 的 category 是自由文本（「Web」「web」「WEB」都有），直接入库
// 会污染赛道统计。

// challengeImportPreview 是一条待确认的导入结果。
type challengeImportPreview struct {
	Name           string              `json:"name"`
	Category       string              `json:"category"`
	CategoryRaw    string              `json:"category_raw,omitempty"`
	Description    string              `json:"description"`
	ConnectionInfo string              `json:"connection_info,omitempty"`
	Value          int                 `json:"value,omitempty"`
	Files          []string            `json:"files,omitempty"`
	HintBudget     int                 `json:"hint_budget"`
	Checkpoints    []db.Checkpoint     `json:"checkpoints,omitempty"`
	ShortestPath   int                 `json:"shortest_path,omitempty"`
	Goal           string              `json:"goal,omitempty"`
	Warnings       []string            `json:"warnings,omitempty"`
	// Source 记录这条预览来自哪种 schema：ctfd / challenge_card。
	Source string `json:"source"`
}

// ctfdChallenge 是 CTFd 导出 JSON 的最小兼容子集。
type ctfdChallenge struct {
	Name           string   `json:"name"`
	Category       string   `json:"category"`
	Description    string   `json:"description"`
	Value          int      `json:"value"`
	Files          []string `json:"files"`
	ConnectionInfo string   `json:"connection_info"`
}

// nativeChallenge 是原生 ChallengeCard schema（含 checkpoint / hints）。
type nativeChallenge struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Category    string         `json:"category"`
	Description string         `json:"description"`
	HintBudget  int            `json:"hint_budget"`
	ShortestPath int           `json:"shortest_path"`
	Checkpoints []db.Checkpoint `json:"checkpoints"`
	ConnectionInfo string      `json:"connection_info"`
}

// canonicalCategory 把自由文本赛道名映射到六个标准值。计划书 §12.3 明确
// 这一步必须在入库前做，否则统计会被「Web」「web」「WEB」拆成三类。
func canonicalCategory(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case v == "":
		return "", false
	case strings.Contains(v, "web"), strings.Contains(v, "web安全"), strings.Contains(v, "web 安全"):
		return "web", true
	case strings.Contains(v, "pwn"), strings.Contains(v, "exploit"), strings.Contains(v, "binary"):
		return "pwn", true
	case strings.Contains(v, "rev"), strings.Contains(v, "reverse"), strings.Contains(v, "逆向"):
		return "rev", true
	case strings.Contains(v, "crypto"), strings.Contains(v, "密码"):
		return "crypto", true
	case strings.Contains(v, "forensic"), strings.Contains(v, "取证"), strings.Contains(v, "流量"):
		return "forensics", true
	case strings.Contains(v, "misc"), strings.Contains(v, "杂项"):
		return "misc", true
	}
	return "", false
}

// parseChallengeImport 把任意支持的 JSON 解析成预览列表。
func parseChallengeImport(body []byte) ([]challengeImportPreview, error) {
	// 先看是不是数组（批量），再按单对象处理。
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, fmt.Errorf("导入内容为空")
	}
	if strings.HasPrefix(trimmed, "[") {
		var rawList []json.RawMessage
		if err := json.Unmarshal(body, &rawList); err != nil {
			return nil, fmt.Errorf("JSON 数组解析失败: %w", err)
		}
		out := make([]challengeImportPreview, 0, len(rawList))
		for _, raw := range rawList {
			p, err := parseOneChallenge(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return out, nil
	}
	p, err := parseOneChallenge(body)
	if err != nil {
		return nil, err
	}
	return []challengeImportPreview{p}, nil
}

// parseOneChallenge 判定是原生 ChallengeCard 还是 CTFd 导出。
func parseOneChallenge(body []byte) (challengeImportPreview, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return challengeImportPreview{}, fmt.Errorf("JSON 解析失败: %w", err)
	}
	// 原生 schema 的特征：有 checkpoints 或 hint_budget 或 id。
	_, hasCps := probe["checkpoints"]
	_, hasBudget := probe["hint_budget"]
	_, hasID := probe["id"]
	if hasCps || hasBudget || hasID {
		var n nativeChallenge
		if err := json.Unmarshal(body, &n); err != nil {
			return challengeImportPreview{}, fmt.Errorf("ChallengeCard 解析失败: %w", err)
		}
		cat, ok := canonicalCategory(n.Category)
		p := challengeImportPreview{
			Name: n.Name, Category: cat, CategoryRaw: n.Category,
			Description: n.Description, HintBudget: n.HintBudget,
			Checkpoints: n.Checkpoints, ConnectionInfo: n.ConnectionInfo,
			Source: "challenge_card",
		}
		if n.ID != "" && p.Name == "" {
			p.Name = n.ID
		}
		if !ok && n.Category != "" {
			p.Warnings = append(p.Warnings, fmt.Sprintf("赛道 %q 无法映射到标准值，已留空待确认", n.Category))
		}
		if p.HintBudget <= 0 {
			p.HintBudget = 5
		}
		for _, cp := range p.Checkpoints {
			if strings.TrimSpace(cp.ID) == "" {
				p.Warnings = append(p.Warnings, "存在没有 id 的 checkpoint，提交时会被拒绝")
				break
			}
		}
		return p, nil
	}

	var c ctfdChallenge
	if err := json.Unmarshal(body, &c); err != nil {
		return challengeImportPreview{}, fmt.Errorf("CTFd 题目解析失败: %w", err)
	}
	cat, ok := canonicalCategory(c.Category)
	p := challengeImportPreview{
		Name: c.Name, Category: cat, CategoryRaw: c.Category,
		Description: c.Description, Value: c.Value, Files: c.Files,
		ConnectionInfo: c.ConnectionInfo, HintBudget: 5, Source: "ctfd",
	}
	if !ok {
		p.Warnings = append(p.Warnings, fmt.Sprintf("赛道 %q 无法映射到标准值，已留空待确认", c.Category))
	}
	if len(c.Files) > 0 {
		p.Warnings = append(p.Warnings, "CTFd 只给出附件文件名，需在题目详情页手工上传实际文件")
	}
	if c.ConnectionInfo != "" {
		p.Warnings = append(p.Warnings, "靶机地址需登记进 task_scope 后探针才能访问")
	}
	return p, nil
}

// POST /api/challenges/import/preview — 第一段：解析 + 映射预览，不写库。
func (s *Server) previewChallengeImport(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可导入题目")
		return
	}
	body, err := readLimitedBody(r, 8<<20)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	previews, err := parseChallengeImport(body)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"previews": previews, "count": len(previews)})
}

// commitChallengeReq 是第二段：确认后的写入载荷。
type commitChallengeReq struct {
	Challenges []challengeImportPreview `json:"challenges"`
	// Mode 默认 solve；coach 用于指导模式题目。
	Mode string `json:"mode,omitempty"`
}

// POST /api/challenges/import/commit — 第二段：人工确认后写库。
func (s *Server) commitChallengeImport(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok || !v.isOwner() {
		writeErr(w, 403, "仅 owner 可导入题目")
		return
	}
	var req commitChallengeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if len(req.Challenges) == 0 {
		writeErr(w, 400, "没有可导入的题目")
		return
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "solve"
	}
	if mode != "pentest" && mode != "solve" && mode != "coach" {
		writeErr(w, 400, "mode 只能是 pentest / solve / coach")
		return
	}
	created := make([]map[string]any, 0, len(req.Challenges))
	// 逐题建库；任一题失败就把已建的题回滚掉。CreateTaskWithOptions 内部是事务，
	// 但「建题 + 写 CTF 元数据 + 写 checkpoint」这三步跨事务，不补偿会留下
	// 没有 checkpoint 的孤儿任务（冒烟测试里真实踩到过）。
	rollback := func() {
		for _, item := range created {
			if id, ok := item["task_id"].(int64); ok {
				if _, err := s.m.DeleteTask(strconv.FormatInt(id, 10), DeleteTaskOptions{}); err != nil {
					log.Printf("[import] 回滚任务 %d 失败: %v", id, err)
				}
			}
		}
	}
	for _, ch := range req.Challenges {
		if strings.TrimSpace(ch.Name) == "" {
			rollback()
			writeErr(w, 400, "题目名称不能为空")
			return
		}
		card := db.ChallengeCard{
			Category: ch.Category, HintBudget: ch.HintBudget,
			Origin: ch.Source, ConnectionInfo: ch.ConnectionInfo,
			ShortestPath: ch.ShortestPath, ShortestPathSource: "manual",
		}
		// 名称走 TaskCreateOptions.Name，description 用题面正文——两者不能混。
		desc := strings.TrimSpace(ch.Description)
		if desc == "" {
			desc = ch.Name
		}
		goal := strings.TrimSpace(ch.Goal)
		if goal == "" {
			goal = "拿到 flag"
		}
		task, err := s.m.CreateTaskWithOptions(desc, goal, db.TaskCreateOptions{Name: ch.Name})
		if err != nil {
			rollback()
			writeErr(w, 500, "建题失败: "+err.Error())
			return
		}
		taskID := mustParseInt64(task.ID)
		card.CheckpointTotal = len(ch.Checkpoints)
		if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, &v.ID); err != nil {
			if _, derr := s.m.DeleteTask(task.ID, DeleteTaskOptions{}); derr != nil {
				log.Printf("[import] 清理 %d 失败: %v", taskID, derr)
			}
			rollback()
			writeErr(w, 500, "写题目元数据失败: "+err.Error())
			return
		}
		if len(ch.Checkpoints) > 0 {
			if err := s.m.pg.ReplaceCheckpoints(taskID, ch.Checkpoints); err != nil {
				if _, derr := s.m.DeleteTask(task.ID, DeleteTaskOptions{}); derr != nil {
					log.Printf("[import] 清理 %d 失败: %v", taskID, derr)
				}
				rollback()
				writeErr(w, 500, "写 checkpoint 失败: "+err.Error())
				return
			}
		}
		created = append(created, map[string]any{"task_id": taskID, "name": ch.Name})
	}
	writeJSON(w, 201, map[string]any{"created": created, "count": len(created)})
}

// POST /api/tasks/{id}/challenge-card — 手工填写 / 修改题目元数据（手填主路径）。
func (s *Server) setChallengeCard(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	v, _ := viewerFrom(r)
	if !v.isOwner() && !s.canAccessTask(r, mustParseInt64(task.ID)) {
		writeErr(w, 403, "无权修改该题目")
		return
	}
	var req struct {
		Card  db.ChallengeCard `json:"challenge_card"`
		Mode  string           `json:"mode,omitempty"`
		Checkpoints []db.Checkpoint `json:"checkpoints,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	taskID := mustParseInt64(task.ID)
	var modePtr *string
	if req.Mode != "" {
		if req.Mode != "pentest" && req.Mode != "solve" && req.Mode != "coach" {
			writeErr(w, 400, "mode 只能是 pentest / solve / coach")
			return
		}
		modePtr = &req.Mode
	}
	req.Card.CheckpointTotal = len(req.Checkpoints)
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &req.Card, modePtr, nil); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	if req.Checkpoints != nil {
		if err := s.m.pg.ReplaceCheckpoints(taskID, req.Checkpoints); err != nil {
			writeErr(w, 500, "保存 checkpoint 失败: "+err.Error())
			return
		}
	}
	card, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	writeJSON(w, 200, map[string]any{"challenge_card": card, "mode": mode})
}

// readLimitedBody 读取请求体并限制大小，避免超大导入打爆内存。
func readLimitedBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, fmt.Errorf("缺少请求体")
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败: %w", err)
	}
	if int64(len(buf)) > limit {
		return nil, fmt.Errorf("导入内容超过上限 %d 字节", limit)
	}
	return buf, nil
}
