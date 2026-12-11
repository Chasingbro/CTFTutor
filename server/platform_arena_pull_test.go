package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/arena"
)

// Arena 建题链路（计划 §3.5 / Task 5）：账号 → 比赛列表 → 题单 → preview →
// commit → 建任务 → 指派。全部走既有 pull 入口，不新建平行流程。
//
// P1 待校准：unique_code 的字段位置未经真实平台确认，本用例按「题单条目顶层
// unique_code」这一假设驱动；真实平台若把它放在别处，只有题卡上的 unique_code
// 会留空（建题不失败），字段位置确定后改 platform/arena/types.go 一处即可。
func TestArenaPullPreviewCommitBuildsTaskCard(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetSetting("platform.pull_enabled", "1"); err != nil {
		t.Fatal(err)
	}
	// 账号 base_url 指向本机假服务器；生产里不设这个开关就只接受公网地址。
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	t.Setenv("CTF_ARENA_TEST_PAT", "arena-pat-test-value")
	fake, srv := newFakeArena(t)
	s.arenaClientFactory = func(baseURL, token string) *arena.Client {
		c := arena.New(baseURL, token, nil)
		c.MinInterval = 0
		return c
	}
	fake.challenges = []map[string]any{
		{"id": "ch-1", "name": "Web1", "description": "找 flag", "category": "web",
			"difficulty": "easy", "points": 100, "unique_code": "UC-CH-1"},
		// 中文赛道不在 align 白名单里：必须 pending，再由 override 人工对齐。
		{"id": "ch-2", "name": "Misc1", "description": "杂项题", "category": "综合",
			"difficulty": "easy", "points": 50},
	}

	// 1. 账号：经现有账号 API 建 platform='arena'（PAT 走 credential_ref，正文不入库）。
	if code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "arena-pull-direct-" + serverUniqueSuffix(), "adapter_key": "arena",
		"identity_kind": "pat", "token": "pat-inline",
	}); code != 422 {
		t.Fatalf("arena 账号用 token 入口应 422（PAT 只走 credential_ref）: %d %v", code, out)
	}
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "arena-pull-" + serverUniqueSuffix(), "adapter_key": "arena", "identity_kind": "pat",
		"base_url": srv.URL, "credential_ref": "env:CTF_ARENA_TEST_PAT",
	})
	if code != 200 {
		t.Fatalf("create arena account: %d %v", code, out)
	}
	acctID := int64(out["id"].(float64))
	var platform, credEnc string
	var adapterID int64
	if err := s.m.pg.QueryRow(`SELECT platform, COALESCE(adapter_id,0), credential_enc
FROM platform_accounts WHERE id=$1`, acctID).Scan(&platform, &adapterID, &credEnc); err != nil {
		t.Fatal(err)
	}
	if platform != "arena" || adapterID != 0 || credEnc != "" {
		t.Fatalf("arena account row: platform=%q adapter_id=%d enc=%q", platform, adapterID, credEnc)
	}

	// 2. 比赛列表 = ListCollections。
	code, out = do("GET", fmt.Sprintf("/api/platform/accounts/%d/practice", acctID), nil)
	if code != 200 {
		t.Fatalf("practice list: %d %v", code, out)
	}
	comps, _ := out["items"].([]any)
	if len(comps) != 1 || comps[0].(map[string]any)["id"] != "comp-1" {
		t.Fatalf("competitions: %v", out["items"])
	}

	// 3. 题单 = ListChallenges（ground 是比赛 id）。
	code, out = do("GET", fmt.Sprintf("/api/platform/accounts/%d/practice/comp-1/challenges", acctID), nil)
	if code != 200 {
		t.Fatalf("challenge list: %d %v", code, out)
	}
	chals, _ := out["items"].([]any)
	if len(chals) != 2 {
		t.Fatalf("challenges: %v", out["items"])
	}
	// Arena 题单必须带比赛 id：无集合概念的入口不能拼出平台端点。
	if code, out = do("GET", fmt.Sprintf("/api/platform/accounts/%d/challenges", acctID), nil); code != 400 {
		t.Fatalf("缺 ground 应 400: %d %v", code, out)
	}

	// 4. preview：ch-1 自动对齐，ch-2 走 override 才对齐。
	key1 := db.RemoteKey("arena", acctID, "collection", "comp-1", "ch-1")
	key2 := db.RemoteKey("arena", acctID, "collection", "comp-1", "ch-2")
	previewReq := map[string]any{
		"account_id": acctID, "ground": "comp-1", "challenge_ids": []string{"ch-1", "ch-2"},
	}
	code, out = do("POST", "/api/platform/pull/preview", previewReq)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("preview items: %v", out["items"])
	}
	first := items[0].(map[string]any)
	if first["status"] != "aligned" || first["title"] != "Web1" || first["submission_type"] != "flag" {
		t.Fatalf("ch-1 应对齐: %v", first)
	}
	if cat := first["alignment"].(map[string]any)["fields"].(map[string]any)["category"].(map[string]any); cat["mapped"] != "web" {
		t.Fatalf("ch-1 category 未映射: %v", cat)
	}
	if second := items[1].(map[string]any); second["status"] != "pending" {
		t.Fatalf("ch-2 未知赛道应 pending: %v", second)
	}
	// 未 override 就 commit 必须 422，不能把 pending 建成本地题。
	code, out = do("POST", "/api/platform/pull/commit", map[string]any{
		"remote_keys": []string{key2}, "mode": "solve",
	})
	if code != 422 {
		t.Fatalf("pending commit 应 422: %d %v", code, out)
	}
	previewReq["overrides"] = map[string]map[string]string{key2: {"category": "misc", "difficulty": "easy"}}
	code, out = do("POST", "/api/platform/pull/preview", previewReq)
	if code != 200 {
		t.Fatalf("preview with override: %d %v", code, out)
	}
	if second := out["items"].([]any)[1].(map[string]any); second["status"] != "aligned" {
		t.Fatalf("override 后 ch-2 仍 %v: %v", second["status"], second)
	}

	// 5. commit 建任务：题卡带 arena 来源段（competition + challenge + unique_code）。
	code, out = do("POST", "/api/platform/pull/commit", map[string]any{
		"remote_keys": []string{key1}, "mode": "solve",
	})
	if code != 200 {
		t.Fatalf("commit: %d %v", code, out)
	}
	commitItems, _ := out["items"].([]any)
	if len(commitItems) != 1 {
		t.Fatalf("commit items: %v", out["items"])
	}
	task1 := int64(commitItems[0].(map[string]any)["task_id"].(float64))
	if task1 <= 0 {
		t.Fatalf("task id: %v", commitItems[0])
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(strconv.FormatInt(task1, 10), DeleteTaskOptions{}) })

	card, mode, _, err := s.m.pg.TaskChallengeMeta(task1)
	if err != nil || mode != "solve" {
		t.Fatalf("task meta: %v mode=%q", err, mode)
	}
	if card.Arena == nil {
		t.Fatalf("题卡缺少 arena 段: %+v", card)
	}
	// P1 待校准：unique_code 来自题单条目顶层字段（fixture 同假设）。
	if card.Arena.CompetitionID != "comp-1" || card.Arena.ChallengeID != "ch-1" ||
		card.Arena.UniqueCode != "UC-CH-1" || card.Arena.AttemptDBID != 0 {
		t.Fatalf("arena 段 = %+v", card.Arena)
	}
	if card.Category != "web" || card.Difficulty != "easy" || card.Origin != "arena" {
		t.Fatalf("卡片对齐字段: %+v", card)
	}
	var checkpointRows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM task_checkpoints WHERE task_id=$1`, task1).Scan(&checkpointRows); err != nil {
		t.Fatal(err)
	}
	if checkpointRows != 1 {
		t.Fatalf("checkpoint 行数 = %d, want 1", checkpointRows)
	}
	// 附件下载路径：Arena 题没有 payload files，commit 不得因此报错（上面已 200）；
	// 同时账本 raw_payload 必须带着 unique_code，供 commit 派生题卡段。
	var raw string
	if err := s.m.pg.QueryRow(`SELECT raw_payload::text FROM platform_challenges WHERE remote_key=$1`, key1).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "UC-CH-1") {
		t.Fatalf("账本 payload 缺 unique_code: %s", raw)
	}

	// 6. coach 题：commit 后可指派（不启动引擎，不需要配 LLM）。
	code, out = do("POST", "/api/platform/pull/commit", map[string]any{
		"remote_keys": []string{key2}, "mode": "coach",
	})
	if code != 200 {
		t.Fatalf("commit coach: %d %v", code, out)
	}
	task2 := int64(out["items"].([]any)[0].(map[string]any)["task_id"].(float64))
	t.Cleanup(func() { _, _ = s.m.DeleteTask(strconv.FormatInt(task2, 10), DeleteTaskOptions{}) })
	code, out = do("POST", "/api/tasks/"+strconv.FormatInt(task2, 10)+"/start", map[string]any{"start_engine": false})
	if code != 200 || out["dispatched"] != true {
		t.Fatalf("dispatch coach: %d %v", code, out)
	}
	card2, _, _, err := s.m.pg.TaskChallengeMeta(task2)
	if err != nil || card2.DispatchedAt == "" {
		t.Fatalf("派发未落卡: %+v %v", card2, err)
	}
	if card2.Arena == nil || card2.Arena.ChallengeID != "ch-2" || card2.Arena.CompetitionID != "comp-1" {
		t.Fatalf("派发后 arena 段丢失: %+v", card2.Arena)
	}

	// 7. 建题入口保持 owner-only（拉题既有语义是 403），arena attempt 入口不回归（404）。
	trainee := newRoleToken(t, s, "arena-pull-trainee-"+serverUniqueSuffix(), db.RoleTrainee)
	for _, c := range []struct {
		path string
		body any
	}{
		{"/api/platform/pull/preview", previewReq},
		{"/api/platform/pull/commit", map[string]any{"remote_keys": []string{key1}, "mode": "solve"}},
	} {
		if code, _ := arenaDoAs(t, s, trainee, "POST", c.path, c.body); code != http.StatusForbidden {
			t.Fatalf("%s 非 owner 应 403，got %d", c.path, code)
		}
	}
	if code, _ := arenaDoAs(t, s, trainee, "POST", "/api/arena/attempts", map[string]any{
		"account_id": acctID, "competition_id": "comp-1",
	}); code != http.StatusNotFound {
		t.Fatalf("arena attempt 入口非 owner 应 404，got %d", code)
	}
}

// arenaDoAs 用任意令牌发一次请求，供越权断言复用。
func arenaDoAs(t *testing.T, s *Server, tok, method, path string, body any) (int, map[string]any) {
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

// Arena PAT 常被整行粘贴（含换行/引号/Bearer 前缀），平台按整串比对；
// normalizeArenaToken 必须剥掉全部空白，而不是像 ctf2 那样在首个空白处截断。
func TestNormalizeArenaTokenStripsWhitespace(t *testing.T) {
	cases := map[string]string{
		"  pat_abc\n":        "pat_abc",
		"Bearer pat_abc":     "pat_abc",
		"\"pat_abc\"":        "pat_abc",
		" \r\npat_abc \r\n ": "pat_abc",
		"pat_\nabc":          "pat_abc",
	}
	for raw, want := range cases {
		if got := normalizeArenaToken(raw); got != want {
			t.Fatalf("normalizeArenaToken(%q) = %q, want %q", raw, got, want)
		}
	}
}
