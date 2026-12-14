package server

// 知识库混合语义检索引擎（K2-2）。
//
// 两路召回 + RRF 融合：
//   - 路 1（语义向量）：内存中维护 L2 归一化 []float32 向量缓存，纯 Go 余弦点积
//     取 Top-30（相似度阈值 >= 0.38）。向量由 SyncKBEmbeddings 按 content_hash
//     增量构建，落库为 kb_node_embeddings(vec REAL[])。
//   - 路 2（关键词/pg_trgm）：现有加权词面打分 + pg_trgm similarity，取 Top-30。
//
// 两路按 RRF(k=60) 融合后乘以 kind 权重（playbook 2.0 / antipattern 1.6 /
// technique 1.5 / tool 1.2 / concept 1.0 / heuristic 0.6），同时保留分类/场景白名单
// 强过滤。未配置 Embedding 或无向量时自动降级为纯关键词加权排序，绝不报错阻塞解题。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	kbSemanticTopN   = 30
	kbSemanticMinCos = 0.38
	kbKeywordTopN    = 30
	kbRRFK           = 60.0
	kbEmbedTextMax   = 1200 // 单节点送入 Embedding 的文本上限（rune）
	kbStepFieldMax   = 500  // 联表 kb_steps 单字段截断上限（rune）
	kbStepsPerNode   = 6
)

// kbKindWeight 为不同 kind 的节点赋排序权重，压住一句碎语式 heuristic。
func kbKindWeight(kind string) float64 {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "playbook":
		return 2.0
	case "antipattern":
		return 1.6
	case "technique":
		return 1.5
	case "tool":
		return 1.2
	case "concept":
		return 1.0
	case "heuristic":
		return 0.6
	default:
		return 1.0
	}
}

// kbNormalize 返回 L2 归一化后的新向量；零向量原样返回。
func kbNormalize(vec []float32) []float32 {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	if sum == 0 {
		return vec
	}
	inv := float32(1 / math.Sqrt(sum))
	out := make([]float32, len(vec))
	for i, v := range vec {
		out[i] = v * inv
	}
	return out
}

func kbContentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func formatFloatArray(vec []float32) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'g', -1, 32))
	}
	b.WriteByte('}')
	return b.String()
}

func parseFloatArray(raw string) []float32 {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var f []float64
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return nil
	}
	out := make([]float32, len(f))
	for i, v := range f {
		out[i] = float32(v)
	}
	return out
}

// KBVectorIndex 在内存中缓存 L2 归一化向量，支持替换与余弦检索。
type KBVectorIndex struct {
	mu      sync.RWMutex
	loaded  bool
	model   string
	dims    int
	entries map[string][]float32
}

func newKBVectorIndex() *KBVectorIndex {
	return &KBVectorIndex{entries: map[string][]float32{}}
}

func (idx *KBVectorIndex) replace(model string, dims int, entries map[string][]float32) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.loaded = true
	idx.model = model
	idx.dims = dims
	idx.entries = entries
}

func (idx *KBVectorIndex) isLoaded() bool {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.loaded
}

// topCosine 返回与 query（需 L2 归一化）余弦相似度 >= kbSemanticMinCos 的 Top-N 节点。
// 维度不一致的向量（不同模型残留）直接跳过。
func (idx *KBVectorIndex) topCosine(query []float32, topN int) []kbSemHit {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if len(query) == 0 || idx.dims != len(query) {
		return nil
	}
	hits := make([]kbSemHit, 0, len(idx.entries))
	for id, vec := range idx.entries {
		if len(vec) != len(query) {
			continue
		}
		var dot float32
		for i, v := range query {
			dot += v * vec[i]
		}
		if float64(dot) >= kbSemanticMinCos {
			hits = append(hits, kbSemHit{nodeID: id, score: float64(dot)})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].nodeID < hits[j].nodeID
	})
	if topN > 0 && len(hits) > topN {
		hits = hits[:topN]
	}
	return hits
}

