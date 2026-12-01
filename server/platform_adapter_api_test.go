package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

func TestAdapterRoutesAre404WhenSwitchOff(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	// 设置是库级全局状态：其它用例可能已打开开关，这里显式关掉再测 404。
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "0")

	if code, _ := do("GET", "/api/platform/adapters", nil); code != 404 {
		t.Fatalf("适配器开关关闭时应 404，got %d", code)
	}
	if err := s.m.pg.SetSetting("platform.adapters_enabled", "1"); err != nil {
		t.Fatal(err)
	}
	code, out := do("GET", "/api/platform/adapters", nil)
	if code != 200 {
		t.Fatalf("开关打开后应 200，got %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) < 5 {
		t.Fatalf("预设未入库或不足 5 个: %v", out)
	}
}

func TestAdapterValidateReturnsEvidenceErrors(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	noEvidence := map[string]any{
		"spec_version": 1, "key": "x", "label": "x", "provenance": "custom",
		"base_url": "https://ctf.example",
		"auth":     map[string]any{"mode": "none"},
		"capabilities": map[string]any{
			"list_challenges": map[string]any{
				"method": "GET", "url": "{{base_url}}/c",
				"extract": map[string]any{"items": "$.data"},
			},
		},
		"evidence": map[string]any{},
	}
	code, out := do("POST", "/api/platform/adapters/validate", map[string]any{"spec": noEvidence})
	if code != 200 {
		t.Fatalf("validate 自身应 200，got %d %v", code, out)
	}
	errs, _ := out["errors"].([]any)
	joined := ""
	for _, e := range errs {
		joined += e.(string) + "\n"
	}
	if !strings.Contains(joined, "evidence") {
		t.Fatalf("无 evidence 的能力必须被点名: %v", out)
	}
}

func TestPlatformAdapterPresetIsReadOnly(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	_, list := do("GET", "/api/platform/adapters", nil)
	items, _ := list["items"].([]any)
	id := int64(0)
	for _, it := range items {
		m := it.(map[string]any)
		if m["key"] == "ctfd" {
			id = int64(m["id"].(float64))
		}
	}
	if id == 0 {
		t.Fatal("ctfd 预设缺失")
	}
	if code, _ := do("PUT", "/api/platform/adapters/"+strconv.FormatInt(id, 10), map[string]any{"label": "改名"}); code != 409 {
		t.Fatalf("preset 不可改，got %d", code)
	}
	if code, _ := do("DELETE", "/api/platform/adapters/"+strconv.FormatInt(id, 10), nil); code != 409 {
		t.Fatalf("preset 不可删，got %d", code)
	}
}

func TestProbeRejectsPrivateBaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	id, err := s.m.pg.CreatePlatformAdapter("probe-test-"+serverUniqueSuffix(), "体检", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, id) })

	code, out := do("POST", "/api/platform/adapters/"+strconv.FormatInt(id, 10)+"/probe",
		map[string]any{"base_url": "http://192.168.1.10", "credentials": map[string]string{"api_token": "t"}})
	if code != 400 {
		t.Fatalf("私网 base_url 应 400，got %d %v", code, out)
	}
}

// 带 account_id 的体检不得覆盖 base_url（review finding 1）。
func TestProbeRejectsBaseURLOverrideWithAccount(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	id, err := s.m.pg.CreatePlatformAdapter("probe-acct-"+serverUniqueSuffix(), "体检", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, id) })

	acctID, err := s.m.pg.CreatePlatformAccount("probe-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", "", id, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	code, out := do("POST", "/api/platform/adapters/"+strconv.FormatInt(id, 10)+"/probe",
		map[string]any{"account_id": acctID, "base_url": "http://attacker.example"})
	if code != 422 {
		t.Fatalf("带 account_id 覆盖 base_url 必须 422，got %d %v", code, out)
	}
}

