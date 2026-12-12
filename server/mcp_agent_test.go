package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// mcpPost 直接打 /mcp（不走 JWT）；hdr 为完整 Authorization 头值。
func agentMCPPost(t *testing.T, s *Server, body string, hdr string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("POST", "/mcp", bytes.NewReader([]byte(body)))
	if hdr != "" {
		r.Header.Set("Authorization", hdr)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func createTestCLISession(t *testing.T, s *Server) int64 {
	t.Helper()
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-sess-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "echo hi"})
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := s.m.pg.CreateAgentSession(connID, 0, "cli", "测试会话", "", 0)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	return sessID
}

func TestAgentMCPAuthAndHandshake(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	if code, _ := agentMCPPost(t, s, init, ""); code != 401 {
		t.Fatalf("无令牌应 401, got %d", code)
	}
	if code, _ := agentMCPPost(t, s, init, "Bearer deadbeef"); code != 404 {
		t.Fatalf("坏令牌应 404, got %d", code)
	}
	sessID := createTestCLISession(t, s)
	tok := s.issueAgentToken(sessID)
	hdr := "Bearer " + tok

	code, resp := agentMCPPost(t, s, init, hdr)
	if code != 200 || resp["error"] != nil {
		t.Fatalf("initialize: %d %v", code, resp)
	}
	code, resp = agentMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, hdr)
	if code != 200 {
		t.Fatalf("tools/list: %d", code)
	}
	result, _ := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) != 10 {
		t.Fatalf("应有 10 个工具（legacy 七工具 + 情报图与知识库三只读工具）, got %d", len(tools))
	}
	// notifications/initialized → 202
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, hdr); code != 202 {
		t.Fatalf("initialized 应 202, got %d", code)
	}
	// 未知工具 → isError=true，不中断连接
	code, resp = agentMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}`, hdr)
	if code != 200 {
		t.Fatalf("tools/call: %d", code)
	}
	res, _ := resp["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("未知工具应 isError: %v", resp)
	}
	// 会话 done 后令牌失效
	if err := s.m.pg.SetAgentSessionStatus(sessID, "done", ""); err != nil {
		t.Fatal(err)
	}
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","id":4,"method":"ping"}`, hdr); code != 404 {
		t.Fatalf("done 会话令牌应 404, got %d", code)
	}
}

func TestAgentTokenRevokeAndExpiry(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sessID := createTestCLISession(t, s)
	tok := s.issueAgentToken(sessID)
	if _, ok := s.consumeAgentToken(tok); !ok {
		t.Fatal("新令牌应可用")
	}
	s.revokeAgentToken(sessID)
	if _, ok := s.consumeAgentToken(tok); ok {
		t.Fatal("撤销后令牌应失效")
	}
	// 过期令牌
	tok2 := s.issueAgentToken(sessID)
	s.agentTokensMu.Lock()
	e := s.agentTokens[tok2]
	e.expires = e.expires.Add(-48 * 3600 * 1e9)
	s.agentTokens[tok2] = e
	s.agentTokensMu.Unlock()
	if _, ok := s.consumeAgentToken(tok2); ok {
		t.Fatal("过期令牌应失效")
	}
	_ = fmt.Sprint()
}