func (idx *KBVectorIndex) size() int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.entries)
}

type kbSemHit struct {
	nodeID string
	score  float64
}

// kbVectorIndex 懒初始化进程内向量索引。
func (s *Server) kbVectorIndex() *KBVectorIndex {
	s.kbVecMu.Lock()
	defer s.kbVecMu.Unlock()
	if s.kbVecIdx == nil {
		s.kbVecIdx = newKBVectorIndex()
	}
	return s.kbVecIdx
}

// ---------- 同步 ----------

// KBEmbeddingSyncStats 是一次增量同步的统计结果。
type KBEmbeddingSyncStats struct {
	Enabled       bool   `json:"enabled"`
	Total         int    `json:"total"`
	Embedded      int    `json:"embedded"`
	NewlyEmbedded int    `json:"newly_embedded"`
	Skipped       int    `json:"skipped"`
	Failed        int    `json:"failed"`
	Model         string `json:"model"`
	Dims          int    `json:"dims"`
	Error         string `json:"error,omitempty"`
}

// SyncKBEmbeddings 按 content_hash 增量向量化 kb_nodes 并重建内存索引。
// 未配置 Embedding 时只重建索引并回报状态，不报错。
func (s *Server) SyncKBEmbeddings(ctx context.Context) KBEmbeddingSyncStats {
	stats := KBEmbeddingSyncStats{}
	cfg := s.kbEmbeddingConfig()
	stats.Enabled = cfg.Enabled()
	stats.Model = cfg.Model
	if s.m == nil || s.m.pg == nil {
		stats.Error = "数据库不可用"
		return stats
	}

	type nodeRow struct {
		id, name, category, aliases, playbook, material string
	}
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT id, COALESCE(name,''), COALESCE(category,''),
       COALESCE(array_to_json(aliases)::text,'[]'),
       COALESCE(playbook::text,'{}'), COALESCE(material::text,'[]')
FROM kb_nodes`)
	if err != nil {
		stats.Error = "读取知识节点失败: " + err.Error()
		return stats
	}
	var nodes []nodeRow
	for rows.Next() {
		var n nodeRow
		if rows.Scan(&n.id, &n.name, &n.category, &n.aliases, &n.playbook, &n.material) == nil {
			nodes = append(nodes, n)
		}
	}
	rows.Close()
	stats.Total = len(nodes)

	existing := map[string]struct{ model, hash string }{}
	if er, err := s.m.pg.QueryContext(ctx, `SELECT node_id, COALESCE(model,''), COALESCE(content_hash,'') FROM kb_node_embeddings`); err == nil {
		for er.Next() {
			var id, model, hash string
			if er.Scan(&id, &model, &hash) == nil {
				existing[id] = struct{ model, hash string }{model, hash}
			}
		}
		er.Close()
	}

	// 计算增量待向量化集合（内容摘要变化或模型切换的节点）。
	type pendingNode struct {
		id, text, hash string
	}
	var pending []pendingNode
	for _, n := range nodes {
		text := kbEmbeddingText(n.name, n.category, n.aliases, n.playbook, n.material)
		hash := kbContentHash(text)
		if ex, ok := existing[n.id]; ok && ex.model == cfg.Model && ex.hash == hash {
			stats.Skipped++
			continue
		}
		pending = append(pending, pendingNode{id: n.id, text: text, hash: hash})
	}

	if cfg.Enabled() {
		for start := 0; start < len(pending); start += kbEmbeddingBatchSize {
			end := start + kbEmbeddingBatchSize
			if end > len(pending) {
				end = len(pending)
			}
			batch := pending[start:end]
			texts := make([]string, len(batch))
			for i, p := range batch {
				texts[i] = p.text
			}
			vecs, model, dims, berr := s.embedTexts(ctx, cfg, texts)
			if berr != nil {
				stats.Failed += len(batch)
				if stats.Error == "" {
					stats.Error = berr.Error()
				}
				continue
			}
			if strings.TrimSpace(model) == "" {
				model = cfg.Model
			}
			for i, p := range batch {
				if err := s.upsertKBEmbedding(ctx, p.id, model, dims, kbNormalize(vecs[i]), p.hash); err != nil {
					stats.Failed++
					if stats.Error == "" {
						stats.Error = err.Error()
					}
					continue
				}
				stats.NewlyEmbedded++
			}
		}
	} else if len(pending) > 0 {
		stats.Error = "未配置 Embedding（base_url/model 为空）"
	}

	embedded, dims, ierr := s.reloadKBVectorIndex(ctx, cfg)
	stats.Embedded = embedded
	stats.Dims = dims
	if ierr != nil && stats.Error == "" {
		stats.Error = ierr.Error()
	}
	return stats
}

// reloadKBVectorIndex 从 kb_node_embeddings 重建内存索引；仅装入当前模型的行，
// embedded 返回库中已向量化行总数（跨模型计数，供状态展示）。
func (s *Server) reloadKBVectorIndex(ctx context.Context, cfg kbEmbeddingConfig) (embedded, dims int, err error) {
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT node_id, COALESCE(model,''), COALESCE(array_to_json(vec)::text,'[]')
FROM kb_node_embeddings`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	entries := map[string][]float32{}
	usableDims := 0
	for rows.Next() {
		var id, model, raw string
		if rows.Scan(&id, &model, &raw) != nil {
			continue
		}
		embedded++
		if cfg.Enabled() && model != cfg.Model {
			continue
		}
		vec := parseFloatArray(raw)
		if len(vec) == 0 {
			continue
		}
		vec = kbNormalize(vec)
		entries[id] = vec
		if len(vec) > usableDims {
			usableDims = len(vec)
		}
	}
	if err := rows.Err(); err != nil {
		return embedded, usableDims, err
	}
	s.kbVectorIndex().replace(cfg.Model, usableDims, entries)
	return embedded, usableDims, nil
}

