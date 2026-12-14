package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// mockKBEmbedding 把文本映射到固定 4 维空间的语义组，模拟「别名/中英文跨词面」召回：
//
//	dim0: thinkphp / tp5
//	dim1: 5.0.23 / invokefunction / rce / 漏洞 / 利用
//	dim2: nginx / lfi / 日志
//	dim3: 其它兜底
func mockKBEmbedding(text string) []float64 {
	low := strings.ToLower(text)
	vec := make([]float64, 4)
	if strings.Contains(low, "thinkphp") || strings.Contains(low, "tp5") {
		vec[0] = 1
	}
	if strings.Contains(low, "5.0.23") || strings.Contains(low, "invokefunction") || strings.Contains(low, "rce") ||
		strings.Contains(low, "漏洞") || strings.Contains(low, "利用") {
		vec[1] = 1
	}
	if strings.Contains(low, "nginx") || strings.Contains(low, "lfi") || strings.Contains(low, "日志") {
		vec[2] = 1
	}
	if vec[0] == 0 && vec[1] == 0 && vec[2] == 0 {
		vec[3] = 1
	}
	return vec
}

// newMockEmbeddingServer 起一个 OpenAI 兼容 /embeddings 假服务。
func newMockEmbeddingServer(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var calls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		var req struct {
			Input []string `json:"input"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		type item struct {
			Embedding []float64 `json:"embedding"`
			Index     int       `json:"index"`
		}
		out := struct {
			Data  []item `json:"data"`
			Model string `json:"model"`
		}{Model: "mock-embed"}
		for i, in := range req.Input {
			out.Data = append(out.Data, item{Embedding: mockKBEmbedding(in), Index: i})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func clearKBEmbeddingSettings(t *testing.T, pg *db.DB) {
	t.Helper()
	keys := []string{"embedding_base_url", "embedding_api_key", "embedding_model"}
	if _, err := pg.Exec(`DELETE FROM settings WHERE key = ANY($1::text[])`, keys); err != nil {
		t.Fatalf("clear embedding settings: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM settings WHERE key = ANY($1::text[])`, keys)
	})
}

func configureKBEmbedding(t *testing.T, pg *db.DB, baseURL string) {
	t.Helper()
	clearKBEmbeddingSettings(t, pg)
	if err := pg.SetSetting("embedding_base_url", baseURL+"/v1"); err != nil {
		t.Fatalf("set base_url: %v", err)
	}
	if err := pg.SetSetting("embedding_model", "mock-embed"); err != nil {
		t.Fatalf("set model: %v", err)
	}
	if err := pg.SetSetting("embedding_api_key", "unit-test-secret-key"); err != nil {
		t.Fatalf("set api_key: %v", err)
	}
}

// seedHybridKBNodes 写入一组 playbook / heuristic 节点，并给 playbook 挂一条 kb_steps。
func seedHybridKBNodes(t *testing.T, pg *db.DB) (packID int64) {
	t.Helper()
	var expID, taskID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('hybtest') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("exploration: %v", err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(description,goal,exploration_id,mode,status)
		VALUES ('hybtest','hybtest',$1,'solve','done') RETURNING id`, expID).Scan(&taskID); err != nil {
		t.Fatalf("task: %v", err)
	}
	if err := pg.QueryRow(`INSERT INTO kb_packs(task_id,status,title) VALUES ($1,'published','hybtest pack') RETURNING id`, taskID).Scan(&packID); err != nil {
		t.Fatalf("kb_pack: %v", err)
	}
	playbook := `{"scenario":"web_business","fingerprints":["ThinkPHP","X-Powered-By: ThinkPHP"],` +
		`"verify_cmd":"curl -s 'http://t/index.php?s=index/think\\app/invokefunction&function=phpinfo'",` +
		`"expected_signal":"返回 phpinfo 页面","pitfalls":["5.0.23 之后默认关闭 invokefunction"]}`
	mustExec(t, pg, `INSERT INTO kb_nodes(id,name,category,kind,aliases,playbook)
		VALUES ('hybtest-tp5','ThinkPHP 5.0.23 invokefunction RCE','web','playbook',ARRAY['TP5','ThinkPHP'],$1::jsonb)
		ON CONFLICT (id) DO UPDATE SET playbook=EXCLUDED.playbook`, playbook)
	mustExec(t, pg, `INSERT INTO kb_nodes(id,name,category,kind,aliases)
		VALUES ('hybtest-tp5-heur','ThinkPHP 版本探测小技巧','web','heuristic',ARRAY['ThinkPHP'])
		ON CONFLICT (id) DO NOTHING`)
	mustExec(t, pg, `INSERT INTO kb_steps(pack_id,step_no,title,command,observation)
		VALUES ($1,1,'探测 ThinkPHP 指纹',$2,$3) ON CONFLICT (pack_id,step_no) DO NOTHING`,
		packID, "curl -sI http://t/ ; grep -i thinkphp", "响应头含 X-Powered-By: ThinkPHP")
	mustExec(t, pg, `INSERT INTO kb_pack_nodes(pack_id,node_id) VALUES ($1,'hybtest-tp5')
		ON CONFLICT (pack_id,node_id) DO NOTHING`, packID)

	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM kb_packs WHERE id=$1`, packID)
		_, _ = pg.Exec(`DELETE FROM kb_nodes WHERE id LIKE 'hybtest-%'`)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return packID
}

