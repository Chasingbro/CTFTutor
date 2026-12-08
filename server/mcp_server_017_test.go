package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
)

func insertGrantDirect(t *testing.T, s *Server, ownerID int64, scopes []string) string {
	t.Helper()
	token := "ctfg_test_" + serverUniqueSuffix()
	sum := sha256.Sum256([]byte(token))
	if _, err := s.m.pg.CreateMCPGrant("g-"+serverUniqueSuffix(), hex.EncodeToString(sum[:]), ownerID, scopes, nil); err != nil {
		t.Fatalf("create grant: %v", err)
	}
	return token
}

func attachPlatformChallengeForTest(t *testing.T, s *Server, ownerID, taskID int64) {
	t.Helper()
	seedPlatformKey(t, s)
	accID, err := s.m.pg.CreatePlatformAccount("acc-"+serverUniqueSuffix(), "api_token", "v1:AAAA", "", "http://127.0.0.1:18080", 0, ownerID)
	if err != nil {
		t.Fatalf("create platform account: %v", err)
	}
	chID := "ch-" + serverUniqueSuffix()
	pc, err := s.m.pg.UpsertPlatformChallenge(
		"ctfd", accID, "practice", "g1",
		platform.Challenge{ID: chID},
		align.Result{Fields: map[string]align.Field{}, Status: "aligned", SuiteMode: "single", SubmissionType: "flag"},
		[]byte(`{"id":"`+chID+`","title":"mock chall"}`),
	)
	if err != nil {
		t.Fatalf("upsert platform challenge: %v", err)
	}
	if _, err := s.m.pg.Exec(`UPDATE platform_challenges SET local_task_id=$1 WHERE id=$2`, taskID, pc.ID); err != nil {
		t.Fatalf("bind platform challenge: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM platform_submissions WHERE platform_challenge_id=$1`, pc.ID)
		_, _ = s.m.pg.Exec(`DELETE FROM platform_challenges WHERE id=$1`, pc.ID)
		_, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, accID)
	})
}