func (s *Server) upsertKBEmbedding(ctx context.Context, nodeID, model string, dims int, vec []float32, hash string) error {
	_, err := s.m.pg.ExecContext(ctx, `
INSERT INTO kb_node_embeddings(node_id, model, dims, vec, content_hash, updated_at)
VALUES ($1,$2,$3,$4::real[],$5, now())
ON CONFLICT (node_id) DO UPDATE SET
    model=EXCLUDED.model, dims=EXCLUDED.dims, vec=EXCLUDED.vec,
    content_hash=EXCLUDED.content_hash, updated_at=now()`,
		nodeID, model, dims, formatFloatArray(vec), hash)
	return err
}

// kbEmbeddingText 组装送向 Embedding 的节点文本：名称 + 别名 + 分类 + playbook 结构化
// 字段 + 材料正文摘要，最终按 rune 截断防超长。
func kbEmbeddingText(name, category, aliasesJSON, playbookJSON, materialJSON string) string {
	var parts []string
	if strings.TrimSpace(name) != "" {
		parts = append(parts, name)
	}
	var aliases []string
	if json.Unmarshal([]byte(aliasesJSON), &aliases) == nil && len(aliases) > 0 {
		parts = append(parts, strings.Join(aliases, " "))
	}
	if c := strings.TrimSpace(category); c != "" {
		parts = append(parts, c)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(playbookJSON), &pb) == nil {
		for _, k := range []string{"scenario", "verify_cmd", "expected_signal"} {
			if v, ok := pb[k].(string); ok && strings.TrimSpace(v) != "" {
				parts = append(parts, v)
			}
		}
		for _, k := range []string{"fingerprints", "preconditions", "pitfalls"} {
			if arr, ok := pb[k].([]any); ok {
				for _, x := range arr {
					if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
						parts = append(parts, s)
					}
				}
			}
		}
	}
	var mats []struct {
		Ref  string `json:"ref"`
		Note string `json:"note"`
	}
	if json.Unmarshal([]byte(materialJSON), &mats) == nil {
		for _, m := range mats {
			if strings.TrimSpace(m.Ref) != "" {
				parts = append(parts, m.Ref)
			}
			if strings.TrimSpace(m.Note) != "" {
				parts = append(parts, m.Note)
			}
		}
	}
	text := strings.Join(parts, " ")
	return preview(text, kbEmbedTextMax)
}

