package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// ---------- host 兜底模式测试（设计稿 §8 P3 验收） ----------
//
// 登记 → 可达性探针 → 独占冲突负例。全程本机回环 listener，不触 docker、
// 不触真实平台/第三方资产。

func TestVPNHostProbeTarget(t *testing.T) {
	cidrs := []string{"10.99.0.0/24"}
	for _, target := range []string{"10.99.0.3:8080", "10.99.0.1:1"} {
		if err := vpnHostProbeTarget(target, cidrs); err != nil {
			t.Fatalf("valid target %q rejected: %v", target, err)
		}
	}
	for _, target := range []string{
		"", "10.99.0.3", "10.99.0.3:0", "10.99.0.3:99999", "10.99.0.3:abc",
		"10.88.0.1:8080", "example.com:8080",
	} {
		if err := vpnHostProbeTarget(target, cidrs); err == nil {
			t.Fatalf("invalid target %q accepted", target)
		}
	}
}

func TestVPNHostExclusivityChecks(t *testing.T) {
	host := db.VPNConnection{ID: 1, Kind: "host", AllowedCIDRs: []string{"10.99.0.0/24"}, ProbeTarget: "10.99.0.3:8080"}
	sidecar := db.VPNConnection{ID: 2, Kind: "wireguard", AllowedCIDRs: []string{"10.98.0.0/24"}, ConfigRef: "wg0.conf"}

	if err := vpnHostStartCheck(host, nil); err != nil {
		t.Fatalf("host with no active connections rejected: %v", err)
	}
	if err := vpnHostStartCheck(host, []db.VPNConnection{sidecar}); err == nil {
		t.Fatal("host activated while sidecar active: want exclusivity rejection")
	}
	otherHost := host
	otherHost.ID = 3
	if err := vpnHostStartCheck(host, []db.VPNConnection{otherHost}); err == nil {
		t.Fatal("host activated while another host active: want exclusivity rejection")
	}
	if err := vpnHostStartCheck(host, []db.VPNConnection{host}); err != nil {
		t.Fatalf("self in active list must be skipped: %v", err)
	}

	// 反向：sidecar 启动遇活跃 host 也拒绝（vpnStartCheck 先查文件，给一个真实临时文件）。
	cfgPath := filepath.Join(t.TempDir(), "wg0.conf")
	if err := os.WriteFile(cfgPath, []byte("[Interface]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := vpnStartCheck(sidecar, []db.VPNConnection{host}, cfgPath); err == nil {
		t.Fatal("sidecar started while host active: want exclusivity rejection")
	}
}

func TestVPNHostAPIRegistration(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	post := func(body map[string]any) (int, map[string]any) {
		return do("POST", "/api/platform/vpn/connections", body)
	}
	base := func() map[string]any {
		return map[string]any{
			"account_id": acct, "kind": "host", "label": "proprietary",
			"allowed_cidrs": []string{"127.0.0.0/8"}, "probe_target": "127.0.0.1:9",
		}
	}

	body := base()
	body["config"] = vpnTestConfig
	if code, _ := post(body); code != 422 {
		t.Fatalf("host with config = %d, want 422", code)
	}
	body = base()
	body["probe_target"] = "10.99.0.3:9"
	if code, _ := post(body); code != 422 {
		t.Fatalf("probe outside cidrs = %d, want 422", code)
	}
	body = base()
	body["split_tunnel"] = false
	if code, _ := post(body); code != 422 {
		t.Fatalf("global route without confirm = %d, want 422", code)
	}

	code, out := post(base())
	if code != 200 {
		t.Fatalf("host registration = %d %v, want 200", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id) })
	if out["split_tunnel"] != true || out["probe_target"] != "127.0.0.1:9" {
		t.Fatalf("host meta not echoed: %v", out)
	}
	if _, leaked := out["config_ref"]; leaked {
		t.Fatalf("config_ref leaked: %v", out)
	}
	c, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.ConfigRef != "" || c.Kind != "host" || !c.SplitTunnel {
		t.Fatalf("host row wrong: kind=%s config_ref=%q split_tunnel=%v", c.Kind, c.ConfigRef, c.SplitTunnel)
	}

	// 更新：全局路由声明需显式确认；带确认则通过。
	upd := map[string]any{"split_tunnel": false}
	if code, _ := do("PUT", fmt.Sprintf("/api/platform/vpn/connections/%d", id), upd); code != 422 {
		t.Fatalf("update to global route without confirm = %d, want 422", code)
	}
	upd["confirm_global_route"] = true
	code, out = do("PUT", fmt.Sprintf("/api/platform/vpn/connections/%d", id), upd)
	if code != 200 || out["split_tunnel"] != false {
		t.Fatalf("confirmed global route update = %d %v, want 200 split_tunnel=false", code, out)
	}

	// 全局路由 + 显式确认的新账号登记可通过。
	acct2 := vpnTestAccount(t, s, do)
	body = base()
	body["account_id"] = acct2
	body["split_tunnel"] = false
	body["confirm_global_route"] = true
	code, out = post(body)
	if code != 200 {
		t.Fatalf("confirmed global route registration = %d %v, want 200", code, out)
	}
	id2 := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id2) })
}

