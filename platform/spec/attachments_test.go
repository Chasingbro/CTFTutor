package spec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
)

func signedURLSpec(base string) string {
	return strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", base, 1)
}

func TestOpenAttachmentDirectURLWithInheritedAuth(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/a.zip":
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("ZIPDATA"))
		default:
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	s, err := Parse([]byte(signedURLSpec(srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	s.Attachments = &Attachments{Mode: "direct_url", Auth: "inherit"}
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, meta, err := cli.OpenAttachment(context.Background(),
		platform.AttachmentRef{Name: "a.zip", URL: srv.URL + "/files/a.zip"})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	if string(data) != "ZIPDATA" {
		t.Fatalf("body = %q", data)
	}
	if gotAuth != "Token tok" {
		t.Errorf("inherit 模式必须带认证头，got %q", gotAuth)
	}
	sum := sha256.Sum256(data)
	if meta.SHA256 != hex.EncodeToString(sum[:]) || meta.Size != 7 || meta.Name != "a.zip" {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestOpenAttachmentDirectURLWithoutAuth(t *testing.T) {
	gotAuth := "unset"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("x"))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	s.Attachments = &Attachments{Mode: "direct_url", Auth: "none"}
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, _, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{URL: srv.URL + "/a"})
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if gotAuth != "" {
		t.Fatalf("auth:none 不得带认证头，got %q", gotAuth)
	}
}

func TestOpenAttachmentSignedURLTwoStep(t *testing.T) {
	var steps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		steps = append(steps, r.URL.Path+"?"+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v1/files/9/url":
			_, _ = w.Write([]byte(`{"success":true,"data":{"url":"http://` + r.Host + `/signed/9?sig=abc"}}`))
		case "/signed/9":
			if r.Header.Get("Authorization") != "" {
				t.Error("签名 URL 下载不得带 Authorization")
			}
			_, _ = w.Write([]byte("PAYLOAD"))
		default:
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = ""
	s.Attachments = &Attachments{Mode: "signed_url", Auth: "none", Op: &Op{
		Method:  "GET",
		URL:     "{{base_url}}/api/v1/files/{{file_id}}/url",
		Extract: map[string]string{"url": "$.data.url"},
	}}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, meta, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "9", Name: "p.bin"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if string(data) != "PAYLOAD" || meta.Size != 7 {
		t.Fatalf("data=%q meta=%+v", data, meta)
	}
	if len(steps) != 2 || !strings.HasPrefix(steps[0], "/api/v1/files/9/url?Token tok") {
		t.Fatalf("两步调用顺序或认证头不对: %v", steps)
	}
}

func TestOpenAttachmentUnsupportedMode(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.test")))
	s.BaseURL = "https://ctf.test"
	s.Attachments = nil
	cli := New(s, nil, nil, 1, nil)
	_, _, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "1"})
	if err == nil || !strings.Contains(err.Error(), platform.ErrCapabilityUnsupported.Error()) {
		t.Fatalf("got %v", err)
	}
}
