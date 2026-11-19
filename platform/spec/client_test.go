package spec

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
)

const ctfdLikeSpec = `{
  "spec_version": 1, "key": "ctfd-test", "label": "CTFd test", "provenance": "opensource",
  "base_url": "%s",
  "auth": {"mode": "token-prefix", "header": "Authorization", "prefix": "Token",
           "credential_fields": [{"name": "api_token", "secret": true}]},
  "capabilities": {
    "list_collections": null,
    "list_challenges": {
      "method": "GET", "url": "{{base_url}}/api/v1/challenges",
      "query": {"page": "{{page}}", "limit": "{{limit}}"},
      "envelope": {"ok_path": "$.success"},
      "extract": {"items": "$.data", "total": "$.meta.pagination.total", "page": "$.meta.pagination.page"}
    },
    "challenge_detail": {
      "method": "GET", "url": "{{base_url}}/api/v1/challenges/{{challenge_id}}",
      "extract": {"id": "$.data.id", "name": "$.data.name", "category": "$.data.category",
                  "description": "$.data.description", "points": "$.data.value"}
    },
    "attachments": {"mode": "direct_url", "auth": "inherit", "op": null},
    "submit_flag": {
      "method": "POST", "url": "{{base_url}}/api/v1/challenges/attempt",
      "headers": {"Content-Type": "application/json"},
      "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
      "extract": {"accepted": "$.data.status == 'correct'", "message": "$.data.message"},
      "error_map": {"401": "credential_invalid", "429": "rate_limited"}
    }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": {"mode": "none"},
  "limits": {"min_interval_ms": 0, "max_page_size": 100},
  "evidence": {"list_challenges": "GET /api/v1/challenges 列出全部题目",
               "challenge_detail": "GET /api/v1/challenges/<id> 返回题面",
               "submit_flag": "POST /api/v1/challenges/attempt 提交 flag",
               "attachments": "题面 data.files 直接给出附件下载 URL，按直链下载即可"}
}`

func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	raw := []byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", srv.URL, 1))
	s, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	// base_url 在真实流程里是「预设留空、用户填实例地址」；这里先空白过通用校验，
	// 再注入 httptest 的回环地址（客户端寻址不走 ValidateBaseURL，由构造方把关）。
	s.BaseURL = ""
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	s.BaseURL = srv.URL
	return New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client()), srv
}

func TestListChallengesExtractsItems(t *testing.T) {
	var gotAuth, gotQuery string
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery = r.Header.Get("Authorization"), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"name":"a","category":"web","value":100}],
			"meta":{"pagination":{"page":1,"total":1}}}`))
	})
	page, err := cli.ListChallenges(context.Background(), "", platform.ChallengeQuery{Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Token tok" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if !strings.Contains(gotQuery, "page=1") || !strings.Contains(gotQuery, "limit=20") {
		t.Errorf("query = %q", gotQuery)
	}
	if len(page.Items) != 1 || page.Items[0].Name != "a" || page.Items[0].Category != "web" {
		t.Fatalf("items = %+v", page.Items)
	}
	if page.Total != 1 || page.Page != 1 {
		t.Fatalf("pagination = %+v", page)
	}
}

func TestSubmitFlagPredicateExtractAndBody(t *testing.T) {
	var body string
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1024)
		n, _ := r.Body.Read(buf)
		body = string(buf[:n])
		_, _ = w.Write([]byte(`{"success":true,"data":{"status":"correct","message":"ok"}}`))
	})
	res, err := cli.SubmitFlag(context.Background(), "", "7", `flag{a"b}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted || res.Message != "ok" {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(body, `"challenge_id": 7`) {
		t.Errorf("challenge_id_json 未渲染成裸数字: %s", body)
	}
	if !strings.Contains(body, `"submission": "flag{a\"b}"`) {
		t.Errorf("flag_json 未做 JSON 转义: %s", body)
	}
}

func TestEnvelopeNotOKMapsToAPIError(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"success":false,"message":"slow down"}`))
	})
	_, err := cli.SubmitFlag(context.Background(), "", "7", "x", "")
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if ae.Code != "rate_limited" || ae.HTTPStatus() != 429 {
		t.Fatalf("ae = %+v", ae)
	}
	if !ae.IsRetryable() {
		t.Fatal("429 应判为可重试，交给 gateway 熔断计数")
	}
}

func TestUnsupportedCapabilityReturnsSentinel(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("不该发出请求") })
	_, err := cli.ListCollections(context.Background(), 10, "")
	if err == nil || !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("got %v", err)
	}
}

func TestVarsNeverContainSecret(t *testing.T) {
	s, err := Parse([]byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", "https://ctf.test", 1)))
	if err != nil {
		t.Fatal(err)
	}
	s.BaseURL = "https://ctf.test"
	cli := New(s, map[string]string{"api_token": "SUPERSECRET", "key": "K", "secret": "S"}, nil, 1, http.DefaultClient)
	vars := cli.Vars("submit_flag", map[string]string{"challenge_id": "7", "flag": "f"})
	for k, v := range vars {
		if strings.Contains(v, "SUPERSECRET") {
			t.Fatalf("vars 泄漏凭据: %s=%s", k, v)
		}
		if k == "credential:secret" || k == "secret" {
			t.Fatalf("secret 不得出现在 vars 里: %s", k)
		}
	}
	if vars["challenge_id_json"] != "7" || vars["flag_json"] != `"f"` {
		t.Fatalf("vars = %v", vars)
	}
}

var _ = json.Marshal

// NSSCTF Arena 协议：current 返回单个 attempt 对象，字段嵌在 problem 下。
func TestSingleObjectItemsAndNestedItemMap(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"attempt":{"id":100,
			"problem":{"title":"x","type_label":"Web","rating":1500}}}}`))
	})
	op := cli.spec.CapabilitiesOps["list_challenges"]
	op.URL = "{{base_url}}/api/v1/challenges"
	op.Envelope = &Envelope{OKPath: "$.code == 200"}
	op.Extract = map[string]string{"items": "$.data.attempt"}
	op.ItemMap = map[string]string{"id": "id", "name": "problem.title", "category": "problem.type_label", "points": "problem.rating"}

	page, err := cli.ListChallenges(context.Background(), "", platform.ChallengeQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("单对象必须包成单元素列表: %+v", page.Items)
	}
	got := page.Items[0]
	if got.ID != "100" || got.Name != "x" || got.Category != "Web" || got.Points != 1500 {
		t.Fatalf("嵌套 item_map 映射错误: %+v", got)
	}
}
