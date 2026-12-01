package spec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
)

func TestDryRunReportsRawAndExtractedSideBySide(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"name":"a","category":"web","value":100}],
			"meta":{"pagination":{"page":1,"total":1}}}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(rep.Steps) != 1 {
		t.Fatalf("rep = %+v", rep)
	}
	st := rep.Steps[0]
	if st.Capability != "list_challenges" || st.HTTPStatus != 200 {
		t.Fatalf("step = %+v", st)
	}
	if !strings.Contains(st.RawSnippet, `"name":"a"`) {
		t.Errorf("原始响应片段缺失: %q", st.RawSnippet)
	}
	if len(st.Extracted) == 0 {
		t.Error("提取结果必须并排给出，空 map 等于没体检")
	}
}

func TestDryRunFailsWhenExtractMisses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rep, _ := cli.DryRun(context.Background())
	if rep.OK {
		t.Fatal("提取不出就必须判不通——这是防幻觉的第三闸门")
	}
	if rep.Steps[0].Err == "" {
		t.Fatal("失败原因必须回给人看")
	}
}

func TestDryRunSkipsUnsupportedCapability(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.test")))
	s.BaseURL = "https://ctf.test"
	s.CapabilitiesOps = map[string]*Op{} // 一个能力都没有
	cli := New(s, nil, nil, 1, nil)
	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || len(rep.Steps) != 0 {
		t.Fatalf("无只读能力时 OK 必须为 false 且不发请求: %+v", rep)
	}
}

func TestDryRunRefusesWriteMethodWithoutSending(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	s.CapabilitiesOps["list_challenges"] = &Op{Method: "POST", URL: "{{base_url}}/api/v1/challenges"}
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("只读体检绝不发写请求，实际发出 %d 个 HTTP 请求", n)
	}
	if rep.OK {
		t.Fatal("只读能力声明了写方法必须判不通")
	}
	if len(rep.Steps) != 1 || rep.Steps[0].Err != ErrReadOnlyWriteMethod.Error() {
		t.Fatalf("step = %+v", rep.Steps)
	}
}

func TestSnippetRedactsCredentials(t *testing.T) {
	raw := []byte(`{"token":"SUPERSECRET","ok":true}`)
	got := platform.Snippet(raw, 4096, map[string]string{"api_token": "SUPERSECRET"})
	if strings.Contains(got, "SUPERSECRET") {
		t.Fatalf("凭据必须被替换: %q", got)
	}
	if !strings.Contains(got, "***") {
		t.Fatalf("应留 *** 占位: %q", got)
	}
}