// TestKBHybrid_RRFAndKindWeighting 验证：
//  1. 查询「ThinkPHP 5.0.23」能经语义向量召回别名「TP5 invokefunction」的 playbook 节点；
//  2. playbook 节点排名高于同词 heuristic 节点（RRF × kind 权重）。
func TestKBHybrid_RRFAndKindWeighting(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	srv, calls := newMockEmbeddingServer(t)
	configureKBEmbedding(t, pg, srv.URL)
	seedHybridKBNodes(t, pg)

	s := &Server{m: &Manager{pg: pg}}
	stats := s.SyncKBEmbeddings(context.Background())
	if stats.Error != "" {
		t.Fatalf("sync error: %s", stats.Error)
	}
	if stats.NewlyEmbedded == 0 {
		t.Fatalf("expected some nodes embedded, stats=%+v", stats)
	}
	if atomic.LoadInt64(calls) == 0 {
		t.Fatalf("mock embedding server was never called")
	}

	results := s.HybridSearchKBNodes(context.Background(), "ThinkPHP 5.0.23", "web", "web_business", 30)
	if len(results) == 0 {
		t.Fatalf("expected hybrid results, got none")
	}
	pbIdx, heurIdx := -1, -1
	for i, r := range results {
		switch r.ID {
		case "hybtest-tp5":
			pbIdx = i
			if r.Kind != "playbook" {
				t.Fatalf("hybtest-tp5 kind=%q want playbook", r.Kind)
			}
		case "hybtest-tp5-heur":
			heurIdx = i
		}
	}
	if pbIdx < 0 {
		t.Fatalf("playbook node not recalled (semantic alias miss); results=%v", resultIDs(results))
	}
	if heurIdx < 0 {
		t.Fatalf("heuristic node not recalled; results=%v", resultIDs(results))
	}
	if pbIdx > heurIdx {
		t.Fatalf("playbook ranked below heuristic (pb=%d heur=%d); results=%v", pbIdx, heurIdx, resultIDs(results))
	}
}