// ---------- 混合检索 ----------

// KBNodeStep 是联表带出的解题步骤（有界截断）。
type KBNodeStep struct {
	Title       string `json:"title"`
	Command     string `json:"command"`
	Observation string `json:"observation"`
}

// KBNodeResult 是一次混合检索命中的知识节点及其结构化附录。
type KBNodeResult struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Category string          `json:"category"`
	Kind     string          `json:"kind"`
	Aliases  []string        `json:"aliases,omitempty"`
	Playbook json.RawMessage `json:"playbook,omitempty"`
	Steps    []KBNodeStep    `json:"steps,omitempty"`
	Score    float64         `json:"score"`
}

type kbScoredID struct {
	id    string
	score float64
}

type kbNodeDetail struct {
	ID       string
	Name     string
	Category string
	Kind     string
	Aliases  []string
	Playbook json.RawMessage
}

// HybridSearchKBNodes 执行语义 + 关键词/pg_trgm 双路召回并按 RRF×kind 权重融合。
// category/scenario 触发的分类白名单在融合前后强制过滤。无 Embedding 时只用关键词路。
func (s *Server) HybridSearchKBNodes(ctx context.Context, query, category, scenario string, limit int) []KBNodeResult {
	q := strings.TrimSpace(query)
	if q == "" || limit <= 0 || s.m == nil || s.m.pg == nil {
		return nil
	}
	effCat := inferKBCategory(category, scenario, q)
	allowedCats := kbAllowedCategories(effCat)

	// 路 1：语义向量 Top-N（仅在配置了 Embedding 且索引就绪时；进程冷启动首次查询自动从库懒加载）。
	var semOrder []string
	if cfg := s.kbEmbeddingConfig(); cfg.Enabled() {
		idx := s.kbVectorIndex()
		if !idx.isLoaded() {
			_, _, _ = s.reloadKBVectorIndex(ctx, cfg)
		}
		if idx.size() > 0 {
			if qvec, ok := s.kbEmbedQuery(ctx, cfg, q); ok {
				for _, h := range idx.topCosine(qvec, kbSemanticTopN) {
					semOrder = append(semOrder, h.nodeID)
				}
			}
		}
	}

	// 路 2：关键词 + pg_trgm Top-N。
	var kwOrder []string
	if cands, err := s.kbKeywordCandidates(ctx, q, allowedCats, kbKeywordTopN); err == nil {
		for _, c := range cands {
			kwOrder = append(kwOrder, c.id)
		}
	}
	if len(semOrder) == 0 && len(kwOrder) == 0 {
		return nil
	}

	// 取并集节点详情。
	idSet := map[string]bool{}
	for _, id := range semOrder {
		idSet[id] = true
	}
	for _, id := range kwOrder {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	details, err := s.kbNodeDetails(ctx, ids)
	if err != nil {
		return nil
	}
	allow := func(id string) bool {
		d, ok := details[id]
		if !ok {
			return false
		}
		if len(allowedCats) == 0 {
			return true
		}
		cat := strings.ToLower(strings.TrimSpace(d.Category))
		for _, a := range allowedCats {
			if cat == a {
				return true
			}
		}
		return false
	}

	// RRF 融合：每路名次贡献 1/(k+rank)，再乘节点 kind 权重。
	fused := map[string]float64{}
	for rank, id := range semOrder {
		if !allow(id) {
			continue
		}
		fused[id] += 1.0 / (kbRRFK + float64(rank+1))
	}
	for rank, id := range kwOrder {
		if !allow(id) {
			continue
		}
		fused[id] += 1.0 / (kbRRFK + float64(rank+1))
	}
	type ranked struct {
		id    string
		score float64
	}
	list := make([]ranked, 0, len(fused))
	for id, sc := range fused {
		list = append(list, ranked{id: id, score: sc * kbKindWeight(details[id].Kind)})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].id < list[j].id
	})
	if len(list) > limit {
		list = list[:limit]
	}

	finalIDs := make([]string, len(list))
	for i, r := range list {
		finalIDs[i] = r.id
	}
	steps := s.kbNodeStepsBatch(ctx, finalIDs, kbStepsPerNode)

	out := make([]KBNodeResult, 0, len(list))
	for _, r := range list {
		d := details[r.id]
		out = append(out, KBNodeResult{
			ID: d.ID, Name: d.Name, Category: d.Category, Kind: d.Kind,
			Aliases: d.Aliases, Playbook: d.Playbook, Steps: steps[d.ID],
			Score: r.score,
		})
	}
	return out
}

