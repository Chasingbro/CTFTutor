package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// seedPlatformTask 直接建平台账本 + 本地 solve 任务（不启动引擎）。
func seedPlatformTask(t *testing.T, s *Server, ownerID int64) (int64, int64) {
	t.Helper()
	task, err := s.m.CreateTaskWithOptions("平台提交测试题", "拿到 flag", db.TaskCreateOptions{Name: "平台提交测试题"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustParseInt64(task.ID)
	mode := "solve"
	card := db.ChallengeCard{Category: "web", HintBudget: 5, VerifyMode: "manual"}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, &ownerID); err != nil {
		t.Fatal(err)
	}
	acctID, err := s.m.pg.CreatePlatformAccount("sub-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"c7","name":"题","category":"Web","difficulty":"easy","has_container":false,"flag_completion_mode":"all","sub_flags":[{"id":"sf1","index":1,"points":10,"is_solved":false,"earned_points":0}]}`)
	var pcID int64
	if err := s.m.pg.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256,suite_mode,submission_type,alignment_status,local_task_id)
		VALUES ($1,'g7','c7',$2,$3,'sha','all','flag','aligned',$4) RETURNING id`, acctID, "rk-"+serverUniqueSuffix(), raw, taskID).Scan(&pcID); err != nil {
		t.Fatal(err)
	}
	return taskID, pcID
}

func TestProposeIdempotencyMatrix(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	taskID, _ := seedPlatformTask(t, s, 1)
	path := fmt.Sprintf("/api/tasks/%d/platform/submit-intents", taskID)
	body := map[string]any{"value": "flag{propose_1}", "sub_flag_id": "sf1"}

	code, out := do("POST", path, body)
	if code != 200 || out["created"] != true || out["state"] != "intent" {
		t.Fatalf("first propose: %d %v", code, out)
	}
	intentID := int64(out["intent_id"].(float64))
	code, out = do("POST", path, body)
	if code != 200 || out["created"] != false || int64(out["intent_id"].(float64)) != intentID {
		t.Fatalf("idempotent propose: %d %v", code, out)
	}
	// 缺 sub_flag_id（all-suite）→ 400
	code, _ = do("POST", path, map[string]any{"value": "flag{propose_2}"})
	if code != 400 {
		t.Fatalf("missing sub_flag_id must 400, got %d", code)
	}
	// submitted → 409
	if _, err := s.m.pg.Exec(`UPDATE platform_submissions SET state='submitted' WHERE id=$1`, intentID); err != nil {
		t.Fatal(err)
	}
	code, _ = do("POST", path, body)
	if code != 409 {
		t.Fatalf("submitted duplicate must 409, got %d", code)
	}
	// rejected 后允许同 flag 新行
	if _, err := s.m.pg.Exec(`UPDATE platform_submissions SET state='rejected' WHERE id=$1`, intentID); err != nil {
		t.Fatal(err)
	}
	code, out = do("POST", path, body)
	if code != 200 || out["created"] != true || int64(out["intent_id"].(float64)) == intentID {
		t.Fatalf("rejected must allow new intent: %d %v", code, out)
	}
}

func TestTraineeProposeOwnTaskOnly(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	u, err := s.m.pg.CreateUser(db.User{Username: "trainee2-" + serverUniqueSuffix(), DisplayName: "t2", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	ownTask, _ := seedPlatformTask(t, s, u.ID)
	otherTask, _ := seedPlatformTask(t, s, 1)
	tok, err := signJWTFor(s.jwtKey, &db.User{ID: u.ID, Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	call := func(taskID int64) int {
		r := httptest.NewRequest("POST", fmt.Sprintf("/api/tasks/%d/platform/submit-intents", taskID),
			strings.NewReader(`{"value":"flag{trainee}","sub_flag_id":"sf1"}`))
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		return rec.Code
	}
	if code := call(ownTask); code != 200 {
		t.Fatalf("trainee own task propose: %d", code)
	}
	if code := call(otherTask); code != 404 {
		t.Fatalf("trainee other task propose must 404, got %d", code)
	}
	// 列表只含自己的行
	r := httptest.NewRequest("GET", fmt.Sprintf("/api/tasks/%d/platform/submissions", ownTask), nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Fatalf("list: %d", rec.Code)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Items) != 1 || out.Items[0]["requested_by"] != float64(u.ID) {
		t.Fatalf("trainee list wrong: %v", out.Items)
	}
	if strings.Contains(rec.Body.String(), "flag{trainee}") {
		t.Fatal("list must not leak plaintext flag")
	}
}

func TestTranscriptRedaction(t *testing.T) {
	s, _ := newCTFTestServer(t)
	dir := filepath.Join(s.m.dir, "transcripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	expID := int64(424242)
	path := filepath.Join(dir, fmt.Sprintf("exp%d-worker-i1.jsonl", expID))
	line := `{"type":"message","message":{"role":"assistant","content":[{"type":"tool_use","name":"propose_platform_submit","input":{"value":"flag{leak_me}"}}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.redactTranscriptValue(expID, "flag{leak_me}"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "flag{leak_me}") {
		t.Fatalf("flag still present: %s", data)
	}
	if !strings.Contains(string(data), "<redacted>") {
		t.Fatalf("expected <redacted>: %s", data)
	}
}

func TestProposeToolVisibility(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID, _ := seedPlatformTask(t, s, 1)
	task, ok := s.m.Task(fmt.Sprint(taskID))
	if !ok {
		t.Fatal("task missing from manager")
	}
	if !s.shouldProposePlatformTool(task) {
		t.Fatal("platform task must expose propose tool")
	}
	plain, err := s.m.CreateTaskWithOptions("普通题", "goal", db.TaskCreateOptions{Name: "普通题"})
	if err != nil {
		t.Fatal(err)
	}
	pt, ok := s.m.Task(plain.ID)
	if !ok || s.shouldProposePlatformTool(pt) {
		t.Fatal("non-platform task must not expose propose tool")
	}
}
