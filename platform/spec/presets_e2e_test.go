package spec

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
)

// TestEmbeddedCTFdPresetEndToEnd 用内嵌的 ctfd 预设跑通「列表 → 详情 → 提交 → 附件」，
// 证明预设本身可用（不依赖外部网络）。docker 版真实 CTFd 见 Task 19。
func TestEmbeddedCTFdPresetEndToEnd(t *testing.T) {
	files, err := PresetFiles()
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := files["ctfd"]
	if !ok {
		t.Fatal("缺少 ctfd 预设")
	}

	var sawToken, sawBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/challenges":
			sawToken = r.Header.Get("Authorization")
			// 真实 CTFd 3.7 的列表响应只有 success+data，没有 meta.pagination。
			_, _ = w.Write([]byte(`{"success":true,
				"data":[{"id":11,"name":"baby-web","category":"web","value":100,"solved_by_me":false}]}`))
		case r.URL.Path == "/api/v1/challenges/11":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":11,"name":"baby-web","category":"web",
				"description":"找 flag","value":100,
				"files":[{"id":"9","name":"a.txt","mime_type":"text/plain","size":5,
				          "url":"http://` + r.Host + `/files/a.txt"}]}}`))
		case r.URL.Path == "/api/v1/challenges/attempt":
			buf := make([]byte, 512)
			n, _ := r.Body.Read(buf)
			sawBody = string(buf[:n])
			_, _ = w.Write([]byte(`{"success":true,"data":{"status":"correct","message":"accepted"}}`))
		case r.URL.Path == "/files/a.txt":
			if r.Header.Get("Authorization") == "" {
				t.Error("direct_url + inherit 必须带认证头")
			}
			_, _ = w.Write([]byte("hello"))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)

	s, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.BaseURL = srv.URL
	creds := map[string]string{"api_token": "tok"}
	cli := New(s, creds, nil, 0, srv.Client())

	page, err := cli.ListChallenges(context.Background(), "", platformQuery())
	if err != nil {
		t.Fatal(err)
	}
	if sawToken != "Token tok" {
		t.Errorf("token-prefix 头不对: %q", sawToken)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "11" || page.Items[0].Name != "baby-web" || page.Items[0].Points != 100 {
		t.Fatalf("列表映射错误: %+v", page.Items)
	}

	ch, err := cli.ChallengeDetail(context.Background(), "", "11")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Name != "baby-web" || ch.Description != "找 flag" {
		t.Fatalf("详情映射错误: %+v", ch)
	}
	if len(ch.Attachments) != 1 || ch.Attachments[0].Name != "a.txt" {
		t.Fatalf("附件未映射: %+v", ch.Attachments)
	}

	res, err := cli.SubmitFlag(context.Background(), "", "11", "flag{x}", "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted {
		t.Fatalf("accepted 未解析: %+v", res)
	}
	if !strings.Contains(sawBody, `"challenge_id": 11`) || !strings.Contains(sawBody, `"submission": "flag{x}"`) {
		t.Errorf("提交体不对: %s", sawBody)
	}

	rc, meta, err := cli.OpenAttachment(context.Background(), ch.Attachments[0])
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	if string(data) != "hello" || meta.Size != 5 || meta.Name != "a.txt" {
		t.Fatalf("附件下载错误: %q %+v", data, meta)
	}
}

// TestEmbeddedRCTFPresetEndToEnd 验收 T4（rCTF 预设解析 + Bearer 鉴权 + mock 列表/交 flag + 限流下限）
// 以及 T3（GZCTF 只读）与 T5（ctf2 已从 Presets() 屏蔽）。
func TestEmbeddedRCTFPresetEndToEnd(t *testing.T) {
	presets, err := Presets()
	if err != nil {
		t.Fatalf("Presets() failed: %v", err)
	}
	var rctfSpec, gzctfSpec *Spec
	for _, p := range presets {
		switch p.Key {
		case "rctf":
			rctfSpec = p
		case "gzctf":
			gzctfSpec = p
		case "ctf2":
			t.Fatal("T5 违约：ctf2 不应再出现在 spec Presets() 中（已由 typed client 专线处理）")
		}
	}
	if rctfSpec == nil {
		t.Fatal("缺少 rctf 预设")
	}
	if rctfSpec.Limits.MinIntervalMs < 3400 {
		t.Fatalf("rctf min_interval_ms=%d, want >= 3400", rctfSpec.Limits.MinIntervalMs)
	}
	if gzctfSpec == nil || gzctfSpec.CapabilitiesOps["submit_flag"] != nil {
		t.Fatalf("T3 违约：gzctf 必须维持只读（submit_flag=null），got %+v", gzctfSpec)
	}
	if !strings.Contains(gzctfSpec.TermsNote, "RequireAdmin") || !strings.Contains(gzctfSpec.TermsNote, "JoinGame") {
		t.Fatalf("T3 gzctf terms_note 缺少实证说明: %s", gzctfSpec.TermsNote)
	}

	var sawAuth, sawSubmitBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/challs":
			_, _ = w.Write([]byte(`{"kind":"goodChallenges","message":"The challenges have been retrieved.","data":[{"id":"web-1","name":"ez-web","category":"web","points":250}]}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/challs/web-1/submit":
			rawBody, _ := io.ReadAll(r.Body)
			sawSubmitBody = string(rawBody)
			if strings.Contains(sawSubmitBody, "flag{rctf_ok}") {
				_, _ = w.Write([]byte(`{"kind":"goodFlag","message":"The flag is correct."}`))
			} else {
				_, _ = w.Write([]byte(`{"kind":"badFlag","message":"The flag is incorrect."}`))
			}
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)

	sCopy := *rctfSpec
	sCopy.BaseURL = srv.URL
	cli := New(&sCopy, map[string]string{"api_token": "rctf-jwt-tok"}, nil, 0, srv.Client())

	page, err := cli.ListChallenges(context.Background(), "", platformQuery())
	if err != nil {
		t.Fatalf("rctf ListChallenges: %v", err)
	}
	if sawAuth != "Bearer rctf-jwt-tok" {
		t.Fatalf("rctf auth header = %q, want Bearer rctf-jwt-tok", sawAuth)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "web-1" || page.Items[0].Points != 250 {
		t.Fatalf("rctf list items unexpected: %+v", page.Items)
	}

	resOK, err := cli.SubmitFlag(context.Background(), "", "web-1", "flag{rctf_ok}", "")
	if err != nil {
		t.Fatalf("rctf SubmitFlag ok: %v", err)
	}
	if !resOK.Accepted || !strings.Contains(sawSubmitBody, `"flag": "flag{rctf_ok}"`) {
		t.Fatalf("rctf SubmitFlag ok mismatch: res=%+v body=%s", resOK, sawSubmitBody)
	}

	resBad, err := cli.SubmitFlag(context.Background(), "", "web-1", "flag{wrong}", "")
	if err != nil {
		t.Fatalf("rctf SubmitFlag bad: %v", err)
	}
	if resBad.Accepted {
		t.Fatalf("rctf badFlag should not be accepted: %+v", resBad)
	}
}

func platformQuery() platform.ChallengeQuery {
	return platform.ChallengeQuery{Page: 1, Limit: 20}
}