// callTool 走 /mcp 的 tools/call，返回 (text, isError)。
func callAgentTool(t *testing.T, s *Server, tok, name, args string) (string, bool) {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	code, resp := agentMCPPost(t, s, body, "Bearer "+tok)
	if code != 200 {
		t.Fatalf("tools/call %s: %d %v", name, code, resp)
	}
	res, _ := resp["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("%s 无 content: %v", name, resp)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	isErr, _ := res["isError"].(bool)
	return text, isErr
}

func TestAgentMCPReadTools(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	const flag = "flag{mcp-read}"
	taskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", Difficulty: "easy",
			FlagHash: dispatchFlagSHA(flag), FlagRegex: `flag\{[^}]+\}`, ConnectionInfo: "http://127.0.0.1:8080"},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)}}),
		}},
	})
	taskID, _ := strconv.ParseInt(taskIDStr, 10, 64)

	// scope：登记一条 ip
	if _, err := s.m.pg.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
		VALUES ($1,'ip','127.0.0.1/32','manual','本地靶机')`, taskID); err != nil {
		t.Fatal(err)
	}
	// 附件：material 与 answer 各一个
	// 人工上传形态：相对路径 <task>/<sha16>-<name>，实体在 <data>/files 下。
	relDir := strconv.FormatInt(taskID, 10)
	absDir := filepath.Join(s.m.dir, "files", relDir)
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(absDir, "hint.txt"), []byte("material-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(absDir, "solve.py"), []byte("print('ANSWER')"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.AddChallengeFile(db.ChallengeFile{TaskID: taskID, Filename: "hint.txt",
		SHA256: "sha-hint-" + serverUniqueSuffix(), SizeBytes: 16, Role: "material",
		StoredPath: filepath.Join(relDir, "hint.txt")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.AddChallengeFile(db.ChallengeFile{TaskID: taskID, Filename: "solve.py",
		SHA256: "sha-ans-" + serverUniqueSuffix(), SizeBytes: 15, Role: "answer",
		StoredPath: filepath.Join(relDir, "solve.py")}); err != nil {
		t.Fatal(err)
	}

	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-read-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "读侧", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	tok := s.issueAgentToken(sessID)

	brief, isErr := callAgentTool(t, s, tok, "get_task_brief", `{}`)
	if isErr {
		t.Fatalf("brief 不应报错: %s", brief)
	}
	for _, want := range []string{"ctf test", "web", "127.0.0.1:8080", "hint.txt", "submit_flag"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief 缺 %q: %s", want, brief)
		}
	}
	for _, banned := range []string{flag, "expected_sha256", "flag_hash", "solve.py", "ANSWER"} {
		if strings.Contains(brief, banned) {
			t.Fatalf("brief 泄漏 %q: %s", banned, brief)
		}
	}
	if strings.Contains(brief, "verify_mode") && strings.Contains(brief, "spec") {
		t.Fatalf("brief 不应回传 probe 原文: %s", brief)
	}

	scope, isErr := callAgentTool(t, s, tok, "list_scope", `{}`)
	if isErr || !strings.Contains(scope, "127.0.0.1") {
		t.Fatalf("list_scope 不符: err=%v %s", isErr, scope)
	}

	att, isErr := callAgentTool(t, s, tok, "get_attachment", `{"name":"hint.txt"}`)
	if isErr || !strings.Contains(att, base64.StdEncoding.EncodeToString([]byte("material-content"))) {
		t.Fatalf("附件读取不符: err=%v %s", isErr, att)
	}
	// answer 角色永不进 agent 上下文
	if _, isErr := callAgentTool(t, s, tok, "get_attachment", `{"name":"solve.py"}`); !isErr {
		t.Fatal("answer 附件必须拒绝")
	}
	// 名单外名字
	if _, isErr := callAgentTool(t, s, tok, "get_attachment", `{"name":"../etc/passwd"}`); !isErr {
		t.Fatal("名单外附件必须拒绝")
	}
}

func TestAgentMCPSubmitFlag(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	const flag = "flag{mcp-test}"
	taskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: dispatchFlagSHA(flag), FlagRegex: `flag\{[^}]+\}`},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)}}),
		}},
	})
	taskID, _ := strconv.ParseInt(taskIDStr, 10, 64)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-sub-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "裁决", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	tok := s.issueAgentToken(sessID)

	text, isErr := callAgentTool(t, s, tok, "submit_flag", `{"flag":"flag{wrong}"}`)
	if isErr || !strings.Contains(text, "rejected") {
		t.Fatalf("错 flag 应 rejected: err=%v %s", isErr, text)
	}
	if st := s.ahSessionStatus(sessID); st != "open" {
		t.Fatalf("错 flag 后会话应 open, got %s", st)
	}
	text, isErr = callAgentTool(t, s, tok, "submit_flag", `{"flag":"`+flag+`"}`)
	if isErr || !strings.Contains(text, "matched") {
		t.Fatalf("正 flag 应 matched: err=%v %s", isErr, text)
	}
	if strings.Contains(text, flag) {
		t.Fatalf("响应不得回显候选明文: %s", text)
	}
	if st := s.ahSessionStatus(sessID); st != "done" {
		t.Fatalf("matched 后会话应 done, got %s", st)
	}
	// done 后令牌失效
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Bearer "+tok); code != 404 {
		t.Fatalf("done 后令牌应 404, got %d", code)
	}
	// 空 flag
	tok2 := s.issueAgentToken(sessID)
	_ = s.m.pg.SetAgentSessionStatus(sessID, "open", "")
	if _, isErr := callAgentTool(t, s, tok2, "submit_flag", `{"flag":"  "}`); !isErr {
		t.Fatal("空 flag 应报错")
	}
}

func TestAgentMCPProgressAndProbe(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	const flag = "flag{probe-test}"
	taskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: dispatchFlagSHA(flag)},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)}}),
		}},
	})
	taskID, _ := strconv.ParseInt(taskIDStr, 10, 64)
	connID, _ := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-prog-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "echo hi"})
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, _ := s.m.pg.CreateAgentSession(connID, taskID, "cli", "进展", "", 0)
	tok := s.issueAgentToken(sessID)

	if text, isErr := callAgentTool(t, s, tok, "report_progress", `{"phase":"recon","note":"扫描端口"}`); isErr {
		t.Fatalf("report_progress 失败: %s", text)
	}
	turns, _ := s.m.pg.ListAgentTurns(sessID, 0, 50)
	found := false
	for _, tr := range turns {
		if tr.Role == "system" && strings.Contains(tr.Content, "扫描端口") {
			found = true
		}
	}
	if !found {
		t.Fatal("进展未落成 system 回合")
	}
	// probe: 未知 checkpoint 报错；flag_match 走探针但不回显明文
	if _, isErr := callAgentTool(t, s, tok, "probe", `{"probe_id":"nope"}`); !isErr {
		t.Fatal("未知 checkpoint 应报错")
	}
	if text, isErr := callAgentTool(t, s, tok, "probe", `{"probe_id":"flag","value":"`+flag+`"}`); !isErr || !strings.Contains(text, "submit_flag") {
		t.Fatalf("flag_match 必须被 probe 拒绝并指向 submit_flag: err=%v %s", isErr, text)
	}
	// extend_env: 非平台题必须报错
	if _, isErr := callAgentTool(t, s, tok, "extend_env", `{}`); !isErr {
		t.Fatal("非平台题 extend_env 应报错")
	}
}

func TestAgentMCPGateAndDisabledConnection(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	sessID := createTestCLISession(t, s)
	tok := s.issueAgentToken(sessID)
	// 未识别通知只回 202，不回包
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`, "Bearer "+tok); code != 202 {
		t.Fatalf("notifications/* 应 202, got %d", code)
	}
	// 连接 disabled → 令牌失效（404）
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetAgentConnectionStatus(sess.ConnectionID, "disabled"); err != nil {
		t.Fatal(err)
	}
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Bearer "+tok); code != 404 {
		t.Fatalf("禁用连接后令牌应 404, got %d", code)
	}
	_ = s.m.pg.SetAgentConnectionStatus(sess.ConnectionID, "unverified")
	// 总开关关闭 → 503（即使令牌有效）
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "0"); err != nil {
		t.Fatal(err)
	}
	tok2 := s.issueAgentToken(sessID)
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, "Bearer "+tok2); code != 503 {
		t.Fatalf("开关关闭应 503, got %d", code)
	}
}
