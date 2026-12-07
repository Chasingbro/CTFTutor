package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// 独立性是硬门禁：配置缺失、解题 profile 不明、双方同一 profile 都必须拒绝；
// 只有「配置齐、解题集非空、reviewer 不在其中」才放行。
func TestReviewerIndependence(t *testing.T) {
	if err := reviewerIndependence(true, []int64{3, 4}, 5); err != nil {
		t.Fatalf("不同 profile 应放行: %v", err)
	}
	if err := reviewerIndependence(true, []int64{3, 4}, 3); err == nil {
		t.Fatal("相同 profile 必须拒绝")
	}
	if err := reviewerIndependence(false, nil, 5); err == nil {
		t.Fatal("缺少 reviewer 配置必须拒绝")
	}
	if err := reviewerIndependence(true, nil, 5); err == nil {
		t.Fatal("无法确定解题 profile 必须拒绝")
	}
}

// 解析是整批的唯一闸口：非数组、零发现、字段缺失都让整批失败；超量只留前 3 条。
func TestParseRetroFindings(t *testing.T) {
	t.Run("合法数组", func(t *testing.T) {
		raw := `[{"pattern":"先猜题型再看响应","category":"web","evidence_attempt_ids":[11,12],
			"counter_evidence":"无","edit":{"skill":"ctf-web","section":"侦察","patch":"先请求 /robots.txt"},
			"confidence":0.7,"rerun_task_ids":[21]}]`
		got, err := parseRetroFindings(raw)
		if err != nil {
			t.Fatalf("合法输出应解析成功: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("发现数=%d, want 1", len(got))
		}
		f := got[0]
		if f.Pattern != "先猜题型再看响应" || f.Category != "web" {
			t.Fatalf("字段解析错误: %+v", f)
		}
		if len(f.EvidenceAttemptIDs) != 2 || f.EvidenceAttemptIDs[0] != 11 || f.EvidenceAttemptIDs[1] != 12 {
			t.Fatalf("evidence_attempt_ids 解析错误: %v", f.EvidenceAttemptIDs)
		}
		if f.Edit.Skill != "ctf-web" || f.Edit.Section != "侦察" || f.Edit.Patch != "先请求 /robots.txt" {
			t.Fatalf("edit 解析错误: %+v", f.Edit)
		}
		if f.Confidence != 0.7 {
			t.Fatalf("confidence=%v, want 0.7", f.Confidence)
		}
		if len(f.RerunTaskIDs) != 1 || f.RerunTaskIDs[0] != 21 {
			t.Fatalf("rerun_task_ids 解析错误: %v", f.RerunTaskIDs)
		}
	})

	t.Run("非法 JSON 必须报错", func(t *testing.T) {
		cases := map[string]string{
			"对象而非数组":   `{"pattern":"x"}`,
			"裸文本":      `建议先看源码`,
			"字段类型错":    `[{"pattern":1,"category":"web"}]`,
			"空数组":      `[]`,
			"数组后有多余内容": `[] [{"pattern":"x"}]`,
		}
		for name, raw := range cases {
			if _, err := parseRetroFindings(raw); err == nil {
				t.Fatalf("%s：应报错而不是当作空批通过", name)
			}
		}
	})

	t.Run("字段缺失或越界必须报错", func(t *testing.T) {
		cases := map[string]string{
			"缺 pattern":     `[{"pattern":"","category":"web","edit":{"skill":"ctf-web"}}]`,
			"缺 category":    `[{"pattern":"p","category":" ","edit":{"skill":"ctf-web"}}]`,
			"缺 skill":       `[{"pattern":"p","category":"web","edit":{"section":"x","patch":"y"}}]`,
			"confidence 越界": `[{"pattern":"p","category":"web","edit":{"skill":"ctf-web"},"confidence":1.5}]`,
			"证据编号非正":        `[{"pattern":"p","category":"web","edit":{"skill":"ctf-web"},"evidence_attempt_ids":[0]}]`,
		}
		for name, raw := range cases {
			if _, err := parseRetroFindings(raw); err == nil {
				t.Fatalf("%s：应报错", name)
			}
		}
	})

	t.Run("超过 3 条只留前 3 条", func(t *testing.T) {
		var items []string
		for i := 1; i <= 5; i++ {
			items = append(items, fmt.Sprintf(`{"pattern":"p%d","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5}`, i))
		}
		got, err := parseRetroFindings("[" + strings.Join(items, ",") + "]")
		if err != nil {
			t.Fatalf("超量输出应截断而不是报错: %v", err)
		}
		if len(got) != retroMaxFindings {
			t.Fatalf("发现数=%d, want %d", len(got), retroMaxFindings)
		}
		for i, f := range got {
			if want := fmt.Sprintf("p%d", i+1); f.Pattern != want {
				t.Fatalf("第 %d 条 pattern=%q, want %q", i, f.Pattern, want)
			}
		}
	})

	// 第 4 条起本来就会被丢掉，它残缺不该让前 3 条可用建议整批失败。
	t.Run("截断之后才校验", func(t *testing.T) {
		raw := `[
			{"pattern":"p1","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5},
			{"pattern":"p2","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5},
			{"pattern":"p3","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5},
			{"pattern":"","category":"","edit":{},"confidence":9}]`
		got, err := parseRetroFindings(raw)
		if err != nil {
			t.Fatalf("第 4 条残缺不该拖垮整批: %v", err)
		}
		if len(got) != retroMaxFindings {
			t.Fatalf("发现数=%d, want %d", len(got), retroMaxFindings)
		}
	})

	t.Run("前 3 条内仍逐条校验", func(t *testing.T) {
		raw := `[
			{"pattern":"p1","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5},
			{"pattern":"","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5},
			{"pattern":"p3","category":"web","edit":{"skill":"ctf-web"},"confidence":0.5}]`
		if _, err := parseRetroFindings(raw); err == nil {
			t.Fatal("前 3 条内的不合法发现仍应整批失败")
		}
	})

	// confidence 缺字段说明模型没按契约输出；显式 0 是合法的低置信度。
	t.Run("confidence 缺失与显式 0", func(t *testing.T) {
		_, err := parseRetroFindings(`[{"pattern":"p","category":"web","edit":{"skill":"s"}}]`)
		if err == nil || !strings.Contains(err.Error(), "confidence missing") {
			t.Fatalf("缺 confidence 必须整批报错, got %v", err)
		}
		got, err := parseRetroFindings(`[{"pattern":"p","category":"web","edit":{"skill":"s"},"confidence":0}]`)
		if err != nil {
			t.Fatalf("显式 confidence=0 应通过: %v", err)
		}
		if len(got) != 1 || got[0].Confidence != 0 {
			t.Fatalf("confidence=0 解析错误: %+v", got)
		}
	})
}

// 解题 profile 从批次尝试反查：COALESCE 优先 active_llm_profile_id，
// 同一 profile 只算一次，空 task_id / 其他批次的尝试不参与。
func TestSolverProfileIDs(t *testing.T) {
	s := newRetroReviewerTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	profile := func(tag string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model)
			VALUES($1,'openai','m') RETURNING id`, "retro-"+tag+"-"+suffix).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		return id
	}
	solverA := profile("solver-a")
	solverB := profile("solver-b")
	unused := profile("unused")

	task := func(tag string, llm, active *int64) int64 {
		var expID, id int64
		if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro solver') RETURNING id`).Scan(&expID); err != nil {
			t.Fatal(err)
		}
		if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,mode,llm_profile_id,active_llm_profile_id)
			VALUES($1,'retro','retro',$2,'solve',$3,$4) RETURNING id`, "retro-"+tag+"-"+suffix, expID, llm, active).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, id)
			_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		})
		return id
	}
	noProfileTask := task("none", nil, nil)
	onlyLLMTask := task("llm", &solverA, nil)
	activeWinsTask := task("active", &solverA, &solverB)
	bothSameTask := task("same", &solverB, &solverB)

	var connID int64
	if err := pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command)
		VALUES($1,'claude-cli','claude -p') RETURNING id`, "retro-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	batch := func(title, strategy string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO evaluation_batches(title,status,connection_id,runtime_kind,
				max_concurrency,max_attempts,attempt_timeout_seconds,strategy)
			VALUES($1,'completed',$2,'cli',1,1,60,$3) RETURNING id`, title+"-"+suffix, connID, strategy).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, id) })
		return id
	}
	batchID := batch("solver-profiles", "planner_worker")
	otherBatch := batch("solver-profiles-other", "planner_worker")

	item := func(b int64, ordinal int) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO evaluation_items(batch_id,ordinal,name) VALUES($1,$2,'item') RETURNING id`,
			b, ordinal).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	attempt := func(b, itemID int64, no int, taskID *int64) {
		if _, err := pg.Exec(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,task_id,status)
			VALUES($1,$2,$3,$4,'failed')`, b, itemID, no, taskID); err != nil {
			t.Fatal(err)
		}
	}
	// 空 task_id 的尝试不提供解题 profile。
	attempt(batchID, item(batchID, 1), 1, nil)
	attempt(batchID, item(batchID, 2), 1, &noProfileTask)
	attempt(batchID, item(batchID, 3), 1, &onlyLLMTask)
	attempt(batchID, item(batchID, 4), 1, &activeWinsTask)
	attempt(batchID, item(batchID, 5), 1, &bothSameTask)
	// 其他批次的尝试不得混入。
	attempt(otherBatch, item(otherBatch, 1), 1, &onlyLLMTask)

	got, err := solverProfileIDs(pg, batchID)
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{solverA, solverB}
	if len(got) != len(want) {
		t.Fatalf("解题 profile=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("解题 profile=%v, want %v（应按 id 升序去重）", got, want)
		}
	}
	for _, id := range got {
		if id == unused {
			t.Fatal("未出现在尝试里的 profile 不应算作解题方")
		}
	}

	// 空批次必须返回空集（由 reviewerIndependence 判失败），而不是凭全局配置猜一个。
	emptyBatch := batch("solver-profiles-empty", "planner_worker")
	none, err := solverProfileIDs(pg, emptyBatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Fatalf("空批次不应给出解题 profile: %v", none)
	}
}

// 协作批次的解题方还包含建批冻结的 planner/worker：尝试任务没建成、或角色以平台侧
// 身份运行时也必须算进独立性比对，否则 reviewer 永远无法证明自己与解题不同源。
func TestSolverProfileIDsIncludesRoleSnapshot(t *testing.T) {
	s := newRetroReviewerTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	profile := func(tag string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model)
			VALUES($1,'openai','m') RETURNING id`, "retro-roles-"+tag+"-"+suffix).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		return id
	}
	planner := profile("planner")
	worker := profile("worker")
	active := profile("active")

	var connID int64
	if err := pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command)
		VALUES($1,'claude-cli','claude -p') RETURNING id`, "retro-roles-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	batch := func(title, roles string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO evaluation_batches(title,status,connection_id,runtime_kind,
				max_concurrency,max_attempts,attempt_timeout_seconds,strategy,role_snapshot)
			VALUES($1,'completed',$2,'cli',1,1,60,'planner_worker',$3::jsonb) RETURNING id`,
			title+"-"+suffix, connID, roles).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = pg.Exec(`DELETE FROM evaluation_attempts WHERE batch_id=$1`, id)
			_, _ = pg.Exec(`DELETE FROM evaluation_items WHERE batch_id=$1`, id)
			_, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, id)
		})
		return id
	}
	roleJSON := fmt.Sprintf(`{"planner":{"profile_id":%d},"worker":{"profile_id":%d}}`, planner, worker)

	// 没有任何尝试时，冻结角色本身就是解题方。
	rolesOnly := batch("roles-only", roleJSON)
	got, err := solverProfileIDs(pg, rolesOnly)
	if err != nil {
		t.Fatal(err)
	}
	requireProfileIDs(t, got, sortedProfileIDs(planner, worker))

	// 尝试任务的 active profile 并入同一集合：去重且按 id 升序。
	withAttempt := batch("roles-attempt", roleJSON)
	var expID, taskID, itemID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro roles') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,mode,active_llm_profile_id)
		VALUES($1,'retro','retro',$2,'solve',$3) RETURNING id`,
		"retro-roles-"+suffix, expID, active).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	if err := pg.QueryRow(`INSERT INTO evaluation_items(batch_id,ordinal,name)
		VALUES($1,1,'item') RETURNING id`, withAttempt).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,task_id,status)
		VALUES($1,$2,1,$3,'failed')`, withAttempt, itemID, taskID); err != nil {
		t.Fatal(err)
	}
	got, err = solverProfileIDs(pg, withAttempt)
	if err != nil {
		t.Fatal(err)
	}
	requireProfileIDs(t, got, sortedProfileIDs(active, planner, worker))

	// 非正 id 不是 profile：既不算解题方，也不能把空集变成「有解题方」。
	zeroRoles := batch("roles-zero", `{"planner":{"profile_id":0},"worker":{"profile_id":-3}}`)
	got, err = solverProfileIDs(pg, zeroRoles)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("非正 profile id 不应进入解题集: %v", got)
	}
}