// kbEmbedQuery 把查询文本向量化并归一化；失败返回 ok=false（触发降级）。
func (s *Server) kbEmbedQuery(ctx context.Context, cfg kbEmbeddingConfig, q string) ([]float32, bool) {
	vecs, _, _, err := s.embedTexts(ctx, cfg, []string{q})
	if err != nil || len(vecs) == 0 || len(vecs[0]) == 0 {
		return nil, false
	}
	return kbNormalize(vecs[0]), true
}

// kbTrigramAvailable 检测 pg_trgm 扩展是否已安装；未安装则不拼 similarity() 表达式。
func (s *Server) kbTrigramAvailable(ctx context.Context) bool {
	var n int
	if err := s.m.pg.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_extension WHERE extname='pg_trgm'`).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// kbKeywordCandidates 返回按加权词面（+ pg_trgm）打分的节点，阈值 >= 3，降序。
func (s *Server) kbKeywordCandidates(ctx context.Context, q string, allowedCats []string, limit int) ([]kbScoredID, error) {
	args := make([]any, 0, 6)
	add := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	full := add("%" + q + "%")
	specs := add(kbSpecificPatterns(q))
	trgm := "0::float8"
	if s.kbTrigramAvailable(ctx) {
		raw := add(q)
		trgm = fmt.Sprintf("(CASE WHEN similarity(name, %s) > 0.1 THEN similarity(name, %s) * 5 ELSE 0 END)", raw, raw)
	}
	catSQL := ""
	if len(allowedCats) > 0 {
		cs := add(allowedCats)
		catSQL = fmt.Sprintf(" AND LOWER(COALESCE(category,'')) = ANY(%s::text[])", cs)
	}
	lim := add(limit)

	sql := fmt.Sprintf(`
WITH scored AS (
	SELECT id, name,
		(CASE WHEN name ILIKE %s THEN 6 ELSE 0 END)
		+ COALESCE((SELECT COUNT(*)::int * 3 FROM unnest(%s::text[]) pat WHERE name ILIKE pat), 0)
		+ COALESCE((SELECT COUNT(*)::int * 2 FROM unnest(%s::text[]) pat WHERE EXISTS (SELECT 1 FROM unnest(aliases) al WHERE al ILIKE pat)), 0)
		+ %s AS score
	FROM kb_nodes
	WHERE 1=1%s
)
SELECT id, score FROM scored
WHERE score >= 3
ORDER BY score DESC, char_length(name) ASC, name ASC
LIMIT %s`, full, specs, specs, trgm, catSQL, lim)

	rows, err := s.m.pg.QueryContext(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbScoredID
	for rows.Next() {
		var id string
		var score float64
		if rows.Scan(&id, &score) == nil {
			out = append(out, kbScoredID{id: id, score: score})
		}
	}
	return out, rows.Err()
}

// kbNodeDetails 批量取节点详情（含 playbook），供融合与结果组装使用。
func (s *Server) kbNodeDetails(ctx context.Context, ids []string) (map[string]kbNodeDetail, error) {
	out := map[string]kbNodeDetail{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT id, COALESCE(name,''), COALESCE(category,''), COALESCE(kind,'concept'),
       COALESCE(array_to_json(aliases)::text,'[]'), COALESCE(playbook::text,'{}')
FROM kb_nodes WHERE id = ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d kbNodeDetail
		var aliases, playbook string
		if rows.Scan(&d.ID, &d.Name, &d.Category, &d.Kind, &aliases, &playbook) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(aliases), &d.Aliases)
		if d.Aliases == nil {
			d.Aliases = []string{}
		}
		d.Playbook = json.RawMessage(playbook)
		out[d.ID] = d
	}
	return out, rows.Err()
}

// kbNodeStepsBatch 批量联表 kb_pack_nodes → kb_steps，按节点聚合前 perNode 步，
// 单字段截断到 kbStepFieldMax rune 防膨胀。
func (s *Server) kbNodeStepsBatch(ctx context.Context, nodeIDs []string, perNode int) map[string][]KBNodeStep {
	out := map[string][]KBNodeStep{}
	if len(nodeIDs) == 0 {
		return out
	}
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT pn.node_id, COALESCE(s.title,''), COALESCE(s.command,''), COALESCE(s.observation,'')
FROM kb_pack_nodes pn
JOIN kb_steps s ON s.pack_id = pn.pack_id
WHERE pn.node_id = ANY($1::text[])
ORDER BY pn.node_id, s.step_no`, nodeIDs)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var nid, title, cmd, obs string
		if rows.Scan(&nid, &title, &cmd, &obs) != nil {
			continue
		}
		if len(out[nid]) >= perNode {
			continue
		}
		out[nid] = append(out[nid], KBNodeStep{
			Title:       preview(title, kbStepFieldMax),
			Command:     preview(cmd, kbStepFieldMax),
			Observation: preview(obs, kbStepFieldMax),
		})
	}
	return out
}

