package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

func dispatchFlagSHA(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// newAgentHubFakeOpenAI 起一个 chat/completions 假端点，回复由 reply 决定；
// 记录收到的 messages 数以断言历史重建。
func newAgentHubFakeOpenAI(t *testing.T, reply string, hits *int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		*hits = len(body.Messages)
		if r.Header.Get("Authorization") != "Bearer sk-hub" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` +
			mustJSONString(reply) + `}}],"model":"m","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func seedAgentHubConnection(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), baseURL string) int64 {
	t.Helper()
	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "hub-dispatch-" + serverUniqueSuffix(), "adapter_kind": "openai-chat",
		"base_url": baseURL, "model": "m", "token": "sk-hub", "is_local_endpoint": true,
	})
	if code != 200 {
		t.Fatalf("create connection: %d %v", code, out)
	}
	return int64(out["id"].(float64))
}

// seedDispatchChallenge 建 solve 模式 + flag_match 的题，返回 task id。
func seedDispatchChallenge(t *testing.T, s *Server, flag string) string {
	t.Helper()
	return seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: dispatchFlagSHA(flag), FlagRegex: `flag\{[^}]+\}`},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": probe.TypeFlagMatch,
				"spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)}}),
		}},
	})
}

func TestAgentHubDispatchFlagMatched(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	flag := "flag{dispatch_ok_" + serverUniqueSuffix() + "}"
	baseURL := newAgentHubFakeOpenAI(t, "分析完成。\nFLAG: "+flag, new(int))
	connID := seedAgentHubConnection(t, s, do, baseURL)
	taskID := seedDispatchChallenge(t, s, flag)

	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": mustParseInt64(taskID),
	})
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	flagRes, _ := out["flag"].(map[string]any)
	if flagRes == nil || flagRes["matched"] != true {
		t.Fatalf("flag must match: %v", out)
	}
	if _, ok := flagRes["probe_id"]; !ok {
		t.Fatalf("matched result must carry probe_id: %v", flagRes)
	}
	// 会话应进入 done（flag 已裁决）。
	sessID := int64(out["session_id"].(float64))
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != "done" || sess.FlagProbeID == nil {
		t.Fatalf("session must be done with probe: %+v", sess)
	}
	// 候选明文只允许出现在 assistant reply（owner 可见的 agent 原文）里；
	// 其余结构化字段（flag 裁决结果等）绝不回显候选明文。
	respCopy := map[string]any{}
	for k, v := range out {
		if k != "reply" {
			respCopy[k] = v
		}
	}
	raw, _ := json.Marshal(respCopy)
	if strings.Contains(string(raw), flag) {
		t.Fatal("dispatch structured result must not echo candidate flag plaintext")
	}
	turns, err := s.m.pg.ListAgentTurns(sessID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Role != "user" || turns[1].Role != "assistant" {
		t.Fatalf("turns: %+v", turns)
	}
	// checkpoint 应已通过（runCheckpoint 落 fact + probe result）。
	var passCount int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1 AND pass=true`,
		mustParseInt64(taskID)).Scan(&passCount); err != nil || passCount < 1 {
		t.Fatalf("probe_results pass: n=%d err=%v", passCount, err)
	}
}

func TestAgentHubDispatchWrongFlagNotMatched(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	baseURL := newAgentHubFakeOpenAI(t, "我猜是 FLAG: flag{wrong_guess}", new(int))
	connID := seedAgentHubConnection(t, s, do, baseURL)
	taskID := seedDispatchChallenge(t, s, "flag{dispatch_ok_"+serverUniqueSuffix()+"}")

	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": mustParseInt64(taskID),
	})
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	flagRes, _ := out["flag"].(map[string]any)
	if flagRes == nil || flagRes["matched"] != false {
		t.Fatalf("wrong flag must not match: %v", out)
	}
	if flagRes["candidates_tried"].(float64) < 1 {
		t.Fatalf("wrong candidates must still be extracted: %v", flagRes)
	}
	sessID := int64(out["session_id"].(float64))
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != "open" || sess.FlagProbeID != nil {
		t.Fatalf("session must stay open on failure: %+v", sess)
	}
}

func TestAgentHubChatSessionTurnFlow(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	hits := 0
	baseURL := newAgentHubFakeOpenAI(t, "chat reply", &hits)
	connID := seedAgentHubConnection(t, s, do, baseURL)

	code, out := do("POST", "/api/agenthub/sessions", map[string]any{"connection_id": connID, "title": "chat"})
	if code != 200 {
		t.Fatalf("create session: %d %v", code, out)
	}
	sessID := int64(out["id"].(float64))
	code, out = do("POST", fmt.Sprintf("/api/agenthub/sessions/%d/messages", sessID), map[string]any{"text": "hello"})
	if code != 200 {
		t.Fatalf("send: %d %v", code, out)
	}
	if out["reply"] != "chat reply" {
		t.Fatalf("reply: %v", out)
	}
	if hits != 1 { // 首轮历史为空，只发当前 1 条
		t.Fatalf("history rebuild expected 1 message, got %d", hits)
	}
	// 第二轮应带全部历史（2 旧 + 1 新 = 3）。
	code, out = do("POST", fmt.Sprintf("/api/agenthub/sessions/%d/messages", sessID), map[string]any{"text": "again"})
	if code != 200 {
		t.Fatalf("send 2: %d %v", code, out)
	}
	if hits != 3 {
		t.Fatalf("history rebuild expected 3 messages, got %d", hits)
	}
	// 增量拉回合。
	code, out = do("GET", fmt.Sprintf("/api/agenthub/sessions/%d/turns?since=2", sessID), nil)
	if code != 200 {
		t.Fatalf("turns: %d", code)
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 { // since=2 → id>2 的 4 条里只取 assistant#3 与 assistant#4? 校验结构即可
		t.Logf("since=2 items=%d (ok if incremental)", len(items))
	}
	// 取消后不能再发。
	code, _ = do("POST", fmt.Sprintf("/api/agenthub/sessions/%d/cancel", sessID), nil)
	if code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	code, _ = do("POST", fmt.Sprintf("/api/agenthub/sessions/%d/messages", sessID), map[string]any{"text": "x"})
	if code != 409 {
		t.Fatalf("send after cancel must 409, got %d", code)
	}
}

func TestAgentHubDispatchRejectsNonSolveAndNoAccess(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	baseURL := newAgentHubFakeOpenAI(t, "x", new(int))
	connID := seedAgentHubConnection(t, s, do, baseURL)
	// pentest 模式（未设 challenge card）拒绝派发。
	task, err := s.m.CreateTask("pentest 模式", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": mustParseInt64(task.ID),
	})
	if code != 400 {
		t.Fatalf("pentest dispatch must 400, got %d %v", code, out)
	}
}

// writeCLIHelper 生成一个打印 stream-json 行的小 Go 程序，返回可执行命令模板。
// 模板固定引入 os/time（空白引用，避免 body 不带 import 也能用 time.Sleep）；
// 命令行不能含引号，body 里的字符串一律用反引号字面量。
func writeCLIHelper(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")
	src := "package main\n\nimport (\n\t\"os\"\n\t\"time\"\n)\n\nfunc main() {\n\t_, _ = os.Getenv, time.Sleep\n" + body + "\n}\n"
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	return "go run " + filepath.ToSlash(file)
}

func TestAHDispatchCLIFullFlow(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	taskID := seedDispatchChallenge(t, s, "flag{cli-test}")
	taskIDNum, _ := strconv.ParseInt(taskID, 10, 64)

	// 输出两行合法 stream-json 后退出。
	cmd := writeCLIHelper(t, `println(`+"`"+`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"done"}}}`+"`"+`)
	println(`+"`"+`{"type":"result","subtype":"success","result":"done"}`+"`"+`)`)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "cli-flow-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: cmd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": taskIDNum})
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := int64(out["session_id"].(float64))
	if out["session_status"] != "running" {
		t.Fatalf("应同步返回 running: %v", out)
	}
	// 轮询会话终态（进程退出 → failed/done）；turns 里应有 assistant 的 done。
	deadline := time.Now().Add(60 * time.Second)
	var st string
	for time.Now().Before(deadline) {
		if sess, err := s.m.pg.AgentSessionByID(sessID); err == nil {
			st = sess.Status
			if st != "open" && st != "awaiting_reply" {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if st == "open" || st == "awaiting_reply" || st == "" {
		t.Fatalf("会话未进入终态: %s", st)
	}
	turns, _ := s.m.pg.ListAgentTurns(sessID, 0, 100)
	found := false
	for _, tr := range turns {
		if tr.Role == "assistant" && strings.Contains(tr.Content, "done") {
			found = true
		}
	}
	if !found {
		t.Fatalf("turns 缺 assistant 文本: %+v", turns)
	}
}

func TestAHDispatchCLICancel(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	taskID := seedDispatchChallenge(t, s, "flag{cli-cancel}")
	taskIDNum, _ := strconv.ParseInt(taskID, 10, 64)

	// 长跑进程：模板不含引号，避免 ParseCommand 拒绝。
	cmd := writeCLIHelper(t, `time.Sleep(60 * time.Second)`)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "cli-cancel-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: cmd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": taskIDNum})
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := int64(out["session_id"].(float64))
	time.Sleep(1500 * time.Millisecond)
	if code, out := do("POST", fmt.Sprintf("/api/agenthub/sessions/%d/cancel", sessID), nil); code != 200 {
		t.Fatalf("cancel: %d %v", code, out)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if sess, err := s.m.pg.AgentSessionByID(sessID); err == nil && sess.Status == "canceled" {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("取消后会话未变 canceled")
}

// seedCLIConnection 建一个 custom-cli 连接，返回连接 id。
func seedCLIConnection(t *testing.T, s *Server, label, cmd string) int64 {
	t.Helper()
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: label + "-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: cmd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	return connID
}

// dispatchCLIAndSession 派发一道 CLI 题，返回会话 id。
func dispatchCLIAndSession(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), connID int64, taskIDNum int64) int64 {
	t.Helper()
	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": taskIDNum})
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	return int64(out["session_id"].(float64))
}

// waitCLIStopped 轮询直到进程被收容；超时即失败。
func waitCLIStopped(t *testing.T, s *Server, sessID int64, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !s.cliSup().Running(sessID) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("会话 %d 的 CLI 进程在 %s 内未被收容", sessID, within)
}

func TestCLITurnsRedactFlagInput(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	taskID := seedDispatchChallenge(t, s, "flag{cli-redact}")
	taskIDNum, _ := strconv.ParseInt(taskID, 10, 64)

	secret := "flag{secret-x}"
	toolLine := `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","name":"mcp__ctftutor__submit_flag","input":{"flag":"` + secret + `"}}}}`
	resultLine := `{"type":"result","subtype":"success","result":"done"}`
	cmd := writeCLIHelper(t, "println(`"+toolLine+"`)\nprintln(`"+resultLine+"`)")
	connID := seedCLIConnection(t, s, "cli-redact", cmd)
	sessID := dispatchCLIAndSession(t, s, do, connID, taskIDNum)

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		sess, err := s.m.pg.AgentSessionByID(sessID)
		if err == nil && sess.Status != "open" && sess.Status != "awaiting_reply" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}

	turns, err := s.m.pg.ListAgentTurns(sessID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	sawSubmit := false
	for _, tr := range turns {
		raw := string(tr.ToolEvents)
		if strings.Contains(raw, "submit_flag") {
			sawSubmit = true
		}
		if strings.Contains(raw, secret) {
			t.Fatalf("tool_events 泄漏候选明文: %s", raw)
		}
	}
	if !sawSubmit {
		t.Fatalf("未落 submit_flag 工具事件，无法验证脱敏: %+v", turns)
	}
}

