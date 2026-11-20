package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// ---------- helpers ----------

func enableConnectorHub(t *testing.T, s *Server) {
	t.Helper()
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
}

func connectorOwner(t *testing.T, s *Server) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: "conn-owner-" + serverUniqueSuffix(), DisplayName: "conn owner", Role: db.RoleOwner,
	})
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func connectorTrainee(t *testing.T, s *Server) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: "conn-trainee-" + serverUniqueSuffix(), DisplayName: "conn trainee", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatalf("create trainee: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func connectorCall(t *testing.T, s *Server, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// pairConnector 走完整的 owner 生成配对码 → 设备兑换，返回设备 token 与 id。
func pairConnector(t *testing.T, s *Server, ownerToken string) (int64, string, string) {
	t.Helper()
	code, out := connectorCall(t, s, ownerToken, "POST", "/api/agenthub/connectors/pairings", nil)
	if code != 200 {
		t.Fatalf("create pairing: %d %v", code, out)
	}
	pairingCode, _ := out["code"].(string)
	fp, _ := out["deployment_fingerprint"].(string)
	if pairingCode == "" || fp == "" {
		t.Fatalf("pairing response incomplete: %v", out)
	}
	code, red := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version":       connector.ProtocolVersion,
		"code":                   pairingCode,
		"deployment_fingerprint": fp,
		"hostname":               "WIN-TEST",
		"os":                     "windows",
		"version":                "0.1.0-u2",
	})
	if code != 200 {
		t.Fatalf("redeem: %d %v", code, red)
	}
	token, _ := red["connector_token"].(string)
	idFloat, _ := red["connector_id"].(float64)
	if token == "" || idFloat == 0 {
		t.Fatalf("redeem response incomplete: %v", red)
	}
	return int64(idFloat), token, fp
}

func connectorList(t *testing.T, s *Server, ownerToken string) []any {
	t.Helper()
	code, out := connectorCall(t, s, ownerToken, "GET", "/api/agenthub/connectors", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	return items
}

// ---------- 配对 ----------

func TestConnectorPairingSingleUseAndNoSecretAtRest(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)

	code, out := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/pairings", nil)
	if code != 200 {
		t.Fatalf("create pairing: %d %v", code, out)
	}
	pairingCode, _ := out["code"].(string)
	fp, _ := out["deployment_fingerprint"].(string)
	pairingID := int64(out["pairing_id"].(float64))
	if out["owner_username"] != mustUsername(t, s, owner) {
		t.Fatalf("owner_username mismatch: %v", out)
	}
	// 落库只有摘要：明文配对码不得出现在 agent_pairing_requests。
	var stored string
	if err := s.m.pg.QueryRow(`SELECT code_sha256 FROM agent_pairing_requests WHERE id=$1`, pairingID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == pairingCode || stored != db.HashConnectorSecret(normalizePairingCode(pairingCode)) {
		t.Fatalf("pairing code stored wrong: %q", stored)
	}

	// 设备侧预览不消耗配对码，且只给账户/指纹。
	code, prev := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair/preview", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": pairingCode,
	})
	if code != 200 || prev["deployment_fingerprint"] != fp {
		t.Fatalf("preview: %d %v", code, prev)
	}
	rawPrev, _ := json.Marshal(prev)
	if strings.Contains(string(rawPrev), "token") {
		t.Fatalf("preview leaks token: %s", rawPrev)
	}

	// 错误指纹不消耗配对码。
	code, bad := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": pairingCode,
		"deployment_fingerprint": "fp1-wrong",
	})
	if code != http.StatusConflict || bad["code"] != "fingerprint_mismatch" {
		t.Fatalf("wrong fingerprint: %d %v", code, bad)
	}
	// 正确兑换一次。
	code, red := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": pairingCode,
		"deployment_fingerprint": fp, "hostname": "WIN-A",
	})
	if code != 200 {
		t.Fatalf("redeem: %d %v", code, red)
	}
	token, _ := red["connector_token"].(string)
	if token == "" {
		t.Fatal("redeem must return token once")
	}
	var digest string
	var hint string
	if err := s.m.pg.QueryRow(`SELECT token_sha256,token_hint FROM agent_connectors WHERE id=$1`,
		int64(red["connector_id"].(float64))).Scan(&digest, &hint); err != nil {
		t.Fatal(err)
	}
	if digest != db.HashConnectorSecret(token) || strings.Contains(digest, token) {
		t.Fatalf("device token not stored as digest: %q", digest)
	}
	if hint != token[len(token)-4:] {
		t.Fatalf("token hint = %q", hint)
	}
	// 第二次兑换被拒。
	code, again := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": pairingCode,
		"deployment_fingerprint": fp,
	})
	if code != http.StatusConflict || again["code"] != "pairing_consumed" {
		t.Fatalf("second redeem: %d %v", code, again)
	}
	// owner 列表不得回显配对码或 token 摘要。
	rawList, _ := json.Marshal(connectorList(t, s, owner))
	for _, secret := range []string{token, digest, pairingCode} {
		if strings.Contains(string(rawList), secret) {
			t.Fatalf("list leaks secret %q: %s", secret, rawList)
		}
	}
}

