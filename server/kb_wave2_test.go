package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

const wave2SeedPath = "../kb/playbooks/seed_playbooks.jsonl"

// wave2SeedIDs 读取种子文件里的全部节点 id，供测试清理与断言。
func wave2SeedIDs(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(wave2SeedPath)
	if err != nil {
		t.Fatalf("打开种子文件失败: %v", err)
	}
	defer f.Close()
	var ids []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && strings.TrimSpace(e.ID) != "" {
			ids = append(ids, e.ID)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("读取种子文件失败: %v", err)
	}
	return ids
}

func wave2CleanupSeedNodes(t *testing.T, pg *db.DB, ids []string) {
	t.Helper()
	for _, id := range ids {
		_, _ = pg.Exec(`DELETE FROM kb_nodes WHERE id=$1`, id)
	}
}

func TestLoadSeedPlaybooks_Idempotent(t *testing.T) {
	s, _ := newRetestServer(t)
	pg := s.m.pg
	ids := wave2SeedIDs(t)
	if len(ids) < 38 {
		t.Fatalf("种子文件条目=%d, want >=38", len(ids))
	}
	wave2CleanupSeedNodes(t, pg, ids)
	t.Cleanup(func() { wave2CleanupSeedNodes(t, pg, ids) })

	first, err := s.LoadSeedPlaybooks(context.Background(), wave2SeedPath)
	if err != nil {
		t.Fatalf("首次加载: %v", err)
	}
	if first < 38 {
		t.Fatalf("首次加载条数=%d, want >=38", first)
	}
	var n int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM kb_nodes
WHERE source='seed' AND status='published' AND kind IN ('playbook','antipattern') AND id = ANY($1::text[])`, ids).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 38 {
		t.Fatalf("入库种子卡=%d, want >=38", n)
	}

	// 重复加载幂等：第二次不应报错，数量不回退。
	second, err := s.LoadSeedPlaybooks(context.Background(), wave2SeedPath)
	if err != nil {
		t.Fatalf("重复加载: %v", err)
	}
	if second < 38 {
		t.Fatalf("重复加载条数=%d, want >=38", second)
	}

	// 人工改过的节点绝不能被种子覆盖。
	humanID := ids[0]
	if _, err := pg.Exec(`UPDATE kb_nodes SET source='human', name='人工改过的卡' WHERE id=$1`, humanID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadSeedPlaybooks(context.Background(), wave2SeedPath); err != nil {
		t.Fatalf("human 存在时加载: %v", err)
	}
	var name, source string
	if err := pg.QueryRow(`SELECT name, source FROM kb_nodes WHERE id=$1`, humanID).Scan(&name, &source); err != nil {
		t.Fatal(err)
	}
	if name != "人工改过的卡" || source != "human" {
		t.Fatalf("human 节点被种子覆盖: name=%q source=%q", name, source)
	}
}

func TestPushPlaybooksForText_MatchesAndCapsLength(t *testing.T) {
	s, _ := newRetestServer(t)
	pg := s.m.pg
	ids := wave2SeedIDs(t)
	wave2CleanupSeedNodes(t, pg, ids)
	t.Cleanup(func() { wave2CleanupSeedNodes(t, pg, ids) })
	if _, err := s.LoadSeedPlaybooks(context.Background(), wave2SeedPath); err != nil {
		t.Fatalf("加载种子: %v", err)
	}

	const taskID int64 = 9000010
	_, _ = pg.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID)
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID) })

	text := "侦察结果：GET /api/v1/dashboard/base 返回 version，Server 1Panel；响应头 X-Jenkins: 2.4.0"
	block, hits := s.PushPlaybooksForText(context.Background(), taskID, text, 5)
	if strings.TrimSpace(block) == "" {
		t.Fatal("指纹命中但推卡块为空")
	}
	if len(block) > kbFingerprintPushMaxBytes {
		t.Fatalf("推卡块长度=%d, want <= %d", len(block), kbFingerprintPushMaxBytes)
	}
	if len(hits) == 0 || len(hits) > kbFingerprintPushMaxCards {
		t.Fatalf("命中卡数=%d, want 1..%d", len(hits), kbFingerprintPushMaxCards)
	}
	want := map[string]bool{
		"pb-1panel-panel-rce": false,
		"pb-jenkins-unauth":   false,
	}
	for _, id := range hits {
		if _, ok := want[id]; ok {
			want[id] = true
		}
	}
	for id, found := range want {
		if !found {
			t.Fatalf("命中列表缺少 %s: %v", id, hits)
		}
	}
	var hitCount int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM task_kb_node_hits WHERE task_id=$1`, taskID).Scan(&hitCount); err != nil {
		t.Fatal(err)
	}
	if hitCount != len(hits) {
		t.Fatalf("task_kb_node_hits=%d, want %d", hitCount, len(hits))
	}
}

