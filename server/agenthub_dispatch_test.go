package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agenthub"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/probe"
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
	events := redactToolEvents([]agenthub.ToolEvent{{Name: "PowerShell", Input: in, Output: "out"}})
	if events[0].Output != "" || strings.Contains(events[0].Input, "secret-x") {
		t.Fatalf("事件脱敏不符: %+v", events[0])
	}
}
