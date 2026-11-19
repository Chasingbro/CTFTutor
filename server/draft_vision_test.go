package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// visionRequest 是一次视觉调用留下的可断言现场（不含图片二进制本身）。
type visionRequest struct {
	path    string
	auth    string
	apiKey  string
	version string
	body    string
}

type visionCapture struct {
	mu       sync.Mutex
	requests []visionRequest
}

func (c *visionCapture) all() []visionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]visionRequest(nil), c.requests...)
}

// newVisionFakeServer 起一个固定回包的视觉接口，并记录每次请求。
func newVisionFakeServer(t *testing.T, response string) (*visionCapture, string) {
	t.Helper()
	cap := &visionCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		cap.mu.Lock()
		cap.requests = append(cap.requests, visionRequest{
			path:    r.URL.Path,
			auth:    r.Header.Get("Authorization"),
			apiKey:  r.Header.Get("x-api-key"),
			version: r.Header.Get("anthropic-version"),
			body:    string(raw),
		})
		cap.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(srv.Close)
	return cap, srv.URL
}

// setupVisionDraft 建草稿并传一张 1×1 PNG，返回草稿 id 与图片 id。
func setupVisionDraft(t *testing.T, s *Server, do func(method, path string, body any) (int, map[string]any)) (string, string) {
	t.Helper()
	draftID := createDraftForImages(t, do)
	tok := draftOwnerToken(t, s)
	code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", encodeTestPNG(t, 1, 1))
	if code != 200 {
		t.Fatalf("upload = %d %v", code, out)
	}
	img, _ := out["image"].(map[string]any)
	imageID, _ := img["id"].(string)
	if imageID == "" {
		t.Fatalf("upload missing image id: %v", out)
	}
	return draftID, imageID
}

func TestPostDraftVisionRejectsRedirect(t *testing.T) {
	for _, format := range []llm.Format{llm.FormatOpenAI, llm.FormatAnthropic} {
		t.Run(string(format), func(t *testing.T) {
			for _, status := range []int{301, 302, 303, 307, 308} {
				t.Run(http.StatusText(status), func(t *testing.T) {
					var targetRequests atomic.Int64
					target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						targetRequests.Add(1)
						w.WriteHeader(http.StatusOK)
					}))
					t.Cleanup(target.Close)

					cfg := agent.Config{Format: format, APIKey: "LOCAL", Model: "m"}
					body, err := draftVisionPayload(cfg, []draftVisionImage{{mime: "image/png", data: encodeTestPNG(t, 1, 1)}})
					if err != nil {
						t.Fatal("construct image payload failed")
					}
					var sourceRequests atomic.Int64
					source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sourceRequests.Add(1)
						raw, readErr := io.ReadAll(r.Body)
						if readErr != nil || string(raw) != string(body) || r.Method != http.MethodPost {
							t.Error("source did not receive the image POST")
						}
						if format == llm.FormatAnthropic {
							if r.Header.Get("x-api-key") != cfg.APIKey {
								t.Error("source missing Anthropic authentication")
							}
						} else if r.Header.Get("Authorization") != "Bearer "+cfg.APIKey {
							t.Error("source missing OpenAI authentication")
						}
						w.Header().Set("Location", target.URL+"/redirected?private=LOCAL")
						w.WriteHeader(status)
						_, _ = w.Write(body)
					}))
					t.Cleanup(source.Close)
					cfg.BaseURL = source.URL

					raw, err := (&Server{}).postDraftVision(context.Background(), cfg, body)
					if sourceRequests.Load() != 1 {
						t.Errorf("source requests = %d, want 1", sourceRequests.Load())
					}
					if n := targetRequests.Load(); n != 0 {
						t.Errorf("redirect target received %d requests; want no image or authentication requests", n)
					}
					if err == nil {
						t.Error("redirect must return an error")
					} else if err.Error() != "视觉模型返回状态 "+strconv.Itoa(status) {
						t.Error("redirect error must contain only the status, not Location, authentication, or image data")
					}
					if len(raw) != 0 {
						t.Error("redirect must not return a response body")
					}
				})
			}
		})
	}
}

