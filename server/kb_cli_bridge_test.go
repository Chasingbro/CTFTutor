package server

import (
	"context"
	"testing"
)

// 外部 CLI 会话只写 agent_session_turns；知识包生成前的 activity 计数门禁必须被
// 投影打通，否则真解出的题永远拿不到 409 以外的结果。
func TestKBPackCLIBridgeUnblocksActivityGate(t *testing.T) {
	s, _ := newCTFTestServer(t)
	pg := s.m.pg
	suffix := serverUniqueSuffix()

	var expID, taskID, connID, sessID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('cli bridge gate') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name, description, goal, exploration_id, mode)
VALUES ($1,'cli bridge','cli bridge',$2,'solve') RETURNING id`, "cli-bridge-"+suffix, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, command)
VALUES ($1,'custom-cli','fixture-no-spawn') RETURNING id`, "cli-bridge-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO agent_sessions(connection_id, task_id, kind, runtime_kind)
VALUES ($1,$2,'cli','claude') RETURNING id`, connID, taskID).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.InsertAgentTurn(sessID, "assistant", "调用工具",
		[]byte(`[{"name":"Bash","input":"{\"command\":\"ls\"}"}]`), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM activity WHERE exploration_id=$1`, expID)
		_, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	before, err := pg.CountActivities(expID)
	if err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatalf("夹具应无内置轨迹，得到 %d 条", before)
	}

	imported, err := pg.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if imported != 1 {
		t.Fatalf("应导入 1 条 CLI 工具调用，得到 %d", imported)
	}
	after, err := pg.CountActivities(expID)
	if err != nil {
		t.Fatal(err)
	}
	if after == 0 {
		t.Fatal("投影后 activity 仍为 0，知识包门禁不会放行")
	}
}
