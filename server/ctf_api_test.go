package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// newCTFTestServer 建一个带 owner 的测试服务器与 API 调用闭包。
// 题目用 m.CreateTask 直接建（不走 POST /api/tasks），后者会启动后台引擎，
// 与测试的 TempDir 清理相互干扰。
func newCTFTestServer(t *testing.T) (*Server, func(method, path string, body any) (int, map[string]any)) {
	t.Helper()
	// 数据目录不交给 t.TempDir()：Manager 的后台 goroutine 可能还在写文件，
	// t.TempDir 的清理会与之竞争并报 "directory not empty"（不是断言失败）。
	// 这里自己管理：先关 Manager，再删目录。
	dataDir, err := os.MkdirTemp("", "ctf-srv-*")
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(dataDir, "")
	if err != nil {
		_ = os.RemoveAll(dataDir)
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() {
		_ = m.Close()
		_ = os.RemoveAll(dataDir)
	})
	td := t.TempDir()
	s := New(context.Background(), m, td, td, td)
	_ = m.pg.EnsureOwnerUser()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	return s, do
}

func TestHintGateRules(t *testing.T) {
	cases := []struct {
		name    string
		gate    HintGate
		level   int
		wantErr bool
		missing int
	}{
		{"L1 fresh", HintGate{Budget: 5}, 1, false, 0},
		{"skip L2", HintGate{Budget: 5}, 2, true, 1},
		{"skip L3", HintGate{Budget: 5}, 3, true, 2},
		{"L2 after L1", HintGate{Budget: 5, Consumed: []int{1}}, 2, false, 0},
		{"L3 after L2", HintGate{Budget: 5, Consumed: []int{1, 2}}, 3, false, 0},
		{"L4 needs confirm", HintGate{Budget: 5, Consumed: []int{1, 2, 3}}, 4, true, 0},
		{"budget exhausted", HintGate{Budget: 2, Consumed: []int{1, 2}}, 3, true, 0},
		{"bad level", HintGate{Budget: 5}, 5, true, 0},
	}
	for _, c := range cases {
		err := c.gate.Check(c.level)
		if c.wantErr && err == nil {
			t.Errorf("%s: expected rejection", c.name)
		}
		if !c.wantErr && err != nil {
			t.Errorf("%s: unexpected rejection: %v", c.name, err)
		}
		if err != nil && err.Missing != c.missing {
			t.Errorf("%s: missing = %d, want %d", c.name, err.Missing, c.missing)
		}
	}
	// 预算耗尽要标记 exhausted，前端据此显示「本题提示已用尽」。
	err := (HintGate{Budget: 1, Consumed: []int{1}}).Check(1)
	if err == nil || !err.Exhausted {
		t.Fatalf("exhausted flag missing: %+v", err)
	}
	// L4 显式确认后允许（前提已到 L3）。
	if err := (HintGate{Budget: 5, Consumed: []int{1, 2, 3}}).ConfirmL4(); err != nil {
		t.Fatalf("L4 with confirmation should pass: %v", err)
	}
	if err := (HintGate{Budget: 5, Consumed: []int{1, 2}}).ConfirmL4(); err == nil {
		t.Fatal("L4 before L3 must be rejected")
	}
}

func TestHintCapSummary(t *testing.T) {
	g := HintGate{Budget: 5, Consumed: []int{1, 2, 3, 4}, SawL4: true}
	sum := g.summary()
	if sum["max_level"] != 4 || sum["cci_cap"] != 40 || sum["exhausted"] != false {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	g2 := HintGate{Budget: 2, Consumed: []int{1, 2}}
	if g2.summary()["cci_cap"] != 40 {
		t.Fatalf("exhausted budget should cap CCI: %+v", g2.summary())
	}
}

// 完整链路：建题 → 写 checkpoint → 跑探针 → checkpoint 变绿 → 评分不再报错。
func TestProbeFlowEndToEnd(t *testing.T) {
	s, do := newCTFTestServer(t)

	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", HintBudget: 5, ShortestPath: 2},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "解出明文", Weight: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "flag.txt"},
			})},
		},
	})

	code, out := do("GET", "/api/tasks/"+taskID+"/checkpoints", nil)
	if code != 200 {
		t.Fatalf("list checkpoints: %d %v", code, out)
	}
	cps, _ := out["checkpoints"].([]any)
	if len(cps) != 1 {
		t.Fatalf("want 1 checkpoint, got %v", out)
	}
	if pass, _ := cps[0].(map[string]any)["pass"].(bool); pass {
		t.Fatalf("checkpoint must start red: %v", cps[0])
	}

	// 什么都不做 → 探针保持红（无误报）。
	code, out = do("POST", "/api/tasks/"+taskID+"/probes/c1/run", nil)
	if code != 200 {
		t.Fatalf("run probe: %d %v", code, out)
	}
	if pass, _ := out["pass"].(bool); pass {
		t.Fatalf("empty workspace must stay red: %v", out)
	}

	// 放入产物后重跑 → 变绿并写 checkpoint fact。
	if err := writeTestFile(t, s, taskID, "flag.txt", "flag{probe_ok}"); err != nil {
		t.Fatal(err)
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/probes/c1/run", nil)
	if code != 200 || out["pass"] != true {
		t.Fatalf("probe should pass after artifact: code=%d %v", code, out)
	}

	// 评分现在应有结果，且 C 项 > 0。
	code, out = do("GET", "/api/tasks/"+taskID+"/score", nil)
	if code != 200 {
		t.Fatalf("score: %d %v", code, out)
	}
	sc, _ := out["score"].(map[string]any)
	if c, _ := sc["c"].(float64); c <= 0 {
		t.Fatalf("coverage should be > 0: %v", sc)
	}
}

