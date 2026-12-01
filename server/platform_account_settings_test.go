package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
)

// setPlatformEnabled 打开平台开关；测试库是共享的，必须显式设置。
func setPlatformEnabled(t *testing.T, s *Server) {
	t.Helper()
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
}

func createAccount(t *testing.T, do func(string, string, any) (int, map[string]any), body map[string]any) int64 {
	t.Helper()
	if _, ok := body["label"]; !ok {
		body["label"] = "acct-" + serverUniqueSuffix()
	}
	code, out := do("POST", "/api/platform/accounts", body)
	if code != 200 {
		t.Fatalf("create account: %d %v", code, out)
	}
	return int64(out["id"].(float64))
}

func cleanupAccount(t *testing.T, s *Server, id int64) {
	t.Helper()
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })
}

func listAccount(t *testing.T, do func(string, string, any) (int, map[string]any), id int64) map[string]any {
	t.Helper()
	code, out := do("GET", "/api/platform/accounts", nil)
	if code != 200 {
		t.Fatalf("list accounts: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if int64(m["id"].(float64)) == id {
			return m
		}
	}
	t.Fatalf("account %d not found in list: %v", id, out)
	return nil
}

func accountRow(t *testing.T, s *Server, id int64) (baseURL, enc, ref, status, errCode string) {
	t.Helper()
	if err := s.m.pg.QueryRow(`SELECT base_url, credential_enc, credential_ref, status, last_error_code
		FROM platform_accounts WHERE id=$1`, id).Scan(&baseURL, &enc, &ref, &status, &errCode); err != nil {
		t.Fatal(err)
	}
	return
}

func TestPlatformAccountListReportsBaseURLMetadata(t *testing.T) {
	s, do := newCTFTestServer(t)
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)

	id1 := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "http://127.0.0.1:19001", "token": "tok-a",
	})
	cleanupAccount(t, s, id1)
	id2 := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "http://127.0.0.1:19002", "token": "tok-b",
	})
	cleanupAccount(t, s, id2)
	id3 := createAccount(t, do, map[string]any{
		"identity_kind": "agent", "token": "tok-c", // 默认 ctf2
	})
	cleanupAccount(t, s, id3)
	id4 := createAccount(t, do, map[string]any{
		"adapter_key": "nssctf-balderich", "identity_kind": "signed_key",
		"credentials": map[string]string{"key": "k", "secret": "s"},
	})
	cleanupAccount(t, s, id4)
	id5 := createAccount(t, do, map[string]any{
		"identity_kind": "agent", "credential_ref": "env:LIST_REF_PROBE", // 默认 ctf2，仅 ctf2 允许 ref
	})
	cleanupAccount(t, s, id5)

	got1 := listAccount(t, do, id1)
	got2 := listAccount(t, do, id2)
	got3 := listAccount(t, do, id3)
	got4 := listAccount(t, do, id4)
	got5 := listAccount(t, do, id5)

	if got1["base_url"] != "http://127.0.0.1:19001" || got1["effective_base_url"] != "http://127.0.0.1:19001" {
		t.Fatalf("account1 addresses: %v", got1)
	}
	if got2["base_url"] != "http://127.0.0.1:19002" || got2["effective_base_url"] != "http://127.0.0.1:19002" {
		t.Fatalf("account2 addresses: %v", got2)
	}
	if got1["credential_source"] != "secret" || got2["credential_source"] != "secret" {
		t.Fatalf("credential_source: %v / %v", got1, got2)
	}
	if got1["configured"] != true || got5["configured"] != true {
		t.Fatalf("configured must reflect stored credential: %v / %v", got1, got5)
	}
	if got1["adapter_id"].(float64) == 0 {
		t.Fatalf("adapter_id missing: %v", got1)
	}
	if got3["base_url"] != "" || got3["effective_base_url"] != s.platformBaseURL() {
		t.Fatalf("ctf2 account has empty override and platform base as effective: %v (want %q)", got3, s.platformBaseURL())
	}
	if got4["base_url"] != "" || got4["effective_base_url"] != "https://www.nssctf.cn" {
		t.Fatalf("spec base url must be the effective address: %v", got4)
	}
	if got5["credential_source"] != "ref" {
		t.Fatalf("ref account must report source kind only: %v", got5)
	}

	_, raw := do("GET", "/api/platform/accounts", nil)
	b, _ := json.Marshal(raw)
	for _, needle := range []string{"credential_enc", "credential_ref", "tok-a", "tok-b", "LIST_REF_PROBE", "LEAK"} {
		if strings.Contains(string(b), needle) {
			t.Fatalf("list leaks %q: %s", needle, b)
		}
	}
}

