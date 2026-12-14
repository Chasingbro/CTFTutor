package server

// 知识库 Embedding 管线（K2-1）：OpenAI 兼容 /v1/embeddings 客户端 + 配置解析。
//
// 配置来源优先级：系统 settings（embedding_base_url / embedding_api_key /
// embedding_model，管理员在 /system/llm 页配置）> 环境变量
// （CTF_EMBEDDING_BASE_URL / CTF_EMBEDDING_API_KEY / CTF_EMBEDDING_MODEL）。
// 绝不把明文 api_key 回显到任何状态接口——只报告是否已配置。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// kbEmbeddingHTTPTimeout 限制单次 Embedding 请求耗时，避免同步/查询被挂死。
const kbEmbeddingHTTPTimeout = 60 * time.Second

// kbEmbeddingBatchSize 每次请求打包的文本数；512 维内向量下 32 条一批足够稳。
const kbEmbeddingBatchSize = 32

type kbEmbeddingConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

// Enabled 报告是否具备可用的 Embedding 配置：必须有 base_url 与 model（部分本地
// 服务免鉴权，api_key 可空）。
func (c kbEmbeddingConfig) Enabled() bool {
	return strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.Model) != ""
}

// kbEmbeddingConfig 从 settings 与环境变量解析配置；settings 优先（管理员显式配置）。
func (s *Server) kbEmbeddingConfig() kbEmbeddingConfig {
	cfg := kbEmbeddingConfig{
		BaseURL: strings.TrimSpace(os.Getenv("CTF_EMBEDDING_BASE_URL")),
		APIKey:  strings.TrimSpace(os.Getenv("CTF_EMBEDDING_API_KEY")),
		Model:   strings.TrimSpace(os.Getenv("CTF_EMBEDDING_MODEL")),
	}
	if db := s.settingsDB(); db != nil {
		if v, ok, _ := db.GetSetting("embedding_base_url"); ok && strings.TrimSpace(v) != "" {
			cfg.BaseURL = strings.TrimSpace(v)
		}
		if v, ok, _ := db.GetSetting("embedding_api_key"); ok && strings.TrimSpace(v) != "" {
			cfg.APIKey = strings.TrimSpace(v)
		}
		if v, ok, _ := db.GetSetting("embedding_model"); ok && strings.TrimSpace(v) != "" {
			cfg.Model = strings.TrimSpace(v)
		}
	}
	return cfg
}

// kbEmbeddingEndpoint 把 base_url 归一化为 .../embeddings。已以 /embeddings 结尾则原样用；
// 否则补一层 /embeddings（base_url 通常含 /v1）。
func kbEmbeddingEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/embeddings") {
		return b
	}
	return b + "/embeddings"
}

type kbEmbeddingResponse struct {
	Data []struct {
		Embedding []float64 `json:"embedding"`
		Index     int       `json:"index"`
	} `json:"data"`
	Model string `json:"model"`
}

