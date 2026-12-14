package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// TestTaskKBHitsAPI 验证：需登录；返回技能命中与节点命中，total 为二者之和。
func TestTaskKBHitsAPI(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner, tok := spOwner(t, s, "kbhits")

	var expID, taskID int64
	_ = s.m.pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('g') RETURNING id`).Scan(&expID)
	_ = s.m.pg.QueryRow(`INSERT INTO tasks(description,goal,exploration_id,mode,owner_id,status,name) VALUES ('d','g',$1,'solve',$2,'done','命中题') RETURNING id`, expID, owner.ID).Scan(&taskID)
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID)
		_, _ = s.m.pg.Exec(`DELETE FROM skill_usage WHERE task_id=$1`, taskID)
		_, _ = s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = s.m.pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	// 造数据：技能 ctf-web ×2（1 次显式 invoke + 1 次 kb_search 检索命中）、节点 t004 ×1
	_ = s.m.pg.InsertSkillUsage(&db.SkillUsage{Skill: "ctf-web", TaskID: taskID, Found: true, Source: "invoke"})
	_ = s.m.pg.InsertSkillUsage(&db.SkillUsage{Skill: "ctf-web", TaskID: taskID, Found: true, Source: "kb_search"})
	_ = s.m.pg.UpsertKBNode(db.KBNode{ID: "t004-ssti-engine-detect", Name: "SSTI 引擎识别", Category: "web", Kind: "technique", Status: "published"})
	_ = s.m.pg.InsertTaskKBNodeHits(taskID, []string{"t004-ssti-engine-detect"})

	code, out := spCall(t, s, tok, "GET", "/api/tasks/"+itoa64(taskID)+"/kb-hits", nil)
	if code != 200 {
		t.Fatalf("kb-hits = %d %v", code, out)
	}
	if total, _ := out["total"].(float64); total != 3 {
		t.Fatalf("total = %v, want 3 (skill2+node1)", out["total"])
	}
	sk, _ := out["skill_hits"].([]any)
	nh, _ := out["node_hits"].([]any)
	if len(sk) != 1 || len(nh) != 1 {
		t.Fatalf("skill_hits=%d node_hits=%d", len(sk), len(nh))
	}
	s0 := sk[0].(map[string]any)
	if s0["skill"] != "ctf-web" || s0["calls"].(float64) != 2 || s0["invoke_calls"].(float64) != 1 || s0["search_calls"].(float64) != 1 {
		t.Fatalf("skill row = %v", s0)
	}
	n0 := nh[0].(map[string]any)
	if n0["name"] != "SSTI 引擎识别" || n0["calls"].(float64) != 1 {
		t.Fatalf("node row = %v", n0)
	}
	// 无 token 401
	if code, _ := spCall(t, s, "", "GET", "/api/tasks/"+itoa64(taskID)+"/kb-hits", nil); code != 401 {
		t.Fatalf("no-token = %d, want 401", code)
	}
}