func TestDescribeDraftImagesOpenAIPayload(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID, imageID := setupVisionDraft(t, s, do)
	cap, baseURL := newVisionFakeServer(t, `{"choices":[{"message":{"role":"assistant","content":"题面要点：回显"}}]}`)
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: baseURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatalf("applyLLM: %v", err)
	}

	text, err := s.DescribeDraftImages(context.Background(), draftID, 1, []string{imageID})
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if text != "题面要点：回显" {
		t.Fatalf("text = %q", text)
	}
	reqs := cap.all()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.path != "/chat/completions" {
		t.Fatalf("path = %q", req.path)
	}
	if req.auth != "Bearer k" {
		t.Fatalf("authorization header wrong: %q", req.auth)
	}
	if !strings.Contains(req.body, `"type":"image_url"`) || !strings.Contains(req.body, "data:image/png;base64,") {
		t.Fatalf("OpenAI payload 缺少 image_url data URL: %s", req.body)
	}
	if !strings.Contains(req.body, `"max_tokens":800`) || !strings.Contains(req.body, `"model":"m"`) {
		t.Fatalf("OpenAI payload 缺少 model / max_tokens: %s", req.body)
	}
}

func TestDescribeDraftImagesAnthropicPayload(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID, imageID := setupVisionDraft(t, s, do)
	cap, baseURL := newVisionFakeServer(t, `{"content":[{"type":"text","text":"题面要点：回显"}]}`)
	if err := s.applyLLM(agent.Config{Format: llm.FormatAnthropic, BaseURL: baseURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatalf("applyLLM: %v", err)
	}

	text, err := s.DescribeDraftImages(context.Background(), draftID, 1, []string{imageID})
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if text != "题面要点：回显" {
		t.Fatalf("text = %q", text)
	}
	reqs := cap.all()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.path != "/v1/messages" {
		t.Fatalf("path = %q", req.path)
	}
	if req.apiKey != "k" || req.version != "2023-06-01" {
		t.Fatalf("anthropic headers = %q / %q", req.apiKey, req.version)
	}
	for _, want := range []string{`"type":"image"`, `"type":"base64"`, `"media_type":"image/png"`, `"data":"`} {
		if !strings.Contains(req.body, want) {
			t.Fatalf("Anthropic payload 缺少 %s: %s", want, req.body)
		}
	}
}

func TestDescribeDraftImagesUnavailable(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID, imageID := setupVisionDraft(t, s, do)

	if _, err := s.DescribeDraftImages(context.Background(), draftID, 1, []string{imageID}); !errors.Is(err, errVisionUnavailable) {
		t.Fatalf("无 LLM 配置应 errVisionUnavailable, got %v", err)
	}
	// 非 openai/anthropic 的格式（如 http-template）同样视为不可用。
	if draftVisionFormatSupported(llm.Format("http-template")) {
		t.Fatalf("http-template 不应被当成视觉格式")
	}
}

func TestDescribeDraftImagesOwnerScoped(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID, imageID := setupVisionDraft(t, s, do)
	_, baseURL := newVisionFakeServer(t, `{"choices":[{"message":{"content":"不该被调用"}}]}`)
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: baseURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatalf("applyLLM: %v", err)
	}
	other := newDraftOtherUserToken(t, s)
	claims, ok := parseJWT(other, s.jwtKey)
	if !ok {
		t.Fatal("other token invalid")
	}
	if _, err := s.DescribeDraftImages(context.Background(), draftID, claims.UID, []string{imageID}); !errors.Is(err, db.ErrDraftImageNotFound) {
		t.Fatalf("他人图片应 ErrDraftImageNotFound, got %v", err)
	}
}

func TestDescribeDraftImagesSurfacesStatusOnly(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID, imageID := setupVisionDraft(t, s, do)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"sk-secret leaked in body"}`))
	}))
	t.Cleanup(srv.Close)
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatalf("applyLLM: %v", err)
	}
	_, err := s.DescribeDraftImages(context.Background(), draftID, 1, []string{imageID})
	if err == nil {
		t.Fatal("500 应报错")
	}
	if !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("错误只应带状态码: %v", err)
	}
}
