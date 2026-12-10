package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// kbPackStepMaxRunes 限制单个步骤字段的长度，避免把整段轨迹塞进一行。
const kbPackStepMaxRunes = 600

// kbPackMaxSteps 限制抽取出的步骤数，防止超长任务撑爆知识包。
const kbPackMaxSteps = 40

// extractKBPackDraft 从任务的探索轨迹与事实节点确定性抽取一个知识包草稿：
// 只做结构化归纳（观察/动作/结果），不调用模型、不猜测语义，因此可复跑、零成本。
// 输入是未截断的 activity 轨迹（TaskActivityFull）与事实/发现节点（Nodes）。
//
// 所有文本在拼接前都过 kbRedact：知识包会被「发布」进已发布知识库，外部 Agent 的
// kb_search 能检索到，flag / token / 凭据绝不能落进去。轨迹里的命令与输出常含
// 明文 flag（如 CTF2{...}），必须先打码再截断。
func extractKBPackDraft(title, summary string, acts []db.TaskActivityFullRow, nodes []*db.Node) db.KBPackDraft {
	draft := db.KBPackDraft{
		Title:   kbRedact(title),
		Summary: kbRedact(summary),
		Model:   "deterministic",
	}
	// 事实节点先落成「观察」步：confirmed 的 fact/finding 是解法骨架。
	stepNo := 0
	for _, n := range nodes {
		if n == nil || (n.Kind != "fact" && n.Kind != "finding") {
			continue
		}
		if n.State != "confirmed" {
			continue
		}
		sum, detail := kbFactText(n.Payload)
		if sum == "" {
			continue
		}
		stepNo++
		draft.Steps = append(draft.Steps, db.KBStep{
			StepNo:      stepNo,
			Title:       kbTruncate(fmt.Sprintf("%s #%d", kbKindLabel(n.Kind), n.ID), 120),
			Observation: kbTruncate(kbRedact(sum), kbPackStepMaxRunes),
			Result:      kbTruncate(kbRedact(detail), kbPackStepMaxRunes),
			IsKeyStep:   n.Kind == "finding",
		})
		if stepNo >= kbPackMaxSteps {
			break
		}
	}
	// 再按轨迹补充「动作」步：成对的 tool_use / tool_result 记命令与结果。
	for _, a := range acts {
		if stepNo >= kbPackMaxSteps {
			break
		}
		if a.Kind != "tool_use" || a.IsError {
			continue
		}
		cmd := strings.TrimSpace(a.Input)
		if cmd == "" {
			cmd = strings.TrimSpace(a.Summary)
		}
		if cmd == "" {
			continue
		}
		stepNo++
		draft.Steps = append(draft.Steps, db.KBStep{
			StepNo: stepNo,
			Title:  kbTruncate(fmt.Sprintf("%s 调用", nonEmpty(a.Tool, "工具")), 120),
			Action: kbTruncate(kbRedact(cmd), kbPackStepMaxRunes),
			Result: kbTruncate(kbRedact(strings.TrimSpace(a.Summary)), kbPackStepMaxRunes),
		})
	}
	return draft
}

// kbRedact 对将写入知识包的文本打码：fusedFlagCandidateRe 覆盖任意形如 PREFIX{...}
// 的 flag（含 CTF2{...} 这类非 flag{} 前缀），redactToolText 再兜底 token/凭据与
// flag{} 形态。两道都跑，避免任一正则漏掉的敏感串落进已发布知识库。
func kbRedact(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	s = fusedFlagCandidateRe.ReplaceAllString(s, "[REDACTED_FLAG]")
	return redactToolText(s)
}

// kbFactText 从节点 payload 里取 summary / detail（兼容 text / evidence 字段）。
func kbFactText(raw json.RawMessage) (summary, detail string) {
	var p map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return "", ""
	}
	get := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := p[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	return get("summary", "text"), get("detail", "evidence")
}

func kbKindLabel(kind string) string {
	if kind == "finding" {
		return "突破"
	}
	return "事实"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func kbTruncate(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// extractTaskKBPack 读取任务轨迹与节点，抽取并落库一个知识包（review 态）。
// 已存在时返回已存在的包，幂等。
func (s *Server) extractTaskKBPack(taskID int64) (*db.KBPack, error) {
	task, err := s.m.pg.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("任务不存在")
	}
	if p, err := s.m.pg.KBPackByTask(taskID); err != nil {
		return nil, err
	} else if p != nil {
		return p, nil
	}
	store := s.m.pg.Exploration(task.ExplorationID)
	nodes, err := store.Nodes(2000)
	if err != nil {
		return nil, err
	}
	acts, err := s.m.pg.TaskActivityFull(task.ExplorationID, 2000)
	if err != nil {
		return nil, err
	}
	title := task.Name
	if strings.TrimSpace(title) == "" {
		title = fmt.Sprintf("任务 #%d 知识包", taskID)
	}
	draft := extractKBPackDraft(title, task.Goal, acts, nodes)
	if _, err := s.m.pg.CreateKBPack(taskID, task.ExplorationID, draft); err != nil {
		// 并发下已有知识包：回读返回，保持幂等。
		if p, e2 := s.m.pg.KBPackByTask(taskID); e2 == nil && p != nil {
			return p, nil
		}
		return nil, err
	}
	return s.m.pg.KBPackByTask(taskID)
}

// kbPackView 是知识包的对外视图：包元数据 + 步骤。
type kbPackView struct {
	Pack  *db.KBPack  `json:"pack"`
	Steps []db.KBStep `json:"steps"`
}

// registerKBPackRoutes 挂知识包抽取/查询/发布路由（owner 限定）。
func (s *Server) registerKBPackRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/extract", s.extractKBPackHandler)
	mux.HandleFunc("GET /api/tasks/{id}/kb-pack", s.getKBPackHandler)
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/publish", s.publishKBPackHandler)
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/archive", s.archiveKBPackHandler)
}

func (s *Server) extractKBPackHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "任务 id 无效")
		return
	}
	pack, err := s.extractTaskKBPack(id)
	if err != nil {
		writeErr(w, 500, "抽取知识包失败: "+err.Error())
		return
	}
	steps, _ := s.m.pg.KBPackSteps(pack.ID)
	writeJSON(w, 200, kbPackView{Pack: pack, Steps: steps})
}

func (s *Server) getKBPackHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "任务 id 无效")
		return
	}
	pack, err := s.m.pg.KBPackByTask(id)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return
	}
	if pack == nil {
		writeJSON(w, 200, kbPackView{Pack: nil, Steps: []db.KBStep{}})
		return
	}
	steps, _ := s.m.pg.KBPackSteps(pack.ID)
	writeJSON(w, 200, kbPackView{Pack: pack, Steps: steps})
}

func (s *Server) publishKBPackHandler(w http.ResponseWriter, r *http.Request) {
	s.setKBPackStatusHandler(w, r, "published")
}

func (s *Server) archiveKBPackHandler(w http.ResponseWriter, r *http.Request) {
	s.setKBPackStatusHandler(w, r, "archived")
}

func (s *Server) setKBPackStatusHandler(w http.ResponseWriter, r *http.Request, status string) {
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "任务 id 无效")
		return
	}
	pack, err := s.m.pg.KBPackByTask(id)
	if err != nil || pack == nil {
		writeErr(w, 404, "知识包不存在")
		return
	}
	ok2, err := s.m.pg.SetKBPackStatus(pack.ID, status)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if !ok2 {
		writeErr(w, 409, "不允许的知识包状态迁移")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "status": status})
}
