package server

import (
	"strconv"
	"strings"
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

func TestPresetAdapterIsReadOnly(t *testing.T) {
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

	acctID, err := s.m.pg.CreatePlatformAccount("probe-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", id, 0)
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
	acctID, err := s.m.pg.CreatePlatformAccount("lk-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", adID, 0)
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
	acctID, err := s.m.pg.CreatePlatformAccount("pa-acct-"+serverUniqueSuffix(), "api_token", "", "env:NOPE", aID, 0)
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

	acctID, err := s.m.pg.CreatePlatformAccount("del-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", 0, 0)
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