func TestPlatformAccountCreateRejectsCTF2BaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "ctf2-url-" + serverUniqueSuffix(), "identity_kind": "agent",
		"base_url": "https://ctf2.example", "token": "tok",
	})
	if code != 422 {
		t.Fatalf("ctf2 base_url override must 422, got %d %v", code, out)
	}
}

func TestPlatformAccountCreateRejectsInvalidBaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	cases := map[string]string{
		"userinfo": "https://user:pw@ctf.example",
		"query":    "https://ctf.example/?token=abc",
		"fragment": "https://ctf.example/#frag",
		"private":  "http://10.9.8.7",
		"scheme":   "ftp://ctf.example",
	}
	for name, raw := range cases {
		code, out := do("POST", "/api/platform/accounts", map[string]any{
			"label": "bad-url-" + name + "-" + serverUniqueSuffix(), "adapter_key": "ctfd",
			"identity_kind": "api_token", "base_url": raw, "token": "tok",
		})
		if code != 422 {
			t.Fatalf("%s base_url must 422, got %d %v", name, code, out)
		}
	}
}

func TestPlatformAccountCreateRejectsConflictingCredentialSources(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	cases := []map[string]any{
		{"token": "tok", "credentials": map[string]string{"api_token": "t"}},
		{"token": "tok", "credential_ref": "env:REF"},
		{"credentials": map[string]string{"api_token": "t"}, "credential_ref": "env:REF"},
	}
	for _, extra := range cases {
		body := map[string]any{
			"adapter_key": "ctfd", "identity_kind": "api_token",
			"label": "conflict-" + serverUniqueSuffix(),
		}
		for k, v := range extra {
			body[k] = v
		}
		code, out := do("POST", "/api/platform/accounts", body)
		if code != 422 {
			t.Fatalf("conflicting sources must 422, got %d %v", code, out)
		}
	}
}

func TestPlatformAccountCreateRejectsNonCTF2CredentialRef(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "ref-ctfd-" + serverUniqueSuffix(), "adapter_key": "ctfd",
		"identity_kind": "api_token", "credential_ref": "env:CTFD_REF",
	})
	if code != 422 {
		t.Fatalf("non-ctf2 credential_ref must 422, got %d %v", code, out)
	}
}

func cookieCSRFSpec(key string) []byte {
	return []byte(fmt.Sprintf(`{
  "spec_version": 1, "key": %q, "label": "Cookie 测试", "provenance": "custom", "base_url": "",
  "auth": {
    "mode": "cookie-csrf", "header": "X-CSRF-Token",
    "credential_fields": [
      {"name": "cookie", "label": "Cookie", "secret": true, "required_when": "cookie-csrf"},
      {"name": "csrf_token", "label": "CSRF", "secret": true, "required_when": "cookie-csrf"}
    ]
  },
  "capabilities": {
    "list_challenges": {"method": "GET", "url": "{{base_url}}/c", "extract": {"items": "$.data"}}
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "evidence": {"list_challenges": "测试用假服务返回 data 数组，仅覆盖服务端凭据必填校验，不连接真实平台。"}
}`, key))
}

func TestPlatformAccountCredentialsHonorRequiredWhen(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	key := "cookie-" + serverUniqueSuffix()
	adID, err := s.m.pg.CreatePlatformAdapter(key, "Cookie 测试", "custom", "custom", cookieCSRFSpec(key), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })

	// required_when 命中的字段不能当作可省略：缺 csrf_token 必须拒绝。
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "cookie-missing-" + serverUniqueSuffix(), "adapter_key": key,
		"identity_kind": "cookie", "credentials": map[string]string{"cookie": "c=1"},
	})
	if code != 422 {
		t.Fatalf("missing required_when field must 422, got %d %v", code, out)
	}
	code, out = do("POST", "/api/platform/accounts", map[string]any{
		"label": "cookie-ok-" + serverUniqueSuffix(), "adapter_key": key,
		"identity_kind": "cookie", "credentials": map[string]string{"cookie": "c=1", "csrf_token": "csrf"},
	})
	if code != 200 {
		t.Fatalf("complete credentials must pass: %d %v", code, out)
	}
	cleanupAccount(t, s, int64(out["id"].(float64)))
}