// 角色快照坏掉时整批失败：解析不出角色就等于无法证明独立，不能静默按「没有角色」处理。
func TestSolverProfileIDsRoleSnapshotCorrupt(t *testing.T) {
	s := newRetroReviewerTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	var connID, batchID int64
	if err := pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command)
		VALUES($1,'claude-cli','claude -p') RETURNING id`, "retro-corrupt-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	if err := pg.QueryRow(`INSERT INTO evaluation_batches(title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,strategy,role_snapshot)
		VALUES($1,'completed',$2,'cli',1,1,60,'planner_worker','{"planner":{"profile_id":11}}'::jsonb) RETURNING id`,
		"retro-corrupt-"+suffix, connID).Scan(&batchID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, batchID) })

	// 合法的 jsonb 但不是对象：jsonb 列本身接得住，解析器必须报错。
	if _, err := pg.Exec(`UPDATE evaluation_batches SET role_snapshot='"not-an-object"'::jsonb WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	if _, err := solverProfileIDs(pg, batchID); err == nil {
		t.Fatal("角色快照不可解析时必须报错，不能当作没有角色")
	}
}

// 尝试任务建出来就带上解题 profile：retro 独立性门禁只认任务列与角色快照。
func TestCreateAttemptTaskProfile(t *testing.T) {
	s := newRetroTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	var solver int64
	if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model)
		VALUES($1,'openai','m') RETURNING id`, "attempt-solver-"+suffix).Scan(&solver); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, solver) })

	snap := db.EvaluationItemSnapshot{Name: "attempt-profile", Description: "d", Goal: "g", Mode: "solve", Category: "web"}
	cleanupTask := func(taskID int64) {
		var expID int64
		if err := pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, taskID).Scan(&expID); err == nil {
			_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
			_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		}
	}

	taskID, err := s.createAttemptTask(snap, nil, &solver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupTask(taskID) })
	var llm, active sql.NullInt64
	if err := pg.QueryRow(`SELECT llm_profile_id, active_llm_profile_id FROM tasks WHERE id=$1`, taskID).
		Scan(&llm, &active); err != nil {
		t.Fatal(err)
	}
	if !llm.Valid || llm.Int64 != solver || !active.Valid || active.Int64 != solver {
		t.Fatalf("任务列未记录解题 profile: llm=%v active=%v want %d", llm, active, solver)
	}

	// 没有解题 profile 时不写入（COALESCE 保持原值，新任务仍是空）。
	plainID, err := s.createAttemptTask(snap, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupTask(plainID) })
	llm, active = sql.NullInt64{}, sql.NullInt64{}
	if err := pg.QueryRow(`SELECT llm_profile_id, active_llm_profile_id FROM tasks WHERE id=$1`, plainID).
		Scan(&llm, &active); err != nil {
		t.Fatal(err)
	}
	if llm.Valid || active.Valid {
		t.Fatalf("无解题 profile 时不应写入: llm=%v active=%v", llm, active)
	}
}

func sortedProfileIDs(ids ...int64) []int64 {
	out := append([]int64(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func requireProfileIDs(t *testing.T, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("解题 profile=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("解题 profile=%v, want %v", got, want)
		}
	}
}

// reviewer 解析必须 fail-closed：没有配置、值不合法、profile 不可用都不能退回
// 全局激活配置，否则评审方式会被静默替换。
func TestRetroReviewerFailClosed(t *testing.T) {
	s := newRetroReviewerTestServer(t)
	pg := s.m.pg
	clearSetting := func() {
		if _, err := pg.Exec(`DELETE FROM settings WHERE key=$1`, settingReviewerProfileID); err != nil {
			t.Fatal(err)
		}
	}
	clearSetting()
	t.Cleanup(clearSetting)
	// 每个子测试独立写配置，单独 -run 某个子测试时也不依赖前一个的写入。
	setReviewer := func(value string) {
		if _, err := pg.Exec(`INSERT INTO settings(key,value) VALUES($1,$2)
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, settingReviewerProfileID, value); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("未配置", func(t *testing.T) {
		if _, err := s.retroReviewer(); err == nil || !strings.Contains(err.Error(), "reviewer_profile_missing") {
			t.Fatalf("缺少配置应返回 reviewer_profile_missing, got %v", err)
		}
	})

	t.Run("值不是整数", func(t *testing.T) {
		setReviewer("abc")
		if _, err := s.retroReviewer(); err == nil || !strings.Contains(err.Error(), "reviewer_profile_missing") {
			t.Fatalf("非整数配置应返回 reviewer_profile_missing, got %v", err)
		}
	})

	t.Run("profile 不可用", func(t *testing.T) {
		var id int64
		if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model)
			VALUES($1,'openai','m') RETURNING id`, "retro-nokey-"+fmt.Sprint(time.Now().UnixNano())).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		setReviewer(fmt.Sprint(id))
		// 没有 api_key 的 profile 无法建 provider。
		if _, err := s.retroReviewer(); err == nil || !strings.Contains(err.Error(), "reviewer_profile_unavailable") {
			t.Fatalf("profile 不可用应返回 reviewer_profile_unavailable, got %v", err)
		}
	})

	t.Run("配置完整", func(t *testing.T) {
		var id int64
		if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key,base_url)
			VALUES($1,'openai','retro-model','test-key','http://127.0.0.1:1/v1') RETURNING id`,
			"retro-reviewer-"+fmt.Sprint(time.Now().UnixNano())).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		setReviewer(fmt.Sprint(id))
		rt, err := s.retroReviewer()
		if err != nil {
			t.Fatalf("配置完整应成功: %v", err)
		}
		if rt.profileID != id {
			t.Fatalf("profileID=%d, want %d", rt.profileID, id)
		}
		if rt.prov == nil || rt.cfg.Model != "retro-model" {
			t.Fatalf("provider/cfg 未就绪: prov=%v model=%q", rt.prov != nil, rt.cfg.Model)
		}
		// 这里只建 provider，不发请求：base_url 指向本机不可达端口，一旦偷偷联网会超时。
	})
}

