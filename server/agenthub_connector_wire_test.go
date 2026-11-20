package server

import (
	"net/http"
	"testing"

	"github.com/Chasingbro/ctftutor/connector"
)

// U5 平台侧接线：设备端运行路由并入主 mux 豁免表，Windows 连接派题前过
// ConnectorDispatchGate（owner 可见性 + 电脑绑定 + 连接级授权）。
//
// 这里的所有请求都走 s.Handler()，与生产路径一致：路由注册、requireAuth 豁免、
// 设备令牌鉴权三处必须同时成立，单独注册 handler 无法证明接线完成。

// deviceRunBody 给四条运行接口一份"形状合法但没有对应运行"的请求体：
// claim 返回空运行（200），其余三条在归属校验处 404，证明 handler 真的执行了。
func deviceRunBody(path string) map[string]any {
	base := map[string]any{"protocol_version": connector.ProtocolVersion}
	switch path {
	case "/api/agenthub/connector/runs/events":
		base["session_id"] = 999999999
		base["epoch"] = 1
		base["events"] = []map[string]any{{"seq": 1, "stream": "stdout", "text": "x"}}
	case "/api/agenthub/connector/runs/lease":
		base["session_id"] = 999999999
		base["epoch"] = 1
		base["lease_ms"] = 30000
	case "/api/agenthub/connector/runs/stop":
		base["session_id"] = 999999999
		base["epoch"] = 1
		base["final_status"] = "canceled"
	}
	return base
}

func TestConnectorRunRoutesRegisteredOnMainMux(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	ownerToken := connectorOwner(t, s)
	_, deviceToken, _ := pairConnector(t, s, ownerToken)

	want := map[string]int{
		"/api/agenthub/connector/runs/claim":  200,
		"/api/agenthub/connector/runs/events": 404,
		"/api/agenthub/connector/runs/lease":  404,
		"/api/agenthub/connector/runs/stop":   404,
	}
	// requireAuth 的精确豁免必须已包含运行路径，否则设备请求会先被 JWT 拦成 401。
	for _, p := range ConnectorRunDevicePaths() {
		if !isConnectorDevicePath(p) {
			t.Fatalf("%s 未登记进 JWT 豁免表", p)
		}
	}
	for path, code := range want {
		body := deviceRunBody(path)
		got, out := connectorCall(t, s, deviceToken, "POST", path, body)
		if got != code {
			t.Fatalf("设备令牌 %s = %d %v，期望 %d", path, got, out, code)
		}
		// 用户 JWT 不能借道设备接口：豁免只放行设备令牌校验，不放行用户身份。
		got, out = connectorCall(t, s, ownerToken, "POST", path, body)
		if got != http.StatusUnauthorized || out["code"] != "connector_token_invalid" {
			t.Fatalf("用户 JWT 调 %s 应 401: %d %v", path, got, out)
		}
	}
}

// countConnectorRuns 数本连接下平台登记的会话与启动授权，用于断言被闸门拦下的
// 派题没有留下任何运行痕迹。
func countConnectorRuns(t *testing.T, s *Server, connID int64) (sessions, starts int) {
	t.Helper()
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE connection_id=$1`, connID).Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_connector_starts WHERE connection_id=$1`, connID).Scan(&starts); err != nil {
		t.Fatalf("count starts: %v", err)
	}
	return sessions, starts
}

func TestDispatchWindowsConnectionRequiresAuthorization(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{wire-pending}", 0)
	if _, err := s.m.pg.Exec(`UPDATE agent_connections SET authorization_status='pending' WHERE id=$1`, f.ConnectionID); err != nil {
		t.Fatal(err)
	}
	code, out := f.dispatch(t, s)
	if code != http.StatusConflict || out["code"] != "authorization_required" {
		t.Fatalf("未授权 Windows 连接派题应 409: %d %v", code, out)
	}
	if sessions, starts := countConnectorRuns(t, s, f.ConnectionID); sessions != 0 || starts != 0 {
		t.Fatalf("被闸门拦下的派题留下了运行痕迹: sessions=%d starts=%d", sessions, starts)
	}

	// 撤销态同样不得放行，且不能靠重新授权静默复活。
	if _, err := s.m.pg.Exec(`UPDATE agent_connections SET authorization_status='revoked' WHERE id=$1`, f.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if code, out := f.dispatch(t, s); code != http.StatusConflict || out["code"] != "authorization_required" {
		t.Fatalf("撤销态派题应 409: %d %v", code, out)
	}
}

func TestDispatchWindowsConnectionCrossOwnerNotFound(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{wire-cross-owner}", 0)
	otherOwner := connectorOwner(t, s)
	code, out := connectorCall(t, s, otherOwner, "POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": f.ConnectionID, "task_id": f.TaskID,
	})
	if code != http.StatusNotFound || out["code"] != "connection_not_found" {
		t.Fatalf("跨 owner 派题应 404: %d %v", code, out)
	}
	if sessions, starts := countConnectorRuns(t, s, f.ConnectionID); sessions != 0 || starts != 0 {
		t.Fatalf("跨 owner 派题留下了运行痕迹: sessions=%d starts=%d", sessions, starts)
	}
}

func TestDispatchWindowsConnectionAuthorizedReachesClaim(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{wire-authorized}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("已授权 Windows 连接派题: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	if out["execution_location"] != "windows_connector" || int64(out["connector_id"].(float64)) != f.ConnectorID {
		t.Fatalf("派题响应未标明连接器执行: %v", out)
	}
	// 平台不 spawn 本地进程，只登记会话 + 一次性启动授权。
	if s.cliSup().Running(sessID) {
		t.Fatal("Windows 连接的派题不得在平台侧创建进程")
	}
	var starts int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_connector_starts WHERE session_id=$1 AND epoch=1`,
		sessID).Scan(&starts); err != nil || starts != 1 {
		t.Fatalf("启动授权未登记: %d %v", starts, err)
	}
	// 授权后的派题可从主 mux 领到启动载荷（真实子进程由连接器在本机创建）。
	code, claim := connectorCall(t, s, f.DeviceToken, "POST", "/api/agenthub/connector/runs/claim",
		map[string]any{"protocol_version": connector.ProtocolVersion})
	if code != 200 {
		t.Fatalf("claim: %d %v", code, claim)
	}
	run, _ := claim["run"].(map[string]any)
	if run == nil || int64(run["session_id"].(float64)) != sessID || int64(run["epoch"].(float64)) != 1 {
		t.Fatalf("claim 载荷不完整: %v", claim)
	}
}