func TestPlatformAccountUpdateLabelOnlyKeepsCredentialAndStatus(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://ctf.example", "token": "tok-old",
	})
	cleanupAccount(t, s, id)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='error', last_error_code='http_401' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, encBefore, _, _, _ := accountRow(t, s, id)

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"label": "renamed-" + serverUniqueSuffix()})
	if code != 200 {
		t.Fatalf("label-only update: %d %v", code, out)
	}
	_, encAfter, _, status, errCode := accountRow(t, s, id)
	if encAfter != encBefore {
		t.Fatal("label-only update must not touch credentials")
	}
	if status != "error" || errCode != "http_401" {
		t.Fatalf("label-only update must not reset status: %s/%s", status, errCode)
	}
}

func TestPlatformAccountUpdateSwitchesCredentialSource(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"identity_kind": "agent", "credential_ref": "env:LEGACY_REF", // 默认 ctf2
	})
	cleanupAccount(t, s, id)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='error', last_error_code='http_401' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}

	// ref → 密文：清空 ref，状态与写回同一条 UPDATE 重置。
	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"credentials": map[string]string{"api_token": "new-token"},
	})
	if code != 200 {
		t.Fatalf("ref->secret: %d %v", code, out)
	}
	_, enc, ref, status, errCode := accountRow(t, s, id)
	if enc == "" || ref != "" || status != "unverified" || errCode != "" {
		t.Fatalf("ref->secret mismatch: enc=%q ref=%q status=%s err=%s", enc, ref, status, errCode)
	}

	// 密文 → token：仍然清空 ref。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"token": "another"})
	if code != 200 {
		t.Fatalf("secret->token: %d %v", code, out)
	}
	_, enc, ref, _, _ = accountRow(t, s, id)
	if enc == "" || ref != "" {
		t.Fatalf("secret->token mismatch: enc=%q ref=%q", enc, ref)
	}

	// 密文 → ref（仅 ctf2）：清空密文。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"credential_ref": "env:NEW_REF"})
	if code != 200 {
		t.Fatalf("secret->ref: %d %v", code, out)
	}
	_, enc, ref, _, _ = accountRow(t, s, id)
	if enc != "" || ref != "env:NEW_REF" {
		t.Fatalf("secret->ref mismatch: enc=%q ref=%q", enc, ref)
	}

	// 多来源冲突必须拒绝且不改库。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"token": "x", "credentials": map[string]string{"api_token": "y"},
	})
	if code != 422 {
		t.Fatalf("conflicting update sources must 422, got %d %v", code, out)
	}
	_, enc2, ref2, _, _ := accountRow(t, s, id)
	if enc2 != enc || ref2 != ref {
		t.Fatal("rejected update must not change stored credentials")
	}
}

func TestPlatformAccountUpdateRejectsNonCTF2CredentialRef(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://ctf.example", "token": "tok",
	})
	cleanupAccount(t, s, id)
	_, encBefore, _, _, _ := accountRow(t, s, id)

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"credential_ref": "env:NOPE"})
	if code != 422 {
		t.Fatalf("non-ctf2 ref update must 422, got %d %v", code, out)
	}
	_, encAfter, refAfter, _, _ := accountRow(t, s, id)
	if encAfter != encBefore || refAfter != "" {
		t.Fatal("rejected ref update must not change stored credentials")
	}
}

func TestPlatformAccountUpdateRequiresCompleteCredentials(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "nssctf-balderich", "identity_kind": "signed_key",
		"credentials": map[string]string{"key": "k", "secret": "s"},
	})
	cleanupAccount(t, s, id)
	_, encBefore, _, _, _ := accountRow(t, s, id)

	// 漏 secret（条件为空的必填字段）。
	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"credentials": map[string]string{"key": "k2"},
	})
	if code != 422 || !strings.Contains(fmt.Sprint(out["error"]), "secret") {
		t.Fatalf("missing secret must 422: %d %v", code, out)
	}
	// 漏 key（secret=false 的必填字段）：不能因为非秘密就跳过。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"credentials": map[string]string{"secret": "s2"},
	})
	if code != 422 || !strings.Contains(fmt.Sprint(out["error"]), "key") {
		t.Fatalf("missing non-secret key must 422: %d %v", code, out)
	}
	_, encAfter, _, _, _ := accountRow(t, s, id)
	if encAfter != encBefore {
		t.Fatal("rejected credential update must keep old credentials")
	}

	// 完整集合通过。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"credentials": map[string]string{"key": "k3", "secret": "s3"},
	})
	if code != 200 {
		t.Fatalf("complete credentials must pass: %d %v", code, out)
	}
	_, encAfter, _, status, errCode := accountRow(t, s, id)
	if encAfter == encBefore || status != "unverified" || errCode != "" {
		t.Fatalf("credential update must reset status atomically: enc_changed=%v status=%s err=%s", encAfter != encBefore, status, errCode)
	}
}