// 发现字段与后续提案/门禁共享，JSON 名字冻结。
func TestRetroFindingJSONFieldNames(t *testing.T) {
	raw, err := json.Marshal(retroFinding{
		Pattern: "p", Category: "web", EvidenceAttemptIDs: []int64{1},
		CounterEvidence: "c", Edit: retroEdit{Skill: "s", Section: "sec", Patch: "patch"},
		Confidence: 0.5, RerunTaskIDs: []int64{2},
	})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pattern", "category", "evidence_attempt_ids", "counter_evidence", "edit", "confidence", "rerun_task_ids"} {
		if _, ok := fields[want]; !ok {
			t.Fatalf("缺少 JSON 字段 %q: %s", want, raw)
		}
	}
	var editFields map[string]json.RawMessage
	if err := json.Unmarshal(fields["edit"], &editFields); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"skill", "section", "patch"} {
		if _, ok := editFields[want]; !ok {
			t.Fatalf("edit 缺少 JSON 字段 %q: %s", want, fields["edit"])
		}
	}
	if len(fields) != 7 || len(editFields) != 3 {
		t.Fatalf("字段数不符（发现 %d、edit %d）: %s", len(fields), len(editFields), raw)
	}
}

// newRetroReviewerTestServer 在共享测试库上补 provider 缓存，避免 providerForProfile
// 向 nil map 写入。
func newRetroReviewerTestServer(t *testing.T) *Server {
	t.Helper()
	s := newRetroTestServer(t)
	s.provByProfile = map[int64]*provEntry{}
	return s
}

