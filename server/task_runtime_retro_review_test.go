package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func insertRetroLedger(t *testing.T, pg *db.DB, taskID int64, evidenceID, ruleID string, count int, sourceEvent int64) {
	t.Helper()
	if _, err := pg.Exec(`
INSERT INTO task_runtime_audit
    (task_id, evidence_id, rule_version, rule_id, reason, count, coverage, source_event_id)
VALUES ($1,$2,$3,$4,$5,$6,'complete',$7)
ON CONFLICT (task_id, evidence_id) DO UPDATE SET
    count=EXCLUDED.count, source_event_id=EXCLUDED.source_event_id`,
		taskID, evidenceID, db.TaskAuditRuleVersion, ruleID, db.TaskAuditReasonToolError, count, sourceEvent); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeRetroStrictDecodeRejectsTrailing(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	s := newRetroServer(pg)
	taskID, _ := newRetroTestTask(t, pg, nil, "paused", true)

	trailing := []string{
		fmt.Sprintf(`{"task_ids":["%d"]}{"more":1}`, taskID),
		fmt.Sprintf(`{"task_ids":["%d"]} garbage`, taskID),
		fmt.Sprintf(`{"task_ids":["%d"]}`+"\n[]", taskID),
	}
	for _, body := range trailing {
		rec := retroRequest(s, 1, db.RoleTrainee, http.MethodPost, "/api/runtime-retros", nil, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("trailing batch body %q = %d, want 400", body, rec.Code)
		}
	}
	// PATCH 同样拒绝尾随内容与未知字段。
	rec := retroRequest(s, 1, db.RoleTrainee, http.MethodPatch,
		"/api/runtime-retros/1/recommendations/tool_reliability",
		map[string]string{"id": "1", "key": "tool_reliability"},
		`{"adoption_state":"adopted"} {"x":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing patch = %d, want 400", rec.Code)
	}
}

func TestRuntimeRetroDetailEventIDNullAndEvidenceID(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	owner, err := pg.CreateUser(db.User{Username: "retro-gap-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	s := newRetroServer(pg)

	taskID, _ := newRetroTestTask(t, pg, &owner.ID, "paused", true)
	insertRetroLedger(t, pg, taskID, "observation_gap", db.TaskAuditRuleObservationGap, 1, 0)

	rec := retroRequest(s, owner.ID, owner.Role, http.MethodPost, "/api/runtime-retros", nil,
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

	rec = retroRequest(s, owner.ID, owner.Role, http.MethodGet, "/api/runtime-retros/x",
		map[string]string{"id": reportID}, "")
	var detail struct {
		Evidence []struct {
			EventID    json.RawMessage `json:"event_id"`
			EvidenceID string          `json:"evidence_id"`
			Category   string          `json:"category"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Evidence) != 1 {
		t.Fatalf("evidence = %+v", detail.Evidence)
	}
	if string(detail.Evidence[0].EventID) != "null" {
		t.Fatalf("event_id = %s, want null", detail.Evidence[0].EventID)
	}
	if detail.Evidence[0].EvidenceID != "observation_gap" || detail.Evidence[0].Category != db.TaskAuditRuleObservationGap {
		t.Fatalf("evidence identity = %+v", detail.Evidence[0])
	}
}

func TestRuntimeRetroOwnershipTransferRoute(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	a, err := pg.CreateUser(db.User{Username: "retro-ta-" + serverUniqueSuffix(), DisplayName: "A", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	b, err := pg.CreateUser(db.User{Username: "retro-tb-" + serverUniqueSuffix(), DisplayName: "B", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, id := range []int64{a.ID, b.ID} {
			_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, id)
		}
	})
	s := newRetroServer(pg)

	taskID, _ := newRetroTestTask(t, pg, &a.ID, "paused", true)
	seedRetroAuditEntry(t, pg, taskID)
	rec := retroRequest(s, a.ID, a.Role, http.MethodPost, "/api/runtime-retros", nil,
		fmt.Sprintf(`{"task_ids":["%d"]}`, taskID))
	var created struct {
		Results []struct {
			Status   string `json:"status"`
			ReportID string `json:"report_id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rA := created.Results[0].ReportID
	if rA == "" {
		t.Fatalf("A create failed: %s", rec.Body.String())
	}

	if _, err := pg.Exec(`UPDATE tasks SET owner_id=$2 WHERE id=$1`, taskID, b.ID); err != nil {
		t.Fatal(err)
	}

	// A 失去读/写；B 也看不到 A 的报告。
	if rec := retroRequest(s, a.ID, a.Role, http.MethodGet, "/api/runtime-retros/x", map[string]string{"id": rA}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("A detail after transfer = %d, want 404", rec.Code)
	}
	if rec := retroRequest(s, b.ID, b.Role, http.MethodGet, "/api/runtime-retros/x", map[string]string{"id": rA}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("B detail of A report = %d, want 404", rec.Code)
	}
	var listA struct {
		Reports []any `json:"reports"`
	}
	rec = retroRequest(s, a.ID, a.Role, http.MethodGet, "/api/runtime-retros", nil, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &listA)
	if len(listA.Reports) != 0 {
		t.Fatalf("A list after transfer = %d, want 0", len(listA.Reports))
	}
	if rec := retroRequest(s, a.ID, a.Role, http.MethodPatch,
		"/api/runtime-retros/x/recommendations/tool_reliability",
		map[string]string{"id": rA, "key": "tool_reliability"}, `{"adoption_state":"adopted"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("A patch after transfer = %d, want 404", rec.Code)
	}

	// B 对同一快照得到自己的新报告，不复用 A 的 ID。
	rec = retroRequest(s, b.ID, b.Role, http.MethodPost, "/api/runtime-retros", nil,
		fmt.Sprintf(`{"task_ids":["%d"]}`, taskID))
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rB := created.Results[0].ReportID
	if rec.Code != http.StatusOK || created.Results[0].Status != "created" || rB == "" || rB == rA {
		t.Fatalf("B create = %d %+v", rec.Code, created.Results)
	}
	if rec := retroRequest(s, b.ID, b.Role, http.MethodGet, "/api/runtime-retros/x", map[string]string{"id": rB}, ""); rec.Code != http.StatusOK {
		t.Fatalf("B detail own report = %d", rec.Code)
	}
	if rec := retroRequest(s, b.ID, b.Role, http.MethodPatch,
		"/api/runtime-retros/x/recommendations/tool_reliability",
		map[string]string{"id": rB, "key": "tool_reliability"}, `{"adoption_state":"adopted"}`); rec.Code != http.StatusOK {
		t.Fatalf("B patch own report = %d", rec.Code)
	}
	if rec := retroRequest(s, a.ID, a.Role, http.MethodGet, "/api/runtime-retros/x", map[string]string{"id": rB}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("A detail of B report = %d, want 404", rec.Code)
	}
}

func TestRuntimeRetroBatchPersistenceFailureContinues(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	owner, err := pg.CreateUser(db.User{Username: "retro-fail-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	s := newRetroServer(pg)

	badTask, _ := newRetroTestTask(t, pg, &owner.ID, "paused", true)
	goodTask, _ := newRetroTestTask(t, pg, &owner.ID, "paused", true)
	seedRetroAuditEntry(t, pg, badTask)
	seedRetroAuditEntry(t, pg, goodTask)

	// 合成持久化失败：只对 badTask 的报告插入抛错，验证批处理逐项事务继续。
	suffix := strings.ReplaceAll(serverUniqueSuffix(), "-", "")
	fn := "retro_fail_fn_" + suffix
	trg := "retro_fail_trg_" + suffix
	if _, err := pg.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
  IF NEW.task_id = %d THEN RAISE EXCEPTION 'synthetic persistence failure'; END IF;
  RETURN NEW;
END $fn$`, fn, badTask)); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(fmt.Sprintf(
		`CREATE TRIGGER %s BEFORE INSERT ON task_runtime_retro_reports FOR EACH ROW EXECUTE FUNCTION %s()`, trg, fn)); err != nil {
		_, _ = pg.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON task_runtime_retro_reports`, trg))
		_, _ = pg.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
	})

	body := fmt.Sprintf(`{"task_ids":["%d","%d"]}`, badTask, goodTask)
	rec := retroRequest(s, owner.ID, owner.Role, http.MethodPost, "/api/runtime-retros", nil, body)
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
	if len(resp.Results) != 2 {
		t.Fatalf("results = %+v", resp.Results)
	}
	if resp.Results[0].Status != "failed" || resp.Results[0].ReportID != "" {
		t.Fatalf("bad item = %+v, want failed", resp.Results[0])
	}
	if resp.Results[1].Status != "created" || resp.Results[1].ReportID == "" {
		t.Fatalf("good item = %+v, want created", resp.Results[1])
	}
	var badCount, goodCount int
	if err := pg.QueryRow(`SELECT count(*) FROM task_runtime_retro_reports WHERE task_id=$1`, badTask).Scan(&badCount); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`SELECT count(*) FROM task_runtime_retro_reports WHERE task_id=$1`, goodTask).Scan(&goodCount); err != nil {
		t.Fatal(err)
	}
	if badCount != 0 || goodCount != 1 {
		t.Fatalf("report counts bad=%d good=%d, want 0/1", badCount, goodCount)
	}
}
