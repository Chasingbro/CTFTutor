package server

import (
	"net/http"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/probe"
)

// redactChallengeCard 去掉只应留在服务端的字段。flag 明文校验值永不回显；
// flag 哈希对学员没有意义，也不该成为「猜答案」的旁路信息。
func redactChallengeCard(card db.ChallengeCard) db.ChallengeCard {
	card.FlagHash = ""
	card.VerifiedFlag = ""
	return card
}

func probeTypeOf(cp db.Checkpoint) string {
	if len(cp.Probe) == 0 {
		return ""
	}
	p, err := probe.Parse(cp.Probe)
	if err != nil {
		return ""
	}
	return p.Type
}

// checkpointView 是对外的 checkpoint 投影。probe 原文（含 expected_sha256）
// 只给 owner / 教练；学员只看到探针类型。
func checkpointView(cp db.Checkpoint, pass, seen, manager bool) map[string]any {
	out := map[string]any{
		"id": cp.ID, "title": cp.Title, "weight": cp.Weight,
		"concept": cp.Concept, "order": cp.Order,
		"pass": pass, "evaluated": seen,
		"probe_type": probeTypeOf(cp),
	}
	if manager {
		out["probe"] = cp.Probe
	}
	return out
}

// probeResultViews 对学员隐藏 observed/error：这两栏可能带出题面之外的环境信息。
func probeResultViews(rows []db.ProbeResult, manager bool) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		item := map[string]any{
			"id": r.ID, "probe_id": r.ProbeID, "pass": r.Pass,
			"elapsed_ms": r.ElapsedMs, "ran_at": r.RanAt,
		}
		if manager {
			item["observed"] = r.Observed
			item["error"] = r.Error
		}
		out = append(out, item)
	}
	return out
}

// ensureManager 是写接口的统一闸门：owner 全通，coach 仅限可见任务。
func (s *Server) ensureManager(w http.ResponseWriter, r *http.Request, taskID int64, message string) bool {
	if s.isChallengeManager(r, taskID) {
		return true
	}
	writeErr(w, http.StatusForbidden, message)
	return false
}
