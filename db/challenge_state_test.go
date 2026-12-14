package db

import (
	"testing"
)

func TestTaskChallengeStateLifecycle(t *testing.T) {
	pg := openTestDB(t)
	defer pg.Close()

	// Create an isolated exploration + task row for FK integrity.
	var expID int64
	if err := pg.QueryRow(`INSERT INTO explorations (goal) VALUES ($1) RETURNING id`, "test-multistage-vault").Scan(&expID); err != nil {
		t.Fatalf("insert test exploration: %v", err)
	}
	var taskID int64
	if err := pg.QueryRow(
		`INSERT INTO tasks (name, description, goal, exploration_id, status, mode) VALUES ($1, $2, $3, $4, 'running', 'solve') RETURNING id`,
		"test-multistage-vault", "test desc", "solve multi-flag target", expID,
	).Scan(&taskID); err != nil {
		t.Fatalf("insert test task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	ck := "chal:b-03"

	// 1. Initial get returns nil, nil (no row yet).
	if st, err := pg.GetTaskChallengeState(taskID, ck); err != nil || st != nil {
		t.Fatalf("expected nil initial state, got st=%v err=%v", st, err)
	}

	// 2. MergeChallengeFoothold with first foothold auto-promotes phase recon_entry -> intranet_lateral.
	st, gainedFirst, err := pg.MergeChallengeFoothold(taskID, ck, FootholdPatch{
		ReproScript: "/work/chal_b-03/foothold.sh",
		Footholds: []FootholdEntry{
			{ID: "fh-1", Host: "10.0.0.10", AccessKind: "webshell", Endpoint: "http://10.0.0.10/shell.php", Active: true},
		},
		Tunnels: []TunnelEntry{
			{ID: "tn-1", Kind: "socks5", LocalAddr: "127.0.0.1:1080", TargetCIDR: "172.20.0.0/24", Active: true},
		},
		Creds: []CredEntry{
			{ID: "cr-1", Host: "172.20.0.5", Service: "ssh", Username: "ops", Secret: "s3cr3t"},
		},
		Hosts: []IntranetHostEntry{
			{IP: "172.20.0.5", Hostname: "internal-oa", Ports: "22,8080"},
		},
		AddedBy: "worker",
	})
	if err != nil {
		t.Fatalf("MergeChallengeFoothold failed: %v", err)
	}
	if !gainedFirst {
		t.Fatalf("expected gainedFirst=true on first active foothold")
	}
	if st.Phase != ChallengePhaseIntranetLateral {
		t.Fatalf("expected auto phase transition to %s, got %s", ChallengePhaseIntranetLateral, st.Phase)
	}
	if len(st.Footholds) != 1 || len(st.Tunnels) != 1 || len(st.Creds) != 1 || len(st.Hosts) != 1 {
		t.Fatalf("unexpected counts: fh=%d tn=%d cr=%d hosts=%d", len(st.Footholds), len(st.Tunnels), len(st.Creds), len(st.Hosts))
	}

	// 3. Second merge with same foothold ID deduplicates and gainedFirst=false.
	st2, gainedSecond, err := pg.MergeChallengeFoothold(taskID, ck, FootholdPatch{
		Footholds: []FootholdEntry{
			{ID: "fh-1", Host: "10.0.0.10", AccessKind: "webshell", Note: "upgraded to www-data", Active: true},
		},
	})
	if err != nil {
		t.Fatalf("second merge failed: %v", err)
	}
	if gainedSecond {
		t.Fatalf("expected gainedFirst=false on second merge")
	}
	if len(st2.Footholds) != 1 || st2.Footholds[0].Note != "upgraded to www-data" {
		t.Fatalf("expected dedup update on fh-1, got %+v", st2.Footholds)
	}

	// 4. PatchTaskChallengeState toggles tunnel active=false and adds manual cred.
	inactive := false
	patched, err := pg.PatchTaskChallengeState(taskID, ck, ChallengeStateManualPatch{
		ToggleTunnelID:     "tn-1",
		ToggleTunnelActive: &inactive,
		AddCred:            &CredEntry{Host: "172.20.0.9", Service: "mysql", Username: "root", Secret: "dbpass"},
	})
	if err != nil {
		t.Fatalf("PatchTaskChallengeState failed: %v", err)
	}
	if patched.Tunnels[0].Active {
		t.Fatalf("expected tunnel tn-1 active=false after manual toggle")
	}
	if len(patched.Creds) != 2 {
		t.Fatalf("expected 2 creds after manual add, got %d", len(patched.Creds))
	}

	// 5. RecordChallengeMetric accumulates deltas and updates flags/hot_container.
	hot := true
	solved := 2
	total := 4
	if err := pg.RecordChallengeMetric(taskID, ck, ChallengeMetrics{
		HotReuses:         3,
		ContainerRestarts: 1,
		AutoContinuations: 2,
		MilestoneBonuses:  1,
	}, &hot, &solved, &total); err != nil {
		t.Fatalf("RecordChallengeMetric failed: %v", err)
	}
	list, err := pg.ListTaskChallengeStates(taskID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListTaskChallengeStates failed: len=%d err=%v", len(list), err)
	}
	got := list[0]
	if !got.HotContainer || got.FlagsSolved != 2 || got.FlagsTotal != 4 {
		t.Fatalf("unexpected flags/hot state: %+v", got)
	}
	if got.Metrics.HotReuses != 3 || got.Metrics.ContainerRestarts != 1 || got.Metrics.AutoContinuations != 2 || got.Metrics.MilestoneBonuses != 1 {
		t.Fatalf("unexpected metrics: %+v", got.Metrics)
	}
}

func TestNormalizeChallengeKey(t *testing.T) {
	cases := []struct {
		raw, fb, want string
	}{
		{"a-13", "", "chal:a-13"},
		{"chal:B-02", "", "chal:b-02"},
		{"", "解决 b-01（medium 1200）：企业门户渗透", "chal:b-01"},
		{"default", "[冲刺高分] 解决 b-03（flag_count=4）", "chal:b-03"},
		{"intent", "无题号的普通提示", ""},
		{"intent", "submit_flag(b-03) correct=true", "chal:b-03"},
		{"", "排查 CVE-2025-1234 和 UTF-8 编码问题", ""},
		{"task:2773", "", "task:2773"},
	}
	for _, tc := range cases {
		if got := NormalizeChallengeKey(tc.raw, tc.fb); got != tc.want {
			t.Fatalf("NormalizeChallengeKey(%q, %q) = %q, want %q", tc.raw, tc.fb, got, tc.want)
		}
	}
}