func TestMCPGrantWriteTools_ScopeAuthzAndIntentOnly(t *testing.T) {
	s, _ := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "1")

	u1, err := s.m.pg.CreateUser(db.User{Username: "u1-" + serverUniqueSuffix(), DisplayName: "u1", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	u2, err := s.m.pg.CreateUser(db.User{Username: "u2-" + serverUniqueSuffix(), DisplayName: "u2", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}

	ownTask, err := s.m.CreateTaskWithOptions("own", "goal", db.TaskCreateOptions{Name: "own"})
	if err != nil {
		t.Fatal(err)
	}
	ownID := mustParseInt64(ownTask.ID)
	mode := "solve"
	card := db.ChallengeCard{Category: "web", HintBudget: 5}
	if err := s.m.pg.SetTaskChallengeMeta(ownID, &card, &mode, &u1.ID); err != nil {
		t.Fatal(err)
	}
	attachPlatformChallengeForTest(t, s, u1.ID, ownID)

	otherTask, err := s.m.CreateTaskWithOptions("other", "goal", db.TaskCreateOptions{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	otherID := mustParseInt64(otherTask.ID)
	if err := s.m.pg.SetTaskChallengeMeta(otherID, &card, &mode, &u2.ID); err != nil {
		t.Fatal(err)
	}
	attachPlatformChallengeForTest(t, s, u2.ID, otherID)

	// 1. scope 不足 → -32003
	readOnlyTok := insertGrantDirect(t, s, u1.ID, []string{"tasks:read"})
	_, out := mcpPost(t, s, readOnlyTok, "tools/call", map[string]any{
		"name":      "ctftutor_submit_flag",
		"arguments": map[string]any{"task_id": ownID, "flag": "flag{scope_check}"},
	})
	if out["error"] == nil || out["error"].(map[string]any)["code"] != float64(-32003) {
		t.Fatalf("submit_flag without scope want -32003, got %v", out)
	}
	_, out = mcpPost(t, s, readOnlyTok, "tools/call", map[string]any{
		"name":      "ctftutor_get_hint",
		"arguments": map[string]any{"task_id": ownID},
	})
	if out["error"] == nil || out["error"].(map[string]any)["code"] != float64(-32003) {
		t.Fatalf("get_hint without scope want -32003, got %v", out)
	}

	// 2. 越权访问他人任务 → 一律返回「任务不存在」
	fullTok := insertGrantDirect(t, s, u1.ID, []string{"flags:write", "hints:read"})
	for _, toolName := range []string{"ctftutor_submit_flag", "ctftutor_get_hint"} {
		args := map[string]any{"task_id": otherID}
		if toolName == "ctftutor_submit_flag" {
			args["flag"] = "flag{cross_tenant_secret}"
		}
		_, out = mcpPost(t, s, fullTok, "tools/call", map[string]any{"name": toolName, "arguments": args})
		res := out["result"].(map[string]any)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"] != true || text != "任务不存在" {
			t.Fatalf("%s cross-tenant want isError=true '任务不存在', got %v", toolName, res)
		}
	}

	// 3. 合法 submit_flag：只落 state=intent 候选，绝不返回 approved/correct 或回显明文 flag
	secretFlag := "flag{intent_only_never_echo_" + serverUniqueSuffix() + "}"
	_, out = mcpPost(t, s, fullTok, "tools/call", map[string]any{
		"name":      "ctftutor_submit_flag",
		"arguments": map[string]any{"task_id": ownID, "flag": secretFlag},
	})
	res := out["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("submit_flag failed: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(text, secretFlag) || strings.Contains(strings.ToLower(text), "approved") || strings.Contains(strings.ToLower(text), "correct") {
		t.Fatalf("submit_flag leaked flag or self-certified: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal submit_flag text: %v", err)
	}
	if payload["state"] != db.SubStateIntent || payload["intent_id"].(float64) <= 0 {
		t.Fatalf("want state=intent and positive intent_id, got %v", payload)
	}

	// 3b. 回归：当同 idempotency_key 已有 state='approved' 活跃记录时，重复调用也绝不返回 approved/correct
	intentID := int64(payload["intent_id"].(float64))
	if _, err := s.m.pg.Exec(`UPDATE platform_submissions SET state='approved' WHERE id=$1`, intentID); err != nil {
		t.Fatalf("set state=approved: %v", err)
	}
	_, out = mcpPost(t, s, fullTok, "tools/call", map[string]any{
		"name":      "ctftutor_submit_flag",
		"arguments": map[string]any{"task_id": ownID, "flag": secretFlag},
	})
	res = out["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("duplicate submit_flag on approved row failed: %v", res)
	}
	dupText := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(dupText, secretFlag) || strings.Contains(strings.ToLower(dupText), "approved") || strings.Contains(strings.ToLower(dupText), "correct") {
		t.Fatalf("duplicate submit_flag leaked approved/correct or flag: %s", dupText)
	}
	var dupPayload map[string]any
	if err := json.Unmarshal([]byte(dupText), &dupPayload); err != nil {
		t.Fatalf("unmarshal duplicate submit_flag: %v", err)
	}
	if dupPayload["state"] != db.SubStateIntent {
		t.Fatalf("duplicate submit_flag on approved row want state=intent, got %v", dupPayload)
	}

	// 4. 合法 get_hint：只读返回档位与已释放提示，不扣分不新建节点
	exp := s.m.pg.Exploration(ownTask.ExpID)
	if _, err := exp.AddNode(db.KindHint, map[string]any{"level": 1, "text": "先查 robots.txt"}, 0, "consumed", "coach", nil); err != nil {
		t.Fatal(err)
	}
	_, out = mcpPost(t, s, fullTok, "tools/call", map[string]any{
		"name":      "ctftutor_get_hint",
		"arguments": map[string]any{"task_id": ownID},
	})
	res = out["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("get_hint failed: %v", res)
	}
	hintText := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var hintResp struct {
		TaskID        int64            `json:"task_id"`
		Gate          map[string]any   `json:"gate"`
		ReleasedHints []map[string]any `json:"released_hints"`
	}
	if err := json.Unmarshal([]byte(hintText), &hintResp); err != nil {
		t.Fatalf("unmarshal get_hint: %v", err)
	}
	if hintResp.TaskID != ownID || len(hintResp.ReleasedHints) != 1 || hintResp.Gate["used"] != float64(1) {
		t.Fatalf("unexpected get_hint response: %+v", hintResp)
	}
}

func TestProposePlatformIntent_RedactsDuplicateAndFailedTranscripts(t *testing.T) {
	s, _ := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	u, err := s.m.pg.CreateUser(db.User{Username: "u-redact-" + serverUniqueSuffix(), DisplayName: "ur", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}

	task, err := s.m.CreateTaskWithOptions("redact task", "goal", db.TaskCreateOptions{Name: "redact task"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustParseInt64(task.ID)
	attachPlatformChallengeForTest(t, s, u.ID, taskID)

	txDir := filepath.Join(s.m.dir, "transcripts")
	if err := os.MkdirAll(txDir, 0o755); err != nil {
		t.Fatal(err)
	}
	txFile := filepath.Join(txDir, "exp"+strconv.FormatInt(task.ExpID, 10)+"-worker.jsonl")

	// 1. 首次提交
	dupFlag := "flag{dup_redact_" + serverUniqueSuffix() + "}"
	if err := os.WriteFile(txFile, []byte(`{"tool":"propose","flag":"`+dupFlag+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.proposePlatformIntent(task, dupFlag, "", "worker", u.ID); err != nil || !created {
		t.Fatalf("first propose: created=%v err=%v", created, err)
	}

	// 2. 二次重复提交：再次写入 transcript 后调用，created==false 仍必须脱敏
	if err := os.WriteFile(txFile, []byte(`{"tool":"propose_again","flag":"`+dupFlag+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.proposePlatformIntent(task, dupFlag, "", "worker", u.ID); err != nil || created {
		t.Fatalf("second propose: want created=false err=nil, got created=%v err=%v", created, err)
	}
	afterDup, err := os.ReadFile(txFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterDup), dupFlag) || !strings.Contains(string(afterDup), "<redacted>") {
		t.Fatalf("duplicate propose did not redact transcript: %s", string(afterDup))
	}

	// 3. 失败路径（非平台题）：即使返回 errNotPlatformTask，也必须脱敏
	plainTask, err := s.m.CreateTaskWithOptions("plain task", "goal", db.TaskCreateOptions{Name: "plain task"})
	if err != nil {
		t.Fatal(err)
	}
	failFlag := "flag{fail_redact_" + serverUniqueSuffix() + "}"
	plainTx := filepath.Join(txDir, "exp"+strconv.FormatInt(plainTask.ExpID, 10)+"-worker.jsonl")
	if err := os.WriteFile(plainTx, []byte(`{"tool":"propose_fail","flag":"`+failFlag+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.proposePlatformIntent(plainTask, failFlag, "", "worker", u.ID); err == nil {
		t.Fatal("expected errNotPlatformTask on plain task")
	}
	afterFail, err := os.ReadFile(plainTx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterFail), failFlag) || !strings.Contains(string(afterFail), "<redacted>") {
		t.Fatalf("failed propose did not redact transcript: %s", string(afterFail))
	}
}