// 账号列表必须带 platform（导入弹窗据此判断该适配器有没有集合概念）。
func TestAccountListExposesAdapterKey(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	adID, err := s.m.pg.CreatePlatformAdapter("list-key-"+serverUniqueSuffix(), "列表", "custom", "custom", raw["nssctf-arena"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	acctID, err := s.m.pg.CreatePlatformAccount("lk-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", "", adID, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	code, out := do("GET", "/api/platform/accounts", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	found := false
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		if int64(m["id"].(float64)) == acctID {
			if m["platform"] == nil || m["platform"] == "" {
				t.Fatalf("账号未带 platform: %v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("未找到新建账号")
	}
}

// 账号与适配器必须匹配，不能拿 A 适配器的账号凭据去体检 B 适配器。
func TestProbeRejectsAccountFromOtherAdapter(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	aID, err := s.m.pg.CreatePlatformAdapter("pa-"+serverUniqueSuffix(), "A", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := s.m.pg.CreatePlatformAdapter("pb-"+serverUniqueSuffix(), "B", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id IN ($1,$2)`, aID, bID) })
	acctID, err := s.m.pg.CreatePlatformAccount("pa-acct-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", "", aID, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	code, out := do("POST", "/api/platform/adapters/"+strconv.FormatInt(bID, 10)+"/probe", map[string]any{"account_id": acctID})
	if code != 422 {
		t.Fatalf("跨适配器体检必须 422，got %d %v", code, out)
	}
}

// 账本非空时删账号要 409，避免级联删掉对齐记录。
func TestDeleteAccountBlockedByLedger(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")

	acctID, err := s.m.pg.CreatePlatformAccount("del-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	pc, err := s.m.pg.UpsertPlatformChallenge("ctf2", acctID, "practice", "g", platform.Challenge{ID: "1"}, align.Result{
		Fields: map[string]align.Field{}, Status: "aligned", SuiteMode: "single", SubmissionType: "flag",
	}, []byte(`{"id":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_challenges WHERE id=$1`, pc.ID) })

	if code, _ := do("DELETE", "/api/platform/accounts/"+strconv.FormatInt(acctID, 10), nil); code != 409 {
		t.Fatalf("账本非空应 409，got %d", code)
	}
	_, _ = s.m.pg.Exec(`DELETE FROM platform_challenges WHERE id=$1`, pc.ID)
	if code, _ := do("DELETE", "/api/platform/accounts/"+strconv.FormatInt(acctID, 10), nil); code != 200 {
		t.Fatalf("清空账本后应 200，got %d", code)
	}
}

// ctfdSpecCopy 深拷贝一份 ctfd 预设 spec 供用例改字段。
func ctfdSpecCopy(t *testing.T, raw map[string][]byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw["ctfd"], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// KTD2（T3）：自定义模板仍有账号绑定时，改 base_url、能力 URL 或删能力都算
// 改变已有凭据的发送目标，必须 409，且存量 spec 不得被改写。
func TestPlatformAdapterUpdateRejectsTargetChangeWithBoundAccounts(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	adID, err := s.m.pg.CreatePlatformAdapter("bound-"+serverUniqueSuffix(), "绑定", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	acctID, err := s.m.pg.CreatePlatformAccount("bound-acct-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", "", adID, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })
	path := "/api/platform/adapters/" + strconv.FormatInt(adID, 10)

	m := ctfdSpecCopy(t, raw)
	m["base_url"] = "https://moved.example"
	code, out := do("PUT", path, map[string]any{"spec": m})
	if code != 409 {
		t.Fatalf("绑定账号后改 base_url 应 409，got %d %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "发送目标") {
		t.Fatalf("409 文案应说明会改变发送目标: %v", out)
	}

	m = ctfdSpecCopy(t, raw)
	lc := m["capabilities"].(map[string]any)["list_challenges"].(map[string]any)
	lc["url"] = "{{base_url}}/api/v1/challenges/list"
	if code, _ := do("PUT", path, map[string]any{"spec": m}); code != 409 {
		t.Fatalf("绑定账号后改能力 URL 应 409，got %d", code)
	}

	m = ctfdSpecCopy(t, raw)
	delete(m["capabilities"].(map[string]any), "submit_flag")
	if code, _ := do("PUT", path, map[string]any{"spec": m}); code != 409 {
		t.Fatalf("绑定账号后删除能力（目标消失）应 409，got %d", code)
	}

	ad, err := s.m.pg.PlatformAdapterByID(adID)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(sp.BaseURL) != "" || sp.CapabilitiesOps["list_challenges"].URL != "{{base_url}}/api/v1/challenges" {
		t.Fatalf("409 后存量 spec 不得被改写: base_url=%q", sp.BaseURL)
	}
}

// KTD2（T3）：不改 base_url / 能力 URL 时，label 与 extract、item_map 等
// 纯解析映射调整仍然放行并真实持久化。
func TestPlatformAdapterUpdateAllowsNonTargetChangeWithBoundAccounts(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	adID, err := s.m.pg.CreatePlatformAdapter("map-"+serverUniqueSuffix(), "映射", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	acctID, err := s.m.pg.CreatePlatformAccount("map-acct-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", "", adID, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })
	path := "/api/platform/adapters/" + strconv.FormatInt(adID, 10)

	if code, out := do("PUT", path, map[string]any{"label": "改名不动目标"}); code != 200 {
		t.Fatalf("仅改 label 应放行，got %d %v", code, out)
	}

	m := ctfdSpecCopy(t, raw)
	lc := m["capabilities"].(map[string]any)["list_challenges"].(map[string]any)
	lc["extract"] = map[string]any{"items": "$.data"}
	lc["item_map"] = map[string]any{
		"id": "id", "name": "title", "category": "category",
		"points": "score", "is_solved": "solved_by_me",
	}
	if code, out := do("PUT", path, map[string]any{"label": "映射微调", "spec": m}); code != 200 {
		t.Fatalf("不改目标的映射调整应放行，got %d %v", code, out)
	}

	ad, err := s.m.pg.PlatformAdapterByID(adID)
	if err != nil {
		t.Fatal(err)
	}
	if ad.Label != "映射微调" {
		t.Fatalf("label 未持久化: %q", ad.Label)
	}
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := sp.CapabilitiesOps["list_challenges"].ItemMap["points"]; got != "score" {
		t.Fatalf("item_map 调整未持久化: %q", got)
	}
	if sp.CapabilitiesOps["list_challenges"].URL != "{{base_url}}/api/v1/challenges" {
		t.Fatalf("目标 URL 不应变化: %q", sp.CapabilitiesOps["list_challenges"].URL)
	}
}

// KTD2（T3）：没有账号绑定的自定义模板改 base_url 仍然允许——
// 此时模板上没有旧凭据可被误投到新目标。
func TestPlatformAdapterUpdateAllowsBaseURLChangeWithoutAccounts(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	raw, _ := spec.PresetFiles()
	adID, err := s.m.pg.CreatePlatformAdapter("move-"+serverUniqueSuffix(), "搬家", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	path := "/api/platform/adapters/" + strconv.FormatInt(adID, 10)

	m := ctfdSpecCopy(t, raw)
	m["base_url"] = "https://new.example"
	if code, out := do("PUT", path, map[string]any{"label": "新地址", "spec": m}); code != 200 {
		t.Fatalf("无账号绑定改 base_url 应放行，got %d %v", code, out)
	}
	ad, err := s.m.pg.PlatformAdapterByID(adID)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(sp.BaseURL) != "https://new.example" {
		t.Fatalf("base_url 未持久化: %q", sp.BaseURL)
	}
}

// 同适配器两个账号指向不同 base_url 时，带 account_id 体检必须各发往自己的地址（issue 4）。
func TestAdapterProbeUsesAccountBaseURL(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")
	seedPlatformKey(t, s)

	var hits1, hits2 atomic.Int32
	newFake := func(hits *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    []map[string]any{{"id": "1", "name": "x"}},
			})
		}))
	}
	srv1 := newFake(&hits1)
	defer srv1.Close()
	srv2 := newFake(&hits2)
	defer srv2.Close()

	raw, _ := spec.PresetFiles()
	key := "iso" + serverUniqueSuffix()
	adID, err := s.m.pg.CreatePlatformAdapter(key, "隔离", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })

	acct1 := createAccount(t, do, map[string]any{
		"adapter_key": key, "identity_kind": "api_token",
		"base_url": srv1.URL, "credentials": map[string]string{"api_token": "tok1"},
	})
	cleanupAccount(t, s, acct1)
	acct2 := createAccount(t, do, map[string]any{
		"adapter_key": key, "identity_kind": "api_token",
		"base_url": srv2.URL, "credentials": map[string]string{"api_token": "tok2"},
	})
	cleanupAccount(t, s, acct2)

	probe := func(acctID int64) {
		t.Helper()
		code, out := do("POST", "/api/platform/adapters/"+strconv.FormatInt(adID, 10)+"/probe",
			map[string]any{"account_id": acctID})
		if code != 200 {
			t.Fatalf("probe account %d: %d %v", acctID, code, out)
		}
	}
	probe(acct1)
	if hits1.Load() != 1 || hits2.Load() != 0 {
		t.Fatalf("account1 probe must hit its own base_url: hits1=%d hits2=%d", hits1.Load(), hits2.Load())
	}
	probe(acct2)
	if hits2.Load() != 1 || hits1.Load() != 1 {
		t.Fatalf("account2 probe must hit its own base_url: hits1=%d hits2=%d", hits1.Load(), hits2.Load())
	}
}

// disabled 账号体检必须在出站前拒绝，0 次请求（issue 4）。
func TestAdapterProbeRejectsDisabledAccount(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")
	seedPlatformKey(t, s)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": []any{}})
	}))
	defer srv.Close()

	raw, _ := spec.PresetFiles()
	key := "dis" + serverUniqueSuffix()
	adID, err := s.m.pg.CreatePlatformAdapter(key, "禁用", "custom", "custom", raw["ctfd"], 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	acctID := createAccount(t, do, map[string]any{
		"adapter_key": key, "identity_kind": "api_token",
		"base_url": srv.URL, "credentials": map[string]string{"api_token": "tok"},
	})
	cleanupAccount(t, s, acctID)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='disabled' WHERE id=$1`, acctID); err != nil {
		t.Fatal(err)
	}

	code, out := do("POST", "/api/platform/adapters/"+strconv.FormatInt(adID, 10)+"/probe",
		map[string]any{"account_id": acctID})
	if code != 409 && code != 422 {
		t.Fatalf("disabled account probe must be rejected, got %d %v", code, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("disabled account must not send credentials: hits=%d", hits.Load())
	}
}
