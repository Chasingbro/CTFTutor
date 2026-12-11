package db

import "testing"

// 建题链路（P5）先给题卡写「来源段」（competition + challenge + unique_code，
// attempt_db_id=0），随后才由 attempt 绑定补上 attempt 引用。绑定必须认这个
// 半成品来源段为「未绑定」，否则 arena 题在 commit 之后永远绑不上 attempt。
func TestArenaBindingFillsCommitSourceSegment(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attempt := newArenaTestAttempt(t, d, accountID, "commit-src")
	task, err := d.CreateTask("arena commit source", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })

	// 前置：模拟 pull/commit 落卡的来源段（还没有 attempt）。
	card := ChallengeCard{Origin: "arena", Arena: &ArenaAttemptRef{
		CompetitionID: "comp-1", ChallengeID: "ch-1", UniqueCode: "UC-1",
	}}
	if err := d.SetTaskChallengeMeta(task.ID, &card, nil, nil); err != nil {
		t.Fatalf("write source segment: %v", err)
	}

	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attempt.ID,
		Bindings:  []ArenaBinding{{TaskID: task.ID, ChallengeID: "ch-1"}},
		Hosts:     []string{"198.51.100.21"},
	}); err != nil {
		t.Fatalf("bind after commit: %v", err)
	}
	got := arenaTaskCard(t, d, task.ID)
	if got == nil || got.AttemptDBID != attempt.ID {
		t.Fatalf("attempt 引用未补上: %+v", got)
	}
	// 来源段信息是 commit 写的，绑定不得抹掉。
	if got.CompetitionID != "comp-1" || got.UniqueCode != "UC-1" || got.ChallengeID != "ch-1" {
		t.Fatalf("来源段被改写: %+v", got)
	}

	// 已绑到 attempt 的卡仍然禁止改绑到另一个 attempt。
	other := newArenaTestAttempt(t, d, accountID, "commit-src-other")
	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: other.ID,
		Bindings:  []ArenaBinding{{TaskID: task.ID, ChallengeID: "ch-1"}},
		Hosts:     []string{"198.51.100.22"},
	}); err == nil {
		t.Fatal("已绑定的任务必须拒绝改绑")
	}
}