func TestPlatformAccountUpdateAddressChangeContract(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://a.example", "token": "tok-a",
	})
	cleanupAccount(t, s, id)
	_, encBefore, _, _, _ := accountRow(t, s, id)

	// 只改地址、不确认不重填凭据 → 拒绝。
	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"base_url": "https://b.example"})
	if code != 422 {
		t.Fatalf("address change without confirm must 422, got %d %v", code, out)
	}
	// 确认了但没重填凭据 → 拒绝。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": "https://b.example", "confirm_address_change": true,
	})
	if code != 422 {
		t.Fatalf("address change without credentials must 422, got %d %v", code, out)
	}
	base, enc, _, _, _ := accountRow(t, s, id)
	if base != "https://a.example" || enc != encBefore {
		t.Fatal("rejected address change must not persist")
	}

	// 确认 + 完整凭据 → 成功。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": "https://b.example", "confirm_address_change": true, "token": "tok-b",
	})
	if code != 200 {
		t.Fatalf("confirmed address change: %d %v", code, out)
	}
	base, enc, _, status, errCode := accountRow(t, s, id)
	if base != "https://b.example" || enc == encBefore || status != "unverified" || errCode != "" {
		t.Fatalf("address change not persisted: base=%q enc_changed=%v status=%s err=%s", base, enc != encBefore, status, errCode)
	}
	if got := listAccount(t, do, id); got["effective_base_url"] != "https://b.example" {
		t.Fatalf("effective address after update: %v", got)
	}

	// 有效地址未变化（同值回填）不需要确认，也不要求重输凭据。
	_, encAtB, _, _, _ := accountRow(t, s, id)
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": "https://b.example", "label": "same-addr-" + serverUniqueSuffix(),
	})
	if code != 200 {
		t.Fatalf("same-address update must not require confirm: %d %v", code, out)
	}
	if base, enc, _, _, _ := accountRow(t, s, id); base != "https://b.example" || enc != encAtB {
		t.Fatal("same-address update must not touch credentials")
	}

	// 显式空串清除覆盖；字段缺省表示不变。ctfd 的模板地址为空，清除后有效地址为空。
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": "", "confirm_address_change": true, "token": "tok-c",
	})
	if code != 200 {
		t.Fatalf("clear override: %d %v", code, out)
	}
	base, _, _, _, _ = accountRow(t, s, id)
	if base != "" {
		t.Fatalf("override not cleared: %q", base)
	}
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"label": "no-address-change-" + serverUniqueSuffix()})
	if code != 200 {
		t.Fatalf("label-only after clear: %d %v", code, out)
	}
	if base, _, _, _, _ := accountRow(t, s, id); base != "" {
		t.Fatalf("omitted base_url must keep current value: %q", base)
	}
}

func TestPlatformAccountUpdateRejectsCTF2BaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{"identity_kind": "agent", "token": "tok"})
	cleanupAccount(t, s, id)

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": "https://ctf2.example", "confirm_address_change": true, "token": "tok2",
	})
	if code != 422 {
		t.Fatalf("ctf2 base_url override must 422, got %d %v", code, out)
	}
	if base, _, _, _, _ := accountRow(t, s, id); base != "" {
		t.Fatalf("rejected ctf2 override changed row: %q", base)
	}
}

func TestPlatformAccountUpdateRejectsInvalidBaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://good.example", "token": "tok",
	})
	cleanupAccount(t, s, id)

	for name, raw := range map[string]string{
		"userinfo": "https://user:pw@ctf.example",
		"query":    "https://ctf.example/?a=1",
		"fragment": "https://ctf.example/#x",
		"private":  "http://192.168.1.10",
	} {
		code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
			"base_url": raw, "confirm_address_change": true, "token": "tok2",
		})
		if code != 422 {
			t.Fatalf("%s base_url must 422, got %d %v", name, code, out)
		}
	}
	if base, _, _, _, _ := accountRow(t, s, id); base != "https://good.example" {
		t.Fatalf("invalid address changed row: %q", base)
	}
}

