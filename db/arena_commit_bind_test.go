package db

import (
	"errors"
	"testing"
)

// 建题链路（P5）先给题卡写「来源段」（competition + challenge + unique_code，
// attempt_db_id=0），随后才由 attempt 绑定补上 attempt 引用。绑定必须认这个
// 半成品来源段为「未绑定」，否则 arena 题在 commit 之后永远绑不上 attempt。
func TestArenaBindingFillsCommitSourceSegment(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	// attempt 的比赛必须与题卡来源段同属一场比赛：0→非0 绑定会核验来源身份。
	attempt := arenaAttemptInCompetition(t, d, accountID, "comp-1", "commit-src")
	task := arenaSourceTask(t, d, "comp-1", "ch-1", "UC-1")

	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attempt.ID,
		Bindings:  []ArenaBinding{{TaskID: task, ChallengeID: "ch-1", UniqueCode: "UC-1"}},
		Hosts:     []string{"198.51.100.21"},
	}); err != nil {
		t.Fatalf("bind after commit: %v", err)
	}
	got := arenaTaskCard(t, d, task)
	if got == nil || got.AttemptDBID != attempt.ID {
		t.Fatalf("attempt 引用未补上: %+v", got)
	}
	// 来源段信息是 commit 写的，绑定不得抹掉。
	if got.CompetitionID != "comp-1" || got.UniqueCode != "UC-1" || got.ChallengeID != "ch-1" {
		t.Fatalf("来源段被改写: %+v", got)
	}

	// 已绑到 attempt 的卡仍然禁止改绑到另一个 attempt。
	other := arenaAttemptInCompetition(t, d, accountID, "comp-1", "commit-src-other")
	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: other.ID,
		Bindings:  []ArenaBinding{{TaskID: task, ChallengeID: "ch-1"}},
		Hosts:     []string{"198.51.100.22"},
	}); !errors.Is(err, ErrArenaTaskRebindForbidden) {
		t.Fatalf("已绑定的任务必须拒绝改绑，得到 %v", err)
	}
}

// TestArenaBindingRejectsSourceIdentityMismatch 覆盖 I2：0→非0 绑定必须核验来源
// 身份，比赛 / 题号 / unique_code 任一双方已知且不等即拒绝，且题卡与范围都不变。
func TestArenaBindingRejectsSourceIdentityMismatch(t *testing.T) {
	cases := []struct {
		name          string
		attemptComp   string
		cardComp      string
		cardChallenge string
		cardCode      string
		reqChallenge  string
		reqCode       string
	}{
		{
			name: "competition mismatch", attemptComp: "comp-b",
			cardComp: "comp-a", cardChallenge: "ch-1", cardCode: "UC-1",
			reqChallenge: "ch-1", reqCode: "UC-1",
		},
		{
			name: "challenge mismatch", attemptComp: "comp-1",
			cardComp: "comp-1", cardChallenge: "ch-a",
			reqChallenge: "ch-b",
		},
		{
			name: "unique_code mismatch", attemptComp: "comp-1",
			cardComp: "comp-1", cardChallenge: "ch-1", cardCode: "UC-A",
			reqChallenge: "ch-1", reqCode: "UC-B",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := openTestDB(t)
			defer d.Close()
			accountID := arenaTestAccount(t, d)
			attempt := arenaAttemptInCompetition(t, d, accountID, c.attemptComp, "src-"+uniqueSuffix())
			task := arenaSourceTask(t, d, c.cardComp, c.cardChallenge, c.cardCode)

			if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
				AttemptID: attempt.ID,
				Bindings: []ArenaBinding{{
					TaskID: task, ChallengeID: c.reqChallenge, UniqueCode: c.reqCode,
				}},
				Hosts: []string{"198.51.100.31"},
			}); !errors.Is(err, ErrArenaSourceMismatch) {
				t.Fatalf("来源冲突应返回 ErrArenaSourceMismatch，得到 %v", err)
			}
			assertArenaSourceUnbound(t, d, task, c.cardComp, c.cardChallenge, c.cardCode)
			if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
				t.Fatalf("冲突后残留 %d 行 scope: %v", len(rows), err)
			}
		})
	}
}

// TestArenaBindingMismatchRollsBackWholeBatch 覆盖「前一张成功、后一张冲突」：
// 冲突任务在批次中途也不能留下已绑定的前一张卡或任何范围行。
func TestArenaBindingMismatchRollsBackWholeBatch(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attempt := arenaAttemptInCompetition(t, d, accountID, "comp-1", "batch-"+uniqueSuffix())

	// task_id 升序加锁，先建的任务先处理：先成功绑定，再撞上另一场比赛的来源段。
	okTask := arenaSourceTask(t, d, "comp-1", "ch-1", "UC-1")
	badTask := arenaSourceTask(t, d, "comp-2", "ch-2", "UC-2")

	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attempt.ID,
		Bindings: []ArenaBinding{
			{TaskID: okTask, ChallengeID: "ch-1", UniqueCode: "UC-1"},
			{TaskID: badTask, ChallengeID: "ch-2", UniqueCode: "UC-2"},
		},
		Hosts: []string{"198.51.100.41"},
	}); !errors.Is(err, ErrArenaSourceMismatch) {
		t.Fatalf("批次内来源冲突应返回 ErrArenaSourceMismatch，得到 %v", err)
	}
	assertArenaSourceUnbound(t, d, okTask, "comp-1", "ch-1", "UC-1")
	assertArenaSourceUnbound(t, d, badTask, "comp-2", "ch-2", "UC-2")
	if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
		t.Fatalf("整批回滚后残留 %d 行 scope: %v", len(rows), err)
	}
}

// arenaAttemptInCompetition 建一个指定比赛的 active attempt（比赛 id 必须与题卡来源段
// 一致才能绑定）。
func arenaAttemptInCompetition(t *testing.T, d *DB, accountID int64, competitionID, tag string) ArenaAttempt {
	t.Helper()
	attempt, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: competitionID, AttemptRef: "att-" + tag,
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	return attempt
}

// arenaSourceTask 建一个带建题来源段（attempt_db_id=0）的任务。
func arenaSourceTask(t *testing.T, d *DB, competitionID, challengeID, uniqueCode string) int64 {
	t.Helper()
	task, err := d.CreateTask("arena source "+challengeID+" "+uniqueSuffix(), "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	card := ChallengeCard{Origin: "arena", Arena: &ArenaAttemptRef{
		CompetitionID: competitionID, ChallengeID: challengeID, UniqueCode: uniqueCode,
	}}
	if err := d.SetTaskChallengeMeta(task.ID, &card, nil, nil); err != nil {
		t.Fatalf("write source segment: %v", err)
	}
	return task.ID
}

// assertArenaSourceUnbound 断言被拒后题卡保持建题时的来源段、仍未绑定 attempt。
func assertArenaSourceUnbound(t *testing.T, d *DB, taskID int64, competitionID, challengeID, uniqueCode string) {
	t.Helper()
	card := arenaTaskCard(t, d, taskID)
	if card == nil {
		t.Fatalf("task #%d 来源段被删除", taskID)
	}
	if card.AttemptDBID != 0 {
		t.Fatalf("task #%d 被拒后仍写入了 attempt 引用: %+v", taskID, card)
	}
	if card.CompetitionID != competitionID || card.ChallengeID != challengeID || card.UniqueCode != uniqueCode {
		t.Fatalf("task #%d 来源段被改写: %+v", taskID, card)
	}
}
