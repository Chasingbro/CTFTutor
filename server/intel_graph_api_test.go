package server

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestIntelGraphAuthzAtomicityAndIsolation(t *testing.T) {
	s, doOwner := newCTFTestServer(t)

	// 创建 solve 题目与另一道对照题（用于跨图非法引用回滚测试）。
	taskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", HintBudget: 3},
	})
	otherTaskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", HintBudget: 3},
	})
	coachTaskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", HintBudget: 3},
	})

	taskID, _ := strconv.ParseInt(taskIDStr, 10, 64)
	otherTaskID, _ := strconv.ParseInt(otherTaskIDStr, 10, 64)
	task, _ := s.m.pg.GetTask(taskID)
	otherTask, _ := s.m.pg.GetTask(otherTaskID)
	store := s.m.pg.Exploration(task.ExplorationID)
	otherStore := s.m.pg.Exploration(otherTask.ExplorationID)

	factID, err := store.AddNode(db.KindFact, map[string]any{"summary": "发现 /login 入口"}, 0, db.StateFactConfirmed, "worker", nil)
	if err != nil {
		t.Fatalf("seed fact: %v", err)
	}
	probeFactID, err := store.AddNode(db.KindFact, map[string]any{"summary": "探针命中"}, 0, db.StateFactConfirmed, "probe", nil)
	if err != nil {
		t.Fatalf("seed probe fact: %v", err)
	}
	otherFactID, err := otherStore.AddNode(db.KindFact, map[string]any{"summary": "他题节点"}, 0, db.StateFactConfirmed, "worker", nil)
	if err != nil {
		t.Fatalf("seed other fact: %v", err)
	}

	// 1. coach 模式任务拒绝情报图写入（零干预挂起中的 coach）。
	code, _ := doOwner("POST", "/api/tasks/"+coachTaskIDStr+"/intel/guidance", map[string]any{
		"text": "不应写入 coach 任务",
	})
	if code != 400 {
		t.Fatalf("coach task guidance write should be 400, got %d", code)
	}

	// 2. 混入一个他图节点 ID 时，整事务回滚，节点与边零增长。
	beforeNodes, _ := store.Nodes(500)
	code, _ = doOwner("POST", "/api/tasks/"+taskIDStr+"/intel/guidance", map[string]any{
		"text":            "跨图测试",
		"target_node_ids": []int64{factID, otherFactID},
	})
	if code != 400 {
		t.Fatalf("cross-graph target must fail with 400, got %d", code)
	}
	afterNodes, _ := store.Nodes(500)
	if len(afterNodes) != len(beforeNodes) {
		t.Fatalf("cross-graph failure must roll back: before=%d after=%d", len(beforeNodes), len(afterNodes))
	}

	// 3. 正常锚定批注 + 物理隔离于 hint_gate 统计。
	code, out := doOwner("POST", "/api/tasks/"+taskIDStr+"/intel/guidance", map[string]any{
		"text":            "重点看 login 参数的 SQL 拼接",
		"target_node_ids": []int64{factID},
		"pinned":          true,
		"wake_planner":    false,
	})
	if code != 201 {
		t.Fatalf("add guidance failed: %d %v", code, out)
	}
	hints, _ := store.ListByKind(db.KindHint, 100)
	if len(hints) != 0 {
		t.Fatalf("guidance must stay isolated from kind=hint query domain, got %d hints", len(hints))
	}

	// 4. 受限 PATCH：禁止改 probe 节点，并发 expected_state 冲突返回 409。
	code, _ = doOwner("PATCH", "/api/tasks/"+taskIDStr+"/intel/nodes/"+strconv.FormatInt(probeFactID, 10), map[string]any{
		"state": "dismissed",
	})
	if code != 400 {
		t.Fatalf("probe node must be immutable (400), got %d", code)
	}
	code, _ = doOwner("PATCH", "/api/tasks/"+taskIDStr+"/intel/nodes/"+strconv.FormatInt(factID, 10), map[string]any{
		"expected_state": "hypothesis",
		"state":          "dismissed",
		"dismiss_reason": "版本不匹配",
	})
	if code != 409 {
		t.Fatalf("stale expected_state must return 409, got %d", code)
	}
	code, _ = doOwner("PATCH", "/api/tasks/"+taskIDStr+"/intel/nodes/"+strconv.FormatInt(factID, 10), map[string]any{
		"expected_state": "confirmed",
		"state":          "dismissed",
		"dismiss_reason": "已证伪：为静态假页面",
	})
	if code != 200 {
		t.Fatalf("valid dead-end patch should return 200, got %d", code)
	}

	// 5. GET /intel/graph 返回完整结构与统计。
	code, body := doOwner("GET", "/api/tasks/"+taskIDStr+"/intel/graph", nil)
	if code != 200 {
		t.Fatalf("get intel graph failed: %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	var resp struct {
		CanWrite bool           `json:"can_write"`
		Stats    map[string]int `json:"stats"`
	}
	_ = json.Unmarshal(raw, &resp)
	if !resp.CanWrite || resp.Stats["active_guidance"] != 1 || resp.Stats["dead_ends"] != 1 {
		t.Fatalf("unexpected intel graph summary: %+v", resp)
	}
}