func mustUsername(t *testing.T, s *Server, token string) string {
	t.Helper()
	claims, ok := parseJWT(token, s.jwtKey)
	if !ok {
		t.Fatal("owner token invalid")
	}
	u, err := s.m.pg.GetUser(claims.UID)
	if err != nil || u == nil {
		t.Fatalf("load owner: %v", err)
	}
	return u.Username
}

func TestConnectorPairingExpiredAndProtocolVersion(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)

	claims, _ := parseJWT(owner, s.jwtKey)
	expiredCode := "EXPIRD" + serverUniqueSuffix()
	if _, err := s.m.pg.Exec(`INSERT INTO agent_pairing_requests(owner_id,code_sha256,deployment_fingerprint,expires_at)
		VALUES ($1,$2,'fp1-expired',now()-interval '1 minute')`, claims.UID, db.HashConnectorSecret(expiredCode)); err != nil {
		t.Fatal(err)
	}
	code, out := connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair/preview", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": expiredCode,
	})
	if code != http.StatusNotFound || out["code"] != "pairing_invalid" {
		t.Fatalf("expired preview: %d %v", code, out)
	}
	code, out = connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": expiredCode,
		"deployment_fingerprint": "fp1-expired",
	})
	if code != http.StatusNotFound {
		t.Fatalf("expired redeem: %d %v", code, out)
	}
	code, out = connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair/preview", map[string]any{
		"protocol_version": connector.ProtocolVersion, "code": "DOESNOTEXIST",
	})
	if code != http.StatusNotFound {
		t.Fatalf("unknown code: %d %v", code, out)
	}
	// 协议版本不匹配明确拒绝（409 + 可定位 code）。
	code, out = connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair/preview", map[string]any{
		"protocol_version": connector.ProtocolVersion + 1, "code": "X",
	})
	if code != http.StatusConflict || out["code"] != "protocol_version_unsupported" {
		t.Fatalf("preview protocol mismatch: %d %v", code, out)
	}
	code, out = connectorCall(t, s, "", "POST", "/api/agenthub/connector/pair", map[string]any{
		"protocol_version": connector.ProtocolVersion + 1, "code": "X", "deployment_fingerprint": "fp1-x",
	})
	if code != http.StatusConflict || out["code"] != "protocol_version_unsupported" {
		t.Fatalf("redeem protocol mismatch: %d %v", code, out)
	}
}

// ---------- 信任边界 ----------

func TestConnectorDeviceAndUserTokensAreNotInterchangeable(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, deviceToken, _ := pairConnector(t, s, owner)

	// 设备 token 不能调用用户管理接口（requireAuth 解析 JWT 失败）。
	if code, _ := connectorCall(t, s, deviceToken, "GET", "/api/agenthub/connectors", nil); code != http.StatusUnauthorized {
		t.Fatalf("device token on owner API: %d", code)
	}
	if code, _ := connectorCall(t, s, deviceToken, "GET", "/api/agenthub/connections", nil); code != http.StatusUnauthorized {
		t.Fatalf("device token on legacy API: %d", code)
	}
	// 普通用户 JWT 与 owner JWT 都不能调用设备接口。
	trainee := connectorTrainee(t, s)
	for name, tok := range map[string]string{"trainee": trainee, "owner": owner} {
		if code, _ := connectorCall(t, s, tok, "POST", "/api/agenthub/connector/heartbeat",
			map[string]any{"protocol_version": connector.ProtocolVersion}); code != http.StatusUnauthorized {
			t.Fatalf("%s jwt on device API: %d", name, code)
		}
	}
	// 设备接口正常可用，且心跳后 list 显示在线。
	if code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/heartbeat",
		map[string]any{"protocol_version": connector.ProtocolVersion}); code != 200 || int64(out["connector_id"].(float64)) != id {
		t.Fatalf("heartbeat: %d %v", code, out)
	}
	items := connectorList(t, s, owner)
	if len(items) != 1 {
		t.Fatalf("owner list = %d items", len(items))
	}
	item := items[0].(map[string]any)
	if item["online"] != true || item["status"] != "active" {
		t.Fatalf("list row not online: %v", item)
	}
	// 设备接口不接受 JWT 形状的 Bearer（明确拒绝而不是落到摘要查询）。
	if code, out := connectorCall(t, s, deviceToken+"x", "POST", "/api/agenthub/connector/heartbeat",
		map[string]any{"protocol_version": connector.ProtocolVersion}); code != http.StatusUnauthorized {
		t.Fatalf("garbage device token: %d %v", code, out)
	}
}

