package server

import (
	"bytes"
	"errors"
	"image"
	// 注册解码器：只允许 PNG / JPEG，DecodeConfig 也必须认得这两种格式。
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// 填题图片：只收 PNG / JPEG，按内容嗅探 + 解码尺寸双重校验，二进制落在
// dataDir 内、由服务端生成的相对路径，元数据进 challenge_draft_images。
// 上传与删除都推进草稿 revision，让旧预览/提交立即失效。
const (
	draftImageMaxBytes = 8 << 20
	// 多段表单自身的边界与头部开销，给 body 上限留一点余量；文件本身仍按
	// draftImageMaxBytes 严格判定。
	draftImageFormSlack   = 1 << 20
	draftImageMaxPixels   = 20_000_000
	draftImageMaxPerDraft = 4
)

// draftImageBase 是图片落盘根目录（dataDir 内，固定一级子目录）。
func draftImageBase(dataDir string) string {
	return filepath.Join(dataDir, "challenge-drafts")
}

// resolveDraftImagePath 把库里的相对路径拼回绝对路径，并强制它仍在根目录内：
// 库值即使被篡改也不能把读写引到 base 之外。
func resolveDraftImagePath(dataDir, rel string) (string, error) {
	base := draftImageBase(dataDir)
	full := filepath.Join(base, rel)
	back, err := filepath.Rel(base, full)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", errors.New("图片路径越界")
	}
	return full, nil
}

// draftImageMime 是嗅探结果的白名单；WebP 单独给明确文案，其余一律拒绝。
func draftImageMime(head []byte) (string, int, string) {
	detected := http.DetectContentType(head)
	switch detected {
	case "image/png", "image/jpeg":
		return detected, 0, ""
	case "image/webp":
		return "", http.StatusUnsupportedMediaType, "暂不支持 WebP，请改用 PNG / JPEG"
	default:
		return "", http.StatusUnsupportedMediaType, "仅支持 PNG / JPEG 图片"
	}
}

// decodeDraftImageDimensions 用解码器读真实尺寸：Content-Type 与文件扩展名都不可信。
func decodeDraftImageDimensions(data []byte, mime string) (int, int, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, errors.New("图片无法解码，请确认是完整的 PNG / JPEG")
	}
	if (mime == "image/png" && format != "png") || (mime == "image/jpeg" && format != "jpeg") {
		return 0, 0, errors.New("图片内容与声明格式不符")
	}
	return cfg.Width, cfg.Height, nil
}

// POST /api/ctf/drafts/{id}/images — multipart 字段 file，一次一张。
func (s *Server) uploadChallengeDraftImage(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	if !draftWriteAllowed(w, v) {
		return
	}
	id := r.PathValue("id")
	draft, err := s.m.pg.ChallengeDraftForOwner(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	if draft.CommittedAt != nil {
		writeErr(w, 409, "草稿已建题，不能再修改")
		return
	}
	existing, err := s.m.pg.ListDraftImages(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	if len(existing) >= draftImageMaxPerDraft {
		writeErr(w, 409, "每份草稿最多 4 张图片，请先删除不用的")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, draftImageMaxBytes+draftImageFormSlack)
	if err := r.ParseMultipartForm(draftImageMaxBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "图片不能超过 8MiB")
			return
		}
		writeErr(w, 400, "解析上传失败: "+err.Error())
		return
	}
	data, hdr, ok := readDraftImageFile(r)
	if !ok {
		writeErr(w, 400, "缺少上传文件（表单字段 file）")
		return
	}
	if hdr.Size > draftImageMaxBytes || int64(len(data)) > draftImageMaxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "图片不能超过 8MiB")
		return
	}

	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	mime, status, message := draftImageMime(head)
	if status != 0 {
		writeErr(w, status, message)
		return
	}
	width, height, err := decodeDraftImageDimensions(data, mime)
	if err != nil {
		writeErr(w, 415, err.Error())
		return
	}
	if width <= 0 || height <= 0 || int64(width)*int64(height) > draftImageMaxPixels {
		writeErr(w, 400, "图片像素过大（上限 2000 万像素）")
		return
	}

	imageID := db.NewDraftImageID()
	ext := ".png"
	if mime == "image/jpeg" {
		ext = ".jpg"
	}
	dir := filepath.Join(draftImageBase(s.dataDir), id)
	// 路径由服务端 imageID 决定；resolve 只做一次越界复核（draftID 已过 owner 校验）。
	if _, err := resolveDraftImagePath(s.dataDir, filepath.Join(id, imageID+ext)); err != nil {
		writeErr(w, 500, "图片路径非法")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeErr(w, 500, "创建图片目录失败")
		return
	}
	dest := filepath.Join(dir, imageID+ext)
	if err := writeDraftImageFile(dest, data); err != nil {
		writeErr(w, 500, "保存图片失败")
		return
	}
	rec := db.DraftImage{
		ID: imageID, DraftID: id, Mime: mime,
		SizeBytes: int64(len(data)), Width: width, Height: height,
		StoredPath: filepath.Join(id, imageID+ext),
	}
	if err := s.m.pg.AddDraftImage(v.ID, id, rec); err != nil {
		_ = os.Remove(dest)
		writeDraftStoreErr(w, err)
		return
	}
	revision, err := s.m.pg.BumpDraftRevision(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"image": map[string]any{
			"id": rec.ID, "mime": rec.Mime,
			"size_bytes": rec.SizeBytes, "width": rec.Width, "height": rec.Height,
		},
		"revision": revision,
	})
}

// readDraftImageFile 取表单字段 file 的内容；hdr.Size 由客户端声明，调用方还要
// 用实际长度复核。
func readDraftImageFile(r *http.Request) ([]byte, *multipart.FileHeader, bool) {
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		return nil, nil, false
	}
	hdr := files[0]
	f, err := hdr.Open()
	if err != nil {
		return nil, nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, draftImageMaxBytes+1))
	if err != nil {
		return nil, nil, false
	}
	return data, hdr, true
}

// writeDraftImageFile 以 0600 新建文件；已存在即失败，不覆盖旧图。
func writeDraftImageFile(dest string, data []byte) error {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(dest)
		return err
	}
	return f.Close()
}

// GET /api/ctf/drafts/{id}/images — 只回元数据，stored_path 永不出站。
func (s *Server) listChallengeDraftImages(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	items, err := s.m.pg.ListDraftImages(r.PathValue("id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// GET /api/ctf/drafts/{id}/images/{image_id} — 原始字节，只对 owner 开放。
func (s *Server) getChallengeDraftImage(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	img, err := s.m.pg.DraftImageForOwner(r.PathValue("id"), r.PathValue("image_id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	full, err := resolveDraftImagePath(s.dataDir, img.StoredPath)
	if err != nil {
		writeErr(w, 500, "图片路径非法")
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		writeErr(w, 404, "图片文件不存在")
		return
	}
	w.Header().Set("Content-Type", img.Mime)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

// DELETE /api/ctf/drafts/{id}/images/{image_id} — 删库记录与文件，并推进 revision。
func (s *Server) deleteChallengeDraftImage(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	if !draftWriteAllowed(w, v) {
		return
	}
	id := r.PathValue("id")
	storedPath, err := s.m.pg.DeleteDraftImage(id, r.PathValue("image_id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	if full, rerr := resolveDraftImagePath(s.dataDir, storedPath); rerr == nil {
		_ = os.Remove(full) // 记录已删；文件残留不影响正确性，且路径不外泄日志
	}
	revision, err := s.m.pg.BumpDraftRevision(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"revision": revision})
}