// seedOpts 是 seedChallenge 的输入。
type seedOpts struct {
	Mode        string
	Card        db.ChallengeCard
	Checkpoints []db.Checkpoint
}

// seedChallenge 直接落库建题并写 CTF 元数据，返回 task id 字符串。
func seedChallenge(t *testing.T, s *Server, opts seedOpts) string {
	t.Helper()
	task, err := s.m.CreateTask("ctf test", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if id, err := strconv.ParseInt(task.ID, 10, 64); err == nil {
			_ = s.m.pg.DeleteTask(id)
		}
	})
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	ownerID := int64(1)
	mode := opts.Mode
	opts.Card.CheckpointTotal = len(opts.Checkpoints)
	if err := s.m.pg.SetTaskChallengeMeta(id, &opts.Card, &mode, &ownerID); err != nil {
		t.Fatal(err)
	}
	if len(opts.Checkpoints) > 0 {
		if err := s.m.pg.ReplaceCheckpoints(id, opts.Checkpoints); err != nil {
			t.Fatal(err)
		}
	}
	return task.ID
}

func probeJSON(v map[string]any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// writeTestFile 把产物直接放进任务工作目录，模拟选手解出文件。
func writeTestFile(t *testing.T, s *Server, taskID, name, content string) error {
	t.Helper()
	dir := s.taskWorkDir(mustParseInt64(taskID))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
}

func TestHintGateHTTP(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", HintBudget: 2},
	})
	code := 0
	var out map[string]any
	// 跳级被拒且说明还差几级。
	code, out = do("POST", "/api/tasks/"+taskID+"/hint-gate/request", map[string]any{
		"level": 2, "text": "skip", "unlocks": []string{"c1"},
	})
	if code != 409 {
		t.Fatalf("skip should be 409, got %d %v", code, out)
	}
	if missing, _ := out["missing"].(float64); missing != 1 {
		t.Fatalf("missing = %v, want 1", out["missing"])
	}
	// 不绑定 checkpoint 的 hint 被拒。
	code, _ = do("POST", "/api/tasks/"+taskID+"/hint-gate/request", map[string]any{
		"level": 1, "text": "no binding",
	})
	if code != 400 {
		t.Fatalf("unbound hint should be 400, got %d", code)
	}
	// 正常 L1 通过。
	code, out = do("POST", "/api/tasks/"+taskID+"/hint-gate/request", map[string]any{
		"level": 1, "text": "先看题型", "unlocks": []string{"c1"},
	})
	if code != 201 {
		t.Fatalf("L1 should pass: %d %v", code, out)
	}
	// 用掉第二级后预算耗尽。
	code, _ = do("POST", "/api/tasks/"+taskID+"/hint-gate/request", map[string]any{
		"level": 2, "text": "技术点", "unlocks": []string{"c2"},
	})
	if code != 201 {
		t.Fatalf("L2 should pass: %d", code)
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/hint-gate/request", map[string]any{
		"level": 3, "text": "命令骨架", "unlocks": []string{"c3"},
	})
	if code != 409 || out["exhausted"] != true {
		t.Fatalf("budget should be exhausted: %d %v", code, out)
	}
}