func TestConnectorCrossOwnerIsolation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	ownerA := connectorOwner(t, s)
	ownerB := connectorOwner(t, s)
	id, _, _ := pairConnector(t, s, ownerA)

	if got := connectorList(t, s, ownerB); len(got) != 0 {
		t.Fatalf("owner B sees owner A connectors: %v", got)
	}
	if code, _ := connectorCall(t, s, ownerB, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/revoke", nil); code != http.StatusNotFound {
		t.Fatalf("owner B revoke: %d", code)
	}
	if code, _ := connectorCall(t, s, ownerB, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/commands",
		map[string]any{"kind": "discovery_request"}); code != http.StatusNotFound {
		t.Fatalf("owner B enqueue: %d", code)
	}
	if got := connectorList(t, s, ownerA); len(got) != 1 {
		t.Fatalf("owner A lost own connector: %v", got)
	}
}

func TestConnectorRevocationStopsDevice(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, deviceToken, _ := pairConnector(t, s, owner)

	if code, _ := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/heartbeat",
		map[string]any{"protocol_version": connector.ProtocolVersion}); code != 200 {
		t.Fatalf("heartbeat before revoke: %d", code)
	}
	code, out := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/revoke", nil)
	if code != 200 || out["status"] != "revoked" {
		t.Fatalf("revoke: %d %v", code, out)
	}
	for _, c := range []struct {
		path string
		body any
	}{
		{"/api/agenthub/connector/heartbeat", map[string]any{"protocol_version": connector.ProtocolVersion}},
		{"/api/agenthub/connector/control", map[string]any{"protocol_version": connector.ProtocolVersion, "wait_ms": 0}},
		{"/api/agenthub/connector/ack", map[string]any{"protocol_version": connector.ProtocolVersion, "command_ids": []int64{1}}},
	} {
		code, out := connectorCall(t, s, deviceToken, "POST", c.path, c.body)
		if code != http.StatusUnauthorized || out["code"] != "connector_revoked" {
			t.Fatalf("revoked device on %s: %d %v", c.path, code, out)
		}
	}
	items := connectorList(t, s, owner)
	if len(items) != 1 || items[0].(map[string]any)["status"] != "revoked" ||
		items[0].(map[string]any)["online"] != false {
		t.Fatalf("list after revoke: %v", items)
	}
}

func TestConnectorFeatureSwitch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "0"); err != nil {
		t.Fatal(err)
	}
	owner := connectorOwner(t, s)
	if code, _ := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/pairings", nil); code != 503 {
		t.Fatalf("pairing while disabled: %d", code)
	}
	if code, _ := connectorCall(t, s, "whatever", "POST", "/api/agenthub/connector/heartbeat",
		map[string]any{"protocol_version": connector.ProtocolVersion}); code != 503 {
		t.Fatalf("device while disabled: %d", code)
	}
}

// ---------- 控制通道 ----------

func TestConnectorControlChannelRedeliveryAndAck(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, deviceToken, _ := pairConnector(t, s, owner)

	base := "/api/agenthub/connectors/" + itoa64(id)
	code, out := connectorCall(t, s, owner, "POST", base+"/commands", map[string]any{"kind": "discovery_request"})
	if code != 200 {
		t.Fatalf("enqueue: %d %v", code, out)
	}
	cmdID := int64(out["id"].(float64))

	poll := func(after int64, waitMS int) (int, map[string]any) {
		return connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/control", map[string]any{
			"protocol_version": connector.ProtocolVersion, "after_id": after, "wait_ms": waitMS,
		})
	}
	code, out = poll(0, 0)
	if code != 200 {
		t.Fatalf("poll: %d %v", code, out)
	}
	cmds, _ := out["commands"].([]any)
	if len(cmds) != 1 || cmds[0].(map[string]any)["kind"] != "discovery_request" {
		t.Fatalf("poll commands: %v", out)
	}
	if out["timed_out"] != false {
		t.Fatalf("poll should not be timed out: %v", out)
	}
	// 未 ack：重复领取仍返回同一命令（断线不丢）。
	_, out = poll(0, 0)
	if cmds, _ := out["commands"].([]any); len(cmds) != 1 {
		t.Fatalf("unacked command lost: %v", out)
	}
	if code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/ack", map[string]any{
		"protocol_version": connector.ProtocolVersion, "command_ids": []int64{cmdID},
	}); code != 200 || out["acked"].(float64) != 1 {
		t.Fatalf("ack: %d %v", code, out)
	}
	_, out = poll(cmdID, 0)
	if cmds, _ := out["commands"].([]any); len(cmds) != 0 || out["timed_out"] != true {
		t.Fatalf("acked command still delivered: %v", out)
	}
}

