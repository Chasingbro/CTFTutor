package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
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

// TestKBPackHTTP_AuthRequired 无 token 访问知识包路由必须 401，且不泄漏任务存在性。
// 越权（他人任务）由 TestKBPackHTTP_CrossUserDenied 覆盖。
func TestKBPackHTTP_AuthRequired(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m}
	mux := http.NewServeMux()
	s.registerKBPackRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/999999999/kb-pack", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-token GET = %d %v, want 401", rec.Code, rec.Body.String())
	}
}

// TestKBPackHTTP_CrossUserDenied 学员用他人任务 id 读取知识包必须 404（不泄漏存在性），
// 本人无主任务的 GET 返回空视图 200。
func TestKBPackHTTP_CrossUserDenied(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	// 学员 A 建一个任务。
	a, aTok := spOwner(t, s, "kb-a")
	var expID int64
	if err := s.m.pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('g') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("exp: %v", err)
	}
	var taskID int64
	if err := s.m.pg.QueryRow(`INSERT INTO tasks(description,goal,exploration_id,mode,owner_id,status,name)
		VALUES ('d','g',$1,'solve',$2,'done','KB 越权题') RETURNING id`, expID, a.ID).Scan(&taskID); err != nil {
		t.Fatalf("task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = s.m.pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	// 学员 B（非 owner）访问 A 的任务 → 404（owner 会直通，故必须用学员角色）。
	bu, err := s.m.pg.CreateUser(db.User{Username: "kb-b-" + serverUniqueSuffix(), DisplayName: "kb-b", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatalf("create trainee: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, bu.ID) })
	bTok, err := signJWTFor(s.jwtKey, bu)
	if err != nil {
		t.Fatalf("sign trainee token: %v", err)
	}
	code, _ := spCall(t, s, bTok, "GET", "/api/tasks/"+itoa64(taskID)+"/kb-pack", nil)
	if code != http.StatusNotFound {
		t.Fatalf("cross-user GET = %d, want 404", code)
	}

	// A 本人访问 → 200（尚无知识包，返回空视图）。
	code, out := spCall(t, s, aTok, "GET", "/api/tasks/"+itoa64(taskID)+"/kb-pack", nil)
	if code != http.StatusOK {
		t.Fatalf("owner GET = %d %v, want 200", code, out)
	}
	if pk, _ := out["pack"]; pk != nil {
		t.Fatalf("expected nil pack, got %v", out["pack"])
	}
}