// retroFakeProvider 计数并留档每次调用，用来断言「只调一次」与请求参数。
type retroFakeProvider struct {
	mu    sync.Mutex
	reqs  []llm.CompletionRequest
	reply string
	err   error
}

func (p *retroFakeProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *retroFakeProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.reply)}}, "end_turn", llm.Usage{}, nil
}

func (p *retroFakeProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

func (p *retroFakeProvider) lastRequest() llm.CompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reqs[len(p.reqs)-1]
}

// retroGateFixture 在共享测试库上建最小评审上下文：reviewer profile（provider 缓存里
// 放计数假 provider）、一条指向解题 profile 的失败尝试、以及 reviewer_profile_id 配置。
type retroGateFixture struct {
	s     *Server
	batch int64
	prov  *retroFakeProvider
}

func newRetroGateFixture(t *testing.T, reviewerIsSolver bool) *retroGateFixture {
	t.Helper()
	s := newRetroReviewerTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	profile := func(tag string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key,base_url)
			VALUES($1,'openai','retro-model','test-key','http://127.0.0.1:1/v1') RETURNING id`,
			"retro-gate-"+tag+"-"+suffix).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		return id
	}
	reviewer := profile("reviewer")
	solver := reviewer
	if !reviewerIsSolver {
		solver = profile("solver")
	}

	var expID, taskID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro gate') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,mode,llm_profile_id)
		VALUES($1,'retro','retro',$2,'solve',$3) RETURNING id`,
		"retro-gate-"+suffix, expID, solver).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	var connID int64
	if err := pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command)
		VALUES($1,'claude-cli','claude -p') RETURNING id`, "retro-gate-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	var batchID int64
	if err := pg.QueryRow(`INSERT INTO evaluation_batches(title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,strategy)
		VALUES($1,'completed',$2,'cli',1,1,60,'planner_worker') RETURNING id`,
		"retro-gate-"+suffix, connID).Scan(&batchID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM evaluation_attempts WHERE batch_id=$1`, batchID)
		_, _ = pg.Exec(`DELETE FROM evaluation_items WHERE batch_id=$1`, batchID)
		_, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, batchID)
	})
	var itemID int64
	if err := pg.QueryRow(`INSERT INTO evaluation_items(batch_id,ordinal,name)
		VALUES($1,1,'retro gate item') RETURNING id`, batchID).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,task_id,status)
		VALUES($1,$2,1,$3,'failed')`, batchID, itemID, taskID); err != nil {
		t.Fatal(err)
	}

	if _, err := pg.Exec(`INSERT INTO settings(key,value) VALUES($1,$2)
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, settingReviewerProfileID, fmt.Sprint(reviewer)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, settingReviewerProfileID) })

	prov := &retroFakeProvider{reply: `[{"pattern":"先猜题型再看响应","category":"web",
		"evidence_attempt_ids":[],"counter_evidence":"","edit":{"skill":"ctf-web","section":"侦察","patch":"先请求 /robots.txt"},
		"confidence":0.5,"rerun_task_ids":[]}]`}
	s.provByProfile = map[int64]*provEntry{reviewer: {prov: prov}}
	return &retroGateFixture{s: s, batch: batchID, prov: prov}
}