func TestConnectorControlLongPollIsBoundedAndWakesOnCommand(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, deviceToken, _ := pairConnector(t, s, owner)

	// 空轮询有界返回。
	start := time.Now()
	code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/control", map[string]any{
		"protocol_version": connector.ProtocolVersion, "wait_ms": 150,
	})
	elapsed := time.Since(start)
	if code != 200 || out["timed_out"] != true {
		t.Fatalf("bounded poll: %d %v", code, out)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("bounded poll took %v", elapsed)
	}

	// 长轮询等待期间入队的命令必须在同一次轮询内返回。
	type result struct {
		code int
		body map[string]any
		at   time.Time
	}
	done := make(chan result, 1)
	go func() {
		r := httptest.NewRequest("POST", "/api/agenthub/connector/control",
			bytes.NewReader([]byte(`{"protocol_version":1,"after_id":0,"wait_ms":5000}`)))
		r.Header.Set("Authorization", "Bearer "+deviceToken)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		done <- result{code: rec.Code, body: body, at: time.Now()}
	}()
	time.Sleep(200 * time.Millisecond)
	if code, out := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/commands",
		map[string]any{"kind": "discovery_request"}); code != 200 {
		t.Fatalf("enqueue during poll: %d %v", code, out)
	}
	select {
	case got := <-done:
		if got.code != 200 {
			t.Fatalf("long poll: %d %v", got.code, got.body)
		}
		cmds, _ := got.body["commands"].([]any)
		if len(cmds) != 1 || got.body["timed_out"] != false {
			t.Fatalf("long poll did not wake on command: %v", got.body)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("long poll did not return after command was enqueued")
	}
}

func TestConnectorLongPollDisconnectKeepsState(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, deviceToken, _ := pairConnector(t, s, owner)

	// 客户端在等待中断开：handler 不应写响应，也不消耗任何命令。
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/api/agenthub/connector/control",
		bytes.NewReader([]byte(`{"protocol_version":1,"after_id":0,"wait_ms":5000}`))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+deviceToken)
	rec := httptest.NewRecorder()
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	s.Handler().ServeHTTP(rec, r)
	if rec.Body.Len() != 0 {
		t.Fatalf("disconnected poll wrote a body: %q", rec.Body.String())
	}
	// 重连后登记的命令仍可领取。
	if code, out := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/commands",
		map[string]any{"kind": "discovery_request"}); code != 200 {
		t.Fatalf("enqueue after disconnect: %d %v", code, out)
	}
	code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/control", map[string]any{
		"protocol_version": connector.ProtocolVersion, "after_id": 0, "wait_ms": 0,
	})
	if code != 200 {
		t.Fatalf("poll after reconnect: %d %v", code, out)
	}
	if cmds, _ := out["commands"].([]any); len(cmds) != 1 {
		t.Fatalf("state lost after disconnect: %v", out)
	}
}

func TestConnectorProtocolVersionRejectedOnDeviceChannel(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	_, deviceToken, _ := pairConnector(t, s, owner)
	for _, path := range []string{"/api/agenthub/connector/heartbeat", "/api/agenthub/connector/control"} {
		code, out := connectorCall(t, s, deviceToken, "POST", path, map[string]any{
			"protocol_version": connector.ProtocolVersion + 1, "wait_ms": 0,
		})
		if code != http.StatusConflict || out["code"] != "protocol_version_unsupported" {
			t.Fatalf("%s version mismatch: %d %v", path, code, out)
		}
	}
}

func TestConnectorCommandKindWhitelist(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	id, _, _ := pairConnector(t, s, owner)
	code, out := connectorCall(t, s, owner, "POST", "/api/agenthub/connectors/"+itoa64(id)+"/commands",
		map[string]any{"kind": "shell"})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown command kind: %d %v", code, out)
	}
}

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

