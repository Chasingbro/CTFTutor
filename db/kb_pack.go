package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// 知识包状态（计划书 §7.2）。
const (
	KBPackExtracting = "extracting"
	KBPackReview     = "review"
	KBPackPublished  = "published"
	KBPackFailed     = "failed"
	KBPackArchived   = "archived"
)

// KBPack 是 kb_packs 的一行。
type KBPack struct {
	ID            int64           `json:"id"`
	TaskID        int64           `json:"task_id"`
	ExplorationID int64           `json:"exploration_id"`
	Version       int             `json:"version"`
	Status        string          `json:"status"`
	Title         string          `json:"title"`
	Summary       string          `json:"summary"`
	Report        json.RawMessage `json:"report"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
	Error         string          `json:"error"`
	ReviewNotes   string          `json:"review_notes"`
	ReviewedBy    *int64          `json:"reviewed_by,omitempty"`
	ReviewedAt    *time.Time      `json:"reviewed_at,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	PublishedAt   *time.Time      `json:"published_at,omitempty"`
}

// KBStep 是 kb_steps 的一行。
type KBStep struct {
	ID               int64          `json:"id"`
	PackID           int64          `json:"pack_id"`
	StepNo           int            `json:"step_no"`
	Title            string         `json:"title"`
	Observation      string         `json:"observation"`
	Hypothesis       string         `json:"hypothesis"`
	Action           string         `json:"action"`
	Result           string         `json:"result"`
	Goal             string         `json:"goal"`
	Command          string         `json:"command"`
	LogFull          string         `json:"log_full"`
	LogTruncated     bool           `json:"log_truncated"`
	LogFindings      []KBLogFinding `json:"log_findings"`
	Decision         string         `json:"decision"`
	ToolNodeID       string         `json:"tool_node_id"`
	ConceptIDs       []string       `json:"concept_ids"`
	ActivityIDs      []int64        `json:"activity_ids"`
	IsKeyStep        bool           `json:"is_key_step"`
	PredictionPrompt string         `json:"prediction_prompt"`
	PredictionAnswer string         `json:"prediction_answer"`
	Folded           bool           `json:"folded"`
}

// KBPackNode 是题目子图成员。
type KBPackNode struct {
	PackID   int64           `json:"pack_id"`
	NodeID   string          `json:"node_id"`
	Role     string          `json:"role"`
	StepNos  []int           `json:"step_nos"`
	Evidence json.RawMessage `json:"evidence"`
	Position int             `json:"position"`
}

// KBPackDetail 是审阅/阅读页需要的聚合。
type KBPackDetail struct {
	Pack      KBPack       `json:"pack"`
	Steps     []KBStep     `json:"steps"`
	Nodes     []KBNode     `json:"nodes"`
	PackNodes []KBPackNode `json:"pack_nodes"`
	Edges     []KBEdge     `json:"edges"`
}

// KBStepInput 是提取产物写入步骤的输入。
type KBStepInput struct {
	StepNo           int
	Title            string
	Observation      string
	Hypothesis       string
	Action           string
	Result           string
	Goal             string
	Command          string
	LogFull          string
	LogTruncated     bool
	LogFindings      []KBLogFinding
	Decision         string
	ToolNodeID       string
	ConceptIDs       []string
	ActivityIDs      []int64
	IsKeyStep        bool
	PredictionPrompt string
	PredictionAnswer string
	Folded           bool
}

// KBNodeInput 是提取产物写入节点的输入。
type KBNodeInput struct {
	Node     KBNode
	Role     string
	StepNos  []int
	Evidence json.RawMessage
}

// KBEdgeInput 是提取产物写入边的输入。
type KBEdgeInput struct {
	SrcID    string
	DstID    string
	Kind     string
	Evidence json.RawMessage
}

// KBPackExtraction 是一次提取的完整落库内容。
type KBPackExtraction struct {
	Title   string
	Summary string
	Report  KBPackReport
	Steps   []KBStepInput
	Nodes   []KBNodeInput
	Edges   []KBEdgeInput
}