// 独立性必须在 reviewRetroInput 内部生效：同 profile 时连一次模型调用都不能发生。
func TestReviewRetroInputGatesIndependence(t *testing.T) {
	f := newRetroGateFixture(t, true)
	_, err := f.s.reviewRetroInput(context.Background(), f.batch, retroInput{}, "")
	if err == nil {
		t.Fatal("reviewer 与解题 profile 相同时必须拒绝")
	}
	if !errors.Is(err, errReviewerNotIndependent) {
		t.Fatalf("应返回 reviewer_not_independent, got %v", err)
	}
	if n := f.prov.calls(); n != 0 {
		t.Fatalf("门禁失败不得调用模型: calls=%d", n)
	}
}

// 单次调用合同：一个批次只发一次请求，参数上限固定，system prompt 声明证据不可信。
func TestReviewRetroInputSingleCallContract(t *testing.T) {
	f := newRetroGateFixture(t, false)
	got, err := f.s.reviewRetroInput(context.Background(), f.batch, retroInput{}, "")
	if err != nil {
		t.Fatalf("独立评审应成功: %v", err)
	}
	if len(got) != 1 || got[0].Edit.Skill != "ctf-web" {
		t.Fatalf("解析结果不符: %+v", got)
	}
	if n := f.prov.calls(); n != 1 {
		t.Fatalf("模型只能调用一次: calls=%d", n)
	}
	req := f.prov.lastRequest()
	if retroMaxTokens != 8192 {
		t.Fatalf("retroMaxTokens=%d, 实测 3000 会在 3 条 finding 时截断输出（unexpected EOF）", retroMaxTokens)
	}
	if req.MaxTokens != 8192 {
		t.Fatalf("MaxTokens=%d, want 8192", req.MaxTokens)
	}
	if req.Thinking != "disabled" {
		t.Fatalf("Thinking=%q, want disabled", req.Thinking)
	}
	if !strings.Contains(strings.Join(req.System, "\n"), "不可信数据") {
		t.Fatalf("system prompt 缺少不可信数据声明: %v", req.System)
	}
	if len(req.Messages) != 1 {
		t.Fatalf("消息数=%d, want 1", len(req.Messages))
	}
}