// 发现上报/列表带 state/reason：非 discovered 项也落库，页面据此显示「已发现/未就绪」；
// reason 截断压平且不携带 argv/凭据，未知 state 整批拒绝。
func TestConnectorDiscoveryStateAndReasonRoundTrip(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	connectorID, deviceToken, _ := pairConnector(t, s, owner)
	base := "/api/agenthub/connectors/" + itoa64(connectorID)
	exePath := `C:\Users\tester\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\bin\claude.exe`

	report := func(clients []map[string]any) (int, map[string]any) {
		return connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/discovery", map[string]any{
			"protocol_version": connector.ProtocolVersion,
			"request_id":       "req-" + serverUniqueSuffix(),
			"clients":          clients,
		})
	}
	longReason := strings.Repeat("超", connector.MaxDiscoveryReasonRunes+40)
	code, out := report([]map[string]any{
		{
			"client_key": "claude:aaaaaaaaaaaaaaaa", "runtime_kind": "claude",
			"label": "Claude Code（npm 包）", "version": "2.1.326",
			"identity_sha256": strings.Repeat("a", 64), "argv": []string{exePath},
			"state": "discovered",
		},
		{
			"client_key": "claude:bbbbbbbbbbbbbbbb", "runtime_kind": "claude",
			"label": "Claude Code（.cmd 包装器，未支持）", "identity_sha256": strings.Repeat("b", 64),
			"state": "unsupported", "reason": "只发现 .cmd/.bat/.ps1 包装器\r\n" + longReason,
		},
		{
			"client_key": "pi:cccccccccccccccc", "runtime_kind": "pi",
			"label": "pi（npm 包）", "version": "1.5.2", "identity_sha256": strings.Repeat("c", 64),
			"state": "version_unavailable", "reason": "版本查询超时",
		},
	})
	if code != 200 || out["stored"].(float64) != 3 {
		t.Fatalf("report: %d %v", code, out)
	}

	listed := func() map[string]map[string]any {
		t.Helper()
		code, list := connectorCall(t, s, owner, "GET", base+"/discoveries", nil)
		if code != 200 {
			t.Fatalf("list discoveries: %d %v", code, list)
		}
		byKey := map[string]map[string]any{}
		for _, it := range list["items"].([]any) {
			row := it.(map[string]any)
			byKey[row["client_key"].(string)] = row
		}
		return byKey
	}
	rows := listed()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %v", len(rows), rows)
	}
	discovered := rows["claude:aaaaaaaaaaaaaaaa"]
	if discovered["state"] != "discovered" || discovered["reason"] != "" {
		t.Fatalf("discovered row = %v", discovered)
	}
	unsupported := rows["claude:bbbbbbbbbbbbbbbb"]
	reason, _ := unsupported["reason"].(string)
	if unsupported["state"] != "unsupported" || reason == "" {
		t.Fatalf("unsupported row = %v", unsupported)
	}
	if n := len([]rune(reason)); n > connector.MaxDiscoveryReasonRunes {
		t.Fatalf("reason 未截断: %d 字", n)
	}
	if strings.Contains(reason, "\n") || !strings.HasPrefix(reason, "只发现 .cmd") {
		t.Fatalf("reason 未压平: %q", reason)
	}
	if strings.Contains(reason, exePath) || strings.Contains(reason, "Users") {
		t.Fatalf("reason 泄漏本机路径: %q", reason)
	}
	unavailable := rows["pi:cccccccccccccccc"]
	if unavailable["state"] != "version_unavailable" || unavailable["reason"] != "版本查询超时" {
		t.Fatalf("version_unavailable row = %v", unavailable)
	}

	// 重投同一 client_key 且状态恢复：不新增行，state/reason 被刷新。
	code, out = report([]map[string]any{{
		"client_key": "claude:bbbbbbbbbbbbbbbb", "runtime_kind": "claude",
		"label": "Claude Code（npm 包）", "version": "2.1.326",
		"identity_sha256": strings.Repeat("b", 64), "argv": []string{exePath},
		"state": "discovered",
	}})
	if code != 200 || out["stored"].(float64) != 1 {
		t.Fatalf("recover report: %d %v", code, out)
	}
	rows = listed()
	if len(rows) != 3 {
		t.Fatalf("redelivery changed row count: %d", len(rows))
	}
	if row := rows["claude:bbbbbbbbbbbbbbbb"]; row["state"] != "discovered" || row["reason"] != "" {
		t.Fatalf("recovered row = %v", row)
	}

	// 未知 state 整批拒绝，且不留下部分写入。
	code, out = report([]map[string]any{{
		"client_key": "claude:dddddddddddddddd", "runtime_kind": "claude",
		"identity_sha256": strings.Repeat("d", 64), "state": "pending",
	}})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown state accepted: %d %v", code, out)
	}
	if _, ok := listed()["claude:dddddddddddddddd"]; ok {
		t.Fatal("unknown state wrote a row")
	}
}
