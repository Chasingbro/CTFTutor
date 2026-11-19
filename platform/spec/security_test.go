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

// 证据闸门必须覆盖 attachments（review finding 3）。
func TestAttachmentsRequireEvidence(t *testing.T) {
	s, err := Parse([]byte(signedURLSpec("https://ctf.example")))
	if err != nil {
		t.Fatal(err)
	}
	delete(s.Evidence, "attachments")
	s.BaseURL = "https://ctf.example"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("attachments 缺 evidence 必须报错")
	}
	// suggest 路径同样要把它降级掉（附件无证据 → 直接清空并记 note）。
	raw := []byte(signedURLSpec("https://ctf.example"))
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	delete(obj["evidence"].(map[string]any), "attachments")
	raw, _ = json.Marshal(obj)
	s2, notes, err := SanitizeDraft(raw)
	if err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	if s2.Attachments != nil {
		t.Fatal("无证据的 attachments 必须被降级为 unsupported")
	}
	if len(notes) == 0 {
		t.Fatal("降级必须在 notes 里说明")
	}
}

// 错误体里的 token 必须被脱敏（review finding 4）。
func TestDryRunRedactsCredentialInErrorBody(t *testing.T) {
	const token = "tok-secret-123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid token","token":"` + token + `"}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": token}, nil, 0, srv.Client())

	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("401 必须判不通")
	}
	if strings.Contains(rep.Steps[0].Err, token) {
		t.Fatalf("错误体里的凭据必须脱敏: %q", rep.Steps[0].Err)
	}
}

// 附件下载不得打到私网（review finding 5）。
func TestOpenAttachmentRejectsPrivateTargetWhenBasePublic(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.example")))
	s.BaseURL = "https://ctf.example"
	s.Attachments = &Attachments{Mode: "direct_url", Auth: "none"}
	cli := New(s, nil, nil, 0, nil)
	_, _, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{URL: "http://127.0.0.1:9787/secret"})
	if err == nil || !strings.Contains(err.Error(), "私网") {
		t.Fatalf("私网附件地址必须被拒: %v", err)
	}
}

// 云元数据地址（169.254/16）属 link-local，必须与私网同等对待。
func TestValidateBaseURLRejectsLinkLocalMetadata(t *testing.T) {
	if err := ValidateBaseURL("http://169.254.169.254/latest/meta-data/", false); err == nil {
		t.Fatal("link-local 元数据地址必须被拒")
	}
}

func TestCursorPaginationRejected(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.example")))
	s.Pagination.Mode = "cursor"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("cursor 模式未实现，必须在校验期拒绝")
	}
}

func TestAttachmentsOpIsValidated(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.example")))
	s.Attachments = &Attachments{Mode: "signed_url", Auth: "none", Op: &Op{
		Method: "GET", URL: "https://evil.example/x", Extract: map[string]string{"url": "$.data.url"},
	}}
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("attachments.op 的 URL 必须以 {{base_url}} 开头")
	}
}

func TestSubmitFlagRejectsSubFlag(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("不应发出请求") })
	if _, err := cli.SubmitFlag(context.Background(), "", "7", "flag{x}", "f1"); !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("子 flag 必须显式拒绝，got %v", err)
	}
}

// Validate 只查形态：私网 base_url 允许保存（自托管实例），能否出站由运行期策略决定。
func TestValidateAllowsPrivateBaseURLShape(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("http://127.0.0.1:8000")))
	s.BaseURL = "http://127.0.0.1:8000"
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("私网 base_url 应通过形态校验: %v", errs)
	}
	s.BaseURL = "ftp://x"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("非 http(s) 仍必须被拒")
	}
}