// 完整闭环：checkpoint 命中 → 评分可复算 → 诊断带行号 → 复盘一页四格。
func TestScoreDiagnosisReviewChain(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "misc", HintBudget: 5, ShortestPath: 1},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "解出明文", Weight: 1, Concept: "file-carving",
				Probe: probeJSON(map[string]any{"id": "c1", "type": "file_exists",
					"spec": map[string]any{"path": "out.txt"}})},
			{ID: "c2", Title: "拿到 flag", Weight: 2,
				Probe: probeJSON(map[string]any{"id": "c2", "type": "file_exists",
					"spec": map[string]any{"path": "flag.txt"}})},
		},
	})

	// 未命中时评分可用、C=0。
	code, out := do("GET", "/api/tasks/"+taskID+"/score", nil)
	if code != 200 {
		t.Fatalf("score: %d %v", code, out)
	}
	sc := out["score"].(map[string]any)
	if c := sc["c"].(float64); c != 0 {
		t.Fatalf("initial C should be 0: %v", sc)
	}
	first := sc["cci"].(float64)

	// 同轨迹算两次，分数差 = 0（G3）。
	_, out2 := do("GET", "/api/tasks/"+taskID+"/score", nil)
	if again := out2["score"].(map[string]any)["cci"].(float64); again != first {
		t.Fatalf("score not deterministic: %v vs %v", first, again)
	}

	// 放入产物并跑探针 → c1 变绿。
	if err := writeTestFile(t, s, taskID, "out.txt", "the secret payload"); err != nil {
		t.Fatal(err)
	}
	if code, out := do("POST", "/api/tasks/"+taskID+"/probes/c1/run", nil); code != 200 || out["pass"] != true {
		t.Fatalf("c1 probe: %d %v", code, out)
	}

	_, out = do("GET", "/api/tasks/"+taskID+"/score", nil)
	sc = out["score"].(map[string]any)
	if c := sc["c"].(float64); c <= 0 {
		t.Fatalf("C should rise after hit: %v", sc)
	}
	if sc["cci"].(float64) <= first {
		t.Fatalf("CCI should rise: %v vs %v", sc["cci"], first)
	}

	// 诊断必须引用轨迹行号或给出明确类型。
	code, out = do("GET", "/api/tasks/"+taskID+"/diagnosis", nil)
	if code != 200 {
		t.Fatalf("diagnosis: %d %v", code, out)
	}
	diag := out["diagnosis"].(map[string]any)
	if diag["type"] == "" || diag["label"] == "" {
		t.Fatalf("diagnosis incomplete: %v", diag)
	}

	// 复盘：一页四格。
	code, out = do("GET", "/api/tasks/"+taskID+"/review-report", nil)
	if code != 200 {
		t.Fatalf("review: %d %v", code, out)
	}
	md, _ := out["markdown"].(string)
	for _, want := range []string{"复盘", "CCI", "你走到了哪", "你差在哪一步", "补什么"} {
		if !strings.Contains(md, want) {
			t.Fatalf("review missing %q:\n%s", want, md)
		}
	}
	// 复盘必须能追溯到 checkpoint。
	if !strings.Contains(md, "✓ c1") || !strings.Contains(md, "✗ c2") {
		t.Fatalf("review should show checkpoint hits:\n%s", md)
	}
}

// 薄弱点 top3 必须能追溯到具体 checkpoint（验收项）。
func TestWeaknessTopTracesToCheckpoints(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", HintBudget: 5},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "a", Concept: "ssrf-basic"},
			{ID: "c2", Title: "b", Concept: "sqli-basic"},
		},
	})
	code, out := do("GET", "/api/review/weakness", nil)
	if code != 200 {
		t.Fatalf("weakness: %d %v", code, out)
	}
	weak, _ := out["weak"].([]any)
	if len(weak) == 0 {
		t.Fatalf("expected weak nodes: %v", out)
	}
	// owner 视角查全量任务，列表里可能混有其他测试遗留的 task，所以每条断言
	// 聚焦「本测试的 concept 存在，且 ref 形如 <task>:<checkpoint>」。
	var ours map[string]any
	for _, w := range weak {
		if m, ok := w.(map[string]any); ok && m["concept"] == "ssrf-basic" {
			ours = m
			break
		}
	}
	if ours == nil {
		t.Fatalf("expected our concept in weak list: %v", weak)
	}
	refs, _ := ours["checkpoints"].([]any)
	if len(refs) == 0 {
		t.Fatalf("weak node must trace to checkpoints: %v", ours)
	}
	ref := refs[0].(string)
	parts := strings.SplitN(ref, ":", 2)
	if len(parts) != 2 || parts[0] != taskID || parts[1] != "c1" {
		t.Fatalf("ref should encode <task>:<checkpoint>, got %q", ref)
	}
}
