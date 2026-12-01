package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/credential"
	"github.com/Chasingbro/ctftutor/platform/gateway"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

type nopRunRecorder struct{}

func (nopRunRecorder) RecordRun(context.Context, gateway.RunRecord) {}

// newPlatformTestServer 只需要凭据盒子与网关能用的最小 server：
// 直接在临时目录建一个 box、挂一个不落库的网关，避免这些纯单元测试依赖数据库。
func newPlatformTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	box, err := credential.LoadOrCreateBox(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{keyDir: dir, dataDir: dir, platformBoxVal: box,
		platformGWVal: gateway.New(nopRunRecorder{}, nil)}
}

func TestAdapterKeyForAccount(t *testing.T) {
	s := &Server{}
	cases := []struct {
		acct db.PlatformAccount
		want string
	}{
		{db.PlatformAccount{Platform: "ctf2"}, "ctf2"},
		{db.PlatformAccount{Platform: ""}, "ctf2"}, // 存量行 platform 列可能为空，按 ctf2 兜底
		{db.PlatformAccount{Platform: "ctfd"}, "ctfd"},
	}
	for _, c := range cases {
		if got := s.adapterKeyFor(c.acct); got != c.want {
			t.Errorf("adapterKeyFor(%q) = %q, want %q", c.acct.Platform, got, c.want)
		}
	}
}

func TestEncodeAndDecodeMultiFieldCredentials(t *testing.T) {
	s := newPlatformTestServer(t)
	enc, err := s.encodeCredentials(map[string]string{"key": "K", "secret": "S", "api_token": "T"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.credsForAccount(db.PlatformAccount{CredentialEnc: enc})
	if err != nil {
		t.Fatal(err)
	}
	if got["key"] != "K" || got["secret"] != "S" || got["api_token"] != "T" {
		t.Fatalf("round-trip 失败: %v", got)
	}
}

func TestCredsForAccountFallsBackToLegacySingleToken(t *testing.T) {
	s := newPlatformTestServer(t)
	box, err := s.platformBox()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Encrypt("legacy-token-value")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.credsForAccount(db.PlatformAccount{CredentialEnc: enc})
	if err != nil {
		t.Fatal(err)
	}
	if got["api_token"] != "legacy-token-value" || len(got) != 1 {
		t.Fatalf("存量单 token 兼容失败: %v", got)
	}
}

func TestSpecClientForAdapterRejectsDisabled(t *testing.T) {
	s := newPlatformTestServer(t)
	raw, _ := spec.PresetFiles()
	ad := db.PlatformAdapter{Key: "ctfd", Spec: raw["ctfd"], Status: "disabled"}
	if _, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "https://ctf.example", 0); err == nil {
		t.Fatal("disabled 适配器不得构造客户端")
	}
	ad.Status = "ok"
	if _, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "https://ctf.example", 0); err != nil {
		t.Fatalf("正常路径应成功: %v", err)
	}
}

// TestSpecClientForAdapterUsesBaseURLOverride 证明构造参数里的账号级地址
// 真的成为出站目标，而不是只回显到列表里。
func TestSpecClientForAdapterUsesBaseURLOverride(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    []map[string]any{{"id": "1", "name": "override"}},
		})
	}))
	defer srv.Close()

	s := newPlatformTestServer(t)
	raw, _ := spec.PresetFiles()
	ad := db.PlatformAdapter{Key: "ctfd", Spec: raw["ctfd"], Status: "ok"}
	cli, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, srv.URL, 0)
	if err != nil {
		t.Fatal(err)
	}
	page, err := cli.ListChallenges(context.Background(), "", platform.ChallengeQuery{Page: 1, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("override address not used: hits=%d", hits.Load())
	}
	if len(page.Items) != 1 || page.Items[0].Name != "override" {
		t.Fatalf("unexpected page: %+v", page)
	}
}

func TestSpecClientForAdapterRejectsPrivateBaseURL(t *testing.T) {
	s := newPlatformTestServer(t)
	raw, _ := spec.PresetFiles()
	ad := db.PlatformAdapter{Key: "ctfd", Spec: raw["ctfd"], Status: "ok"}
	if _, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "http://127.0.0.1:9787", 0); err == nil {
		t.Fatal("私网 base_url 必须被 ValidateBaseURL 拒绝")
	}
}
