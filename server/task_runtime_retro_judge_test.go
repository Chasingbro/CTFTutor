package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// openJudgeTestDB 在 openTaskAuditTestDB 之上补建 llm_usage 计量表：生产由启动流程
// 创建（server/manager.go 的 EnsureLLMUsageTable），测试直接拼 Server 绕过了它，
// 而 Judge 走真实 LLM 调用路径会写计量账本，缺表只会刷 insert 报错噪音。
func openJudgeTestDB(t *testing.T) *db.DB {
	t.Helper()
	pg := openTaskAuditTestDB(t)
	if err := pg.EnsureLLMUsageTable(); err != nil {
		t.Fatalf("EnsureLLMUsageTable: %v", err)
	}
	return pg
}

// judgeRequest 直接调用某个 handler，并按既有复盘测试的口径注入 viewer 身份。
func judgeRequest(s *Server, viewerID int64, role, method, target string, pathValues map[string]string, h http.HandlerFunc) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(""))
	for k, v := range pathValues {
		r.SetPathValue(k, v)
	}
	ctx := context.WithValue(r.Context(), ctxUserID, viewerID)
	ctx = context.WithValue(ctx, ctxRole, role)
	rec := httptest.NewRecorder()
	h(rec, r.WithContext(ctx))
	return rec
}

// newJudgeFakeLLM 起一个 OpenAI 兼容假服务：记录收到的完整请求体（用来断言脱敏），
// 并回固定 JSON。
func newJudgeFakeLLM(t *testing.T, reply string) (string, func() string) {
	t.Helper()
	var mu sync.Mutex
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		last = string(raw)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` +
			mustJSONString(reply) + `}}],"model":"m","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() string {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

const judgeTestReply = `{
  "root_causes": [{"summary":"扫描被拦截","detail":"多次 nmap 失败","evidence":["tool:nmap","bogus-ref"]}],
  "kb_proposals": [
    {"name":"Spring Actuator 指纹","category":"web","kind":"technique","content":"先看 /actuator"},
    {"name":"坏 kind","category":"web","kind":"nonsense","content":"x"}
  ],
  "skill_proposals": [
    {"skill_name":"cve-fingerprint-nday","section":"第二步","patch":"先跑 nuclei -duc","patch_summary":"补 nuclei 步骤"},
    {"skill_name":"not-exist-skill","section":"x","patch":"y","patch_summary":"z"}
  ],
  "strategy_proposals": [
    {"key":"attitude_strategy","value":"hard_first","reason":"题目偏难"},
    {"key":"scout_first","value":false,"reason":"先直攻"},
    {"key":"posture","value":"aggressive","reason":"非法键"}
  ],
  "unexpected_key": {"a":1}
}`

