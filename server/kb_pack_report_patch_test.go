package server

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// kbTestReport 构造一份能通过 ValidateKBPackReport 的报告载荷。
func kbTestReport(goal string) map[string]any {
	return map[string]any{
		"goal":          goal,
		"environment":   []string{"docker 靶机"},
		"prerequisites": []string{"SQL 注入基础"},
		"plan":          []string{"探测注入点", "union 回显", "读 users 表"},
		"decisions": []any{
			map[string]any{"step_no": 1, "signal": "报错回显", "judgement": "字段数 3", "choice": "union"},
		},
		"pitfalls": []any{
			map[string]any{"symptom": "500", "cause": "引号未闭合", "fix": "补注释"},
		},
		"conclusion": "注入可读库，密码在 users 表",
		"reuse":      []string{"先 union 再盲注"},
	}
}

func kbPatchPath(packID int64) string {
	return "/api/kb/packs/" + strconv.FormatInt(packID, 10)
}

// TestKBPatchReportOnlyPreservesOtherFields：只提交 report 时标题/摘要/步骤不变，
// 且带正确的 expected_updated_at 能保存成功并返回新的时间戳。
func TestKBPatchReportOnlyPreservesOtherFields(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	before := kbPatchDetail(t, s, pack.ID)

	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{
		"report":              kbTestReport("拿到管理员密码"),
		"expected_updated_at": before.Pack.UpdatedAt.Format(time.RFC3339Nano),
	})
	if code != 200 {
		t.Fatalf("report patch code=%d body=%v", code, body)
	}
	raw, _ := body["updated_at"].(string)
	if _, err := time.Parse(time.RFC3339, raw); err != nil {
		t.Fatalf("updated_at = %q, want RFC3339: %v", raw, err)
	}

	detail := kbPatchDetail(t, s, pack.ID)
	if detail.Pack.Title != "原标题" || detail.Pack.Summary != "原摘要" {
		t.Fatalf("report patch wiped text: title=%q summary=%q", detail.Pack.Title, detail.Pack.Summary)
	}
	if len(detail.Steps) != 1 || detail.Steps[0].Title != "原步骤" {
		t.Fatalf("report patch changed steps: %+v", detail.Steps)
	}
	report := db.ParseKBPackReport(detail.Pack.Report)
	if report.Goal != "拿到管理员密码" || len(report.Plan) != 3 || report.Conclusion == "" {
		t.Fatalf("report not stored: %+v", report)
	}
}

// TestKBPatchStepsOnlyPreservesReport：先存报告，再只提交步骤，报告不得被清空。
func TestKBPatchStepsOnlyPreservesReport(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)

	if code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{"report": kbTestReport("原报告目标")}); code != 200 {
		t.Fatalf("setup report code=%d body=%v", code, body)
	}
	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{
		"steps": []any{
			map[string]any{
				"step_no":      1,
				"title":        "改后步骤",
				"goal":         "找到注入点",
				"decision":     "报错说明可注入，下一步 union",
				"log_findings": []any{map[string]any{"line": "200 OK", "meaning": "登录成功"}},
			},
		},
	})
	if code != 200 {
		t.Fatalf("step patch code=%d body=%v", code, body)
	}
	detail := kbPatchDetail(t, s, pack.ID)
	if len(detail.Steps) != 1 || detail.Steps[0].Title != "改后步骤" {
		t.Fatalf("step not applied: %+v", detail.Steps)
	}
	if detail.Steps[0].Goal != "找到注入点" || detail.Steps[0].Decision == "" {
		t.Fatalf("step writeup not applied: %+v", detail.Steps[0])
	}
	if report := db.ParseKBPackReport(detail.Pack.Report); report.Goal != "原报告目标" {
		t.Fatalf("step patch wiped report: %+v", report)
	}
}