func TestPutKBEmbeddingConfig_SavesAndNoKeyEcho(t *testing.T) {
	// 屏蔽环境变量回退，确保断言只反映 settings 表。
	t.Setenv("CTF_EMBEDDING_BASE_URL", "")
	t.Setenv("CTF_EMBEDDING_API_KEY", "")
	t.Setenv("CTF_EMBEDDING_MODEL", "")
	s, _ := newRetestServer(t)
	pg := s.m.pg
	clear := func() {
		for _, k := range []string{"embedding_base_url", "embedding_model", "embedding_api_key"} {
			_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, k)
		}
	}
	clear()
	t.Cleanup(clear)

	call := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/system/kb-embeddings/config", strings.NewReader(body))
		ctx := context.WithValue(r.Context(), ctxUserID, int64(1))
		ctx = context.WithValue(ctx, ctxRole, db.RoleOwner)
		rec := httptest.NewRecorder()
		s.putKBEmbeddingConfig(rec, r.WithContext(ctx))
		return rec
	}

	const secret = "sk-secret-wave2"
	rec := call(`{"base_url":"http://127.0.0.1:18080/v1","model":"text-embedding-test","api_key":"` + secret + `"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("保存配置 = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("响应回显了明文 api_key")
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["base_url"] != "http://127.0.0.1:18080/v1" {
		t.Fatalf("base_url 回显=%v", resp["base_url"])
	}
	if resp["api_key_set"] != true || resp["model"] != "text-embedding-test" {
		t.Fatalf("状态响应异常: %v", resp)
	}
	if v, ok, _ := pg.GetSetting("embedding_api_key"); !ok || v != secret {
		t.Fatalf("api_key 未落库: %q ok=%v", v, ok)
	}

	// 留空 api_key 不得覆盖旧 key。
	rec = call(`{"base_url":"http://127.0.0.1:18080/v1","model":"m2","api_key":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("二次保存 = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("二次响应回显了明文 api_key")
	}
	if v, ok, _ := pg.GetSetting("embedding_api_key"); !ok || v != secret {
		t.Fatalf("留空 api_key 覆盖了旧 key: %q", v)
	}

	// clear_api_key=true 才清空。
	rec = call(`{"clear_api_key":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("清空 = %d %s", rec.Code, rec.Body.String())
	}
	var resp2 map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2["api_key_set"] == true {
		t.Fatal("clear_api_key 后 api_key_set 仍为 true")
	}
	if v, ok, _ := pg.GetSetting("embedding_api_key"); ok && v != "" {
		t.Fatalf("clear_api_key 后仍保留 key: %q", v)
	}
}

func TestRetroJudgeKBProposal_AllowsPlaybookAndAntipattern(t *testing.T) {
	s := &Server{skillDir: t.TempDir()}
	reply := `{
  "kb_proposals": [
    {"name":"1Panel 未授权推进","category":"web","kind":"playbook","content":"先读版本再试未授权 API",
     "playbook":{"fingerprints":["1Panel","/api/v1/dashboard/base"],"verify_cmd":"curl -s http://t/api/v1/dashboard/base","exploit_steps":["读版本"],"expected_signal":"返回 version","pitfalls":["新版锁定"]}},
    {"name":"盲目爆破 1Panel 登录","category":"web","kind":"antipattern","content":"锁定后连续爆破只会封 IP"}
  ]
}`
	payload, err := s.parseRetroJudgeReply(reply, "test-model", 0)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(payload.KBProposals) != 2 {
		t.Fatalf("KB 提案=%d, want 2; rejected=%v", len(payload.KBProposals), payload.RejectedFields)
	}
	kinds := map[string]bool{}
	for _, p := range payload.KBProposals {
		kinds[p.Kind] = true
	}
	if !kinds["playbook"] || !kinds["antipattern"] {
		t.Fatalf("playbook/antipattern 未被接受: %v", kinds)
	}
	if len(payload.KBProposals[0].Playbook) == 0 {
		t.Fatal("结构化 playbook 未保留")
	}
	for _, rf := range payload.RejectedFields {
		if strings.Contains(rf, ".kind") {
			t.Fatalf("合法 kind 被拒绝: %v", payload.RejectedFields)
		}
	}
}
