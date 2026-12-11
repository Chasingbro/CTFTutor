package db

import "testing"

func TestTaskKBBHitsAggregate(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	const taskID = int64(9000001) // 专用测试 task id
	_, _ = d.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID)
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID) })

	if e := d.InsertTaskKBNodeHits(taskID, []string{"t004-ssti-engine-detect", "t001-php-pop-chain"}); e != nil {
		t.Fatalf("ins1: %v", e)
	}
	if e := d.InsertTaskKBNodeHits(taskID, []string{"t004-ssti-engine-detect"}); e != nil {
		t.Fatalf("ins2: %v", e)
	}

	stats, err := d.TaskKBNodeHitStats(taskID)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	byID := map[string]int{}
	for _, s := range stats {
		byID[s.NodeID] = s.Calls
	}
	if byID["t004-ssti-engine-detect"] != 2 {
		t.Fatalf("ssti hits = %d, want 2", byID["t004-ssti-engine-detect"])
	}
	if byID["t001-php-pop-chain"] != 1 {
		t.Fatalf("php hits = %d, want 1", byID["t001-php-pop-chain"])
	}
	// 降序：ssti 在前
	if stats[0].NodeID != "t004-ssti-engine-detect" {
		t.Fatalf("not sorted desc: %s", stats[0].NodeID)
	}
}

func TestSkillStatsByTask(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	const taskID = int64(9000002)
	_, _ = d.Exec(`DELETE FROM skill_usage WHERE task_id=$1`, taskID)
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM skill_usage WHERE task_id=$1`, taskID) })

	_ = d.InsertSkillUsage(&SkillUsage{Skill: "ctf-web", TaskID: taskID, Found: true})
	_ = d.InsertSkillUsage(&SkillUsage{Skill: "ctf-web", TaskID: taskID, Found: true})
	_ = d.InsertSkillUsage(&SkillUsage{Skill: "ctf-pwn", TaskID: taskID, Found: true})

	stats, err := d.SkillStatsByTask(taskID)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	by := map[string]int{}
	for _, s := range stats {
		by[s.Skill] = s.Calls
	}
	if by["ctf-web"] != 2 || by["ctf-pwn"] != 1 {
		t.Fatalf("skill counts = %+v", by)
	}
	if stats[0].Skill != "ctf-web" {
		t.Fatalf("not sorted desc: %s", stats[0].Skill)
	}
}
