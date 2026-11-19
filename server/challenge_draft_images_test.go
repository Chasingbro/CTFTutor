package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// blankRGBA 是一个只声明尺寸、不占像素内存的 image.Image：用来生成「像素超限」
// 的 PNG，不必真的分配 5000×5000×4 字节。
type blankRGBA struct{ w, h int }

func (b blankRGBA) ColorModel() color.Model { return color.RGBAModel }
func (b blankRGBA) Bounds() image.Rectangle { return image.Rect(0, 0, b.w, b.h) }
func (b blankRGBA) At(int, int) color.Color { return color.RGBA{A: 255} }

func encodeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, blankRGBA{w: w, h: h}); err != nil {
		t.Fatalf("encode png %dx%d: %v", w, h, err)
	}
	return buf.Bytes()
}

// draftOwnerToken 签一个 owner 身份（用户 1）的 token。
func draftOwnerToken(t *testing.T, s *Server) string {
	t.Helper()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// newDraftOtherUserToken 建一个真实账号并签发 token（用于越权检查）。
func newDraftOtherUserToken(t *testing.T, s *Server) string {
	t.Helper()
	return newDraftOtherUserTokenWithRole(t, s, db.RoleTrainee)
}

func newDraftOtherUserTokenWithRole(t *testing.T, s *Server, role string) string {
	t.Helper()
	name := "draft-img-" + time.Now().Format("150405.000000000")
	u, err := s.m.pg.CreateUser(db.User{
		Username: name, DisplayName: name, PassHash: "x", Role: role,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// rawDraftRequest 发一个可带任意 body/Content-Type 的请求并保留原始响应。
func rawDraftRequest(t *testing.T, s *Server, tok, method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, bytes.NewReader(body))
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

// multipartDraftImage 拼一个单文件 multipart body。
func multipartDraftImage(t *testing.T, filename string, data []byte) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), mw.FormDataContentType()
}

// uploadDraftImage 走真实路由上传一张图，返回状态码、响应与原始字节。
func uploadDraftImage(t *testing.T, s *Server, tok, draftID, filename string, data []byte) (int, map[string]any) {
	t.Helper()
	body, contentType := multipartDraftImage(t, filename, data)
	rec := rawDraftRequest(t, s, tok, "POST", "/api/ctf/drafts/"+draftID+"/images", body, contentType)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// createDraftForImages 建一份可用于传图的草稿（owner 用户 1）。
func createDraftForImages(t *testing.T, do func(method, path string, body any) (int, map[string]any)) string {
	t.Helper()
	code, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name": "图片题", "description": "题面待补", "mode": "solve", "category": "misc",
	})
	if code != 201 {
		t.Fatalf("create draft = %d %v", code, created)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("draft id missing: %v", created)
	}
	return id
}

func TestChallengeDraftImageUploadListFetch(t *testing.T) {
	s, do := newCTFTestServer(t)
	tok := draftOwnerToken(t, s)
	draftID := createDraftForImages(t, do)
	data := encodeTestPNG(t, 1, 1)

	code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", data)
	if code != 200 {
		t.Fatalf("upload = %d %v", code, out)
	}
	if rev, _ := out["revision"].(float64); int64(rev) != 2 {
		t.Fatalf("revision = %v, want 2", out["revision"])
	}
	img, _ := out["image"].(map[string]any)
	imageID, _ := img["id"].(string)
	if imageID == "" || img["mime"] != "image/png" || img["width"] != float64(1) || img["height"] != float64(1) {
		t.Fatalf("image meta = %v", img)
	}
	if strings.Contains(string(mustJSON(out)), "challenge-drafts") || strings.Contains(string(mustJSON(out)), "stored_path") {
		t.Fatalf("响应不得包含磁盘路径: %v", out)
	}

	// 库里的相对路径落在 dataDir/challenge-drafts 下，字节与上传一致。
	var storedPath string
	if err := s.m.pg.QueryRow(`SELECT stored_path FROM challenge_draft_images WHERE id=$1`, imageID).Scan(&storedPath); err != nil {
		t.Fatalf("read stored_path: %v", err)
	}
	full := filepath.Join(s.dataDir, "challenge-drafts", filepath.FromSlash(storedPath))
	onDisk, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("image file missing: %v", err)
	}
	if !bytes.Equal(onDisk, data) {
		t.Fatalf("on-disk bytes differ from upload")
	}
	if info, err := os.Stat(full); err != nil {
		t.Fatalf("stat image file: %v", err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		// Windows 不保留 POSIX 权限位，0600 只在类 Unix 部署上可验证。
		t.Fatalf("image file mode = %v, want 0600", info.Mode().Perm())
	}

	// 列表只回元数据。
	rec := rawDraftRequest(t, s, tok, "GET", "/api/ctf/drafts/"+draftID+"/images", nil, "")
	if rec.Code != 200 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "stored_path") {
		t.Fatalf("列表泄漏 stored_path: %s", rec.Body.String())
	}
	var listing struct {
		Items []struct {
			ID        string `json:"id"`
			Mime      string `json:"mime"`
			SizeBytes int64  `json:"size_bytes"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatalf("list json: %v", err)
	}
	if len(listing.Items) != 1 || listing.Items[0].ID != imageID || listing.Items[0].Mime != "image/png" {
		t.Fatalf("list items = %+v", listing.Items)
	}

	// 预览取回原始字节。
	rec = rawDraftRequest(t, s, tok, "GET", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, "")
	if rec.Code != 200 {
		t.Fatalf("fetch = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Fatalf("cache-control = %q, want private", cc)
	}
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("fetched bytes differ from upload")
	}
}

func TestChallengeDraftImageValidation(t *testing.T) {
	s, do := newCTFTestServer(t)
	tok := draftOwnerToken(t, s)

	t.Run("fake-mime", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		code, out := uploadDraftImage(t, s, tok, draftID, "fake.png", []byte("this is plain text, not a png"))
		if code != 415 {
			t.Fatalf("fake png = %d %v", code, out)
		}
	})
	t.Run("svg", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		svg := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`)
		code, out := uploadDraftImage(t, s, tok, draftID, "x.svg", svg)
		if code != 415 {
			t.Fatalf("svg = %d %v", code, out)
		}
	})
	t.Run("webp", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		// RIFF....WEBP 头足以让 http.DetectContentType 判成 image/webp。
		webp := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), make([]byte, 32)...)
		code, out := uploadDraftImage(t, s, tok, draftID, "x.webp", webp)
		if code != 415 {
			t.Fatalf("webp = %d %v", code, out)
		}
		if msg, _ := out["error"].(string); !strings.Contains(msg, "WebP") {
			t.Fatalf("WebP 拒绝文案不符: %v", out)
		}
	})
	t.Run("too-large", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		oversized := make([]byte, draftImageMaxBytes+1)
		code, out := uploadDraftImage(t, s, tok, draftID, "big.png", oversized)
		if code != http.StatusRequestEntityTooLarge {
			t.Fatalf("8MiB+1 = %d %v", code, out)
		}
	})
	t.Run("too-many-images", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		data := encodeTestPNG(t, 1, 1)
		for i := 0; i < draftImageMaxPerDraft; i++ {
			if code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", data); code != 200 {
				t.Fatalf("upload #%d = %d %v", i+1, code, out)
			}
		}
		code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", data)
		if code != 409 {
			t.Fatalf("5th image = %d %v", code, out)
		}
	})
	t.Run("too-many-pixels", func(t *testing.T) {
		draftID := createDraftForImages(t, do)
		// 5000×5000 = 2500 万像素，超过 2000 万上限；纯色图编码后仍很小。
		data := encodeTestPNG(t, 5000, 5000)
		if len(data) > draftImageMaxBytes {
			t.Fatalf("测试用 PNG 超出大小上限: %d 字节", len(data))
		}
		code, out := uploadDraftImage(t, s, tok, draftID, "huge.png", data)
		if code != 400 {
			t.Fatalf("5000x5000 = %d %v", code, out)
		}
	})
}

