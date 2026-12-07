package server

// 复盘编排与世界组装（P4-4b）的合同测试：HTTP 语义（409/404/400/幂等）、
// 世界组装的任务身份（必须是 evaluation_items.source_task_id，而非 attempt 的临时
// task_id）、holdout 剔除、门禁拒绝不落库、落库前二次脱敏。
//
// 全部离线：reviewer 用 retroFakeProvider 注入，任何用例都不发网络请求。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// ---------- 种子助手 ----------

// retroTestTask 建一个测试任务；llm 为 nil 时 llm_profile_id 为空。
func retroTestTask(t *testing.T, pg *db.DB, name string, llm *int64) int64 {
	t.Helper()
	var expID, id int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro orch') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,mode,llm_profile_id)
		VALUES($1,'retro','retro',$2,'solve',$3) RETURNING id`, name, expID, llm).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, id)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return id
}

// retroTestBatch 建一个已完成批次；ownerID 为 0 时落 NULL（无主批次）。
func retroTestBatch(t *testing.T, pg *db.DB, ownerID int64, title string) int64 {
	t.Helper()
	var id int64
	if err := pg.QueryRow(`INSERT INTO evaluation_batches(owner_id,title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,strategy)
		VALUES(NULLIF($1,0),$2,'completed',NULL,'cli',1,1,60,'planner_worker') RETURNING id`,
		ownerID, title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// 题项与尝试随批次级联删除；提案也一样。
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, id) })
	return id
}

// retroTestItem 建一个题项；source 是语料任务 id，应为 nil 时落 NULL。
func retroTestItem(t *testing.T, pg *db.DB, batchID int64, ordinal int, source *int64, name string) int64 {
	t.Helper()
	var id int64
	if err := pg.QueryRow(`INSERT INTO evaluation_items(batch_id,ordinal,source_task_id,name)
		VALUES($1,$2,$3,$4) RETURNING id`, batchID, ordinal, source, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// retroTestAttempt 建一条尝试；task 是本次尝试新建的临时任务 id。
func retroTestAttempt(t *testing.T, pg *db.DB, batchID, itemID int64, no int, task *int64, status string) int64 {
	t.Helper()
	var id int64
	if err := pg.QueryRow(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,task_id,status)
		VALUES($1,$2,$3,$4,$5) RETURNING id`, batchID, itemID, no, task, status).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// retroTestSkillDir 写一个只含 ctf-* 技能的最小技能库。
func retroTestSkillDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"ctf-web", "ctf-pwn"} {
		sub := filepath.Join(dir, name)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " skill\n---\n" + name + " 正文：先看源码\n"
		if err := os.WriteFile(filepath.Join(sub, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// retroOrchFixture 是复盘编排的最小可跑上下文：owner、两个失败尝试（题项
// source_task_id 是两个语料任务，尝试各自指向临时任务）、reviewer 配置与计数假 provider。
type retroOrchFixture struct {
	s              *Server
	tok            string
	ownerID        int64
	batchID        int64
	attemptIDs     []int64 // 失败尝试 id，按 ordinal 顺序
	attemptTaskIDs []int64 // 每次尝试新建的临时任务 id
	sourceIDs      []int64 // 语料任务 id
	prov           *retroFakeProvider
}

func newRetroOrchFixture(t *testing.T) *retroOrchFixture {
	t.Helper()
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	s.skillDir = retroTestSkillDir(t)
	pg := s.m.pg
	suffix := serverUniqueSuffix()

	owner, tok := spOwner(t, s, "retro-orch")

	profile := func(tag string, withKey bool) int64 {
		var id int64
		var err error
		if withKey {
			err = pg.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key,base_url)
				VALUES($1,'openai','retro-model','test-key','http://127.0.0.1:1/v1') RETURNING id`,
				"retro-orch-"+tag+"-"+suffix).Scan(&id)
		} else {
			err = pg.QueryRow(`INSERT INTO llm_profiles(name,format,model)
				VALUES($1,'openai','retro-model') RETURNING id`, "retro-orch-"+tag+"-"+suffix).Scan(&id)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
		return id
	}
	solver := profile("solver", false)
	reviewer := profile("reviewer", true)

	// 语料任务与「每次尝试新建的任务」必须分开：attempt.task_id 是临时身份。
	sourceA := retroTestTask(t, pg, "retro-orch-source-a-"+suffix, nil)
	sourceB := retroTestTask(t, pg, "retro-orch-source-b-"+suffix, nil)
	attemptTaskA := retroTestTask(t, pg, "retro-orch-attempt-a-"+suffix, &solver)
	attemptTaskB := retroTestTask(t, pg, "retro-orch-attempt-b-"+suffix, &solver)

	batchID := retroTestBatch(t, pg, owner.ID, "retro-orch-"+suffix)
	itemA := retroTestItem(t, pg, batchID, 1, &sourceA, "retro-item-a")
	itemB := retroTestItem(t, pg, batchID, 2, &sourceB, "retro-item-b")
	attemptA := retroTestAttempt(t, pg, batchID, itemA, 1, &attemptTaskA, "failed")
	attemptB := retroTestAttempt(t, pg, batchID, itemB, 1, &attemptTaskB, "failed")

	if _, err := pg.Exec(`INSERT INTO settings(key,value) VALUES($1,$2)
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, settingReviewerProfileID, fmt.Sprint(reviewer)); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetBool(settingAutoSkillApply, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM settings WHERE key = ANY(ARRAY[$1,$2])`,
			settingReviewerProfileID, settingAutoSkillApply)
	})

	prov := &retroFakeProvider{}
	s.provByProfile[reviewer] = &provEntry{prov: prov}

	return &retroOrchFixture{
		s: s, tok: tok, ownerID: owner.ID, batchID: batchID,
		attemptIDs:     []int64{attemptA, attemptB},
		attemptTaskIDs: []int64{attemptTaskA, attemptTaskB},
		sourceIDs:      []int64{sourceA, sourceB},
		prov:           prov,
	}
}

// retro 调复盘接口；body 为 nil 时请求体为空。
func (f *retroOrchFixture) retro(t *testing.T, body any) (int, map[string]any) {
	t.Helper()
	return spCall(t, f.s, f.tok, "POST", "/api/ctf/evaluations/"+itoa64(f.batchID)+"/retro", body)
}

// retroRaw 发送原始请求体：合法 JSON 后面跟多余内容这类请求没法用结构体构造。
func (f *retroOrchFixture) retroRaw(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("POST",
		"/api/ctf/evaluations/"+itoa64(f.batchID)+"/retro", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.tok)
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// retroProposalList 取出响应里的 proposals 数组。
func retroProposalList(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	return retroObjectList(t, out, "proposals")
}

// retroRejectedList 取出响应里的 rejected 数组。
func retroRejectedList(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	return retroObjectList(t, out, "rejected")
}

func retroObjectList(t *testing.T, out map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := out[key].([]any)
	if !ok {
		t.Fatalf("响应缺少 %s 数组: %v", key, out)
	}
	items := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("%s 元素不是对象: %v", key, it)
		}
		items = append(items, m)
	}
	return items
}

// retroFindingPayload 拼一条 reviewer 输出，字段与 P4-2 冻结的契约一致。
func retroFindingPayload(pattern, skill, patch string, evidence, rerun []int64) map[string]any {
	return map[string]any{
		"pattern":              pattern,
		"category":             "web",
		"evidence_attempt_ids": evidence,
		"counter_evidence":     "",
		"edit":                 map[string]any{"skill": skill, "section": "侦察", "patch": patch},
		"confidence":           0.6,
		"rerun_task_ids":       rerun,
	}
}

// retroReply 把若干 finding 编成 reviewer 的 JSON 数组输出。
func retroReply(t *testing.T, findings ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(findings)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// ---------- HTTP 语义 ----------

// 自动技能应用未开启时不得触发评审：409，且一次模型调用都不能发生。
func TestRetroEvaluationRejectsWhenAutoApplyOff(t *testing.T) {
	fx := newRetroOrchFixture(t)
	if err := fx.s.m.pg.SetBool(settingAutoSkillApply, false); err != nil {
		t.Fatal(err)
	}
	code, out := fx.retro(t, nil)
	if code != 409 {
		t.Fatalf("未开自动应用 = %d %v, want 409", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "自动技能应用未开启") {
		t.Fatalf("错误信息不符: %v", out)
	}
	if n := fx.prov.calls(); n != 0 {
		t.Fatalf("未开自动应用不得调用模型: calls=%d", n)
	}
	if items, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID); err != nil || len(items) != 0 {
		t.Fatalf("409 不应落库: %v %v", items, err)
	}
}

// 跨 owner 与不存在的批次统一 404，不泄漏存在性；非法 id 是 400。
func TestRetroEvaluationCrossOwnerIs404(t *testing.T) {
	fx := newRetroOrchFixture(t)
	_, otherTok := spOwner(t, fx.s, "retro-orch-other")
	if code, out := spCall(t, fx.s, otherTok, "POST",
		"/api/ctf/evaluations/"+itoa64(fx.batchID)+"/retro", nil); code != 404 {
		t.Fatalf("跨 owner = %d %v, want 404", code, out)
	}
	if code, out := spCall(t, fx.s, fx.tok, "POST",
		"/api/ctf/evaluations/"+itoa64(fx.batchID+1_000_000)+"/retro", nil); code != 404 {
		t.Fatalf("不存在批次 = %d %v, want 404", code, out)
	}
	if code, out := spCall(t, fx.s, fx.tok, "POST", "/api/ctf/evaluations/abc/retro", nil); code != 400 {
		t.Fatalf("非法批次 id = %d %v, want 400", code, out)
	}
	if n := fx.prov.calls(); n != 0 {
		t.Fatalf("404/400 不得调用模型: calls=%d", n)
	}
}

// 幂等按批次判定：已有提案直接返回既有结果，不再调模型。
func TestRetroEvaluationIdempotentOnExistingProposals(t *testing.T) {
	fx := newRetroOrchFixture(t)
	existing, err := fx.s.m.pg.CreateSkillProposal(fx.ownerID, fx.batchID,
		json.RawMessage(`{"pattern":"既有提案"}`), "ctf-web", "- 既有补丁。")
	if err != nil {
		t.Fatal(err)
	}
	code, out := fx.retro(t, map[string]any{"request_id": "again"})
	if code != 200 {
		t.Fatalf("幂等返回 = %d %v, want 200", code, out)
	}
	props := retroProposalList(t, out)
	if len(props) != 1 {
		t.Fatalf("既有提案数=%d, want 1: %v", len(props), props)
	}
	if got, _ := props[0]["id"].(float64); int64(got) != existing {
		t.Fatalf("返回的提案 id=%v, want %d", props[0]["id"], existing)
	}
	if rej := retroRejectedList(t, out); len(rej) != 0 {
		t.Fatalf("幂等路径不应有 rejected: %v", rej)
	}
	if n := fx.prov.calls(); n != 0 {
		t.Fatalf("幂等路径不得调用模型: calls=%d", n)
	}
}

// 请求体：holdout 上限 200、非正 id 与坏 JSON 都是 400。
func TestRetroEvaluationRejectsInvalidBody(t *testing.T) {
	fx := newRetroOrchFixture(t)
	tooMany := make([]int64, 0, retroHoldoutMaxIDs+1)
	for i := 1; i <= retroHoldoutMaxIDs+1; i++ {
		tooMany = append(tooMany, int64(i))
	}
	cases := []struct {
		name string
		body any
	}{
		{"holdout 超量", map[string]any{"holdout_task_ids": tooMany}},
		{"holdout 含非正 id", map[string]any{"holdout_task_ids": []int64{0}}},
		{"坏 JSON", "not-an-object"},
	}
	for _, c := range cases {
		code, out := fx.retro(t, c.body)
		if code != 400 {
			t.Fatalf("%s = %d %v, want 400", c.name, code, out)
		}
	}
	// JSON 之后还有内容同样 400：多段请求体没有「最后一段才算数」的解释空间。
	for _, raw := range []string{
		`{"holdout_task_ids":[1]}{"holdout_task_ids":[2]}`,
		`{"holdout_task_ids":[1]} trailing`,
	} {
		if code, out := fx.retroRaw(t, raw); code != 400 {
			t.Fatalf("多余内容 %q = %d %v, want 400", raw, code, out)
		}
	}
	if n := fx.prov.calls(); n != 0 {
		t.Fatalf("400 不得调用模型: calls=%d", n)
	}
}

// 技能库为空是配置故障：500 且给出稳定码，不落提案、不调模型。
func TestRetroEvaluationSkillCatalogEmpty(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.s.skillDir = t.TempDir()
	code, out := fx.retro(t, nil)
	if code != 500 {
		t.Fatalf("空技能库 = %d %v, want 500", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "skill_catalog_empty") {
		t.Fatalf("错误信息应带稳定码 skill_catalog_empty: %v", out)
	}
	if n := fx.prov.calls(); n != 0 {
		t.Fatalf("世界组装失败不得调用模型: calls=%d", n)
	}
}

// ---------- 门禁与落库 ----------

// 成功路径：rerun 指向语料任务且非 holdout 的建议落库；指向 holdout 的被拒。
// 两条 finding 共用同一批证据，只有 rerun 键空间不同，因此失败只可能来自 holdout 剔除。
func TestRetroEvaluationPersistsOnlyGatedProposals(t *testing.T) {
	fx := newRetroOrchFixture(t)
	holdout := fx.sourceIDs[1]
	fx.prov.reply = retroReply(t,
		retroFindingPayload("上传题未确认解析产物权限", "ctf-web",
			"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]}),
		retroFindingPayload("先猜题型再看响应头", "ctf-web",
			"- 先看响应头里的服务标识。", fx.attemptIDs, []int64{holdout}),
	)

	code, out := fx.retro(t, map[string]any{
		"request_id": "run-1", "holdout_task_ids": []int64{holdout},
	})
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	if n := fx.prov.calls(); n != 1 {
		t.Fatalf("一次复盘只调一次模型: calls=%d", n)
	}

	props := retroProposalList(t, out)
	if len(props) != 1 {
		t.Fatalf("落库提案数=%d, want 1: %v", len(props), props)
	}
	got := props[0]
	if got["skill"] != "ctf-web" || got["status"] != "proposed" {
		t.Fatalf("落库提案字段不符: %v", got)
	}
	if got["patch"] != "- 先确认上传目录可执行。" {
		t.Fatalf("落库 patch=%v", got["patch"])
	}

	rej := retroRejectedList(t, out)
	if len(rej) != 1 {
		t.Fatalf("rejected 数=%d, want 1: %v", len(rej), rej)
	}
	if reason, _ := rej[0]["reason"].(string); !strings.Contains(reason, "gate_rerun_invalid") {
		t.Fatalf("holdout 的 rerun 应被 gate_rerun_invalid 拒: %v", rej[0])
	}
	if pattern, _ := rej[0]["pattern"].(string); pattern != "先猜题型再看响应头" {
		t.Fatalf("rejected 应带回被拒 finding 的 pattern: %v", rej[0])
	}

	// 被拒项也要留痕（status=rejected + 原因）：库里两条，一条 proposed 一条 rejected。
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("库中提案数=%d, want 2", len(stored))
	}
	var kept, dropped *db.SkillProposal
	for i := range stored {
		if stored[i].Status == db.SkillProposalRejected {
			dropped = &stored[i]
			continue
		}
		kept = &stored[i]
	}
	if kept == nil || dropped == nil {
		t.Fatalf("库中应有 proposed 与 rejected 各一条: %+v", stored)
	}
	if !strings.Contains(dropped.RejectReason, "gate_rerun_invalid") {
		t.Fatalf("rejected 行缺拒绝原因: %+v", *dropped)
	}
	var finding retroFinding
	if err := json.Unmarshal(kept.Finding, &finding); err != nil {
		t.Fatalf("落库 finding 不是合法 JSON: %v", err)
	}
	if len(finding.EvidenceAttemptIDs) != 2 {
		t.Fatalf("落库 finding 丢了证据: %+v", finding)
	}
}

// 通过门禁的建议必须一次全部落库：逐条落库时中途失败会让幂等分支只看到残缺
// 集合，缺席的 finding 再也不会被重放。两条通过 + 一条门禁拒绝，验证通过项全部
// 出现、rejected 不被吞掉。
func TestRetroEvaluationPersistsAllAcceptedProposals(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t,
		retroFindingPayload("上传题未确认解析产物权限", "ctf-web",
			"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]}),
		retroFindingPayload("响应头里的服务标识没看全", "ctf-pwn",
			"- 先看响应头里的服务标识。", fx.attemptIDs, []int64{fx.sourceIDs[0], fx.sourceIDs[1]}),
		retroFindingPayload("未知技能的建议要被门禁拒", "ctf-nope",
			"- 这条会被门禁拒。", fx.attemptIDs, []int64{fx.sourceIDs[0]}),
	)
	code, out := fx.retro(t, nil)
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	props := retroProposalList(t, out)
	if len(props) != 2 {
		t.Fatalf("通过门禁的提案数=%d, want 2: %v", len(props), props)
	}
	patches := map[string]bool{}
	for _, p := range props {
		patch, _ := p["patch"].(string)
		patches[patch] = true
	}
	for _, want := range []string{"- 先确认上传目录可执行。", "- 先看响应头里的服务标识。"} {
		if !patches[want] {
			t.Fatalf("响应缺少通过的提案 %q: %v", want, props)
		}
	}
	rej := retroRejectedList(t, out)
	if len(rej) != 1 {
		t.Fatalf("rejected 数=%d, want 1: %v", len(rej), rej)
	}
	if reason, _ := rej[0]["reason"].(string); !strings.Contains(reason, "gate_skill_unknown") {
		t.Fatalf("被拒项应是未知技能: %v", rej[0])
	}
	// 两条通过 + 一条 rejected 行：拒绝也要留痕，否则整批全被拒时重试会再买一次评审。
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil || len(stored) != 3 {
		t.Fatalf("库中提案数=%d, want 3: %v", len(stored), err)
	}
}

// 整批都被门禁拒时也留 rejected 行：重试直接回放上次结论，零模型调用。
// 否则「全部被拒」等于每重试一次就白付一次评审费。
func TestRetroEvaluationRetryAfterAllRejectedMakesNoModelCall(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t, retroFindingPayload("上传题未确认解析产物权限", "ctf-nope",
		"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]}))

	code, out := fx.retro(t, nil)
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	first := retroRejectedList(t, out)
	if len(first) != 1 {
		t.Fatalf("首次 rejected 数=%d, want 1: %v", len(first), first)
	}

	code, again := fx.retro(t, map[string]any{"request_id": "retry"})
	if code != 200 {
		t.Fatalf("重试 = %d %v, want 200", code, again)
	}
	if props := retroProposalList(t, again); len(props) != 0 {
		t.Fatalf("重试不应拿到提案: %v", props)
	}
	second := retroRejectedList(t, again)
	if len(second) != 1 {
		t.Fatalf("重试 rejected 数=%d, want 1: %v", len(second), second)
	}
	if second[0]["reason"] != first[0]["reason"] || second[0]["pattern"] != first[0]["pattern"] {
		t.Fatalf("重试应原样回放拒绝原因: 首次 %v，重试 %v", first[0], second[0])
	}
	if n := fx.prov.calls(); n != 1 {
		t.Fatalf("重试不得再调模型: calls=%d", n)
	}
}

// retroBlockingProvider 在评审里挂住直到测试放行：并发的第二个请求若没有批次锁，
// 会同时进入评审，调用次数因此变成 2。
type retroBlockingProvider struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	calls   int
	reply   string
}

func (p *retroBlockingProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *retroBlockingProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.release
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.reply)}}, "end_turn", llm.Usage{}, nil
}

func (p *retroBlockingProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// 同一批次的并发复盘只评审一次：后到的请求在批次锁上等待，拿到锁后看到既有提案
// 直接返回，不再调模型、不再插第二套提案。
func TestRetroEvaluationConcurrentSameBatchReviewsOnce(t *testing.T) {
	fx := newRetroOrchFixture(t)
	prov := &retroBlockingProvider{
		entered: make(chan struct{}, 4),
		release: make(chan struct{}),
		reply: retroReply(t, retroFindingPayload("上传题未确认解析产物权限", "ctf-web",
			"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]})),
	}
	for id := range fx.s.provByProfile {
		fx.s.provByProfile[id] = &provEntry{prov: prov}
	}

	h := fx.s.Handler()
	codes := make([]int, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	for i := range codes {
		go func(i int) {
			defer wg.Done()
			r := httptest.NewRequest("POST", "/api/ctf/evaluations/"+itoa64(fx.batchID)+"/retro", nil)
			r.Header.Set("Authorization", "Bearer "+fx.tok)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			codes[i] = rec.Code
		}(i)
	}
	select {
	case <-prov.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("第一个请求没有进入评审")
	}
	select {
	case <-prov.entered:
		// 没有批次锁：第二个请求也进了评审，调用次数随后会是 2。
	case <-time.After(500 * time.Millisecond):
	}
	close(prov.release)
	wg.Wait()

	for i, code := range codes {
		if code != 200 {
			t.Fatalf("并发请求 %d = %d, want 200", i, code)
		}
	}
	if n := prov.callCount(); n != 1 {
		t.Fatalf("同一批次并发复盘只应调一次模型: calls=%d", n)
	}
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil || len(stored) != 1 {
		t.Fatalf("提案只应落一套: 数=%d, err=%v", len(stored), err)
	}
}

// 世界映射：rerun 用 attempt 的临时 task_id 也必须被拒——判定只认 source_task_id。
func TestRetroEvaluationRejectsAttemptTaskIDAsRerun(t *testing.T) {
	fx := newRetroOrchFixture(t)
	// 两个临时 task_id 都不是语料身份，甚至不是「失败非 holdout 任务」。
	fx.prov.reply = retroReply(t,
		retroFindingPayload("上传题未确认解析产物权限", "ctf-web",
			"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.attemptTaskIDs[0]}),
		retroFindingPayload("先猜题型再看响应头", "ctf-web",
			"- 先看响应头里的服务标识。", fx.attemptIDs, []int64{fx.attemptTaskIDs[0], fx.attemptTaskIDs[1]}),
	)
	code, out := fx.retro(t, map[string]any{"holdout_task_ids": []int64{}})
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	if props := retroProposalList(t, out); len(props) != 0 {
		t.Fatalf("临时 task_id 不该落库: %v", props)
	}
	rej := retroRejectedList(t, out)
	if len(rej) != 2 {
		t.Fatalf("rejected 数=%d, want 2: %v", len(rej), rej)
	}
	for _, r := range rej {
		if reason, _ := r["reason"].(string); !strings.Contains(reason, "gate_rerun_invalid") {
			t.Fatalf("临时 task_id 应以 gate_rerun_invalid 拒: %v", r)
		}
	}
}

// 门禁失败（技能不存在）仍回原因，并以 rejected 行留痕：行内有原因，但不算提案。
func TestRetroEvaluationRejectsUnknownSkill(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t, retroFindingPayload("上传题未确认解析产物权限", "ctf-nope",
		"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]}))
	code, out := fx.retro(t, nil)
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	if props := retroProposalList(t, out); len(props) != 0 {
		t.Fatalf("未知技能不该作为提案返回: %v", props)
	}
	rej := retroRejectedList(t, out)
	if len(rej) != 1 {
		t.Fatalf("rejected 数=%d, want 1: %v", len(rej), rej)
	}
	if reason, _ := rej[0]["reason"].(string); !strings.Contains(reason, "gate_skill_unknown") {
		t.Fatalf("应报 gate_skill_unknown: %v", rej[0])
	}
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil || len(stored) != 1 {
		t.Fatalf("拒绝项应留下一条 rejected 行: %v %v", stored, err)
	}
	if stored[0].Status != db.SkillProposalRejected || !strings.Contains(stored[0].RejectReason, "gate_skill_unknown") {
		t.Fatalf("拒绝行状态或原因不符: %+v", stored[0])
	}
}

// request_id 只用于审计，但不能由它决定日志行长度：超过上限必须截断。
func TestRetroEvaluationTruncatesRequestID(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t, retroFindingPayload("上传题未确认解析产物权限", "ctf-web",
		"- 先确认上传目录可执行。", fx.attemptIDs, []int64{fx.sourceIDs[0]}))
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	longID := strings.Repeat("长", retroRequestIDMaxRunes+50)
	if code, out := fx.retro(t, map[string]any{"request_id": longID}); code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	logged := buf.String()
	if strings.Contains(logged, longID) {
		t.Fatalf("request_id 未截断就写进日志: %d 字", len([]rune(longID)))
	}
	if want := strings.Repeat("长", retroRequestIDMaxRunes); !strings.Contains(logged, want) {
		t.Fatalf("日志应保留前 %d 字: %q", retroRequestIDMaxRunes, logged)
	}
}

// 评审失败整批失败：502，不落任何提案。
func TestRetroEvaluationReviewerFailurePersistsNothing(t *testing.T) {
	fx := newRetroOrchFixture(t)
	fx.prov.err = fmt.Errorf("provider down")
	code, out := fx.retro(t, nil)
	if code != 502 {
		t.Fatalf("评审失败 = %d %v, want 502", code, out)
	}
	if msg, _ := out["error"].(string); msg == "" || strings.Contains(msg, "provider down") {
		t.Fatalf("对外应是可读提示而不是原始内部错误: %v", out)
	}
	if stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID); err != nil || len(stored) != 0 {
		t.Fatalf("评审失败不得落库: %v %v", stored, err)
	}
}

// 落库前二次脱敏：bearer 令牌被抹掉后仍能通过门禁，落库内容不含原文。
func TestRetroEvaluationRedactsBeforePersist(t *testing.T) {
	const hexToken = "deadbeefdeadbeefdeadbeefdeadbeef"
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t, retroFindingPayload(
		"上传题未确认解析产物权限", "ctf-web",
		"- 复用令牌前先确认 Bearer "+hexToken+" 的归属。", fx.attemptIDs, []int64{fx.sourceIDs[0]}))
	code, out := fx.retro(t, nil)
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	if strings.Contains(fmt.Sprint(out), hexToken) {
		t.Fatalf("响应泄漏令牌原文: %v", out)
	}
	props := retroProposalList(t, out)
	if len(props) != 1 {
		t.Fatalf("脱敏后应仍可落库: %v", props)
	}
	patch, _ := props[0]["patch"].(string)
	if strings.Contains(patch, hexToken) || !strings.Contains(patch, redactedToolInput) {
		t.Fatalf("落库 patch 未脱敏: %q", patch)
	}
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil || len(stored) != 1 {
		t.Fatalf("库中提案数异常: %v %v", stored, err)
	}
	if strings.Contains(stored[0].Patch, hexToken) || strings.Contains(string(stored[0].Finding), hexToken) {
		t.Fatalf("库中仍有令牌原文: %+v", stored[0])
	}
}

// 带 flag 明文的 finding：脱敏后仍被门禁拒绝，响应与库中都不得出现原文。
func TestRetroEvaluationRejectsFlagPlaintext(t *testing.T) {
	const secret = "orch_secret_flag"
	fx := newRetroOrchFixture(t)
	fx.prov.reply = retroReply(t, retroFindingPayload(
		"提交 flag{"+secret+"} 后仍判错", "ctf-web",
		"- 先确认目标回显。", fx.attemptIDs, []int64{fx.sourceIDs[0]}))
	code, out := fx.retro(t, nil)
	if code != 200 {
		t.Fatalf("retro = %d %v, want 200", code, out)
	}
	if strings.Contains(fmt.Sprint(out), secret) {
		t.Fatalf("响应泄漏 flag 原文: %v", out)
	}
	if props := retroProposalList(t, out); len(props) != 0 {
		t.Fatalf("含 flag 的建议不得落库: %v", props)
	}
	rej := retroRejectedList(t, out)
	if len(rej) != 1 {
		t.Fatalf("rejected 数=%d, want 1: %v", len(rej), rej)
	}
	if reason, _ := rej[0]["reason"].(string); !strings.Contains(reason, "gate_sensitive_content") {
		t.Fatalf("应报 gate_sensitive_content: %v", rej[0])
	}
	// 拒绝也要留痕，但库里不得出现 flag 原文。
	stored, err := fx.s.m.pg.ListSkillProposals(fx.ownerID, &fx.batchID)
	if err != nil || len(stored) != 1 || stored[0].Status != db.SkillProposalRejected {
		t.Fatalf("含 flag 的拒绝项应留下 rejected 行: %v %v", stored, err)
	}
	if strings.Contains(stored[0].Patch, secret) || strings.Contains(string(stored[0].Finding), secret) ||
		strings.Contains(stored[0].RejectReason, secret) {
		t.Fatalf("库中仍有 flag 原文: %+v", stored[0])
	}
}

// ---------- 世界组装 ----------

// 世界组装的任务身份必须来自 evaluation_items.source_task_id：attempt.task_id 是
// 临时身份，既不能进 rerun 白名单，也不能替代题项身份；holdout 按源任务剔除。
func TestBuildRetroGateWorldUsesSourceTaskIDs(t *testing.T) {
	s := newRetroTestServer(t)
	pg := s.m.pg
	suffix := serverUniqueSuffix()

	sourceA := retroTestTask(t, pg, "retro-world-a-"+suffix, nil)
	sourceB := retroTestTask(t, pg, "retro-world-b-"+suffix, nil)
	tempTaskA := retroTestTask(t, pg, "retro-world-temp-a-"+suffix, nil)
	tempTaskB := retroTestTask(t, pg, "retro-world-temp-b-"+suffix, nil)

	batchID := retroTestBatch(t, pg, 0, "retro-world-"+suffix)
	itemA := retroTestItem(t, pg, batchID, 1, &sourceA, "item-a")
	itemB := retroTestItem(t, pg, batchID, 2, &sourceB, "item-b")
	// 无 source_task_id 的题项：只能贡献 attempt id，不能贡献任务身份。
	itemNoSource := retroTestItem(t, pg, batchID, 3, nil, "item-no-source")

	attemptA1 := retroTestAttempt(t, pg, batchID, itemA, 1, &tempTaskA, "failed")
	attemptA2 := retroTestAttempt(t, pg, batchID, itemA, 2, &tempTaskA, "timeout")
	attemptPassed := retroTestAttempt(t, pg, batchID, itemA, 3, &tempTaskA, "passed")
	attemptB := retroTestAttempt(t, pg, batchID, itemB, 1, &tempTaskB, "failed")
	attemptNoSource := retroTestAttempt(t, pg, batchID, itemNoSource, 1, nil, "failed")

	world, err := buildRetroGateWorld(pg, batchID, map[int64]bool{sourceB: true}, s.skillDir)
	if err != nil {
		t.Fatalf("世界组装失败: %v", err)
	}
	wantAttempts := []int64{attemptA1, attemptA2, attemptB, attemptNoSource}
	if len(world.FailedAttemptIDs) != len(wantAttempts) {
		t.Fatalf("失败尝试集=%v, want %v", world.FailedAttemptIDs, wantAttempts)
	}
	for _, id := range wantAttempts {
		if !world.FailedAttemptIDs[id] {
			t.Fatalf("失败/超时尝试 %d 应入选: %v", id, world.FailedAttemptIDs)
		}
	}
	if world.FailedAttemptIDs[attemptPassed] {
		t.Fatal("passed 尝试不得进入证据集")
	}

	if len(world.FailedNonHoldoutTaskIDs) != 1 || !world.FailedNonHoldoutTaskIDs[sourceA] {
		t.Fatalf("失败非 holdout 任务=%v, want 只含 %d（holdout %d 应剔除）",
			world.FailedNonHoldoutTaskIDs, sourceA, sourceB)
	}
	for _, temp := range []int64{tempTaskA, tempTaskB} {
		if world.FailedNonHoldoutTaskIDs[temp] {
			t.Fatalf("attempt 的临时 task_id %d 不得进入 rerun 白名单", temp)
		}
	}

	// 不传 holdout 时两个源任务都在白名单里；仍不含临时 id。
	full, err := buildRetroGateWorld(pg, batchID, nil, s.skillDir)
	if err != nil {
		t.Fatal(err)
	}
	if !full.FailedNonHoldoutTaskIDs[sourceA] || !full.FailedNonHoldoutTaskIDs[sourceB] {
		t.Fatalf("无 holdout 时两个源任务都应可用: %v", full.FailedNonHoldoutTaskIDs)
	}
	if len(full.FailedNonHoldoutTaskIDs) != 2 {
		t.Fatalf("rerun 白名单=%v, want 只有两个源任务", full.FailedNonHoldoutTaskIDs)
	}

	// 技能名用目录 basename，正文是 SKILL.md 原文。
	for _, name := range []string{"ctf-web", "ctf-pwn", "ctf-crypto"} {
		if !world.SkillNames[name] {
			t.Fatalf("技能名 %q 未收录: %v", name, world.SkillNames)
		}
	}
	if body := world.SkillBodies["ctf-web"]; !strings.Contains(body, "web 正文") {
		t.Fatalf("技能正文不是 SKILL.md 原文: %q", body)
	}
}

// 散装 .md 技能在 registry 里的 Dir 指向技能库根目录本身：既不能唯一标识技能，
// 也不是落盘脚本能写补丁的目录，必须退出门禁白名单（fail-closed），而不是被当成
// 「根目录名」这个技能。
func TestRetroSkillCatalogSkipsFlatMarkdown(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctf-web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctf-web", "SKILL.md"),
		[]byte("---\nname: ctf-web\ndescription: web\n---\n正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flat-writer.md"),
		[]byte("---\nname: flat-writer\ndescription: flat\n---\n散装正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	names, _, err := retroSkillCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || !names["ctf-web"] {
		t.Fatalf("散装 .md 不应进白名单: %v", names)
	}
	if names[filepath.Base(dir)] {
		t.Fatalf("技能库根目录名不得成为技能身份: %v", names)
	}
}

// 空技能目录是配置故障，必须报稳定错误而不是回一个「谁都改不了」的世界。
func TestBuildRetroGateWorldRejectsEmptyCatalog(t *testing.T) {
	s := newRetroTestServer(t)
	if _, err := buildRetroGateWorld(s.m.pg, 0, nil, t.TempDir()); err == nil {
		t.Fatal("空技能库必须报错")
	}
}