// embedTexts 调用一次（最多 kbEmbeddingBatchSize 条）Embedding 请求。
// 返回 float32 向量、响应里的 model 名与维度。调用方负责分批。
func (s *Server) embedTexts(ctx context.Context, cfg kbEmbeddingConfig, texts []string) ([][]float32, string, int, error) {
	if !cfg.Enabled() {
		return nil, "", 0, fmt.Errorf("embedding 未配置")
	}
	if len(texts) == 0 {
		return nil, cfg.Model, 0, nil
	}
	reqBody, err := json.Marshal(map[string]any{"model": cfg.Model, "input": texts})
	if err != nil {
		return nil, "", 0, err
	}
	cctx := ctx
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, kbEmbeddingHTTPTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, kbEmbeddingEndpoint(cfg.BaseURL), bytes.NewReader(reqBody))
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	client := &http.Client{Timeout: kbEmbeddingHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, "", 0, fmt.Errorf("embedding HTTP %d: %s", resp.StatusCode, preview(string(body), 200))
	}
	var out kbEmbeddingResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", 0, fmt.Errorf("embedding 响应解析失败: %w", err)
	}
	if len(out.Data) != len(texts) {
		return nil, "", 0, fmt.Errorf("embedding 返回条数不符: got %d want %d", len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	dims := 0
	for _, d := range out.Data {
		idx := d.Index
		if idx < 0 || idx >= len(vecs) {
			// 个别服务不回 index，按出现顺序回填。
			for j := range vecs {
				if vecs[j] == nil {
					idx = j
					break
				}
			}
		}
		if idx < 0 || idx >= len(vecs) || vecs[idx] != nil {
			continue
		}
		vec := make([]float32, len(d.Embedding))
		for i, v := range d.Embedding {
			vec[i] = float32(v)
		}
		vecs[idx] = vec
		if len(vec) > dims {
			dims = len(vec)
		}
	}
	for i := range vecs {
		if vecs[i] == nil {
			return nil, "", 0, fmt.Errorf("embedding 第 %d 条缺失", i)
		}
	}
	model := out.Model
	if model == "" {
		model = cfg.Model
	}
	return vecs, model, dims, nil
}

// ---------- 管理员接口 ----------

// getKBEmbeddingStatus 报告向量化概览：总节点数、已向量化数、当前模型与配置状态。
// 只报 api_key 是否已配置（布尔），绝不回显明文。
func (s *Server) getKBEmbeddingStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.settingsDB()
	if pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	cfg := s.kbEmbeddingConfig()
	var total, embedded int
	if err := pg.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM kb_nodes`).Scan(&total); err != nil {
		writeErr(w, http.StatusInternalServerError, "统计知识节点失败: "+err.Error())
		return
	}
	if err := pg.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM kb_node_embeddings`).Scan(&embedded); err != nil {
		writeErr(w, http.StatusInternalServerError, "统计向量失败: "+err.Error())
		return
	}
	idx := s.kbVectorIndex()
	if !idx.isLoaded() && embedded > 0 && s.m != nil && s.m.pg != nil {
		_, _, _ = s.reloadKBVectorIndex(r.Context(), cfg)
	}
	resp := map[string]any{
		"total_nodes":   total,
		"embedded":      embedded,
		"index_size":    idx.size(),
		"model":         cfg.Model,
		"base_url":      cfg.BaseURL, // 非敏感，供前端表单回填
		"base_url_set":  strings.TrimSpace(cfg.BaseURL) != "",
		"api_key_set":   cfg.APIKey != "",
		"enabled":       cfg.Enabled(),
		"trigram":       s.kbTrigramAvailable(r.Context()),
	}
	writeJSON(w, http.StatusOK, resp)
}

// postKBEmbeddingSync 触发一次增量向量化并返回同步统计。
func (s *Server) postKBEmbeddingSync(w http.ResponseWriter, r *http.Request) {
	stats := s.SyncKBEmbeddings(r.Context())
	writeJSON(w, http.StatusOK, stats)
}

// putKBEmbeddingConfig 保存 Embedding 配置：base_url / model 总是写入；
// api_key 仅在非空时更新（留空保留旧值），clear_api_key=true 才清空。
// 响应复用状态接口，明文 api_key 绝不回显。
func (s *Server) putKBEmbeddingConfig(w http.ResponseWriter, r *http.Request) {
	pg := s.settingsDB()
	if pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req struct {
		BaseURL     string `json:"base_url"`
		Model       string `json:"model"`
		APIKey      string `json:"api_key"`
		ClearAPIKey bool   `json:"clear_api_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := pg.SetSetting("embedding_base_url", strings.TrimSpace(req.BaseURL)); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存 base_url 失败: "+err.Error())
		return
	}
	if err := pg.SetSetting("embedding_model", strings.TrimSpace(req.Model)); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存 model 失败: "+err.Error())
		return
	}
	switch {
	case req.ClearAPIKey:
		if err := pg.SetSetting("embedding_api_key", ""); err != nil {
			writeErr(w, http.StatusInternalServerError, "清空 api_key 失败: "+err.Error())
			return
		}
	case strings.TrimSpace(req.APIKey) != "":
		if err := pg.SetSetting("embedding_api_key", strings.TrimSpace(req.APIKey)); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存 api_key 失败: "+err.Error())
			return
		}
	}
	s.getKBEmbeddingStatus(w, r)
}