func TestChallengeDraftImageOwnership(t *testing.T) {
	s, do := newCTFTestServer(t)
	tok := draftOwnerToken(t, s)
	draftID := createDraftForImages(t, do)
	data := encodeTestPNG(t, 1, 1)
	code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", data)
	if code != 200 {
		t.Fatalf("upload = %d %v", code, out)
	}
	img, _ := out["image"].(map[string]any)
	imageID, _ := img["id"].(string)

	// 另一个教练账号：过得了写入角色闸门，但仍必须看不到他人草稿的图片。
	other := newDraftOtherUserTokenWithRole(t, s, db.RoleCoach)
	if rec := rawDraftRequest(t, s, other, "GET", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, ""); rec.Code != 404 {
		t.Fatalf("other user GET = %d %s", rec.Code, rec.Body.String())
	}
	if rec := rawDraftRequest(t, s, other, "DELETE", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, ""); rec.Code != 404 {
		t.Fatalf("other user DELETE = %d %s", rec.Code, rec.Body.String())
	}
	if code, out := uploadDraftImage(t, s, other, draftID, "tiny.png", data); code != 404 {
		t.Fatalf("other user upload = %d %v", code, out)
	}
	// owner 的图片必须还在。
	if rec := rawDraftRequest(t, s, tok, "GET", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, ""); rec.Code != 200 {
		t.Fatalf("owner GET after attack = %d", rec.Code)
	}
}