func TestVPNHostActivationAndExclusivity(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			_ = c.Close()
		}
	}()
	target := fmt.Sprintf("127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)

	code, out := do("POST", "/api/platform/vpn/connections", map[string]any{
		"account_id": acct, "kind": "host", "allowed_cidrs": []string{"127.0.0.0/8"}, "probe_target": target,
	})
	if code != 200 {
		t.Fatalf("create host conn = %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id) })
	startPath := fmt.Sprintf("/api/platform/vpn/connections/%d/start", id)

	// 未激活 → fail-closed（绝不静默直连一个登记了 VPN 的账号）。
	if _, err := s.vpnClientForAccount(acct); err == nil {
		t.Fatal("stopped host binding must fail closed")
	}

	// 激活：可达性探针通过 → running，无 SOCKS 出口、无容器。
	code, out = do("POST", startPath, nil)
	if code != 200 || out["status"] != "running" {
		t.Fatalf("host start = %d %v, want 200 running", code, out)
	}
	if out["socks_addr"] != "" {
		t.Fatalf("host conn must not have socks addr: %v", out)
	}
	hc, err := s.vpnClientForAccount(acct)
	if err != nil || hc != nil {
		t.Fatalf("running host must yield direct client (host routing), got hc=%v err=%v", hc, err)
	}
	code, out = do("GET", fmt.Sprintf("/api/platform/vpn/connections/%d/health", id), nil)
	if code != 200 || out["status"] != "running" {
		t.Fatalf("host health = %d %v, want running", code, out)
	}

	// 独占负例：host 活跃期间 sidecar 连接启动被拒（裁决先于 docker，不触容器）。
	acct2 := vpnTestAccount(t, s, do)
	sidecarID := vpnCreateConn(t, s, do, acct2)
	code, _ = do("POST", fmt.Sprintf("/api/platform/vpn/connections/%d/start", sidecarID), nil)
	if code != 422 {
		t.Fatalf("sidecar start while host active = %d, want 422", code)
	}

	// 停止 → 注销登记（不触客户端），绑定重新 fail-closed。
	code, out = do("POST", fmt.Sprintf("/api/platform/vpn/connections/%d/stop", id), nil)
	if code != 200 || out["status"] != "stopped" {
		t.Fatalf("host stop = %d %v, want stopped", code, out)
	}
	if _, err := s.vpnClientForAccount(acct); err == nil {
		t.Fatal("stopped host binding must fail closed again")
	}

	// 探针失败 → 拒绝激活并置 error（host_probe_failed），不静默放行。
	_ = ln.Close()
	code, _ = do("POST", startPath, nil)
	if code != 422 {
		t.Fatalf("host start with dead probe = %d, want 422", code)
	}
	c, _ := s.m.pg.VPNConnectionByID(id)
	if c.Status != db.VPNStateError || c.LastErrorCode != "host_probe_failed" {
		t.Fatalf("failed probe state = %s/%s, want error/host_probe_failed", c.Status, c.LastErrorCode)
	}
}

func TestVPNHostTickNoAutoStartNorReconnect(t *testing.T) {
	s, _ := newCTFTestServer(t)
	pg := s.m.pg

	acct, err := pg.CreatePlatformAccount("vpn-host-tick-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acct) })
	connID, err := pg.CreateVPNConnection(acct, "host", "", "", []string{"127.0.0.0/8"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if err := pg.UpdateVPNHostMeta(connID, true, fmt.Sprintf("127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}

	// 活跃提交派生 refcount=1。
	task, err := pg.CreateTask("vpn host tick task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	suffix := serverUniqueSuffix()
	var chalID int64
	err = pg.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256)
		VALUES ($1,'g','c',$2,'{}'::jsonb,'sha') RETURNING id`, acct, "rk-"+suffix).Scan(&chalID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM platform_challenges WHERE id=$1`, chalID) })
	var subID int64
	err = pg.QueryRow(`INSERT INTO platform_submissions(task_id,platform_challenge_id,flag_hmac,state,idempotency_key)
		VALUES ($1,$2,'hmac','intent',$3) RETURNING id`, task.ID, chalID, "idem-"+suffix).Scan(&subID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM platform_submissions WHERE id=$1`, subID) })

	sup := &vpnSupervisor{
		pg: pg, secretsDir: t.TempDir(), image: "unused",
		idle: map[int64]time.Time{}, backoff: map[int64]*vpnRetry{}, idleThreshold: time.Second,
	}
	ctx := context.Background()

	// refcount>0 也不自动激活：host 是外部管理连接，须人工 start。
	sup.tick(ctx)
	c, _ := pg.VPNConnectionByID(connID)
	if c.Refcount != 1 || c.Status != db.VPNStateStopped {
		t.Fatalf("host auto-activated: refcount=%d status=%s, want 1/stopped", c.Refcount, c.Status)
	}

	// 人工激活后探针目标死亡 → tick 只降级，不自动重连（不触 docker）。
	if _, err := sup.Start(ctx, c); err != nil {
		t.Fatalf("manual host start: %v", err)
	}
	_ = ln.Close()
	sup.tick(ctx)
	c, _ = pg.VPNConnectionByID(connID)
	if c.Status != db.VPNStateDegraded {
		t.Fatalf("dead probe after tick = %s, want degraded (no auto-reconnect)", c.Status)
	}

	// idle 回收对 host 生效：任务终态 + 空闲超阈值 → 注销登记（stopped）。
	if _, err := pg.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	sup.lifeMu.Lock()
	sup.idle[connID] = time.Now().Add(-2 * time.Second)
	sup.lifeMu.Unlock()
	sup.tick(ctx)
	c, _ = pg.VPNConnectionByID(connID)
	if c.Status != db.VPNStateStopped || c.Refcount != 0 {
		t.Fatalf("host idle reclaim = %s refcount=%d, want stopped/0", c.Status, c.Refcount)
	}
}