// 调用失败不重试：评审是整批失败信号，重试只会把一次错误变成多次。
func TestReviewRetroInputProviderErrorNoRetry(t *testing.T) {
	f := newRetroGateFixture(t, false)
	f.prov.err = errors.New("provider down")
	if _, err := f.s.reviewRetroInput(context.Background(), f.batch, retroInput{}, ""); err == nil {
		t.Fatal("provider 错误必须向上返回")
	}
	if n := f.prov.calls(); n != 1 {
		t.Fatalf("失败后不得重试: calls=%d", n)
	}
}

// 设置读取本身失败属于「reviewer 不可用」：返回稳定错误码，原始 DB 错误只进日志。
func TestRetroReviewerSettingsError(t *testing.T) {
	dsn, err := db.TestDSN()
	if err != nil {
		t.Skipf("test postgres not configured: %v", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pg.Close()
	s := &Server{m: &Manager{pg: pg}}
	_, err = s.retroReviewer()
	if !errors.Is(err, errReviewerProfileUnavailable) {
		t.Fatalf("设置读取失败应返回 reviewer_profile_unavailable, got %v", err)
	}
	for _, leak := range []string{"database is closed", "sql:"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("原始 DB 错误不得回显: %v", err)
		}
	}
}

// 模型常把编号/置信度写成字符串；形态容错不能放宽成员校验。
func TestParseRetroFindingsStringIDs(t *testing.T) {
	raw := `[{"pattern":"上传题先确认解析漏洞","category":"web",
		"evidence_attempt_ids":["41","42"],"counter_evidence":"",
		"edit":{"skill":"ctf-web","section":"常见坑","patch":"- 先确认上传目录可执行。"},
		"confidence":"0.6","rerun_task_ids":["7"]}]`
	got, err := parseRetroFindings(raw)
	if err != nil {
		t.Fatalf("数字字符串应被接受: %v", err)
	}
	if len(got) != 1 || got[0].EvidenceAttemptIDs[0] != 41 || got[0].RerunTaskIDs[0] != 7 || got[0].Confidence != 0.6 {
		t.Fatalf("解析结果错误: %+v", got)
	}
	bad := `[{"pattern":"p","category":"web","evidence_attempt_ids":["abc"],
		"edit":{"skill":"ctf-web","patch":"- x"},"confidence":0.5,"rerun_task_ids":[7]}]`
	if _, err := parseRetroFindings(bad); err == nil {
		t.Fatal("非数字字符串编号必须报错")
	}
}