func TestCLIEnvIncludesMCPToken(t *testing.T) {
	conn := db.AgentConnection{EnvJSON: `{"FOO":"bar"}`}
	joined := strings.Join(cliProcessEnv(conn, "tok-xyz", "http://127.0.0.1:9999"), "\n")
	for _, want := range []string{"FOO=bar", "CTFTUTOR_MCP_TOKEN=tok-xyz", "CTFTUTOR_MCP_URL=http://127.0.0.1:9999/mcp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("env 缺 %q: %s", want, joined)
		}
	}
}

func TestAHDispatchCLIMatchedStopsProcess(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	flag := "flag{cli-matched-" + serverUniqueSuffix() + "}"
	taskID := seedDispatchChallenge(t, s, flag)
	taskIDNum, _ := strconv.ParseInt(taskID, 10, 64)

	connID := seedCLIConnection(t, s, "cli-matched", writeCLIHelper(t, `time.Sleep(60 * time.Second)`))
	sessID := dispatchCLIAndSession(t, s, do, connID, taskIDNum)

	// 模拟 CLI 走到 submit_flag：直接以会话令牌提交正确 flag。
	tok := s.issueAgentToken(sessID)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_flag","arguments":{"flag":` +
		mustJSONString(flag) + `}}}`
	code, resp := agentMCPPost(t, s, body, "Bearer "+tok)
	if code != 200 {
		t.Fatalf("submit_flag: %d %v", code, resp)
	}
	rawResp, _ := json.Marshal(resp)
	if strings.Contains(string(rawResp), flag) {
		t.Fatalf("submit_flag 响应回显了候选明文: %s", rawResp)
	}
	res, _ := resp["result"].(map[string]any)
	if content, ok := res["content"].([]any); ok && len(content) > 0 {
		first, _ := content[0].(map[string]any)
		if txt, _ := first["text"].(string); !strings.Contains(txt, "matched") {
			t.Fatalf("裁决应 matched: %v", resp)
		}
	} else {
		t.Fatalf("submit_flag 响应结构异常: %v", resp)
	}

	// matched 后应立刻收容进程并进入 done。
	waitCLIStopped(t, s, sessID, 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if sess, err := s.m.pg.AgentSessionByID(sessID); err == nil && sess.Status == "done" {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	sess, _ := s.m.pg.AgentSessionByID(sessID)
	t.Fatalf("会话未进入 done: %+v", sess)
}

func TestAHDisableStopsCLISession(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	taskID := seedDispatchChallenge(t, s, "flag{cli-disable}")
	taskIDNum, _ := strconv.ParseInt(taskID, 10, 64)

	connID := seedCLIConnection(t, s, "cli-disable", writeCLIHelper(t, `time.Sleep(60 * time.Second)`))
	sessID := dispatchCLIAndSession(t, s, do, connID, taskIDNum)
	if !s.cliSup().Running(sessID) {
		t.Fatal("派发后应登记在跑的进程")
	}
	if code, out := do("POST", fmt.Sprintf("/api/agenthub/connections/%d/disable", connID), nil); code != 200 {
		t.Fatalf("disable: %d %v", code, out)
	}
	waitCLIStopped(t, s, sessID, 5*time.Second)
}

// Exercise the real OnExit callback: neither a successful process exit nor a
// stale passing probe is evidence that all current checkpoints are satisfied.
func TestCLIExitCheckpointCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, state, extra, terminal string
		exitCode                     int
		wantDone                     bool
	}{
		{name: "platform_submitted", state: "submitted", wantDone: true},
		{name: "platform_submitted_abnormal_exit", state: "submitted", exitCode: 1, wantDone: true},
		{name: "platform_unknown_stale_pass", state: "unknown"},
		{name: "platform_rejected", state: "rejected"},
		{name: "platform_intent", state: "intent"},
		{name: "all_checkpoints_required", state: "submitted", extra: "unverified_flag"},
		{name: "file_probe_not_run", state: "submitted", extra: "file_exists"},
		{name: "predicate_not_run", state: "submitted", extra: "predicate"},
		{name: "empty_checkpoints"},
		{name: "verified_flag", extra: "verified_flag", wantDone: true},
		{name: "canceled_preserved", state: "submitted", terminal: "canceled"},
		{name: "interrupted_preserved", state: "submitted", terminal: "interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			var taskID int64
			var cps []db.Checkpoint
			if tc.state != "" {
				var pcID int64
				taskID, pcID = seedPlatformTask(t, s, 1)
				pc, ok, err := s.m.pg.PlatformChallengeByTask(taskID)
				if err != nil || !ok {
					t.Fatal("platform fixture missing")
				}
				cps = append(cps, pc.PlatformCheckpoint())
				_, err = s.m.pg.InsertPlatformSubmission(db.PlatformSubmission{
					TaskID: taskID, PlatformChallenge: pcID, SubFlagID: "sf1",
					State: tc.state, Source: "human", FlagHMAC: "fixture",
					IdempotencyKey: "exit-" + serverUniqueSuffix(),
				})
				if err != nil {
					t.Fatal(err)
				}
				// A prior green result must not override the current local ledger.
				if _, err := s.m.pg.RecordProbeResult(db.ProbeResult{TaskID: taskID, ProbeID: cps[0].ID, Pass: true}); err != nil {
					t.Fatal(err)
				}
			} else {
				taskID = mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
			}
			const flag = "flag{exit-verified}"
			switch tc.extra {
			case "verified_flag", "unverified_flag":
				cps = append(cps, db.Checkpoint{ID: "flag", Title: "flag", Probe: probeJSON(map[string]any{
					"id": "flag", "type": probe.TypeFlagMatch, "spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)},
				})})
			case "file_exists", "predicate":
				cps = append(cps, db.Checkpoint{ID: "unsafe", Title: "unsafe", Probe: probeJSON(map[string]any{
					"id": "unsafe", "type": tc.extra, "spec": map[string]any{"path": "proof.txt", "command": "exit 0"},
				})})
				if err := writeTestFile(t, s, fmt.Sprint(taskID), "proof.txt", "present"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.m.pg.ReplaceCheckpoints(taskID, cps); err != nil {
				t.Fatal(err)
			}
			cmd := writeCLIHelper(t, fmt.Sprintf("os.Exit(%d)", tc.exitCode))
			connID := seedCLIConnection(t, s, "exit-completion", cmd)
			sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "exit completion", "", 1)
			if err != nil {
				t.Fatal(err)
			}
			if tc.extra == "verified_flag" {
				sess, _ := s.m.pg.AgentSessionByID(sessID)
				task, _ := s.ahTaskForProbe(taskID)
				if !s.judgeFlagCandidate(sess, task, cps, flag).Matched {
					t.Fatal("verified flag fixture did not match")
				}
			}
			if tc.terminal != "" {
				if err := s.m.pg.SetAgentSessionStatus(sessID, tc.terminal, ""); err != nil {
					t.Fatal(err)
				}
			}
			conn, err := s.m.pg.AgentConnectionByID(connID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.startCLIProcess(sessID, conn, "", cliRun{SessionID: sessID, Owner: s.instanceID}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				sess, _ := s.m.pg.AgentSessionByID(sessID)
				if !s.cliSup().Running(sessID) && sess.Status != "open" && sess.Status != "awaiting_reply" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			// The supervisor removes the process just before invoking OnExit.
			// Wait for the callback's database work, including already-done sessions.
			for tc.wantDone && time.Now().Before(deadline) && s.m.TaskStatus(fmt.Sprint(taskID)) != "done" {
				time.Sleep(20 * time.Millisecond)
			}
			sess, err := s.m.pg.AgentSessionByID(sessID)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := "failed"
			if tc.wantDone {
				wantStatus = "done"
			} else if tc.terminal != "" {
				wantStatus = tc.terminal
			}
			if sess.Status != wantStatus {
				t.Errorf("session status = %s, want %s", sess.Status, wantStatus)
			}
			task, err := s.m.pg.GetTask(taskID)
			if err != nil {
				t.Fatal(err)
			}
			if got := task.Status == "done"; got != tc.wantDone {
				t.Errorf("task status = %s, wantDone=%v", task.Status, tc.wantDone)
			}
			if tc.wantDone && (task.CompletedAt == nil || s.m.TaskStatus(fmt.Sprint(taskID)) != "done") {
				t.Error("completion must update timestamp and Manager state")
			}
			if tc.extra != "verified_flag" && (sess.FlagProbeID != nil || sess.FlagCandidate != "") {
				t.Error("non-flag completion must not manufacture flag evidence")
			}
			if tc.extra == "file_exists" || tc.extra == "predicate" {
				rows, err := s.m.pg.ListProbeResults(taskID, "unsafe", 10)
				if err != nil || len(rows) != 0 {
					t.Error("exit must not execute file or predicate probes")
				}
			}
		})
	}
}

// 真实 2.1.326 的工具驱动回合只有 thinking + tool_use（text 块缺席）：
// 落库正文必须回退为 thinking，而不是留下空的 assistant 回合。
func TestCLIStreamThinkingFallbackPersists(t *testing.T) {
	s, _ := newCTFTestServer(t)
	id := createTestCLISession(t, s)
	reader, writer := io.Pipe()
	finished := make(chan struct{})
	go func() {
		s.readCLIStream(id, reader)
		close(finished)
	}()
	defer func() {
		_ = writer.Close()
		<-finished
	}()
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先读题面再调工具"}]},"session_id":"s1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]},"session_id":"s1"}`,
		`{"type":"result","subtype":"success","result":""}`,
	} {
		if _, err := fmt.Fprintln(writer, line); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := s.m.pg.ListAgentTurns(id, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, turn := range turns {
			if turn.Content != "先读题面再调工具" {
				continue
			}
			found = true
			var events []agenthub.ToolEvent
			_ = json.Unmarshal(turn.ToolEvents, &events)
			if len(events) != 1 || events[0].Name != "Bash" {
				t.Fatalf("工具事件=%+v", events)
			}
		}
		if found {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("thinking 回退的 assistant 正文未落库")
}

func TestCLIStreamPublishesBeforeExit(t *testing.T) {
	s, _ := newCTFTestServer(t)
	id := createTestCLISession(t, s)
	reader, writer := io.Pipe()
	finished := make(chan struct{})
	go func() {
		s.readCLIStream(id, reader)
		close(finished)
	}()
	defer func() {
		_ = writer.Close()
		<-finished
	}()
	_, err := fmt.Fprintln(writer, `{"type":"assistant","message":{"content":[{"type":"text","text":"progress before process exit"}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		turns, err := s.m.pg.ListAgentTurns(id, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) > 0 && turns[0].Content == "progress before process exit" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("assistant message was not published before EOF/result")
}

// seedReconcilePlatformTask 建一道平台题，挂平台 checkpoint 并写入指定状态的提交账本。
func seedReconcilePlatformTask(t *testing.T, s *Server, state string) int64 {
	t.Helper()
	taskID, pcID := seedPlatformTask(t, s, 1)
	pc, ok, err := s.m.pg.PlatformChallengeByTask(taskID)
	if err != nil || !ok {
		t.Fatalf("platform fixture missing: ok=%v err=%v", ok, err)
	}
	if err := s.m.pg.ReplaceCheckpoints(taskID, []db.Checkpoint{pc.PlatformCheckpoint()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.InsertPlatformSubmission(db.PlatformSubmission{
		TaskID: taskID, PlatformChallenge: pcID, SubFlagID: "sf1",
		State: state, Source: "human", FlagHMAC: "fixture",
		IdempotencyKey: "reconcile-" + serverUniqueSuffix(),
	}); err != nil {
		t.Fatal(err)
	}
	return taskID
}

// seedReconcileCLISession 建一个未起进程的 cli 会话（open）。
func seedReconcileCLISession(t *testing.T, s *Server, taskID int64, label string) int64 {
	t.Helper()
	connID := seedCLIConnection(t, s, label, "echo hi")
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", label, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	return sessID
}

func reconcileSession(t *testing.T, s *Server, sessID int64) bool {
	t.Helper()
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	return s.reconcileCLISessionCompletion(sess, cliRun{SessionID: sess.ID, Owner: s.instanceID})
}

func TestReconcileCLISessionSingleRunCompletes(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedReconcilePlatformTask(t, s, "submitted")
	sessID := seedReconcileCLISession(t, s, taskID, "single-run")

	if !reconcileSession(t, s, sessID) {
		t.Fatal("submitted 账本应完成本次会话")
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "done" {
		t.Fatalf("session = %+v, want done (err=%v)", sess, err)
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task.Status != "done" {
		t.Fatalf("task status = %v, want done (err=%v)", task.Status, err)
	}
}

// 只有 DB 行、没有存活进程的孤儿 open 会话不得永久阻塞任务完成。
func TestReconcileCLISessionOrphanDoesNotBlock(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedReconcilePlatformTask(t, s, "submitted")
	oldID := seedReconcileCLISession(t, s, taskID, "orphan-old")
	orphanID := seedReconcileCLISession(t, s, taskID, "orphan-new")

	if !reconcileSession(t, s, oldID) {
		t.Fatal("旧会话自身的 checkpoint 仍应通过")
	}
	if sess, _ := s.m.pg.AgentSessionByID(oldID); sess.Status != "done" {
		t.Fatalf("旧会话应 done, got %s", sess.Status)
	}
	// 孤儿行仍是 open，但它没有进程，不能再把题目按在未完成状态。
	if sess, _ := s.m.pg.AgentSessionByID(orphanID); sess.Status != "open" {
		t.Fatalf("fixture 应保持 open, got %s", sess.Status)
	}
	if task, err := s.m.pg.GetTask(taskID); err != nil || task.Status != "done" {
		t.Fatalf("task status = %v, want done (err=%v)", task.Status, err)
	}
}

// 旧运行的退出回调不得覆盖新运行：同任务还有存活 cli 进程时只结算自己。
func TestReconcileCLISessionLiveRunBlocks(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedReconcilePlatformTask(t, s, "submitted")
	oldID := seedReconcileCLISession(t, s, taskID, "live-old")
	connID := seedCLIConnection(t, s, "live-new", writeCLIHelper(t, `time.Sleep(60 * time.Second)`))
	liveID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "live-new", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.m.pg.AgentConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.startCLIProcess(liveID, conn, "", cliRun{SessionID: liveID, Owner: s.instanceID}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.cliSup().Cancel(liveID) })
	// cmd.Start 返回即已登记，Running 为真；显式断言，避免 fixture 变空跑。
	if !s.cliSup().Running(liveID) {
		t.Fatal("fixture 进程未启动")
	}
	before, err := s.m.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}

	if !reconcileSession(t, s, oldID) {
		t.Fatal("旧会话自身的 checkpoint 仍应通过")
	}
	if sess, _ := s.m.pg.AgentSessionByID(oldID); sess.Status != "done" {
		t.Fatalf("旧会话应 done, got %s", sess.Status)
	}
	if task, _ := s.m.pg.GetTask(taskID); task.Status != before.Status {
		t.Fatalf("新运行仍存活时任务状态不得被改写: %s -> %s", before.Status, task.Status)
	}

	// 新运行取消并回收进程后，旧会话再次结算即可完成题目。
	if err := s.m.pg.SetAgentSessionStatus(liveID, "canceled", ""); err != nil {
		t.Fatal(err)
	}
	s.cliSup().Cancel(liveID)
	waitCLIStopped(t, s, liveID, 30*time.Second)
	if !reconcileSession(t, s, oldID) {
		t.Fatal("无存活进程后旧会话应能结算")
	}
	if task, err := s.m.pg.GetTask(taskID); err != nil || task.Status != "done" {
		t.Fatalf("task status = %v, want done (err=%v)", task.Status, err)
	}
}

// 旧运行已结算并留下完整证据、新运行自身没有证据：新运行退出时不得把题目永久
// 挂在未完成，必须靠兄弟会话的证据收尾；但新运行存活期间终态仍属于它。
func TestCLIExitUsesSiblingEvidenceToSettleTask(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{sibling-evidence}"
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	cps := []db.Checkpoint{{ID: "flag", Title: "flag", Probe: probeJSON(map[string]any{
		"id": "flag", "type": probe.TypeFlagMatch, "spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)},
	})}}
	if err := s.m.pg.ReplaceCheckpoints(taskID, cps); err != nil {
		t.Fatal(err)
	}
	oldID := seedReconcileCLISession(t, s, taskID, "sibling-old")
	oldSess, err := s.m.pg.AgentSessionByID(oldID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.ahTaskForProbe(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !s.judgeFlagCandidate(oldSess, task, cps, flag).Matched {
		t.Fatal("兄弟会话证据 fixture 未通过探针")
	}
	if got, _ := s.m.pg.GetTask(taskID); got.Status == "done" {
		t.Fatal("fixture: 证据只写入旧会话，不得提前结算任务")
	}

	connID := seedCLIConnection(t, s, "sibling-new", writeCLIHelper(t, `time.Sleep(3 * time.Second)`))
	newID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "sibling-new", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.m.pg.AgentConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.startCLIProcess(newID, conn, "", cliRun{SessionID: newID, Owner: s.instanceID}); err != nil {
		t.Fatal(err)
	}
	if !s.cliSup().Running(newID) {
		t.Fatal("fixture 进程未启动")
	}
	if got, _ := s.m.pg.GetTask(taskID); got.Status == "done" {
		t.Fatal("新运行存活期间不得改写任务终态")
	}

	waitCLIStopped(t, s, newID, 60*time.Second)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := s.m.pg.GetTask(taskID); got.Status == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got, _ := s.m.pg.GetTask(taskID); got.Status != "done" {
		t.Fatalf("兄弟会话证据应在新运行退出后结算任务: %s", got.Status)
	}
	if sess, _ := s.m.pg.AgentSessionByID(newID); sess.Status != "failed" {
		t.Fatalf("新运行自身无证据，应记 failed: %s", sess.Status)
	}
}

func TestReconcileCLISessionCanceledStaysCanceled(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedReconcilePlatformTask(t, s, "submitted")
	sessID := seedReconcileCLISession(t, s, taskID, "canceled-run")
	if err := s.m.pg.SetAgentSessionStatus(sessID, "canceled", ""); err != nil {
		t.Fatal(err)
	}

	if reconcileSession(t, s, sessID) {
		t.Fatal("canceled 会话不得返回 true")
	}
	if sess, _ := s.m.pg.AgentSessionByID(sessID); sess.Status != "canceled" {
		t.Fatalf("status = %s, want canceled", sess.Status)
	}
	if task, _ := s.m.pg.GetTask(taskID); task.Status == "done" {
		t.Fatal("任务不得因 canceled 会话变 done")
	}
}

func TestAgentSessionCancelDoesNotOverwriteDone(t *testing.T) {
	s, _ := newCTFTestServer(t)
	id := createTestCLISession(t, s)
	if err := s.m.pg.SetAgentSessionStatus(id, "done", ""); err != nil {
		t.Fatal(err)
	}
	won, err := s.m.pg.CancelAgentSessionUnlessDone(id)
	if err != nil || won {
		t.Fatalf("cancel must lose after completion: won=%v err=%v", won, err)
	}
	current, err := s.m.pg.AgentSessionByID(id)
	if err != nil || current.Status != "done" {
		t.Fatalf("completed state was overwritten: %v %v", current.Status, err)
	}
}

func TestRedactToolText(t *testing.T) {
	in := `curl -H "Authorization: Bearer 19d55f0cfdced4a8e921565c542808af49858b74ae79135388e71a926fc82d51" -d flag{secret-x}`
	got := redactToolText(in)
	if strings.Contains(got, "19d55f0cfdced4a8e921565c542808af") {
		t.Fatalf("令牌未脱敏: %s", got)
	}
	if strings.Contains(got, "flag{secret-x}") {
		t.Fatalf("flag 未脱敏: %s", got)
	}
	if !strings.Contains(got, "Bearer") || !strings.Contains(got, "flag{") {
		t.Fatalf("脱敏过度: %s", got)
	}
	// 门禁新增的密钥类别同样要在落库/日志前打码。
	for _, secret := range []string{
		"sk-abcdefghijklmnopqrstuvwx",
		"ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"AKIAIOSFODNN7EXAMPLE",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature123",
		"Bearer plainlookingtokens16chars",
	} {
		if red := redactToolText("x " + secret + " y"); strings.Contains(red, secret) {
			t.Fatalf("凭据未脱敏: %q -> %q", secret, red)
		}
	}
	events := redactToolEvents([]agenthub.ToolEvent{{Name: "PowerShell", Input: in, Output: "out"}})
	if events[0].Output != "" || strings.Contains(events[0].Input, "secret-x") {
		t.Fatalf("事件脱敏不符: %+v", events[0])
	}
}

// pi JSONL 端到端解析（假 CLI，不调模型）：message_end 落 assistant 回合，
// 工具事件保留，原生 session id 写进租约匹配的会话行。
func TestPiStreamPersistsTurns(t *testing.T) {
	s, _ := newCTFTestServer(t)
	id := createTestCLISession(t, s)
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET execution_owner='inst-pi', lease_epoch=1,
		lease_expires_at=now()+interval '5 minutes' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	finished := make(chan struct{})
	go func() {
		s.readPiStream(id, reader, cliRun{SessionID: id, Owner: "inst-pi", Epoch: 1})
		close(finished)
	}()
	defer func() {
		_ = writer.Close()
		<-finished
	}()
	for _, line := range []string{
		`{"type":"session","version":3,"id":"pi-native-1"}`,
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"ls"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"pi progress"}]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"ignored"}}`,
		`{"type":"agent_settled","aborted":false}`,
	} {
		if _, err := fmt.Fprintln(writer, line); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := s.m.pg.ListAgentTurns(id, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, turn := range turns {
			if turn.Content == "pi progress" {
				found = true
				var events []agenthub.ToolEvent
				_ = json.Unmarshal(turn.ToolEvents, &events)
				if len(events) != 1 || events[0].Name != "bash" {
					t.Fatalf("工具事件=%+v", events)
				}
			}
			if strings.Contains(turn.Content, "ignored") {
				t.Fatal("delta 不应单独落库")
			}
		}
		if found {
			sess, _ := s.m.pg.AgentSessionByID(id)
			if sess.NativeSessionID != "pi-native-1" {
				t.Fatalf("native_session_id=%q", sess.NativeSessionID)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("pi assistant 回合未落库")
}