func TestPlatformAccountUpdateKeepsDisabled(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://ctf.example", "token": "tok",
	})
	cleanupAccount(t, s, id)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"token": "tok-new"})
	if code != 200 {
		t.Fatalf("credential replace on disabled account: %d %v", code, out)
	}
	_, _, _, status, _ := accountRow(t, s, id)
	if status != "disabled" {
		t.Fatalf("disabled account must stay disabled, got %s", status)
	}
}

// ref 账号仅改名时不得触碰 credential_ref/enc，状态也保持不变（issue 1）。
func TestPlatformAccountUpdateRefRenamePreservesCredentialRef(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"identity_kind": "agent", "credential_ref": "env:RENAME_KEEP_REF",
	})
	cleanupAccount(t, s, id)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='error', last_error_code='http_401' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, encBefore, refBefore, _, _ := accountRow(t, s, id)
	if encBefore != "" || refBefore != "env:RENAME_KEEP_REF" {
		t.Fatalf("precondition: enc=%q ref=%q", encBefore, refBefore)
	}

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"label": "renamed-ref-" + serverUniqueSuffix(),
	})
	if code != 200 {
		t.Fatalf("rename-only ref update: %d %v", code, out)
	}
	_, encAfter, refAfter, status, errCode := accountRow(t, s, id)
	if encAfter != "" || refAfter != "env:RENAME_KEEP_REF" {
		t.Fatalf("rename must keep credential_ref: enc=%q ref=%q", encAfter, refAfter)
	}
	if status != "error" || errCode != "http_401" {
		t.Fatalf("rename must keep status: %s/%s", status, errCode)
	}
}

// url.Parse 失败时不得回显原始串（可能夹带 token/查询串）；固定静态文案（issue 6）。
func TestPlatformAccountBaseURLParseErrorDoesNotEchoInput(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	const secret = "PARSE_SECRET_9f3"
	malformed := "http://[" + secret + "/?token=" + secret // 缺少 ] → url.Parse 报错且回显原文

	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "bad-parse-" + serverUniqueSuffix(), "adapter_key": "ctfd",
		"identity_kind": "api_token", "base_url": malformed, "token": "tok",
	})
	if code != 422 {
		t.Fatalf("malformed create base_url must 422, got %d %v", code, out)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), secret) {
		t.Fatalf("create response echoes malformed input: %s", b)
	}

	id := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": "https://good.example", "token": "tok",
	})
	cleanupAccount(t, s, id)
	code, out = do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
		"base_url": malformed, "confirm_address_change": true, "token": "tok2",
	})
	if code != 422 {
		t.Fatalf("malformed update base_url must 422, got %d %v", code, out)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), secret) {
		t.Fatalf("update response echoes malformed input: %s", b)
	}
	if base, _, _, _, _ := accountRow(t, s, id); base != "https://good.example" {
		t.Fatalf("rejected malformed update changed row: %q", base)
	}
}

func TestPlatformAccountDispatchUsesPerAccountBaseURL(t *testing.T) {
	s, do := newCTFTestServer(t)
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)

	var hits1, hits2 atomic.Int32
	newFake := func(hits *atomic.Int32, name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/api/v1/challenges") {
				w.WriteHeader(404)
				return
			}
			hits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    []map[string]any{{"id": name, "name": name}},
			})
		}))
	}
	srv1 := newFake(&hits1, "one")
	defer srv1.Close()
	srv2 := newFake(&hits2, "two")
	defer srv2.Close()

	id1 := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": srv1.URL, "token": "tok-1",
	})
	cleanupAccount(t, s, id1)
	id2 := createAccount(t, do, map[string]any{
		"adapter_key": "ctfd", "identity_kind": "api_token",
		"base_url": srv2.URL, "token": "tok-2",
	})
	cleanupAccount(t, s, id2)

	list := func(id int64) platform.ChallengePage {
		t.Helper()
		cli, _, err := s.platformClientFor(id)
		if err != nil {
			t.Fatal(err)
		}
		page, err := cli.ListChallenges(context.Background(), "", platform.ChallengeQuery{Page: 1, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	page1 := list(id1)
	page2 := list(id2)
	if hits1.Load() != 1 || hits2.Load() != 1 {
		t.Fatalf("each account must hit its own address: %d / %d", hits1.Load(), hits2.Load())
	}
	if len(page1.Items) != 1 || page1.Items[0].Name != "one" {
		t.Fatalf("account1 got %v", page1)
	}
	if len(page2.Items) != 1 || page2.Items[0].Name != "two" {
		t.Fatalf("account2 got %v", page2)
	}
}