// TestKBHybrid_JoinsPlaybookAndSteps 验证检索结果联表带出 playbook 字段与 kb_steps，
// 且 search_local_kb 工具把它们渲染进 detail。
func TestKBHybrid_JoinsPlaybookAndSteps(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	srv, _ := newMockEmbeddingServer(t)
	configureKBEmbedding(t, pg, srv.URL)
	seedHybridKBNodes(t, pg)

	s := &Server{m: &Manager{pg: pg}, skillDir: t.TempDir()}
	if stats := s.SyncKBEmbeddings(context.Background()); stats.Error != "" {
		t.Fatalf("sync error: %s", stats.Error)
	}

	results := s.HybridSearchKBNodes(context.Background(), "ThinkPHP 5.0.23", "web", "web_business", 10)
	var tp5 *KBNodeResult
	for i := range results {
		if results[i].ID == "hybtest-tp5" {
			tp5 = &results[i]
		}
	}
	if tp5 == nil {
		t.Fatalf("playbook node missing from hybrid results")
	}
	var pb map[string]any
	if err := json.Unmarshal(tp5.Playbook, &pb); err != nil {
		t.Fatalf("playbook not valid json: %v", err)
	}
	if !strings.Contains(fmt.Sprint(pb["verify_cmd"]), "invokefunction") {
		t.Fatalf("playbook verify_cmd missing: %v", pb["verify_cmd"])
	}
	if len(tp5.Steps) == 0 || !strings.Contains(tp5.Steps[0].Command, "curl") {
		t.Fatalf("steps not joined: %+v", tp5.Steps)
	}
	// 单条步骤命令有界截断。
	if r := []rune(tp5.Steps[0].Command); len(r) > kbStepFieldMax+1 {
		t.Fatalf("step command not bounded: %d runes", len(r))
	}

	// 走 search_local_kb 工具：detail 应含 playbook 验证命令与步骤。
	tool := s.searchLocalKBTool(&Task{ID: "0"})
	res, err := tool.Call(context.Background(), json.RawMessage(`{"query":"ThinkPHP 5.0.23","scenario":"web_business","limit":10}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("tool call failed: err=%v res=%s", err, res.Flatten())
	}
	var found bool
	for _, h := range decodeHits(t, res.Flatten()) {
		if h["task"] == "hybtest-tp5" {
			found = true
			detail, _ := h["detail"].(string)
			if !strings.Contains(detail, "验证:") || !strings.Contains(detail, "命令:") {
				t.Fatalf("tool detail missing playbook/step content: %q", detail)
			}
		}
	}
	if !found {
		t.Fatalf("search_local_kb did not surface playbook node")
	}
}

// TestKBHybrid_GracefulDegradeWithoutEmbedding 验证未配置 Embedding 时自动降级为纯
// 关键词加权检索，仍能召回 playbook，且语义路不参与（不报错）。
func TestKBHybrid_GracefulDegradeWithoutEmbedding(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	clearKBEmbeddingSettings(t, pg)
	seedHybridKBNodes(t, pg)

	s := &Server{m: &Manager{pg: pg}}
	// 强制清空进程内索引，确保走关键词降级路径。
	s.kbVectorIndex().replace("", 0, map[string][]float32{})

	results := s.HybridSearchKBNodes(context.Background(), "ThinkPHP 5.0.23", "web", "web_business", 10)
	if len(results) == 0 {
		t.Fatalf("keyword-only degrade returned no results")
	}
	var sawPB bool
	for _, r := range results {
		if r.ID == "hybtest-tp5" {
			sawPB = true
		}
	}
	if !sawPB {
		t.Fatalf("keyword degrade failed to recall playbook node; results=%v", resultIDs(results))
	}
}

// TestKBEmbeddingStatusNoKeyEcho 验证状态接口报告已配置状态但绝不回显明文 key。
func TestKBEmbeddingStatusNoKeyEcho(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	srv, _ := newMockEmbeddingServer(t)
	configureKBEmbedding(t, pg, srv.URL)

	s := &Server{m: &Manager{pg: pg}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/system/kb-embeddings/status", nil)
	s.getKBEmbeddingStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "unit-test-secret-key") {
		t.Fatalf("api_key leaked into status response: %s", body)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if out["api_key_set"] != true {
		t.Fatalf("api_key_set = %v, want true", out["api_key_set"])
	}
	if out["enabled"] != true {
		t.Fatalf("enabled = %v, want true", out["enabled"])
	}
}

// TestRetroJudgeExtractKBQuery 验证 rc-4 修复：从 detail（完整 JSON 入参）与
// summary（"search_local_kb {json...}"）稳定提取真实查询文本。
func TestRetroJudgeExtractKBQuery(t *testing.T) {
	cases := []struct {
		name, summary, detail, want string
	}{
		{"detail-json", "search_local_kb", `{"query":"ThinkPHP 5.0.23","category":"web"}`, "ThinkPHP 5.0.23"},
		{"summary-json", `search_local_kb {"query":"Nginx LFI 日志投毒"}`, "{}", "Nginx LFI 日志投毒"},
		{"detail-raw-json", "", `{"query":"Redis 未授权"}`, "Redis 未授权"},
		{"fallback-detail", "x", "纯文本查询", "纯文本查询"},
	}
	for _, c := range cases {
		if got := retroJudgeExtractKBQuery(c.summary, c.detail); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func resultIDs(rs []KBNodeResult) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID+"("+r.Kind+")")
	}
	return out
}
