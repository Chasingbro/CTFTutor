package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// spCall 用指定 token 调接口：提案路由按 owner 隔离，测试必须能换人调用。
func spCall(t *testing.T, s *Server, tok, method, path string, body any) (int, map[string]any) {
	t.Helper()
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

// spOwner 建一个 owner 用户并签 token；owner 角色才能穿过 requireOwner。
func spOwner(t *testing.T, s *Server, prefix string) (*db.User, string) {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: prefix + "-" + serverUniqueSuffix(), DisplayName: prefix,
		PassHash: "x", Role: db.RoleOwner,
	})
	if err != nil {
		t.Fatalf("建 owner %s 失败: %v", prefix, err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatalf("签 token 失败: %v", err)
	}
	return u, tok
}

// spBatch 落一条归属给定 owner 的已完成批次；提案表对批次有外键。
func spBatch(t *testing.T, s *Server, ownerID int64) int64 {
	t.Helper()
	var id int64
	if err := s.m.pg.QueryRow(`INSERT INTO evaluation_batches(owner_id,title,status,connection_id,
			runtime_kind,max_concurrency,max_attempts,attempt_timeout_seconds,batch_deadline_at)
		VALUES ($1,'sp','completed',NULL,'claude',1,1,60,now()+interval '10 minutes') RETURNING id`,
		ownerID).Scan(&id); err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, id) })
	return id
}

// spProposal 建一条 ctf-web 提案。D 起 applied 会写盘到 skills/ctf-web/SKILL.md，
// 因此这里确保测试服务器的 skillDir 下存在该技能文件，避免写盘因文件缺失而 400。
func spProposal(t *testing.T, s *Server, ownerID, batchID int64) int64 {
	t.Helper()
	if strings.TrimSpace(s.skillDir) != "" {
		dir := filepath.Join(s.skillDir, "ctf-web")
		if err := os.MkdirAll(dir, 0o755); err == nil {
			p := filepath.Join(dir, "SKILL.md")
			if _, statErr := os.Stat(p); statErr != nil {
				_ = os.WriteFile(p, []byte("# CTF Web\n\n## 概览\n测试夹具正文。\n"), 0o644)
			}
		}
	}
	id, err := s.m.pg.CreateSkillProposal(ownerID, batchID, json.RawMessage(`{"pattern":"上传题未确认解析"}`),
		"ctf-web", "- 先确认写入目录可执行。")
	if err != nil {
		t.Fatalf("建提案失败: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, id) })
	return id
}

func spItems(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["items"].([]any)
	if !ok {
		t.Fatalf("响应缺少 items 数组: %v", out)
	}
	items := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("items 元素不是对象: %v", it)
		}
		items = append(items, m)
	}
	return items
}

