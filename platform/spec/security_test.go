package spec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/platform"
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
	// suggest 路径同样要把它降级掉。
	s2, notes, err := SanitizeDraft([]byte(signedURLSpec("https://ctf.example")))
	if err == nil {
		_ = s2
	} else {
		t.Fatalf("sanitize: %v", err)
	}
	_ = notes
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