func pgTextArray(items []string) string {
	parts := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		parts = append(parts, `"`+s+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func pgIntArray(items []int) string {
	parts := make([]string, 0, len(items))
	for _, n := range items {
		parts = append(parts, strconv.Itoa(n))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func pgInt64Array(items []int64) string {
	parts := make([]string, 0, len(items))
	for _, n := range items {
		parts = append(parts, strconv.FormatInt(n, 10))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

const kbPackCols = `id, task_id, COALESCE(exploration_id,0), version, status, title, summary,
COALESCE(model,''), COALESCE(prompt_version,''), COALESCE(error,''), COALESCE(review_notes,''),
reviewed_by, reviewed_at, created_at, updated_at, published_at, COALESCE(report,'{}'::jsonb)`

func scanKBPack(scan func(...any) error) (KBPack, error) {
	var p KBPack
	var report []byte
	err := scan(&p.ID, &p.TaskID, &p.ExplorationID, &p.Version, &p.Status, &p.Title, &p.Summary,
		&p.Model, &p.PromptVersion, &p.Error, &p.ReviewNotes, &p.ReviewedBy, &p.ReviewedAt,
		&p.CreatedAt, &p.UpdatedAt, &p.PublishedAt, &report)
	if len(report) == 0 {
		report = []byte(`{}`)
	}
	p.Report = json.RawMessage(report)
	return p, err
}

// CreateKBPack 为任务创建新版本的空 pack；同任务遗留 extracting 包标为 failed。
func (d *DB) CreateKBPack(taskID, explorationID int64, model, promptVersion string) (*KBPack, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`UPDATE kb_packs SET status='failed', error='superseded', updated_at=now()
WHERE task_id=$1 AND status='extracting'`, taskID); err != nil {
		return nil, err
	}
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0)+1 FROM kb_packs WHERE task_id=$1`, taskID).Scan(&version); err != nil {
		return nil, err
	}
	row := tx.QueryRow(`
INSERT INTO kb_packs(task_id, exploration_id, version, status, model, prompt_version)
VALUES ($1,$2,$3,'extracting',$4,$5)
RETURNING `+kbPackCols, taskID, explorationID, version, model, promptVersion)
	p, err := scanKBPack(row.Scan)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &p, nil
}

// FinishKBPackFailed 把未完成的 pack 标记为失败。
func (d *DB) FinishKBPackFailed(packID int64, msg string) error {
	_, err := d.Exec(`UPDATE kb_packs SET status='failed', error=$2, updated_at=now() WHERE id=$1`, packID, msg)
	return err
}

// MarkExtractingPacksFailed 在服务启动时清理上次进程遗留的 extracting 包。
func (d *DB) MarkExtractingPacksFailed() error {
	_, err := d.Exec(`UPDATE kb_packs SET status='failed', error='server restarted', updated_at=now()
WHERE status='extracting'`)
	return err
}

// SaveKBPackExtraction 在一个事务里写入步骤、节点、边与包成员，并把 pack 置为 review。
func (d *DB) SaveKBPackExtraction(packID int64, ex KBPackExtraction) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	report, _ := json.Marshal(ex.Report)
	if len(report) == 0 {
		report = []byte(`{}`)
	}
	if _, err := tx.Exec(`UPDATE kb_packs SET title=$2, summary=$3, report=$4, status='review', error='', updated_at=now()
WHERE id=$1 AND status='extracting'`, packID, ex.Title, ex.Summary, string(report)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_steps WHERE pack_id=$1`, packID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kb_pack_nodes WHERE pack_id=$1`, packID); err != nil {
		return err
	}
	for i, n := range ex.Nodes {
		node := normalizeKBNode(n.Node)
		res, err := tx.Exec(`
INSERT INTO kb_nodes(id, name, category, material, kind, status, aliases, teaching, source)
VALUES ($1,$2,$3,$4,$5,'draft',$6::text[],$7,'agent')
ON CONFLICT (id) DO NOTHING`,
			node.ID, node.Name, node.Category, string(node.Material), node.Kind,
			pgTextArray(node.Aliases), string(node.Teaching))
		if err != nil {
			return err
		}
		inserted, _ := res.RowsAffected()
		role := n.Role
		if role == "" {
			if inserted > 0 {
				role = "introduced"
			} else {
				role = "used"
			}
		}
		if inserted == 0 && len(node.Teaching) > 2 {
			// 旧种子节点没有 teaching 字段；只用本题提取结果补空，不覆盖人工内容。
			if _, err := tx.Exec(`
UPDATE kb_nodes SET teaching=$2, updated_at=now()
WHERE id=$1 AND (teaching IS NULL OR teaching='{}'::jsonb)`, node.ID, string(node.Teaching)); err != nil {
				return err
			}
		}
		evidence := n.Evidence
		if len(evidence) == 0 {
			evidence = json.RawMessage(`{}`)
		}
		if _, err := tx.Exec(`
INSERT INTO kb_pack_nodes(pack_id, node_id, role, step_nos, evidence, position)
VALUES ($1,$2,$3,$4::int[],$5,$6)
ON CONFLICT (pack_id, node_id) DO UPDATE SET role=EXCLUDED.role,
    step_nos=EXCLUDED.step_nos, evidence=EXCLUDED.evidence, position=EXCLUDED.position`,
			packID, node.ID, role, pgIntArray(n.StepNos), string(evidence), i); err != nil {
			return err
		}
	}
	for _, s := range ex.Steps {
		if _, err := tx.Exec(`
INSERT INTO kb_steps(pack_id, step_no, title, observation, hypothesis, action, result,
    goal, command, log_full, log_truncated, log_findings, decision,
    tool_node_id, concept_ids, activity_ids, is_key_step, prediction_prompt, prediction_answer, folded)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,NULLIF($14,''),$15::text[],$16::bigint[],$17,$18,$19,$20)`,
			packID, s.StepNo, s.Title, s.Observation, s.Hypothesis, s.Action, s.Result,
			s.Goal, s.Command, s.LogFull, s.LogTruncated, KBLogFindingsJSON(s.LogFindings), s.Decision,
			s.ToolNodeID, pgTextArray(s.ConceptIDs), pgInt64Array(s.ActivityIDs),
			s.IsKeyStep, s.PredictionPrompt, s.PredictionAnswer, s.Folded); err != nil {
			return err
		}
	}
	for _, e := range ex.Edges {
		evidence := e.Evidence
		if len(evidence) == 0 {
			evidence = json.RawMessage(`{}`)
		}
		if _, err := tx.Exec(`
INSERT INTO kb_edges(src_id, dst_id, kind, source, status, evidence)
VALUES ($1,$2,$3,'agent','draft',$4)
ON CONFLICT (src_id, dst_id, kind) DO NOTHING`,
			e.SrcID, e.DstID, e.Kind, string(evidence)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetKBPack 取 pack；不存在返回 (nil, nil)。
func (d *DB) GetKBPack(packID int64) (*KBPack, error) {
	row := d.QueryRow(`SELECT `+kbPackCols+` FROM kb_packs WHERE id=$1`, packID)
	p, err := scanKBPack(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ListKBPacksByTask 按版本倒序返回某任务的 pack。
func (d *DB) ListKBPacksByTask(taskID int64) ([]KBPack, error) {
	rows, err := d.Query(`SELECT `+kbPackCols+` FROM kb_packs WHERE task_id=$1 ORDER BY version DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBPack
	for rows.Next() {
		p, err := scanKBPack(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LatestPublishedKBPack 返回某任务最新已发布 pack；没有返回 nil。
func (d *DB) LatestPublishedKBPack(taskID int64) (*KBPack, error) {
	row := d.QueryRow(`SELECT `+kbPackCols+` FROM kb_packs
WHERE task_id=$1 AND status='published' ORDER BY version DESC LIMIT 1`, taskID)
	p, err := scanKBPack(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

const kbStepCols = `id, pack_id, step_no, title, observation, hypothesis, action, result,
goal, command, log_full, log_truncated, to_jsonb(log_findings), decision,
COALESCE(tool_node_id,''), to_jsonb(concept_ids), to_jsonb(activity_ids),
is_key_step, prediction_prompt, prediction_answer, folded`

func scanKBStep(scan func(...any) error) (KBStep, error) {
	var s KBStep
	var concepts, activities, findings []byte
	err := scan(&s.ID, &s.PackID, &s.StepNo, &s.Title, &s.Observation, &s.Hypothesis,
		&s.Action, &s.Result, &s.Goal, &s.Command, &s.LogFull, &s.LogTruncated,
		&findings, &s.Decision, &s.ToolNodeID, &concepts, &activities,
		&s.IsKeyStep, &s.PredictionPrompt, &s.PredictionAnswer, &s.Folded)
	if err != nil {
		return s, err
	}
	_ = json.Unmarshal(concepts, &s.ConceptIDs)
	_ = json.Unmarshal(activities, &s.ActivityIDs)
	s.LogFindings = ParseKBLogFindings(findings)
	if s.ConceptIDs == nil {
		s.ConceptIDs = []string{}
	}
	if s.ActivityIDs == nil {
		s.ActivityIDs = []int64{}
	}
	return s, nil
}

// ListKBSteps 返回 pack 的步骤。
func (d *DB) ListKBSteps(packID int64) ([]KBStep, error) {
	rows, err := d.Query(`SELECT `+kbStepCols+` FROM kb_steps WHERE pack_id=$1 ORDER BY step_no`, packID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBStep
	for rows.Next() {
		s, err := scanKBStep(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ListKBPackNodes 返回 pack 的节点成员。
func (d *DB) ListKBPackNodes(packID int64) ([]KBPackNode, error) {
	rows, err := d.Query(`
SELECT pack_id, node_id, role, to_jsonb(step_nos), evidence, position
FROM kb_pack_nodes WHERE pack_id=$1 ORDER BY position, node_id`, packID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBPackNode
	for rows.Next() {
		var n KBPackNode
		var steps, evidence []byte
		if err := rows.Scan(&n.PackID, &n.NodeID, &n.Role, &steps, &evidence, &n.Position); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(steps, &n.StepNos)
		if n.StepNos == nil {
			n.StepNos = []int{}
		}
		if len(evidence) == 0 {
			evidence = []byte(`{}`)
		}
		n.Evidence = json.RawMessage(evidence)
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetKBPackDetail 返回 pack + 步骤 + 节点 + 成员 + 边。
func (d *DB) GetKBPackDetail(packID int64) (*KBPackDetail, error) {
	p, err := d.GetKBPack(packID)
	if err != nil || p == nil {
		return nil, err
	}
	steps, err := d.ListKBSteps(packID)
	if err != nil {
		return nil, err
	}
	packNodes, err := d.ListKBPackNodes(packID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(packNodes))
	for _, pn := range packNodes {
		ids = append(ids, pn.NodeID)
	}
	nodes := make([]KBNode, 0, len(ids))
	for _, id := range ids {
		n, err := d.GetKBNode(id)
		if err != nil {
			return nil, err
		}
		if n != nil {
			nodes = append(nodes, *n)
		}
	}
	edges, err := d.ListKBEdgesForNodes(ids)
	if err != nil {
		return nil, err
	}
	return &KBPackDetail{Pack: *p, Steps: steps, Nodes: nodes, PackNodes: packNodes, Edges: edges}, nil
}

// ReviewKBPack 处理发布/驳回。action 取 publish / reject。
func (d *DB) ReviewKBPack(packID int64, action, notes string, reviewerID int64) error {
	if action != "publish" && action != "reject" {
		return errors.New("action 只能是 publish 或 reject")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	status := KBPackPublished
	if action == "reject" {
		status = KBPackArchived
	}
	res, err := tx.Exec(`
UPDATE kb_packs SET status=$2, review_notes=$3, reviewed_by=NULLIF($4,0),
    reviewed_at=now(), updated_at=now(),
    published_at=CASE WHEN $2='published' THEN now() ELSE published_at END
WHERE id=$1 AND status IN ('review','draft','extracting')`, packID, status, notes, reviewerID)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return errors.New("pack 不存在或当前状态不可审阅")
	}
	if action == "publish" {
		if _, err := tx.Exec(`
UPDATE kb_nodes SET status='published', updated_at=now()
WHERE status='draft' AND id IN (
    SELECT node_id FROM kb_pack_nodes WHERE pack_id=$1 AND role='introduced')`, packID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
UPDATE kb_edges SET status='published'
WHERE status='draft' AND src_id IN (SELECT node_id FROM kb_pack_nodes WHERE pack_id=$1)
  AND dst_id IN (SELECT node_id FROM kb_pack_nodes WHERE pack_id=$1)`, packID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// 空 title/summary 表示本次不改（与 challenge-card 的合并语义一致）。
// UpdateKBPackContent 保存审阅页对摘要与步骤的编辑（只允许 review 状态）。
func (d *DB) UpdateKBPackContent(packID int64, title, summary string, steps []KBStepInput) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.Exec(`UPDATE kb_packs
SET title=COALESCE(NULLIF($2,''), title),
    summary=COALESCE(NULLIF($3,''), summary),
    updated_at=now()
WHERE id=$1 AND status IN ('review','draft')`, packID, title, summary)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return errors.New("pack 不存在或当前状态不可编辑")
	}
	if steps != nil {
		if _, err := tx.Exec(`DELETE FROM kb_steps WHERE pack_id=$1`, packID); err != nil {
			return err
		}
		for _, s := range steps {
			if _, err := tx.Exec(`
INSERT INTO kb_steps(pack_id, step_no, title, observation, hypothesis, action, result,
    goal, command, log_full, log_truncated, log_findings, decision,
    tool_node_id, concept_ids, activity_ids, is_key_step, prediction_prompt, prediction_answer, folded)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,NULLIF($14,''),$15::text[],$16::bigint[],$17,$18,$19,$20)`,
				packID, s.StepNo, s.Title, s.Observation, s.Hypothesis, s.Action, s.Result,
				s.Goal, s.Command, s.LogFull, s.LogTruncated, KBLogFindingsJSON(s.LogFindings), s.Decision,
				s.ToolNodeID, pgTextArray(s.ConceptIDs), pgInt64Array(s.ActivityIDs),
				s.IsKeyStep, s.PredictionPrompt, s.PredictionAnswer, s.Folded); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// KBPackContentPatch 是审阅页的原子编辑载荷；nil 字段表示“本次不改”。
type KBPackContentPatch struct {
	Title             *string
	Summary           *string
	Report            *json.RawMessage
	Steps             []KBStepInput
	ExpectedUpdatedAt *time.Time
}

// ErrKBPackConflict 表示乐观并发检查失败或知识包不在可编辑状态。
var ErrKBPackConflict = errors.New("知识包已被修改或当前状态不可编辑")

// UpdateKBPackContentV2 原子保存标题/摘要/报告/步骤；ExpectedUpdatedAt 非空时
// 做乐观并发检查。返回新的 updated_at。
func (d *DB) UpdateKBPackContentV2(packID int64, p KBPackContentPatch) (time.Time, error) {
	var updatedAt time.Time
	tx, err := d.Begin()
	if err != nil {
		return updatedAt, err
	}
	defer tx.Rollback() //nolint:errcheck
	var title, summary, report any
	if p.Title != nil {
		title = *p.Title
	}
	if p.Summary != nil {
		summary = *p.Summary
	}
	if p.Report != nil {
		report = string(*p.Report)
	}
	err = tx.QueryRow(`UPDATE kb_packs
SET title = COALESCE($2, title),
    summary = COALESCE($3, summary),
    report = COALESCE($4::jsonb, report),
    updated_at = now()
WHERE id=$1 AND status IN ('review','draft')
  AND ($5::timestamptz IS NULL OR updated_at = $5)
RETURNING updated_at`, packID, title, summary, report, p.ExpectedUpdatedAt).Scan(&updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return updatedAt, ErrKBPackConflict
	}
	if err != nil {
		return updatedAt, err
	}
	if p.Steps != nil {
		if _, err := tx.Exec(`DELETE FROM kb_steps WHERE pack_id=$1`, packID); err != nil {
			return updatedAt, err
		}
		for _, s := range p.Steps {
			if _, err := tx.Exec(`
INSERT INTO kb_steps(pack_id, step_no, title, observation, hypothesis, action, result,
    goal, command, log_full, log_truncated, log_findings, decision,
    tool_node_id, concept_ids, activity_ids, is_key_step, prediction_prompt, prediction_answer, folded)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,NULLIF($14,''),$15::text[],$16::bigint[],$17,$18,$19,$20)`,
				packID, s.StepNo, s.Title, s.Observation, s.Hypothesis, s.Action, s.Result,
				s.Goal, s.Command, s.LogFull, s.LogTruncated, KBLogFindingsJSON(s.LogFindings), s.Decision,
				s.ToolNodeID, pgTextArray(s.ConceptIDs), pgInt64Array(s.ActivityIDs),
				s.IsKeyStep, s.PredictionPrompt, s.PredictionAnswer, s.Folded); err != nil {
				return updatedAt, err
			}
		}
	}
	return updatedAt, tx.Commit()
}

// UpdateDraftKBNode 只允许改 draft 节点，避免一题影响全局已发布内容。
func (d *DB) UpdateDraftKBNode(nodeID, name string, aliases []string, teaching json.RawMessage) error {
	res, err := d.Exec(`
UPDATE kb_nodes SET name=$2, aliases=$3::text[], teaching=$4, updated_at=now()
WHERE id=$1 AND status='draft'`, nodeID, name, pgTextArray(aliases), string(teaching))
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return errors.New("节点不存在或不是 draft 状态")
	}
	return nil
}

// KBNodeExample 是节点详情页展示的一条本题用例。
type KBNodeExample struct {
	PackID      int64   `json:"pack_id"`
	TaskID      int64   `json:"task_id"`
	PackTitle   string  `json:"pack_title"`
	TaskName    string  `json:"task_name"`
	StepNo      int     `json:"step_no"`
	StepTitle   string  `json:"step_title"`
	ActivityIDs []int64 `json:"activity_ids"`
}

// ListKBNodeExamples 返回引用该节点的已发布步骤。
func (d *DB) ListKBNodeExamples(nodeID string, limit int) ([]KBNodeExample, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := d.Query(`
SELECT p.id, p.task_id, p.title, COALESCE(t.name,''), s.step_no, s.title, to_jsonb(s.activity_ids)
FROM kb_pack_nodes pn
JOIN kb_packs p ON p.id=pn.pack_id AND p.status='published'
JOIN kb_steps s ON s.pack_id=p.id AND s.step_no = ANY(pn.step_nos)
LEFT JOIN tasks t ON t.id=p.task_id
WHERE pn.node_id=$1
ORDER BY p.published_at DESC NULLS LAST, p.id DESC, s.step_no
LIMIT $2`, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBNodeExample
	for rows.Next() {
		var e KBNodeExample
		var acts []byte
		if err := rows.Scan(&e.PackID, &e.TaskID, &e.PackTitle, &e.TaskName, &e.StepNo, &e.StepTitle, &acts); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(acts, &e.ActivityIDs)
		if e.ActivityIDs == nil {
			e.ActivityIDs = []int64{}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListPublishedPacks 返回全部已发布 pack（导出用）。
func (d *DB) ListPublishedPacks() ([]KBPack, error) {
	rows, err := d.Query(`SELECT ` + kbPackCols + ` FROM kb_packs WHERE status='published' ORDER BY task_id, version DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBPack
	for rows.Next() {
		p, err := scanKBPack(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
