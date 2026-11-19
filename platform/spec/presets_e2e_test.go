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

func platformQuery() platform.ChallengeQuery {
	return platform.ChallengeQuery{Page: 1, Limit: 20}
}