// TestKBPatchInvalidReportRejected：报告校验失败返回 422 且不落任何字段。
func TestKBPatchInvalidReportRejected(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	before := kbPatchDetail(t, s, pack.ID)

	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{
		"title":  "不该写入",
		"report": map[string]any{"goal": "", "plan": []any{}, "conclusion": ""},
	})
	if code != 422 {
		t.Fatalf("invalid report code=%d body=%v, want 422", code, body)
	}
	issues, _ := body["issues"].([]any)
	joined := ""
	for _, it := range issues {
		if s, ok := it.(string); ok {
			joined += s + "\n"
		}
	}
	if !strings.Contains(joined, "report.goal") {
		t.Fatalf("issues = %v, want report.goal", issues)
	}

	after := kbPatchDetail(t, s, pack.ID)
	if after.Pack.Title != before.Pack.Title || after.Pack.Summary != before.Pack.Summary {
		t.Fatalf("rejected report wrote text: title=%q summary=%q", after.Pack.Title, after.Pack.Summary)
	}
	if string(after.Pack.Report) != string(before.Pack.Report) {
		t.Fatalf("rejected report wrote report: %s", after.Pack.Report)
	}
}

// TestKBPatchExpectedUpdatedAtConflict：版本不符返回 409 且不写入。
func TestKBPatchExpectedUpdatedAtConflict(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	before := kbPatchDetail(t, s, pack.ID)

	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{
		"title":               "不该写入",
		"expected_updated_at": "2000-01-01T00:00:00Z",
	})
	if code != 409 {
		t.Fatalf("stale update code=%d body=%v, want 409", code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "刷新") {
		t.Fatalf("error = %q, want refresh hint", msg)
	}
	after := kbPatchDetail(t, s, pack.ID)
	if after.Pack.Title != before.Pack.Title {
		t.Fatalf("stale update wrote title: %q", after.Pack.Title)
	}
	if !after.Pack.UpdatedAt.Equal(before.Pack.UpdatedAt) {
		t.Fatalf("stale update bumped updated_at: %v -> %v", before.Pack.UpdatedAt, after.Pack.UpdatedAt)
	}

	code, body = do("PATCH", kbPatchPath(pack.ID), map[string]any{"expected_updated_at": "not-a-time"})
	if code != 400 {
		t.Fatalf("bad timestamp code=%d body=%v, want 400", code, body)
	}
}

// TestKBPatchReportRejectedForV1Pack：v1 模板不提供整篇报告编辑。
func TestKBPatchReportRejectedForV1Pack(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)
	if _, err := s.m.pg.Exec(`UPDATE kb_packs SET prompt_version='kb-extract-v1' WHERE id=$1`, pack.ID); err != nil {
		t.Fatal(err)
	}
	before := kbPatchDetail(t, s, pack.ID)

	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{"report": kbTestReport("v1 不该改")})
	if code != 409 {
		t.Fatalf("v1 report code=%d body=%v, want 409", code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "v1") {
		t.Fatalf("error = %q, want v1 hint", msg)
	}
	after := kbPatchDetail(t, s, pack.ID)
	if string(after.Pack.Report) != string(before.Pack.Report) {
		t.Fatalf("v1 report changed: %s", after.Pack.Report)
	}
}

// TestKBPatchTitleAndReportBothApply：010 的标题语义在 V2 路径上保持不变。
func TestKBPatchTitleAndReportBothApply(t *testing.T) {
	s, do := newCTFTestServer(t)
	pack := newKBPackInReview(t, s)

	if code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{"title": "只改标题"}); code != 200 {
		t.Fatalf("title patch code=%d body=%v", code, body)
	}
	detail := kbPatchDetail(t, s, pack.ID)
	if detail.Pack.Title != "只改标题" || detail.Pack.Summary != "原摘要" {
		t.Fatalf("title patch: title=%q summary=%q", detail.Pack.Title, detail.Pack.Summary)
	}

	code, body := do("PATCH", kbPatchPath(pack.ID), map[string]any{
		"title":   "标题与报告",
		"summary": "新摘要",
		"report":  kbTestReport("两者同时写"),
	})
	if code != 200 {
		t.Fatalf("combined patch code=%d body=%v", code, body)
	}
	detail = kbPatchDetail(t, s, pack.ID)
	if detail.Pack.Title != "标题与报告" || detail.Pack.Summary != "新摘要" {
		t.Fatalf("combined patch text: title=%q summary=%q", detail.Pack.Title, detail.Pack.Summary)
	}
	if report := db.ParseKBPackReport(detail.Pack.Report); report.Goal != "两者同时写" {
		t.Fatalf("combined patch report: %+v", report)
	}
}
