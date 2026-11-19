package server

import (
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// ip 行存的是 Net，投影必须带上它；否则正常登记 IP 靶机的题会全部报「不在授权范围」。
func TestProbeScopeAllowMapsIPNet(t *testing.T) {
	rows := []db.TaskScope{
		{Kind: "ip", Net: "203.0.113.7/32"},
		{Kind: "cidr", Net: "10.0.0.0/24"},
		{Kind: "subdomain", Domain: "target.example"},
		{Kind: "keyword", Value: "kw"},
	}
	got := probeScopeAllow(rows)
	set := make(map[string]bool, len(got))
	for _, v := range got {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("allow entry is not a string: %#v", v)
		}
		set[s] = true
	}
	for _, want := range []string{"203.0.113.7/32", "10.0.0.0/24", "target.example", "kw"} {
		if !set[want] {
			t.Errorf("allow missing %q, got %v", want, got)
		}
	}
}

// 读取 task_scope 失败时必须覆盖定义自带的 scope，收紧为空白名单（只允许回环）。
func TestProbeScopeFailsClosedOnReadError(t *testing.T) {
	s := &Server{m: &Manager{}} // 未启用 asset store：Assets() == nil
	spec := map[string]any{
		"host":  "evil.example",
		"port":  80,
		"scope": []any{"evil.example"},
	}
	s.setProbeScope(spec, 1)
	got, ok := spec["scope"].([]any)
	if !ok {
		t.Fatalf("scope must be []any, got %#v", spec["scope"])
	}
	if len(got) != 0 {
		t.Fatalf("authored scope must be dropped on read error, got %v", got)
	}
}

// 题目定义里自带的 scope 必须在 AllowedTarget 之前被空白名单覆盖：即使数据库
// 正常但本任务没有 task_scope 行，也不能借定义里的 "8.8.8.8" 放行。
func TestProbeScopeRejectsAuthoredScope(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", HintBudget: 5, ShortestPath: 1},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "端口连通", Weight: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "port_open",
				"spec": map[string]any{"host": "8.8.8.8", "port": 80, "scope": []any{"8.8.8.8"}},
			})},
		},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/probes/c1/run", nil)
	if code != 200 {
		t.Fatalf("run probe: %d %v", code, out)
	}
	if pass, _ := out["pass"].(bool); pass {
		t.Fatalf("authored scope must not authorize the target: %v", out)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "不在授权范围") {
		t.Fatalf("want scope rejection, got %v", out)
	}
}
