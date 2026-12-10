package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// registerSkillProposalRoutes 挂在 /api 鉴权 mux 上。
// retro 编排（生成提案）在 P4-4b，这里只有只读 list 与状态迁移。
func (s *Server) registerSkillProposalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ctf/skill-proposals", s.listSkillProposals)
	mux.HandleFunc("POST /api/ctf/skill-proposals/{id}/state", s.setSkillProposalState)
}

// skillProposalStatuses 是允许外部写入的目标状态。迁移合法性不在这里判定：
// 相邻迁移规则是 db 层契约，这里只挡住拼错的值，避免把 409 和 400 混为一谈。
var skillProposalStatuses = map[string]bool{
	"applied":  true,
	"verified": true,
	"reverted": true,
	"rejected": true,
}

// GET /api/ctf/skill-proposals?batch_id= — 只列自己的提案；跨 owner 天然是空集。
func (s *Server) listSkillProposals(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	var batchID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("batch_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeErr(w, 400, "batch_id 无效")
			return
		}
		batchID = &id
	}
	items, err := s.m.pg.ListSkillProposals(v.ID, batchID)
	if err != nil {
		writeErr(w, 500, "读取提案失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// POST /api/ctf/skill-proposals/{id}/state — 应用/验证/回滚/拒绝一条提案。
// verified 必须带 verification_batch_id、reverted 必须带 reason：两条都是
// 「状态背后要有证据」的落库约束，缺失时不能进 db 层。
func (s *Server) setSkillProposalState(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "提案 id 无效")
		return
	}
	var req struct {
		Status              string `json:"status"`
		Reason              string `json:"reason"`
		VerificationBatchID int64  `json:"verification_batch_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	v, _ := viewerFrom(r)
	p, err := s.m.pg.SkillProposalByID(id)
	if err != nil {
		writeErr(w, 500, "读取提案失败: "+err.Error())
		return
	}
	// 无主提案对任何人都是 404：owner 过滤是唯一可见性边界。
	if p == nil || p.OwnerID == nil || *p.OwnerID != v.ID {
		writeErr(w, 404, "提案不存在")
		return
	}
	status := strings.TrimSpace(req.Status)
	if !skillProposalStatuses[status] {
		writeErr(w, 400, "status 需为 applied/verified/reverted/rejected")
		return
	}
	// verified 必须携带验证批次；reverted 可选携带（回滚也要留验证证据）；
	// 其余状态带上的值会写进别人的语义列，一律丢弃。
	var vb *int64
	var reason string
	switch status {
	case "verified":
		if req.VerificationBatchID <= 0 {
			writeErr(w, 400, "verified 需要携带 verification_batch_id")
			return
		}
		// 外键只保证批次存在；验证证据必须是自己的批次，否则可以拿他人批次冒充验证。
		batch, err := s.m.pg.EvaluationBatchByID(req.VerificationBatchID)
		if err != nil || (batch.OwnerID != nil && *batch.OwnerID != v.ID) {
			writeErr(w, 404, "验证批次不存在")
			return
		}
		vb = &req.VerificationBatchID
	case "reverted":
		reason = strings.TrimSpace(req.Reason)
		if reason == "" {
			writeErr(w, 400, "reverted 需要填写原因")
			return
		}
		if req.VerificationBatchID > 0 {
			batch, err := s.m.pg.EvaluationBatchByID(req.VerificationBatchID)
			if err != nil || (batch.OwnerID != nil && *batch.OwnerID != v.ID) {
				writeErr(w, 404, "验证批次不存在")
				return
			}
			vb = &req.VerificationBatchID
		}
	case "rejected":
		reason = strings.TrimSpace(req.Reason)
	}

	// applied / reverted 会改磁盘上的 SKILL.md。顺序必须是「先确认迁移合法 → 再
	// 改盘 → 再改状态」：若先改盘后因迁移非法失败，磁盘已被追加/还原过一次，
	// 再次点击会重复追加同一补丁（D 之前的真实缺陷）。这里先做纯 DB 的合法性预检，
	// 非法直接 409，完全不碰磁盘。磁盘改动后再备份「改动前的完整正文」，状态迁移
	// 若失败就按它原样写回，不留半应用状态。
	//
	// 并发：用 PostgreSQL advisory lock 按提案 id 跨进程串行化「预检→改盘→改状态」。
	// 进程内 keyedMutex 只能同实例串行；多实例下两次并发 applied 会各自快照再各自
	// 追加，败者用旧快照回滚会抹掉胜者的补丁。DB 锁内再重读一次状态，保证第二个
	// 请求看到第一个的结果、被预检挡成 409。
	if status == "applied" || status == "reverted" {
		var handlerErr error
		lockErr := s.m.pg.WithSkillProposalLock(r.Context(), id, func() error {
			fresh, ferr := s.m.pg.SkillProposalByID(id)
			if ferr != nil {
				return ferr
			}
			// 锁内重读为 nil：提案在持锁前已被并发删除，不能再用锁外的旧指针
			// 去改盘/改状态。一律 404，不泄漏也不误操作。
			if fresh == nil {
				writeErr(w, 404, "提案不存在")
				return nil
			}
			p = fresh
			if !db.CanTransitionSkillProposal(p.Status, status) {
				writeErr(w, 409, "不允许的状态迁移")
				return nil
			}
			handlerErr = s.applyStateChangeWithDisk(w, r, p, status, reason, vb)
			return nil
		})
		if lockErr != nil {
			writeErr(w, 500, "技能补丁锁失败: "+lockErr.Error())
			return
		}
		if handlerErr != nil {
			writeErr(w, 500, "技能补丁处理失败: "+handlerErr.Error())
		}
		return
	}

	changed, err := s.m.pg.SetSkillProposalState(id, status, reason, vb)
	if err != nil {
		writeErr(w, 500, "更新提案状态失败: "+err.Error())
		return
	}
	if !changed {
		writeErr(w, 409, "不允许的状态迁移")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// applyStateChangeWithDisk 在已持锁、已预检合法的前提下完成一次 applied/reverted：
// 快照当前正文 → 改盘 → 改状态，状态失败按快照撤销。响应直接写 w。
func (s *Server) applyStateChangeWithDisk(w http.ResponseWriter, r *http.Request, p *db.SkillProposal, status, reason string, vb *int64) error {
	// undo 在状态迁移失败时把文件写回改盘前的快照。快照路径为空表示本次未改盘
	// （理论不会走到，因为进这里 status 一定是 applied/reverted），此时 undo 是 no-op。
	var undoPath, undoBody string
	switch status {
	case "applied", "reverted":
		snapPath, snapBody, snapErr := s.snapshotSkillFile(p)
		if snapErr != nil {
			writeErr(w, 400, "读取技能文件失败: "+snapErr.Error())
			return nil
		}
		var applyErr error
		if status == "applied" {
			applyErr = s.applySkillProposalToDisk(p)
		} else {
			applyErr = s.revertSkillProposalOnDisk(p)
		}
		if applyErr != nil {
			code := 400
			if status == "reverted" {
				code = 409
			}
			writeErr(w, code, "技能文件操作失败: "+applyErr.Error())
			return nil
		}
		undoPath, undoBody = snapPath, snapBody
	}
	undo := func() error {
		if undoPath == "" {
			return nil
		}
		return writeSkillBody(undoPath, undoBody)
	}
	changed, err := s.m.pg.SetSkillProposalState(p.ID, status, reason, vb)
	if err != nil {
		if undoErr := undo(); undoErr != nil {
			// 撤销失败：返回可观测的合并错误，避免「DB 失败但文件没还原」被静默。
			return fmt.Errorf("%w（且撤销磁盘失败: %v）", err, undoErr)
		}
		return err
	}
	if !changed {
		if undoErr := undo(); undoErr != nil {
			writeErr(w, 500, "状态迁移被拒且撤销磁盘失败: "+undoErr.Error())
			return nil
		}
		writeErr(w, 409, "不允许的状态迁移")
		return nil
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	return nil
}