// 设置项：PUT 写入后 GET 回显；两个键缺失时回 0 / false。
func TestSettingsReviewerProfileAndAutoApply(t *testing.T) {
	s, do := newCTFTestServer(t)
	clear := func() {
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = ANY(ARRAY[$1,$2])`,
			settingReviewerProfileID, settingAutoSkillApply)
	}
	clear()
	t.Cleanup(clear)

	code, out := do("GET", "/api/settings", nil)
	if code != 200 {
		t.Fatalf("GET settings = %d %v", code, out)
	}
	if got, _ := out["reviewer_profile_id"].(float64); got != 0 {
		t.Fatalf("缺省 reviewer_profile_id = %v, want 0", out["reviewer_profile_id"])
	}
	if got, ok := out["auto_skill_apply"].(bool); !ok || got {
		t.Fatalf("缺省 auto_skill_apply = %v, want false", out["auto_skill_apply"])
	}

	code, out = do("PUT", "/api/settings", map[string]any{
		"reviewer_profile_id": 7, "auto_skill_apply": true,
	})
	if code != 200 {
		t.Fatalf("PUT settings = %d %v", code, out)
	}
	if got, _ := out["reviewer_profile_id"].(float64); got != 7 {
		t.Fatalf("PUT 回显 reviewer_profile_id = %v, want 7", out["reviewer_profile_id"])
	}
	if got, _ := out["auto_skill_apply"].(bool); !got {
		t.Fatalf("PUT 回显 auto_skill_apply = %v, want true", out["auto_skill_apply"])
	}

	// 落库值必须是 reviewer 读取时用的文本形式。
	raw, ok, err := s.m.pg.GetSetting(settingReviewerProfileID)
	if err != nil || !ok || raw != "7" {
		t.Fatalf("reviewer_profile_id 落库 = %q, %v, %v", raw, ok, err)
	}
	if !s.m.pg.GetBool(settingAutoSkillApply, false) {
		t.Fatal("auto_skill_apply 未落库")
	}

	code, out = do("GET", "/api/settings", nil)
	if code != 200 {
		t.Fatalf("GET settings 二次 = %d %v", code, out)
	}
	if got, _ := out["reviewer_profile_id"].(float64); got != 7 {
		t.Fatalf("回读 reviewer_profile_id = %v, want 7", out["reviewer_profile_id"])
	}
	if got, _ := out["auto_skill_apply"].(bool); !got {
		t.Fatalf("回读 auto_skill_apply = %v, want true", out["auto_skill_apply"])
	}
}

// list：只回自己的提案；batch_id 过滤生效，非法 batch_id 是 400（不是空集）。
func TestSkillProposalAPIListOwnerIsolation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	a, aTok := spOwner(t, s, "sp-a")
	b, bTok := spOwner(t, s, "sp-b")
	aBatch1 := spBatch(t, s, a.ID)
	aBatch2 := spBatch(t, s, a.ID)
	bBatch1 := spBatch(t, s, b.ID)
	spProposal(t, s, a.ID, aBatch1)
	spProposal(t, s, a.ID, aBatch1)
	spProposal(t, s, a.ID, aBatch2)
	bProposalID := spProposal(t, s, b.ID, bBatch1)

	code, out := spCall(t, s, aTok, "GET", "/api/ctf/skill-proposals", nil)
	if code != 200 {
		t.Fatalf("A list = %d %v", code, out)
	}
	items := spItems(t, out)
	if len(items) != 3 {
		t.Fatalf("A 看到 %d 条提案, want 3: %v", len(items), items)
	}
	for _, it := range items {
		if got, _ := it["owner_id"].(float64); int64(got) != a.ID {
			t.Fatalf("A 列表混入他人提案: %v", it)
		}
	}

	code, out = spCall(t, s, aTok, "GET", "/api/ctf/skill-proposals?batch_id="+itoa64(aBatch1), nil)
	if code != 200 {
		t.Fatalf("A list batch1 = %d %v", code, out)
	}
	items = spItems(t, out)
	if len(items) != 2 {
		t.Fatalf("batch_id 过滤后 %d 条, want 2: %v", len(items), items)
	}
	for _, it := range items {
		if got, _ := it["batch_id"].(float64); int64(got) != aBatch1 {
			t.Fatalf("批次过滤失效: %v", it)
		}
	}

	if code, out = spCall(t, s, aTok, "GET", "/api/ctf/skill-proposals?batch_id=abc", nil); code != 400 {
		t.Fatalf("非法 batch_id = %d %v, want 400", code, out)
	}

	code, out = spCall(t, s, bTok, "GET", "/api/ctf/skill-proposals", nil)
	if code != 200 {
		t.Fatalf("B list = %d %v", code, out)
	}
	items = spItems(t, out)
	if len(items) != 1 {
		t.Fatalf("B 看到 %d 条提案, want 1: %v", len(items), items)
	}
	if got, _ := items[0]["id"].(float64); int64(got) != bProposalID {
		t.Fatalf("B 看到的是 %v, want %d", items[0]["id"], bProposalID)
	}
}

// state：跨 owner 404、非法状态 400、非法迁移 409、verified/reverted 的证据要求 400。
func TestSkillProposalAPIStateTransitions(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	a, aTok := spOwner(t, s, "sp-state-a")
	b, bTok := spOwner(t, s, "sp-state-b")
	aBatch := spBatch(t, s, a.ID)
	verifyBatch := spBatch(t, s, a.ID)
	bBatch := spBatch(t, s, b.ID)

	state := func(id int64, body map[string]any) (int, map[string]any) {
		return spCall(t, s, aTok, "POST", "/api/ctf/skill-proposals/"+itoa64(id)+"/state", body)
	}
	reload := func(id int64) *db.SkillProposal {
		t.Helper()
		p, err := s.m.pg.SkillProposalByID(id)
		if err != nil {
			t.Fatalf("回读提案失败: %v", err)
		}
		if p == nil {
			t.Fatalf("提案 %d 消失", id)
		}
		return p
	}

	id := spProposal(t, s, a.ID, aBatch)

	// 他人提案与不存在的提案一律 404，不泄漏存在性。
	if code, out := spCall(t, s, bTok, "POST", "/api/ctf/skill-proposals/"+itoa64(id)+"/state",
		map[string]any{"status": "applied"}); code != 404 {
		t.Fatalf("跨 owner = %d %v, want 404", code, out)
	}
	if code, out := state(id+1_000_000, map[string]any{"status": "applied"}); code != 404 {
		t.Fatalf("不存在提案 = %d %v, want 404", code, out)
	}
	// 失败请求不得改动状态。
	if st := reload(id).Status; st != "proposed" {
		t.Fatalf("失败请求改了状态: %s", st)
	}

	if code, out := state(id, map[string]any{"status": "bogus"}); code != 400 {
		t.Fatalf("非法 status = %d %v, want 400", code, out)
	}
	// proposed→verified 跳过「应用 + holdout 验证」，即使带 batch 也必须 409。
	if code, out := state(id, map[string]any{"status": "verified", "verification_batch_id": verifyBatch}); code != 409 {
		t.Fatalf("proposed→verified = %d %v, want 409", code, out)
	}

	if code, out := state(id, map[string]any{"status": "applied", "reason": "顺手写的原因"}); code != 200 {
		t.Fatalf("proposed→applied = %d %v", code, out)
	}
	if p := reload(id); p.Status != "applied" || p.AppliedAt == nil {
		t.Fatalf("applied 落库不完整: %+v", p)
	}
	// reason 只在 reverted/rejected 落 reject_reason，applied 不能顺手带上。
	if p := reload(id); p.RejectReason != "" {
		t.Fatalf("applied 写了 reject_reason: %q", p.RejectReason)
	}

	// verified 必须有验证批次证据（P1-1 评审裁定）。
	if code, out := state(id, map[string]any{"status": "verified"}); code != 400 {
		t.Fatalf("verified 缺 verification_batch_id = %d %v, want 400", code, out)
	}
	if st := reload(id).Status; st != "applied" {
		t.Fatalf("缺证据的 verified 改了状态: %s", st)
	}
	// 外键只保证批次存在：别人的批次不能当自己的验证证据，且不泄漏批次存在性。
	if code, out := state(id, map[string]any{"status": "verified", "verification_batch_id": bBatch}); code != 404 {
		t.Fatalf("verified 跨 owner 批次 = %d %v, want 404", code, out)
	}
	if code, out := state(id, map[string]any{"status": "verified", "verification_batch_id": bBatch + 1_000_000}); code != 404 {
		t.Fatalf("verified 不存在批次 = %d %v, want 404", code, out)
	}
	if p := reload(id); p.Status != "applied" || p.VerificationBatchID != nil {
		t.Fatalf("被拒的 verified 改了状态: %+v", p)
	}
	if code, out := state(id, map[string]any{"status": "verified", "verification_batch_id": verifyBatch}); code != 200 {
		t.Fatalf("applied→verified = %d %v", code, out)
	}
	p := reload(id)
	if p.Status != "verified" || p.VerifiedAt == nil ||
		p.VerificationBatchID == nil || *p.VerificationBatchID != verifyBatch {
		t.Fatalf("verified 落库不完整: %+v", p)
	}

	// reverted 必须写原因。
	revID := spProposal(t, s, a.ID, aBatch)
	if code, out := state(revID, map[string]any{"status": "applied"}); code != 200 {
		t.Fatalf("reverted 前置 applied = %d %v", code, out)
	}
	if code, out := state(revID, map[string]any{"status": "reverted"}); code != 400 {
		t.Fatalf("reverted 缺 reason = %d %v, want 400", code, out)
	}
	if st := reload(revID).Status; st != "applied" {
		t.Fatalf("缺 reason 的 reverted 改了状态: %s", st)
	}
	if code, out := state(revID, map[string]any{"status": "reverted", "reason": "holdout 回归", "verification_batch_id": verifyBatch}); code != 200 {
		t.Fatalf("applied→reverted = %d %v", code, out)
	}
	// 回滚同样要留验证证据：reverted 携带的 verification_batch_id 必须落库。
	if p := reload(revID); p.Status != "reverted" || p.RejectReason != "holdout 回归" ||
		p.VerificationBatchID == nil || *p.VerificationBatchID != verifyBatch {
		t.Fatalf("reverted 落库不完整: %+v", p)
	}

	// rejected 走同一白名单，proposed→rejected 是合法迁移，原因落 reject_reason。
	rejID := spProposal(t, s, a.ID, aBatch)
	if code, out := state(rejID, map[string]any{"status": "rejected", "reason": "证据不足"}); code != 200 {
		t.Fatalf("proposed→rejected = %d %v", code, out)
	}
	if p := reload(rejID); p.Status != "rejected" || p.RejectReason != "证据不足" {
		t.Fatalf("rejected 落库不完整: %+v", p)
	}
}
