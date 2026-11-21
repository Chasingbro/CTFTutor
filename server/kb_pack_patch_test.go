package server

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// newKBPackInReview 直接建一个 review 状态的空知识包（含一条步骤），
// 绕开提取流程，用于审阅页 PATCH 的合并语义测试。
func newKBPackInReview(t *testing.T, s *Server) *db.KBPack {
	t.Helper()
	task, err := s.m.CreateTask("kb patch test", "验证审阅页 PATCH 的合并语义", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, taskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = s.m.pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	pack, err := s.m.pg.CreateKBPack(taskID, expID, "test-model", "test-prompt")
	if err != nil {
		t.Fatal(err)
	}
	// CreateKBPack 落的是 extracting；UpdateKBPackContent 只接受 review/draft。
	if _, err := s.m.pg.Exec(`UPDATE kb_packs SET status='review' WHERE id=$1`, pack.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.UpdateKBPackContent(pack.ID, "原标题", "原摘要", []db.KBStepInput{
		{StepNo: 1, Title: "原步骤"},
	}); err != nil {
		t.Fatal(err)
	}
	return pack
}

func kbPatchDetail(t *testing.T, s *Server, packID int64) *db.KBPackDetail {
	t.Helper()
	detail, err := s.m.pg.GetKBPackDetail(packID)
	if err != nil {
		t.Fatal(err)
	}
	if detail == nil {
		t.Fatalf("pack %d not found", packID)
	}
	return detail
}

// TestKBPatchPreservesFields：空 PATCH 与只带 title 的 PATCH 都不得清空未提交字段。
func TestKBPatchPreservesFields(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	path := "/api/kb/packs/" + strconv.FormatInt(pack.ID, 10)

	if code, body := do("PATCH", path, map[string]any{}); code != 200 {
		t.Fatalf("empty patch code=%d body=%v", code, body)
	}
	detail := kbPatchDetail(t, s, pack.ID)
	if detail.Pack.Title != "原标题" || detail.Pack.Summary != "原摘要" {
		t.Fatalf("empty patch wiped fields: title=%q summary=%q", detail.Pack.Title, detail.Pack.Summary)
	}
	if len(detail.Steps) != 1 || detail.Steps[0].Title != "原步骤" {
		t.Fatalf("empty patch changed steps: %+v", detail.Steps)
	}

	if code, body := do("PATCH", path, map[string]any{"title": "新标题"}); code != 200 {
		t.Fatalf("title patch code=%d body=%v", code, body)
	}
	detail = kbPatchDetail(t, s, pack.ID)
	if detail.Pack.Title != "新标题" {
		t.Fatalf("title not updated: %q", detail.Pack.Title)
	}
	if detail.Pack.Summary != "原摘要" {
		t.Fatalf("title-only patch wiped summary: %q", detail.Pack.Summary)
	}
}

// TestKBPatchValidatesBeforeWrite：非法 node 必须先返回 400，且不写入 title/steps。
func TestKBPatchValidatesBeforeWrite(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	path := "/api/kb/packs/" + strconv.FormatInt(pack.ID, 10)
	before := kbPatchDetail(t, s, pack.ID)

	code, body := do("PATCH", path, map[string]any{
		"title": "不该写入",
		"steps": []any{map[string]any{"step_no": 1, "title": "s1"}},
		"node":  map[string]any{"id": ""},
	})
	if code != 400 {
		t.Fatalf("invalid node code=%d body=%v, want 400", code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "node.id") {
		t.Fatalf("error message = %q, want node.id hint", msg)
	}

	after := kbPatchDetail(t, s, pack.ID)
	if after.Pack.Title != "原标题" || after.Pack.Summary != "原摘要" {
		t.Fatalf("rejected request wrote fields: title=%q summary=%q", after.Pack.Title, after.Pack.Summary)
	}
	if len(after.Steps) != len(before.Steps) {
		t.Fatalf("rejected request changed step count: %d -> %d", len(before.Steps), len(after.Steps))
	}
	if len(after.Steps) == 1 && after.Steps[0].Title != "原步骤" {
		t.Fatalf("rejected request rewrote step: %+v", after.Steps[0])
	}
}
