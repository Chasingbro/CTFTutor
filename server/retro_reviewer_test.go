package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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
