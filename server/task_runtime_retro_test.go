package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func newRetroTestTask(t *testing.T, pg *db.DB, ownerID *int64, status string, paused bool) (taskID, expID int64) {
	t.Helper()
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro api') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,owner_id,status,paused)
		VALUES($1,'retro','retro',$2,$3,$4,$5) RETURNING id`,
		"retro-api-"+serverUniqueSuffix(), expID, ownerID, status, paused).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return taskID, expID
}

func seedRetroAuditEntry(t *testing.T, pg *db.DB, taskID int64) {
	t.Helper()
	if _, err := pg.Exec(`
INSERT INTO task_runtime_audit
    (task_id, evidence_id, rule_version, rule_id, reason, count, coverage, source_event_id)
VALUES ($1,'tool_failure:1',$2,$3,$4,3,$5,41)
ON CONFLICT (task_id, evidence_id) DO UPDATE SET count=EXCLUDED.count`,
		taskID, db.TaskAuditRuleVersion, db.TaskAuditRuleToolFailure, db.TaskAuditReasonToolError,
		db.TaskAuditCoverageComplete); err != nil {
		t.Fatalf("seed audit entry: %v", err)
	}
	// state 元数据与当前任务一致，模拟正常审计快照（否则读侧会按陈旧降级）。
	if _, err := pg.Exec(`
INSERT INTO task_runtime_audit_state(task_id, coverage, task_status, task_paused, rule_version)
SELECT id, $2, status, paused, $3 FROM tasks WHERE id=$1
ON CONFLICT (task_id) DO UPDATE SET
    coverage=EXCLUDED.coverage, task_status=EXCLUDED.task_status,
    task_paused=EXCLUDED.task_paused, rule_version=EXCLUDED.rule_version`,
		taskID, db.TaskAuditCoverageComplete, db.TaskAuditRuleVersion); err != nil {
		t.Fatalf("seed audit state: %v", err)
	}
}

func newRetroServer(pg *db.DB) *Server {
	return &Server{ctx: context.Background(), m: &Manager{pg: pg}}
}

func retroRequest(s *Server, viewerID int64, role, method, target string, pathValues map[string]string, body string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, reader)
	for k, v := range pathValues {
		r.SetPathValue(k, v)
	}
	ctx := context.WithValue(r.Context(), ctxUserID, viewerID)
	ctx = context.WithValue(ctx, ctxRole, role)
	rec := httptest.NewRecorder()
	switch {
	case strings.Contains(target, "/runtime-retro/eligibility"):
		s.getRuntimeRetroEligibility(rec, r.WithContext(ctx))
	case strings.Contains(target, "/recommendations/"):
		s.patchRuntimeRetroRecommendation(rec, r.WithContext(ctx))
	case strings.HasSuffix(target, "/quality"):
		s.getRuntimeQuality(rec, r.WithContext(ctx))
	case method == http.MethodPost:
		s.createRuntimeRetros(rec, r.WithContext(ctx))
	case strings.Contains(target, "/api/runtime-retros/"):
		s.getRuntimeRetro(rec, r.WithContext(ctx))
	default:
		s.listRuntimeRetros(rec, r.WithContext(ctx))
	}
	return rec
}

func TestRuntimeRetroEligibilityRoute(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	owner := "retro-elig-" + serverUniqueSuffix()
	ownerUser, err := pg.CreateUser(db.User{Username: owner, DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerUser.ID) })
	s := newRetroServer(pg)

	pausedID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "paused", true)
	doneID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "done", false)
	runningID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "running", false)

	elig := func(viewer int64, id int64) (int, map[string]any) {
		rec := retroRequest(s, viewer, db.RoleTrainee, http.MethodGet,
			"/api/tasks/x/runtime-retro/eligibility", map[string]string{"id": fmt.Sprint(id)}, "")
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, body := elig(ownerUser.ID, pausedID)
	if code != http.StatusOK || body["eligible"] != true || body["reason"] != "paused" || body["task_id"] != fmt.Sprint(pausedID) {
		t.Fatalf("paused eligible = %d %v", code, body)
	}
	if _, body := elig(ownerUser.ID, doneID); body["reason"] != "terminal" {
		t.Fatalf("done reason = %v", body)
	}
	if _, body := elig(ownerUser.ID, runningID); body["eligible"] != false || body["reason"] != "running" {
		t.Fatalf("running reason = %v", body)
	}
	if code, _ := elig(ownerUser.ID+1, pausedID); code != http.StatusNotFound {
		t.Fatalf("cross-user eligibility = %d, want 404", code)
	}
	if code, _ := elig(ownerUser.ID, 999999999); code != http.StatusNotFound {
		t.Fatalf("missing eligibility = %d, want 404", code)
	}

	// 非规范十进制 ID 覆盖：符号、前导零、字母。
	for _, bad := range []string{"+7", "007", "abc", "0", "-1"} {
		rec := retroRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodGet,
			"/api/tasks/x/runtime-retro/eligibility", map[string]string{"id": bad}, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad id %q = %d, want 404", bad, rec.Code)
		}
	}
}

func TestRuntimeRetroBatchRoute(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	ownerUser, err := pg.CreateUser(db.User{Username: "retro-batch-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerUser.ID) })
	s := newRetroServer(pg)

	pausedID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "paused", true)
	seedRetroAuditEntry(t, pg, pausedID)
	runningID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "running", false)
	missingID := int64(999999999)

	payload := fmt.Sprintf(`{"task_ids":["%d","%d","%d"]}`, pausedID, runningID, missingID)
	rec := retroRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost, "/api/runtime-retros", nil, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Results []struct {
			TaskID   string `json:"task_id"`
			Status   string `json:"status"`
			ReportID string `json:"report_id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 3 {
		t.Fatalf("results = %+v", resp.Results)
	}
	if resp.Results[0].Status != "created" || resp.Results[0].ReportID == "" {
		t.Fatalf("first = %+v, want created with report", resp.Results[0])
	}
	if resp.Results[1].Status != "ineligible" || resp.Results[1].ReportID != "" {
		t.Fatalf("second = %+v, want ineligible", resp.Results[1])
	}
	if resp.Results[2].Status != "not_found" {
		t.Fatalf("third = %+v, want not_found", resp.Results[2])
	}
	// 部分失败不影响已创建项；重复提交同一快照返回 existing。
	rec = retroRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost, "/api/runtime-retros", nil,
		fmt.Sprintf(`{"task_ids":["%d"]}`, pausedID))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusOK || resp.Results[0].Status != "existing" {
		t.Fatalf("repeat = %d %+v", rec.Code, resp.Results)
	}
	if resp.Results[0].ReportID == "" {
		t.Fatal("existing must return report id")
	}

	// 边界与非法 ID：整单拒绝，无副作用。
	badBodies := []string{
		`{"task_ids":[]}`,
		`{"task_ids":["007"]}`,
		`{"task_ids":["abc"]}`,
		`{"task_ids":["1"],"extra":1}`,
		`{"task_ids":"1"}`,
	}
	for _, b := range badBodies {
		if rec := retroRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost, "/api/runtime-retros", nil, b); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s = %d, want 400", b, rec.Code)
		}
	}
	tooMany := make([]string, 26)
	for i := range tooMany {
		tooMany[i] = "1"
	}
	if rec := retroRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost, "/api/runtime-retros", nil,
		`{"task_ids":[`+strings.Join(quoteAll(tooMany), ",")+`]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("26 ids = %d, want 400", rec.Code)
	}
}

func quoteAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = `"` + s + `"`
	}
	return out
}

func TestRuntimeRetroListDetailAndPatchRoute(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	ownerUser, err := pg.CreateUser(db.User{Username: "retro-own-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	otherUser, err := pg.CreateUser(db.User{Username: "retro-oth-" + serverUniqueSuffix(), DisplayName: "x", PassHash: "x", Role: db.RoleOwner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, id := range []int64{ownerUser.ID, otherUser.ID} {
			_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, id)
		}
	})
	s := newRetroServer(pg)

	taskID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "paused", true)
	seedRetroAuditEntry(t, pg, taskID)
	rec := retroRequest(s, ownerUser.ID, ownerUser.Role, http.MethodPost, "/api/runtime-retros", nil,
		fmt.Sprintf(`{"task_ids":["%d"]}`, taskID))
	var created struct {
		Results []struct {
			ReportID string `json:"report_id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	reportID := created.Results[0].ReportID
	if reportID == "" {
		t.Fatalf("no report id: %s", rec.Body.String())
	}

	// 列表：只有本人，且 id 是十进制字符串。
	rec = retroRequest(s, ownerUser.ID, ownerUser.Role, http.MethodGet, "/api/runtime-retros", nil, "")
	var list struct {
		Reports []struct {
			ID            string `json:"id"`
			TaskID        string `json:"task_id"`
			EvidenceState string `json:"evidence_state"`
		} `json:"reports"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Reports) != 1 || list.Reports[0].ID != reportID || list.Reports[0].TaskID != fmt.Sprint(taskID) {
		t.Fatalf("list = %+v", list.Reports)
	}
	if list.Reports[0].EvidenceState != "available" {
		t.Fatalf("evidence_state = %q", list.Reports[0].EvidenceState)
	}
	rec = retroRequest(s, otherUser.ID, otherUser.Role, http.MethodGet, "/api/runtime-retros", nil, "")
	var otherList struct {
		Reports []any `json:"reports"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &otherList)
	if len(otherList.Reports) != 0 {
		t.Fatalf("cross-user list = %+v, want empty", otherList.Reports)
	}

	// 详情：字符串 ID、任务状态、证据事件编号、建议字段。
	rec = retroRequest(s, ownerUser.ID, ownerUser.Role, http.MethodGet, "/api/runtime-retros/x",
		map[string]string{"id": reportID}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		ID            string `json:"id"`
		TaskID        string `json:"task_id"`
		TaskStatus    string `json:"task_status"`
		EvidenceState string `json:"evidence_state"`
		Coverage      string `json:"coverage"`
		Evidence      []struct {
			EventID string `json:"event_id"`
		} `json:"evidence"`
		Recommendations []struct {
			Key               string `json:"key"`
			AdoptionState     string `json:"adoption_state"`
			VerificationState string `json:"verification_state"`
		} `json:"recommendations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ID != reportID || detail.TaskID != fmt.Sprint(taskID) || detail.TaskStatus != "paused" {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Coverage != db.TaskAuditCoverageComplete {
		t.Fatalf("coverage = %q, want complete (read-only optional field)", detail.Coverage)
	}
	if len(detail.Evidence) != 1 || detail.Evidence[0].EventID != "41" {
		t.Fatalf("evidence = %+v", detail.Evidence)
	}
	if len(detail.Recommendations) != 1 || detail.Recommendations[0].Key != "tool_reliability" ||
		detail.Recommendations[0].AdoptionState != "pending" || detail.Recommendations[0].VerificationState != "unverified" {
		t.Fatalf("recommendations = %+v", detail.Recommendations)
	}

	// 跨用户读详情 / 改标注一律 404（管理员角色也不能跨用户）。
	if rec := retroRequest(s, otherUser.ID, otherUser.Role, http.MethodGet, "/api/runtime-retros/x",
		map[string]string{"id": reportID}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user detail = %d, want 404", rec.Code)
	}
	patch := func(viewer int64, role, id, key, body string) int {
		return retroRequest(s, viewer, role, http.MethodPatch, "/api/runtime-retros/x/recommendations/"+key,
			map[string]string{"id": id, "key": key}, body).Code
	}
	if code := patch(otherUser.ID, otherUser.Role, reportID, "tool_reliability", `{"adoption_state":"adopted"}`); code != http.StatusNotFound {
		t.Fatalf("cross-user patch = %d, want 404", code)
	}

	// 校验：双字段、非法值、未采纳先验证、未知键。
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"adoption_state":"adopted","verification_state":"verified"}`); code != http.StatusBadRequest {
		t.Fatalf("both fields = %d", code)
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"adoption_state":"maybe"}`); code != http.StatusBadRequest {
		t.Fatalf("bad value = %d", code)
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"verification_state":"verified"}`); code != http.StatusConflict {
		t.Fatalf("verify-before-adopt = %d, want 409", code)
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"execute":true}`); code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d, want 400", code)
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "nope", `{"adoption_state":"adopted"}`); code != http.StatusNotFound {
		t.Fatalf("unknown key = %d, want 404", code)
	}

	// 正常状态转换：采纳 → 验证 → 撤销采纳（验证重置）。
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"adoption_state":"adopted"}`); code != http.StatusOK {
		t.Fatalf("adopt = %d", code)
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"verification_state":"verified"}`); code != http.StatusOK {
		t.Fatalf("verify = %d", code)
	}
	rec = retroRequest(s, ownerUser.ID, ownerUser.Role, http.MethodGet, "/api/runtime-retros/x",
		map[string]string{"id": reportID}, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail.Recommendations[0].AdoptionState != "adopted" || detail.Recommendations[0].VerificationState != "verified" {
		t.Fatalf("after verify = %+v", detail.Recommendations[0])
	}
	if code := patch(ownerUser.ID, ownerUser.Role, reportID, "tool_reliability", `{"adoption_state":"rejected"}`); code != http.StatusOK {
		t.Fatalf("unadopt = %d", code)
	}
	rec = retroRequest(s, ownerUser.ID, ownerUser.Role, http.MethodGet, "/api/runtime-retros/x",
		map[string]string{"id": reportID}, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail.Recommendations[0].AdoptionState != "rejected" || detail.Recommendations[0].VerificationState != "unverified" {
		t.Fatalf("after unadopt = %+v", detail.Recommendations[0])
	}
	// 快照内容未被标注改动。
	if len(detail.Evidence) != 1 || detail.Evidence[0].EventID != "41" || detail.EvidenceState != "available" {
		t.Fatalf("snapshot mutated: %+v", detail)
	}
}
