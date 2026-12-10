package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// TestKBPackLifecycle_ExtractPublish 走完整链路：抽取 → review → 发布 → 已发布可被
// SearchPublishedKB 检索到。验证 C 的生产数据能真正进入「已发布知识库」。
func TestKBPackLifecycle_ExtractPublish(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	pg := m.pg

	var ownerID int64
	if err := pg.QueryRow(`INSERT INTO users(username, role, pass_hash) VALUES ('kbpack_owner','owner','x')
		ON CONFLICT (username) DO UPDATE SET role='owner' RETURNING id`).Scan(&ownerID); err != nil {
		t.Fatalf("owner: %v", err)
	}
	var expID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('拿 flag') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("exp: %v", err)
	}
	var taskID int64
	if err := pg.QueryRow(`INSERT INTO tasks(description, goal, exploration_id, mode, owner_id, status, name)
		VALUES ('d','拿 flag',$1,'solve',$2,'done','KB 题') RETURNING id`, expID, ownerID).Scan(&taskID); err != nil {
		t.Fatalf("task: %v", err)
	}
	// 每次运行用唯一标记，确保断言只命中本测试创建的步骤，不受残留数据干扰。
	marker := "kbmk_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := pg.Exec(`INSERT INTO exploration_nodes(exploration_id, kind, state, payload)
		VALUES ($1,'fact','confirmed',$2::jsonb)`, expID,
		`{"summary":"`+marker+` HugeGraph 反序列化 RCE","detail":"gremlin 注入可执行命令"}`); err != nil {
		t.Fatalf("node: %v", err)
	}
	if _, err := pg.Exec(`INSERT INTO activity(exploration_id, worker, kind, tool, summary, metadata)
		VALUES ($1,'w1','tool_use','Bash','运行 payload','{"input":"curl -d payload http://x"}')`, expID); err != nil {
		t.Fatalf("activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM kb_packs WHERE task_id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerID)
	})

	s := &Server{m: m, skillDir: t.TempDir()}
	pack, err := s.extractTaskKBPack(taskID)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if pack == nil || pack.Status != "review" {
		t.Fatalf("expected review pack, got %+v", pack)
	}
	if pack.Title != "KB 题" {
		t.Errorf("title mismatch: %q", pack.Title)
	}
	steps, err := pg.KBPackSteps(pack.ID)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if len(steps) < 2 {
		t.Fatalf("expected >=2 steps (fact+action), got %d", len(steps))
	}

	// 幂等：再次抽取返回同一个包，不新建。
	again, err := s.extractTaskKBPack(taskID)
	if err != nil || again.ID != pack.ID {
		t.Fatalf("extract not idempotent: %v id=%d want=%d", err, again.ID, pack.ID)
	}

	// 发布前不可检索（pack 为 review）：按本包唯一特征词限定，避免其他残留数据干扰。
	if before, _ := pg.SearchPublishedKB("", marker, 10); len(before.Steps) != 0 {
		t.Fatalf("review pack must not be searchable, got %d steps", len(before.Steps))
	}

	// 发布后应可检索到步骤。
	if ok, err := pg.SetKBPackStatus(pack.ID, "published"); err != nil || !ok {
		t.Fatalf("publish: ok=%v err=%v", ok, err)
	}
	after, err := pg.SearchPublishedKB("", marker, 10)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(after.Steps) == 0 {
		t.Fatalf("published pack steps should be searchable via SearchPublishedKB")
	}

	// 非法迁移：已发布的包不能再回 review。
	if _, err := pg.SetKBPackStatus(pack.ID, "review"); err == nil {
		t.Fatalf("published->review should be rejected")
	}
}

// TestKBPackHTTP_ExtractAndGet 用 httptest 走 HTTP 入口（owner 通过测试 Main 的固定 token）。
func TestKBPackHTTP_GetEmpty(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	// 不存在的任务返回 404 语义由 handler 明确定义；这里只验证路由可达且 JSON 结构正确。
	s := &Server{m: m}
	mux := http.NewServeMux()
	s.registerKBPackRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/999999999/kb-pack", nil)
	rec := httptest.NewRecorder()
	// 经 mux 派发，PathValue 才会被填充。
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view kbPackView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if view.Pack != nil || view.Steps == nil {
		t.Fatalf("expected nil pack + empty steps, got %+v", view)
	}
}