func TestRuntimeRetroJudgeLifecycle(t *testing.T) {
	pg := openJudgeTestDB(t)
	ownerUser, err := pg.CreateUser(db.User{
		Username: "judge-owner-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherUser, err := pg.CreateUser(db.User{
		Username: "judge-other-" + serverUniqueSuffix(), DisplayName: "x", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID, expID := newRetroTestTask(t, pg, &ownerUser.ID, "done", false)

	var reportID int64
	if err := pg.QueryRow(`
INSERT INTO task_runtime_retro_reports(task_id, owner_id, task_status, evidence_state, evidence_version, evidence_digest)
VALUES ($1,$2,'done','available','v1','digest-judge') RETURNING id`, taskID, ownerUser.ID).Scan(&reportID); err != nil {
		t.Fatal(err)
	}

	skillDir := t.TempDir()
	skillPath := filepath.Join(skillDir, "cve-fingerprint-nday", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	originalSkill := "# 指纹 playbook\n"
	if err := os.WriteFile(skillPath, []byte(originalSkill), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM skill_proposals WHERE owner_id=$1`, ownerUser.ID)
		_, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE owner_id=$1`, ownerUser.ID)
		_, _ = pg.Exec(`DELETE FROM kb_nodes WHERE id LIKE 'judge-%'`)
		_, _ = pg.Exec(`DELETE FROM users WHERE id IN ($1,$2)`, ownerUser.ID, otherUser.ID)
	})

	// 轨迹里放一条明文 flag 与一条 search_local_kb 查询：前者必须被脱敏。
	if _, err := pg.Exec(`
INSERT INTO activity(exploration_id, worker, kind, tool, is_error, summary, detail, metadata)
VALUES ($1,'worker','tool_result','nmap',true,$2,$3,'{}'::jsonb),
       ($1,'worker','tool_use','search_local_kb',false,'检索','{}'::jsonb,$4::jsonb)`,
		expID, "扫描失败 flag{judge_leak_probe}", "输出里带 flag{judge_leak_probe}",
		`{"input":"Spring CVE"}`); err != nil {
		t.Fatal(err)
	}

	s := &Server{ctx: context.Background(), m: &Manager{pg: pg}, skillDir: skillDir}
	idPath := map[string]string{"id": fmt.Sprint(reportID)}

	// 1. 没有可用模型时必须 503，且不能把状态改成 queued。
	if rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
		"/api/runtime-retros/x/judge", idPath, s.postRuntimeRetroJudge); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("无 LLM 时启动 = %d, want 503", rec.Code)
	}
	var status string
	if err := pg.QueryRow(`SELECT judge_status FROM task_runtime_retro_reports WHERE id=$1`, reportID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != db.RuntimeRetroJudgeNone {
		t.Fatalf("无 LLM 时状态被改写为 %q", status)
	}

	// 2. 越权一律 404（启动、详情、提案动作）。
	if rec := judgeRequest(s, otherUser.ID, db.RoleTrainee, http.MethodPost,
		"/api/runtime-retros/x/judge", idPath, s.postRuntimeRetroJudge); rec.Code != http.StatusNotFound {
		t.Fatalf("越权启动 = %d, want 404", rec.Code)
	}
	if rec := judgeRequest(s, otherUser.ID, db.RoleTrainee, http.MethodGet,
		"/api/runtime-retros/x", idPath, s.getRuntimeRetro); rec.Code != http.StatusNotFound {
		t.Fatalf("越权详情 = %d, want 404", rec.Code)
	}

	// 3. 接上假模型后启动，异步跑到 done。
	baseURL, prompt := newJudgeFakeLLM(t, judgeTestReply)
	applyDraftAssistantLLM(t, s, baseURL)
	if rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
		"/api/runtime-retros/x/judge", idPath, s.postRuntimeRetroJudge); rec.Code != http.StatusAccepted {
		t.Fatalf("启动 = %d %s, want 202", rec.Code, rec.Body.String())
	}

	var judge map[string]any
	deadline := time.Now().Add(20 * time.Second)
	for {
		rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodGet, "/api/runtime-retros/x", idPath, s.getRuntimeRetro)
		var view map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		judge, _ = view["judge"].(map[string]any)
		if judge != nil && judge["status"] == db.RuntimeRetroJudgeDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Judge 未在时限内完成: %v", judge)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 4. 脱敏：送进模型的证据里不能出现明文 flag。
	sent := prompt()
	if strings.Contains(sent, "flag{judge_leak_probe}") {
		t.Fatal("明文 flag 进了 Judge 提示词")
	}
	if !strings.Contains(sent, "[REDACTED_FLAG]") {
		t.Fatalf("证据里没有脱敏标记: %s", sent)
	}

	// 5. 结构化过滤：非法 kind / 不存在的技能 / 非法策略键 / 未知顶层键都要被丢弃。
	payload, _ := judge["payload"].(map[string]any)
	if payload == nil {
		t.Fatalf("done 但没有 payload: %v", judge)
	}
	if got := len(payload["root_causes"].([]any)); got != 1 {
		t.Fatalf("root_causes = %d, want 1", got)
	}
	rc := payload["root_causes"].([]any)[0].(map[string]any)
	if refs := rc["evidence"].([]any); len(refs) != 1 || refs[0] != "tool:nmap" {
		t.Fatalf("evidence 引用未过滤: %v", refs)
	}
	if got := len(payload["kb_proposals"].([]any)); got != 1 {
		t.Fatalf("kb_proposals = %d, want 1", got)
	}
	if got := len(payload["skill_proposals"].([]any)); got != 1 {
		t.Fatalf("skill_proposals = %d, want 1", got)
	}
	if got := len(payload["strategy_proposals"].([]any)); got != 2 {
		t.Fatalf("strategy_proposals = %d, want 2", got)
	}
	rejected := fmt.Sprint(payload["rejected_fields"])
	for _, want := range []string{"unexpected_key", "kb_proposals[1].kind", "skill_proposals[1].skill_name", "strategy_proposals[2].key/value"} {
		if !strings.Contains(rejected, want) {
			t.Fatalf("rejected_fields 缺少 %q: %s", want, rejected)
		}
	}

	adopt := func(pid string) *httptest.ResponseRecorder {
		return judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
			"/api/runtime-retros/x/proposals/"+pid+"/adopt", map[string]string{"id": fmt.Sprint(reportID), "pid": pid},
			s.postRuntimeRetroProposalAdopt)
	}
	ignore := func(pid string) *httptest.ResponseRecorder {
		return judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
			"/api/runtime-retros/x/proposals/"+pid+"/ignore", map[string]string{"id": fmt.Sprint(reportID), "pid": pid},
			s.postRuntimeRetroProposalIgnore)
	}

	// 6. 根因不是可执行提案；未知 pid 也 404。
	if rec := adopt("rc-1"); rec.Code != http.StatusNotFound {
		t.Fatalf("采纳根因 = %d, want 404", rec.Code)
	}

	// 7. KB 提案 → draft 节点，绝不直接 published。
	if rec := adopt("kb-1"); rec.Code != http.StatusOK {
		t.Fatalf("采纳 KB = %d %s", rec.Code, rec.Body.String())
	}
	var nodeStatus, nodeSource string
	nodeID := fmt.Sprintf("judge-%d-kb-1", reportID)
	if err := pg.QueryRow(`SELECT status, source FROM kb_nodes WHERE id=$1`, nodeID).Scan(&nodeStatus, &nodeSource); err != nil {
		t.Fatal(err)
	}
	if nodeStatus != db.KBStatusDraft || nodeSource != "agent" {
		t.Fatalf("KB 节点 status=%q source=%q, want draft/agent", nodeStatus, nodeSource)
	}

	// 8. Skill 提案 → 进队列待审，磁盘上的 SKILL.md 必须原封不动。
	if rec := adopt("skill-1"); rec.Code != http.StatusOK {
		t.Fatalf("采纳 Skill = %d %s", rec.Code, rec.Body.String())
	}
	var propStatus, propSkill string
	if err := pg.QueryRow(`
SELECT status, skill FROM skill_proposals
WHERE owner_id=$1 AND finding->>'proposal_id'='skill-1'`, ownerUser.ID).Scan(&propStatus, &propSkill); err != nil {
		t.Fatal(err)
	}
	if propStatus != db.SkillProposalProposed || propSkill != "cve-fingerprint-nday" {
		t.Fatalf("Skill 提案 status=%q skill=%q", propStatus, propSkill)
	}
	if body, err := os.ReadFile(skillPath); err != nil || string(body) != originalSkill {
		t.Fatalf("采纳 Skill 提案不应改盘: %q %v", string(body), err)
	}

	// 9. 策略提案 → 只改该任务的 strategy_config。
	if rec := adopt("strategy-1"); rec.Code != http.StatusOK {
		t.Fatalf("采纳策略 = %d %s", rec.Code, rec.Body.String())
	}
	var attitude string
	if err := pg.QueryRow(`SELECT challenge_card->'strategy'->>'attitude_strategy' FROM tasks WHERE id=$1`, taskID).Scan(&attitude); err != nil {
		t.Fatal(err)
	}
	if attitude != "hard_first" {
		t.Fatalf("attitude_strategy = %q, want hard_first", attitude)
	}

	// 10. 同一提案只能决策一次。
	if rec := adopt("kb-1"); rec.Code != http.StatusConflict {
		t.Fatalf("重复采纳 = %d, want 409", rec.Code)
	}
	if rec := ignore("strategy-2"); rec.Code != http.StatusOK {
		t.Fatalf("忽略 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := ignore("strategy-2"); rec.Code != http.StatusConflict {
		t.Fatalf("重复忽略 = %d, want 409", rec.Code)
	}

	// 11. 决策随详情可见；运行中再次启动返回 409。
	rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodGet, "/api/runtime-retros/x", idPath, s.getRuntimeRetro)
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	decisions, _ := view["judge"].(map[string]any)["decisions"].(map[string]any)
	if _, ok := decisions["kb-1"]; !ok {
		t.Fatalf("详情里看不到决策: %v", view["judge"])
	}
	if _, err := pg.Exec(`UPDATE task_runtime_retro_reports SET judge_status='running' WHERE id=$1`, reportID); err != nil {
		t.Fatal(err)
	}
	if rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
		"/api/runtime-retros/x/judge", idPath, s.postRuntimeRetroJudge); rec.Code != http.StatusConflict {
		t.Fatalf("运行中再次启动 = %d, want 409", rec.Code)
	}
}

