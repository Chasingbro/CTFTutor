package server

import (
	"strconv"
	"testing"
)

// 回归：Top-5 面板的状态与「运行中占用」必须和列表页同口径。DB 的 status 列只在终态
// 与显式置位时写，引擎没在跑的任务停在 running 时，面板不得显示成运行中。
func TestTokenOverviewUsesDerivedTaskStatus(t *testing.T) {
	s, do := newCTFTestServer(t)
	task, err := s.m.pg.CreateTask("token-overview", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO activity(exploration_id, worker, kind, summary, input_tokens, output_tokens, cache_read_tokens)
		VALUES ($1,'worker','result','r',1000,200,800)`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE tasks SET status='running' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}

	code, out := do("GET", "/api/ctf/tokens/overview", nil)
	if code != 200 {
		t.Fatalf("overview = %d %v", code, out)
	}
	top, _ := out["top_tasks"].([]any)
	var row map[string]any
	for _, raw := range top {
		if item, _ := raw.(map[string]any); item["task_id"] == strconv.FormatInt(task.ID, 10) {
			row = item
		}
	}
	if row == nil {
		t.Fatalf("top_tasks 未包含本任务: %v", out["top_tasks"])
	}
	if row["status"] != "created" {
		t.Fatalf("引擎未启动时不得显示 running: %v", row)
	}
	if got, _ := out["running_tasks_tokens"].(float64); got != 0 {
		t.Fatalf("running_tasks_tokens = %v, want 0", out["running_tasks_tokens"])
	}
}
