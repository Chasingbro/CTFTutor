package db

import (
	"errors"
	"testing"
	"time"
)

// TestVPNConnectionCRUD 验证 vpn_connections 的 CRUD 往返、TEXT[] 网段读写、
// 状态/引用计数更新与 ErrNotFound 语义（设计稿 §4 双层白名单的连接级载体）。
func TestVPNConnectionCRUD(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	acctID, err := d.CreatePlatformAccount("vpn-"+uniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	cidrs := []string{"10.99.0.0/24", "10.99.1.0/24"}
	id, err := d.CreateVPNConnection(acctID, "wireguard", "lab", "file:secrets/vpn/1/wg0.conf", cidrs, 0)
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteVPNConnection(id) })

	got, err := d.VPNConnectionByID(id)
	if err != nil {
		t.Fatalf("by id: %v", err)
	}
	if got.AccountID != acctID || got.Kind != "wireguard" || got.Status != VPNStateStopped {
		t.Fatalf("unexpected row: %+v", got)
	}
	if len(got.AllowedCIDRs) != 2 || got.AllowedCIDRs[0] != "10.99.0.0/24" {
		t.Fatalf("cidrs round-trip failed: %+v", got.AllowedCIDRs)
	}
	if got.ConfigRef != "file:secrets/vpn/1/wg0.conf" {
		t.Fatalf("config_ref mismatch: %q", got.ConfigRef)
	}

	byAcct, err := d.VPNConnectionByAccount(acctID)
	if err != nil || byAcct.ID != id {
		t.Fatalf("by account: id=%d err=%v", byAcct.ID, err)
	}

	// 空网段写入 → 读回空切片（不是 nil，JSON 序列化为 []）。
	if err := d.UpdateVPNConnection(id, "openvpn", "lab2", "file:secrets/vpn/1/client.ovpn", nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ = d.VPNConnectionByID(id)
	if got.Kind != "openvpn" || got.Label != "lab2" || len(got.AllowedCIDRs) != 0 {
		t.Fatalf("update round-trip failed: %+v", got)
	}

	// 状态 + 出口地址；running 才进 ListActiveVPNConnections。
	if err := d.SetVPNConnectionStatus(id, VPNStateRunning, "socks5://127.0.0.1:1080", "vpn-sidecar-1", ""); err != nil {
		t.Fatalf("set status: %v", err)
	}
	active, err := d.ListActiveVPNConnections()
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	found := false
	for _, c := range active {
		if c.ID == id {
			found = true
			if c.SocksAddr != "socks5://127.0.0.1:1080" {
				t.Fatalf("socks addr mismatch: %q", c.SocksAddr)
			}
		}
	}
	if !found {
		t.Fatal("running connection must appear in ListActiveVPNConnections")
	}

	// 引用计数增减与下限 0。
	if err := d.AddVPNRefcount(id, 2); err != nil {
		t.Fatalf("refcount +2: %v", err)
	}
	if err := d.AddVPNRefcount(id, -5); err != nil {
		t.Fatalf("refcount -5: %v", err)
	}
	got, _ = d.VPNConnectionByID(id)
	if got.Refcount != 0 {
		t.Fatalf("refcount must clamp at 0, got %d", got.Refcount)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := d.SetVPNConnectionHandshake(id, now); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	got, _ = d.VPNConnectionByID(id)
	if got.LastHandshakeAt == nil || !got.LastHandshakeAt.Equal(now) {
		t.Fatalf("handshake round-trip failed: %+v", got.LastHandshakeAt)
	}

	if err := d.DeleteVPNConnection(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := d.VPNConnectionByID(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted connection must return ErrNotFound, got %v", err)
	}
}

// TestVPNConnectionAccountUnique 一个平台账号至多一条 VPN 连接（1:1，设计稿 §4.3）。
func TestVPNConnectionAccountUnique(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	acctID, err := d.CreatePlatformAccount("vpn-u-"+uniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	id, err := d.CreateVPNConnection(acctID, "wireguard", "", "", []string{"10.99.0.0/24"}, 0)
	if err != nil {
		t.Fatalf("first connection: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteVPNConnection(id) })

	if _, err := d.CreateVPNConnection(acctID, "wireguard", "", "", nil, 0); err == nil {
		t.Fatal("second connection for same account must violate UNIQUE(account_id)")
	}
}

// TestRecomputeVPNRefcounts 验证 refcount 按「绑定该账号 challenge 的活跃任务数」派生：
// 活跃任务（created）经 platform_submissions 计入；任务终态（done）后退出计数（设计 §5）。
func TestRecomputeVPNRefcounts(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	acctID, err := d.CreatePlatformAccount("vpn-rc-"+uniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })
	connID, err := d.CreateVPNConnection(acctID, "wireguard", "", "", []string{"10.99.0.0/24"}, 0)
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteVPNConnection(connID) })

	task, err := d.CreateTask("vpn refcount task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })

	suffix := uniqueSuffix()
	var chalID int64
	err = d.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256)
		VALUES ($1,'g','c',$2,'{}'::jsonb,'sha') RETURNING id`, acctID, "rk-"+suffix).Scan(&chalID)
	if err != nil {
		t.Fatalf("create challenge: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_challenges WHERE id=$1`, chalID) })

	var subID int64
	err = d.QueryRow(`INSERT INTO platform_submissions(task_id,platform_challenge_id,flag_hmac,state,idempotency_key)
		VALUES ($1,$2,'hmac','intent',$3) RETURNING id`, task.ID, chalID, "idem-"+suffix).Scan(&subID)
	if err != nil {
		t.Fatalf("create submission: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_submissions WHERE id=$1`, subID) })

	// 活跃任务 → refcount=1。
	if err := d.RecomputeVPNRefcounts(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	c, _ := d.VPNConnectionByID(connID)
	if c.Refcount != 1 {
		t.Fatalf("active task refcount = %d, want 1", c.Refcount)
	}

	// 任务终态 → refcount 回落 0。
	if _, err := d.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, task.ID); err != nil {
		t.Fatalf("terminal task: %v", err)
	}
	if err := d.RecomputeVPNRefcounts(); err != nil {
		t.Fatalf("recompute after terminal: %v", err)
	}
	c, _ = d.VPNConnectionByID(connID)
	if c.Refcount != 0 {
		t.Fatalf("terminal task refcount = %d, want 0", c.Refcount)
	}
}