// TestRuntimeRetroJudgeRejectsBadReply 模型没给 JSON 时必须落 failed，而不是静默当成空提案。
func TestRuntimeRetroJudgeRejectsBadReply(t *testing.T) {
	pg := openJudgeTestDB(t)
	ownerUser, err := pg.CreateUser(db.User{
		Username: "judge-bad-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerUser.ID) })
	taskID, _ := newRetroTestTask(t, pg, &ownerUser.ID, "done", false)
	var reportID int64
	if err := pg.QueryRow(`
INSERT INTO task_runtime_retro_reports(task_id, owner_id, task_status, evidence_state, evidence_version, evidence_digest)
VALUES ($1,$2,'done','available','v1','digest-bad') RETURNING id`, taskID, ownerUser.ID).Scan(&reportID); err != nil {
		t.Fatal(err)
	}

	s := &Server{ctx: context.Background(), m: &Manager{pg: pg}, skillDir: t.TempDir()}
	baseURL, _ := newJudgeFakeLLM(t, "抱歉，我没法给出 JSON。")
	applyDraftAssistantLLM(t, s, baseURL)
	if rec := judgeRequest(s, ownerUser.ID, db.RoleTrainee, http.MethodPost,
		"/api/runtime-retros/x/judge", map[string]string{"id": fmt.Sprint(reportID)}, s.postRuntimeRetroJudge); rec.Code != http.StatusAccepted {
		t.Fatalf("启动 = %d", rec.Code)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var status, errMsg string
		if err := pg.QueryRow(`SELECT judge_status, judge_error FROM task_runtime_retro_reports WHERE id=$1`, reportID).Scan(&status, &errMsg); err != nil {
			t.Fatal(err)
		}
		if status == db.RuntimeRetroJudgeFailed {
			if strings.TrimSpace(errMsg) == "" {
				t.Fatal("failed 但没有错误原因")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("未在时限内落到 failed: %s", status)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
