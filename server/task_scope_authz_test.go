package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// newTraineeToken 建一个真实学员账号（id != 1）并签发 token。种子任务归属
// 用户 1，所以这个 token 访问它必须拿到与「不存在」同样的 404。
func newTraineeToken(t *testing.T, s *Server) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: "t2", DisplayName: "t2", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestTaskScopeAuthz 覆盖「路径 id / ?task= / body id」三条入口：别人的任务一律
// 404，不暴露任务是否存在；同一批接口对 owner 仍然可用。
func TestTaskScopeAuthz(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://127.0.0.1:8080"},
	})
	tok := newTraineeToken(t, s)

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"control", "POST", "/api/tasks/" + taskID + "/control", map[string]any{"action": "pause"}},
		{"rerun-blocked", "POST", "/api/tasks/" + taskID + "/intents/rerun-blocked", nil},
		{"llm-chain", "PUT", "/api/tasks/" + taskID + "/llm", map[string]any{"llm_profile_ids": []any{}}},
		{"goals", "GET", "/api/tasks/" + taskID + "/goals", nil},
		{"constraints", "GET", "/api/tasks/" + taskID + "/constraints", nil},
		{"coverage", "GET", "/api/tasks/" + taskID + "/coverage", nil},
		{"delete-task", "DELETE", "/api/tasks/" + taskID, map[string]any{}},
		{"set-active", "POST", "/api/active", map[string]any{"id": taskID}},
		{"activity", "GET", "/api/exploration/activity?task=" + taskID, nil},
		{"tokens-by-model", "GET", "/api/llm/records/by-model?task=" + taskID, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := doAs(t, s, tok, c.method, c.path, c.body)
			if code != 404 {
				t.Fatalf("%s: want 404, got %d %v", c.name, code, out)
			}
		})
	}

	// tokenStats 保留「解析不到/越权 → 稳定空结构」的客户端契约（见
	// task_admission_test.go 的同名契约测试）：不给他人数据，也不因参数过期报错。
	t.Run("tokens-stable-shape", func(t *testing.T) {
		code, out := doAs(t, s, tok, "GET", "/api/exploration/tokens?task="+taskID, nil)
		if code != 200 {
			t.Fatalf("tokens: want 200, got %d %v", code, out)
		}
		if workers, _ := out["workers"].([]any); len(workers) != 0 {
			t.Fatalf("tokens leaked workers: %v", out)
		}
	})

	// dashboard 轮询不带 task：跟随活跃任务的语义保留，但活跃任务必须可见。
	t.Run("active-task-gate", func(t *testing.T) {
		code, out := doAs(t, s, tok, "GET", "/api/stats", nil)
		if code != 200 {
			t.Fatalf("trainee stats: want 200, got %d %v", code, out)
		}
		if _, leaked := out["exploration"]; leaked {
			t.Fatalf("trainee stats leaked the active task: %v", out)
		}
		code, out = doAs(t, s, tok, "GET", "/api/exploration/activity", nil)
		if code != 200 {
			t.Fatalf("trainee activity: want 200, got %d %v", code, out)
		}
		if items, _ := out["items"].([]any); len(items) != 0 {
			t.Fatalf("trainee activity leaked rows: %v", out)
		}
		if code, out := do("GET", "/api/stats", nil); code != 200 || out["exploration"] == nil {
			t.Fatalf("owner stats lost the active task: %d %v", code, out)
		}
	})

	// 批量接口按条回报，不能整批 500：越权那一条带 error，其余照常处理。
	t.Run("control-batch", func(t *testing.T) {
		code, out := doAs(t, s, tok, "POST", "/api/tasks/control/batch", map[string]any{
			"task_ids": []string{taskID}, "action": "pause",
		})
		if code != 200 {
			t.Fatalf("batch: want 200, got %d %v", code, out)
		}
		items, _ := out["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("batch items: %v", out)
		}
		item, _ := items[0].(map[string]any)
		if item["error"] != "task not found" {
			t.Fatalf("batch item: %v", item)
		}
	})

	// 同一批只读接口对 owner 仍然可用（404 只针对越权）。
	for _, c := range []struct{ name, path string }{
		{"goals", "/api/tasks/" + taskID + "/goals"},
		{"constraints", "/api/tasks/" + taskID + "/constraints"},
		{"coverage", "/api/tasks/" + taskID + "/coverage"},
	} {
		t.Run("owner-"+c.name, func(t *testing.T) {
			code, out := do("GET", c.path, nil)
			if code != 200 {
				t.Fatalf("owner %s: want 200, got %d %v", c.name, code, out)
			}
		})
	}

	// 任务级资产拦截/允许规则随退场计划删除：整组路由必须消失，对 owner 也是 404。
	t.Run("retired-intercept-rules-route", func(t *testing.T) {
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/tasks/" + taskID + "/intercept-rules"},
			{"POST", "/api/tasks/" + taskID + "/intercept-rules"},
			{"PUT", "/api/tasks/" + taskID + "/intercept-rules/1"},
			{"DELETE", "/api/tasks/" + taskID + "/intercept-rules/1"},
			{"POST", "/api/tasks/" + taskID + "/intercept-rules/1/toggle"},
		} {
			if code, out := do(c.method, c.path, nil); code != 404 {
				t.Fatalf("owner %s %s: want 404 (route retired), got %d %v", c.method, c.path, code, out)
			}
			if code, out := doAs(t, s, tok, c.method, c.path, nil); code != 404 {
				t.Fatalf("trainee %s %s: want 404 (route retired), got %d %v", c.method, c.path, code, out)
			}
		}
	})
}

// TestTaskScopeAuthzOwnedTask 确认校验只看归属，不看角色：任务改挂到学员名下后，
// 同一个 token 立刻可读。
func TestTaskScopeAuthzOwnedTask(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://127.0.0.1:8080"},
	})
	tok := newTraineeToken(t, s)
	trainee, err := s.m.pg.GetUserByUsername("t2")
	if err != nil || trainee == nil {
		t.Fatalf("trainee user: %v %v", trainee, err)
	}
	card, mode := db.ChallengeCard{Category: "web"}, "solve"
	if err := s.m.pg.SetTaskChallengeMeta(mustParseInt64(taskID), &card, &mode, &trainee.ID); err != nil {
		t.Fatal(err)
	}
	code, out := doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/goals", nil)
	if code != 200 {
		t.Fatalf("owned task: want 200, got %d %v", code, out)
	}
}
