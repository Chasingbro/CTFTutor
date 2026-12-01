package db

import "testing"

func TestPlatformTablesExist(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, table := range []string{
		"platform_accounts", "platform_challenges", "platform_runs", "platform_submissions",
		"mcp_grants", "mcp_grant_calls", "platform_audit",
	} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_name=$1`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing: n=%d err=%v", table, n, err)
		}
	}
}

func TestPlatformSubmissionPartialUniqueIdempotency(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	task, err := d.CreateTask("平台提交唯一键测试", "goal", nil, 0, 300)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	acctID, err := d.CreatePlatformAccount("t-"+uniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	var pcID int64
	err = d.QueryRow(`INSERT INTO platform_challenges(account_id, practice_ground_id, challenge_id, remote_key, raw_payload, payload_sha256)
		VALUES ($1,'g','c',$2,'{}','sha') RETURNING id`, acctID, "rk-"+uniqueSuffix()).Scan(&pcID)
	if err != nil {
		t.Fatalf("seed platform challenge: %v", err)
	}
	key := "idem-" + uniqueSuffix()
	first, err := d.InsertPlatformSubmission(PlatformSubmission{
		TaskID: task.ID, PlatformChallenge: pcID, FlagHMAC: "h", State: SubStateIntent, Source: "human", IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("insert intent: %v", err)
	}
	// 活动态同键必须冲突（partial unique）
	if _, err := d.InsertPlatformSubmission(PlatformSubmission{
		TaskID: task.ID, PlatformChallenge: pcID, FlagHMAC: "h", State: SubStateApproved, Source: "human", IdempotencyKey: key,
	}); err == nil {
		t.Fatal("duplicate active idempotency_key must violate unique index")
	}
	// 转 rejected 后允许同键新行
	if _, err := d.Exec(`UPDATE platform_submissions SET state='rejected' WHERE id=$1`, first); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if _, err := d.InsertPlatformSubmission(PlatformSubmission{
		TaskID: task.ID, PlatformChallenge: pcID, FlagHMAC: "h", State: SubStateIntent, Source: "human", IdempotencyKey: key,
	}); err != nil {
		t.Fatalf("re-insert after rejected: %v", err)
	}
}