func TestChallengeDraftImageDeleteInvalidatesPreview(t *testing.T) {
	s, do := newCTFTestServer(t)
	tok := draftOwnerToken(t, s)
	draftID := createDraftForImages(t, do)
	data := encodeTestPNG(t, 1, 1)
	code, out := uploadDraftImage(t, s, tok, draftID, "tiny.png", data)
	if code != 200 {
		t.Fatalf("upload = %d %v", code, out)
	}
	img, _ := out["image"].(map[string]any)
	imageID, _ := img["id"].(string)
	revAfterUpload, _ := out["revision"].(float64)

	if code, out := do("POST", "/api/ctf/drafts/"+draftID+"/preview", map[string]any{"revision": int64(revAfterUpload)}); code != 200 {
		t.Fatalf("preview at upload revision = %d %v", code, out)
	}

	var storedPath string
	if err := s.m.pg.QueryRow(`SELECT stored_path FROM challenge_draft_images WHERE id=$1`, imageID).Scan(&storedPath); err != nil {
		t.Fatalf("read stored_path: %v", err)
	}
	onDisk := filepath.Join(s.dataDir, "challenge-drafts", filepath.FromSlash(storedPath))

	rec := rawDraftRequest(t, s, tok, "DELETE", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, "")
	if rec.Code != 200 {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	var deleted struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &deleted)
	if deleted.Revision != int64(revAfterUpload)+1 {
		t.Fatalf("delete revision = %d, want %d", deleted.Revision, int64(revAfterUpload)+1)
	}

	var remaining string
	if err := s.m.pg.QueryRow(`SELECT stored_path FROM challenge_draft_images WHERE id=$1`, imageID).Scan(&remaining); err == nil {
		t.Fatalf("图片记录未删除: %s", remaining)
	}
	if _, err := os.Stat(onDisk); !os.IsNotExist(err) {
		t.Fatalf("图片文件未删除: %v", err)
	}
	rec = rawDraftRequest(t, s, tok, "GET", "/api/ctf/drafts/"+draftID+"/images/"+imageID, nil, "")
	if rec.Code != 404 {
		t.Fatalf("deleted image fetch = %d, want 404", rec.Code)
	}

	// 旧 revision 的预览失效，新 revision 才通过。
	if code, out := do("POST", "/api/ctf/drafts/"+draftID+"/preview", map[string]any{"revision": int64(revAfterUpload)}); code != 409 {
		t.Fatalf("stale preview = %d %v, want 409", code, out)
	}
	if code, out := do("POST", "/api/ctf/drafts/"+draftID+"/preview", map[string]any{"revision": deleted.Revision}); code != 200 {
		t.Fatalf("fresh preview = %d %v", code, out)
	}
}