// formatKBNodeDetail 把一个混合检索命中拼成可读详情：分类/别名 + playbook 结构化
// 字段（指纹/验证/期望信号/避坑）+ 关联解题步骤。字段有界截断，交由调用方再做整体截断。
func formatKBNodeDetail(r KBNodeResult) string {
	var b strings.Builder
	meta := strings.TrimSpace(r.Category + " " + strings.Join(r.Aliases, " "))
	b.WriteString(meta)
	if len(r.Playbook) > 0 {
		var pb struct {
			Scenario       string   `json:"scenario"`
			Fingerprints   []string `json:"fingerprints"`
			VerifyCmd      string   `json:"verify_cmd"`
			ExploitSteps   []string `json:"exploit_steps"`
			ExpectedSignal string   `json:"expected_signal"`
			Pitfalls       []string `json:"pitfalls"`
		}
		if json.Unmarshal(r.Playbook, &pb) == nil {
			if pb.Scenario != "" {
				b.WriteString(" | scenario=" + pb.Scenario)
			}
			if len(pb.Fingerprints) > 0 {
				b.WriteString(" | 指纹: " + strings.Join(pb.Fingerprints, ", "))
			}
			if pb.VerifyCmd != "" {
				b.WriteString(" | 验证: " + pb.VerifyCmd)
			}
			if len(pb.ExploitSteps) > 0 {
				b.WriteString(" | 步骤: " + strings.Join(pb.ExploitSteps, " -> "))
			}
			if pb.ExpectedSignal != "" {
				b.WriteString(" | 期望信号: " + pb.ExpectedSignal)
			}
			if len(pb.Pitfalls) > 0 {
				b.WriteString(" | 避坑: " + strings.Join(pb.Pitfalls, "; "))
			}
		}
	}
	for i, st := range r.Steps {
		fmt.Fprintf(&b, "\n%d. %s", i+1, st.Title)
		if st.Command != "" {
			b.WriteString(" | 命令: " + st.Command)
		}
		if st.Observation != "" {
			b.WriteString(" | 观测: " + st.Observation)
		}
	}
	return b.String()
}
