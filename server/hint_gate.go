package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"github.com/Chasingbro/ctftutor/db"
)

// HintGate 是 hint ladder 的硬约束（计划书 §6.2）。三条规则必须由代码强制，
// 不能写进 prompt 靠自觉：
//
//  1. 逐级解锁：不能跳级，想拿 L3 必须先拿过 L2。
//  2. 每条 hint 绑定 checkpoint（unlocks 非空）。
//  3. 有预算：用完本题 CCI 封顶 40。
type HintGate struct {
	// Consumed 是已释放给选手的 hint 档位（可重复）。
	Consumed []int `json:"consumed"`
	Budget   int   `json:"budget"`
	// SawL4 表示选手已显式确认要看过 L4。
	SawL4 bool `json:"saw_l4"`
}

// HintGateError 是闸门拒绝原因，携带结构化信息供前端展示「还差几级」。
type HintGateError struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	// Missing 是还差几级（跳级时）。
	Missing int `json:"missing,omitempty"`
	// Exhausted 表示预算耗尽。
	Exhausted bool `json:"exhausted,omitempty"`
}

func (e *HintGateError) Error() string { return e.Message }

// MaxLevel 返回已解锁的最高档（0=尚未拿过任何提示）。
func (g HintGate) MaxLevel() int {
	maxLevel := 0
	for _, lv := range g.Consumed {
		if lv > maxLevel {
			maxLevel = lv
		}
	}
	return maxLevel
}

// Used 返回已用提示条数。
func (g HintGate) Used() int { return len(g.Consumed) }

// Exhausted 报告预算是否已用尽。
func (g HintGate) Exhausted() bool { return g.Budget > 0 && g.Used() >= g.Budget }

// Check 校验一次「请求释放 level 档提示」是否允许。
func (g HintGate) Check(level int) *HintGateError {
	if level < 1 || level > 4 {
		return &HintGateError{Status: http.StatusBadRequest, Message: "hint 级别必须在 1..4 之间"}
	}
	if g.Exhausted() {
		return &HintGateError{
			Status: http.StatusConflict, Exhausted: true,
			Message: fmt.Sprintf("本题提示已用尽（预算 %d），CCI 将封顶 40", g.Budget),
		}
	}
	// L4 必须显式确认「我要看」。
	if level == 4 {
		return &HintGateError{Status: http.StatusConflict,
			Message: "L4 需显式确认后才可释放（请求体 confirm_l4=true），且 CCI 封顶 40"}
	}
	maxLevel := g.MaxLevel()
	if level > maxLevel+1 {
		missing := level - maxLevel - 1
		return &HintGateError{
			Status:  http.StatusConflict,
			Missing: missing,
			Message: fmt.Sprintf("不能跳级：当前最高 L%d，想拿 L%d 还差 %d 级", maxLevel, level, missing),
		}
	}
	return nil
}

// ConfirmL4 校验「L4 显式确认」路径。
func (g HintGate) ConfirmL4() *HintGateError {
	if g.Exhausted() {
		return &HintGateError{Status: http.StatusConflict, Exhausted: true,
			Message: fmt.Sprintf("本题提示已用尽（预算 %d）", g.Budget)}
	}
	if g.MaxLevel() < 3 {
		return &HintGateError{Status: http.StatusConflict, Missing: 3 - g.MaxLevel(),
			Message: fmt.Sprintf("不能跳级：L4 之前必须先拿到 L3（当前 L%d）", g.MaxLevel())}
	}
	return nil
}

// ApplyHintRequest 是 hint gate 的写入载荷。
type HintRequest struct {
	Level         int      `json:"level"`
	Text          string   `json:"text"`
	Unlocks       []string `json:"unlocks"`
	RequiresLevel int      `json:"requires_level,omitempty"`
	ConfirmL4     bool     `json:"confirm_l4,omitempty"`
	AssetIDs      []int64  `json:"asset_ids,omitempty"`
}

// hintGateForTask 从探索图的 hint 节点还原当前闸门状态。consumed（已释放
// 给选手）计入用量；active 只是备好的提示，不占预算。
func (s *Server) hintGateForTask(task *Task) (HintGate, error) {
	gate := HintGate{Budget: 5}
	taskID := mustParseInt64(task.ID)
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil && card.HintBudget > 0 {
		gate.Budget = card.HintBudget
	}
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return gate, nil
	}
	hints, err := exp.ListByKind(db.KindHint, 1000)
	if err != nil {
		return gate, err
	}
	for _, h := range hints {
		var payload struct {
			Level int `json:"level"`
		}
		_ = json.Unmarshal(h.Payload, &payload)
		if h.State != "consumed" {
			continue
		}
		level := payload.Level
		if level <= 0 {
			level = 1
		}
		gate.Consumed = append(gate.Consumed, level)
		if level == 4 {
			gate.SawL4 = true
		}
	}
	sort.Ints(gate.Consumed)
	return gate, nil
}

// gateSummary 是前端展示用的状态摘要。
func (g HintGate) summary() map[string]any {
	return map[string]any{
		"max_level": g.MaxLevel(),
		"used":      g.Used(),
		"budget":    g.Budget,
		"exhausted": g.Exhausted(),
		"saw_l4":    g.SawL4,
		"cci_cap":   hintCapForGate(g),
	}
}

func hintCapForGate(g HintGate) int {
	if g.SawL4 || g.Exhausted() {
		return 40
	}
	return 100
}

// GET /api/tasks/{id}/hint-gate — 返回当前档位与预算。
func (s *Server) getHintGate(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	gate, err := s.hintGateForTask(task)
	if err != nil {
		writeErr(w, 500, "读取提示状态失败: "+err.Error())
		return
	}
	out := gate.summary()
	out["hints"] = s.hintHistory(task)
	writeJSON(w, 200, out)
}

// POST /api/tasks/{id}/hint-gate/request — 选手请求下一级提示。
// 越级返回 409 并写明还差几级；预算耗尽返回 409「本题提示已用尽」。
func (s *Server) requestHint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	unlock := s.hintLocks.lock(mustParseInt64(task.ID))
	defer unlock()
	var req HintRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if len(req.Unlocks) == 0 {
		writeErr(w, 400, "每条 hint 必须用 unlocks 绑定至少一个 checkpoint")
		return
	}
	gate, err := s.hintGateForTask(task)
	if err != nil {
		writeErr(w, 500, "读取提示状态失败: "+err.Error())
		return
	}
	var gateErr *HintGateError
	if req.Level == 4 && req.ConfirmL4 {
		gateErr = gate.ConfirmL4()
	} else {
		gateErr = gate.Check(req.Level)
	}
	if gateErr != nil {
		writeJSON(w, gateErr.Status, map[string]any{
			"error": gateErr.Message, "missing": gateErr.Missing, "exhausted": gateErr.Exhausted,
		})
		return
	}

	// 通过闸门：落一条 hint 节点，state 直接置 consumed（已释放给选手）。
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		writeErr(w, 503, "探索图不可用")
		return
	}
	payload := map[string]any{
		"text": req.Text, "level": req.Level, "unlocks": req.Unlocks,
	}
	if req.RequiresLevel > 0 {
		payload["requires_level"] = req.RequiresLevel
	}
	id, err := exp.AddNode(db.KindHint, payload, 0, "consumed", "coach", req.AssetIDs)
	if err != nil {
		writeErr(w, 500, "写入提示失败: "+err.Error())
		return
	}
	gate.Consumed = append(gate.Consumed, req.Level)
	if req.Level == 4 {
		gate.SawL4 = true
	}
	writeJSON(w, 201, map[string]any{"hint_id": id, "gate": gate.summary()})
}
