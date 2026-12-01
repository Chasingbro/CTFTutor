package db

// 侧边栏填表副驾 P2 账本：会话、消息、run、事件、来源、提案与图片。
//
// 归属与生命周期约定（与 server/sidebar_assistant_api.go 一起构成硬边界）：
//   - 所有查询/写入/删除都绑定 owner_id；跨 owner 与不存在统一返回 sql.ErrNoRows，
//     HTTP 层据此统一 404，不泄漏他人资源是否存在。
//   - 同会话 clientMessageId 幂等：重复提交返回原消息与原 run，不重复触发 provider。
//   - 同会话最多一个 queued/running run；并发第二轮返回 ErrSidebarRunConflict。
//   - run 终态（completed/failed/cancelled）不可复活：FinishSidebarRun 只从
//     queued/running 迁移，取消标记优先把终态收敛为 cancelled。
//   - 事件 seq 按 run 单调递增，支持 after=seq 有序回放。

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrSidebarRunConflict             = errors.New("sidebar: conversation already has an active run")
	ErrSidebarRunTerminal             = errors.New("sidebar: run already finished")
	ErrSidebarProposalNotPending      = errors.New("sidebar: proposal is not pending")
	ErrSidebarProposalRunNotCompleted = errors.New("sidebar: proposal run is not completed")
)

// Sidebar run 状态是冻结合同；后续阶段不得改名。
const (
	SidebarRunQueued    = "queued"
	SidebarRunRunning   = "running"
	SidebarRunCompleted = "completed"
	SidebarRunFailed    = "failed"
	SidebarRunCancelled = "cancelled"
)

type SidebarConversation struct {
	ID        string    `json:"id"`
	OwnerID   int64     `json:"owner_id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SidebarMessage struct {
	ID              int64     `json:"id"`
	ConversationID  string    `json:"conversationId"`
	OwnerID         int64     `json:"owner_id"`
	ClientMessageID string    `json:"clientMessageId"`
	Role            string    `json:"role"`
	Content         string    `json:"content"`
	ImageIDs        []string  `json:"imageIds"`
	RunID           string    `json:"runId,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type SidebarRun struct {
	ID              string          `json:"id"`
	ConversationID  string          `json:"conversationId"`
	OwnerID         int64           `json:"owner_id"`
	MessageID       int64           `json:"messageId"`
	Status          string          `json:"status"`
	Target          json.RawMessage `json:"target"`
	BaseRevision    string          `json:"baseRevision"`
	Request         json.RawMessage `json:"request"`
	Result          json.RawMessage `json:"result"`
	Error           string          `json:"error,omitempty"`
	CancelRequested bool            `json:"cancelRequested"`
	CreatedAt       time.Time       `json:"created_at"`
	StartedAt       *time.Time      `json:"started_at,omitempty"`
	FinishedAt      *time.Time      `json:"finished_at,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type SidebarEvent struct {
	EventID   string          `json:"eventId"`
	Seq       int64           `json:"seq"`
	RunID     string          `json:"runId"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

type SidebarSource struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversationId"`
	OwnerID        int64     `json:"owner_id"`
	RunID          string    `json:"runId,omitempty"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title"`
	URL            string    `json:"url"`
	Excerpt        string    `json:"excerpt"`
	Location       string    `json:"location"`
	CreatedAt      time.Time `json:"created_at"`
}

type SidebarProposal struct {
	ID             string          `json:"id"`
	RunID          string          `json:"runId"`
	ConversationID string          `json:"conversationId"`
	OwnerID        int64           `json:"owner_id"`
	Target         json.RawMessage `json:"target"`
	BaseRevision   string          `json:"baseRevision"`
	Fields         json.RawMessage `json:"fields"`
	Status         string          `json:"status"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type SidebarImage struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversationId"`
	OwnerID        int64     `json:"owner_id"`
	Mime           string    `json:"mime"`
	SizeBytes      int64     `json:"size_bytes"`
	Width          int       `json:"width"`
	Height         int       `json:"height"`
	StoredPath     string    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

// SidebarTurnRequest 是一次用户消息提交的冻结请求快照。target 与字段原值由服务端
// 决定；请求体里的模型建议不进入本结构。
type SidebarTurnRequest struct {
	ClientMessageID string
	Target          json.RawMessage
	BaseRevision    string
	Fields          json.RawMessage
	Context         json.RawMessage
	Text            string
	ImageIDs        []string
	LLMProfileID    int64
}

type sidebarRunRequestPayload struct {
	Fields       json.RawMessage `json:"fields"`
	Context      json.RawMessage `json:"context"`
	Text         string          `json:"text"`
	ImageIDs     []string        `json:"imageIds"`
	LLMProfileID int64           `json:"llmProfileId"`
}

// NewSidebarID 生成 16 字节随机 hex 主键；客户端无法指定路径或主键。
func NewSidebarID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const (
	sidebarConversationColumns = `id,owner_id,title,created_at,updated_at`
	sidebarMessageColumns      = `id,conversation_id,owner_id,client_message_id,role,content,image_ids,run_id,created_at`
	sidebarRunColumns          = `id,conversation_id,owner_id,message_id,status,target,base_revision,request,result,error,cancel_requested,created_at,started_at,finished_at,updated_at`
	sidebarEventColumns        = `event_id,run_id,seq,type,payload,created_at`
	sidebarSourceColumns       = `id,conversation_id,owner_id,COALESCE(run_id,''),kind,title,url,excerpt,location,created_at`
	sidebarProposalColumns     = `id,run_id,conversation_id,owner_id,target,base_revision,fields,status,created_at,updated_at`
	sidebarImageColumns        = `id,conversation_id,owner_id,mime,size_bytes,width,height,stored_path,created_at`
)

type sidebarScanner interface{ Scan(...any) error }

func scanSidebarConversation(sc sidebarScanner) (SidebarConversation, error) {
	var c SidebarConversation
	err := sc.Scan(&c.ID, &c.OwnerID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func scanSidebarMessage(sc sidebarScanner) (SidebarMessage, error) {
	var m SidebarMessage
	var images []byte
	if err := sc.Scan(&m.ID, &m.ConversationID, &m.OwnerID, &m.ClientMessageID, &m.Role, &m.Content, &images, &m.RunID, &m.CreatedAt); err != nil {
		return m, err
	}
	if len(images) > 0 {
		_ = json.Unmarshal(images, &m.ImageIDs)
	}
	if m.ImageIDs == nil {
		m.ImageIDs = []string{}
	}
	return m, nil
}

func scanSidebarRun(sc sidebarScanner) (SidebarRun, error) {
	var r SidebarRun
	err := sc.Scan(&r.ID, &r.ConversationID, &r.OwnerID, &r.MessageID, &r.Status, &r.Target,
		&r.BaseRevision, &r.Request, &r.Result, &r.Error, &r.CancelRequested,
		&r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.UpdatedAt)
	return r, err
}

func scanSidebarEvent(sc sidebarScanner) (SidebarEvent, error) {
	var e SidebarEvent
	err := sc.Scan(&e.EventID, &e.RunID, &e.Seq, &e.Type, &e.Payload, &e.CreatedAt)
	return e, err
}

func scanSidebarProposal(sc sidebarScanner) (SidebarProposal, error) {
	var p SidebarProposal
	err := sc.Scan(&p.ID, &p.RunID, &p.ConversationID, &p.OwnerID, &p.Target,
		&p.BaseRevision, &p.Fields, &p.Status, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func scanSidebarImage(sc sidebarScanner) (SidebarImage, error) {
	var i SidebarImage
	err := sc.Scan(&i.ID, &i.ConversationID, &i.OwnerID, &i.Mime, &i.SizeBytes,
		&i.Width, &i.Height, &i.StoredPath, &i.CreatedAt)
	return i, err
}

func sidebarJSONOrEmpty(raw json.RawMessage, fallback string) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(fallback)
	}
	return raw
}

func isSidebarUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---------- 会话 ----------

func (d *DB) CreateSidebarConversation(ownerID int64, title string) (SidebarConversation, error) {
	return scanSidebarConversation(d.QueryRow(`INSERT INTO sidebar_conversations(id, owner_id, title)
		VALUES ($1,$2,$3) RETURNING `+sidebarConversationColumns, NewSidebarID(), ownerID, title))
}

func (d *DB) ListSidebarConversations(ownerID int64, limit int) ([]SidebarConversation, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`SELECT `+sidebarConversationColumns+`
		FROM sidebar_conversations WHERE owner_id=$1 ORDER BY updated_at DESC, id LIMIT $2`, ownerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarConversation{}
	for rows.Next() {
		c, err := scanSidebarConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SidebarConversationForOwner 只回当前 owner 的会话；他人会话与不存在同为 sql.ErrNoRows。
func (d *DB) SidebarConversationForOwner(id string, ownerID int64) (SidebarConversation, error) {
	return scanSidebarConversation(d.QueryRow(`SELECT `+sidebarConversationColumns+`
		FROM sidebar_conversations WHERE id=$1 AND owner_id=$2`, id, ownerID))
}

// DeleteSidebarConversation 删除会话；级联清掉消息/run/事件/提案/来源/图片行。
func (d *DB) DeleteSidebarConversation(id string, ownerID int64) error {
	var got string
	err := d.QueryRow(`DELETE FROM sidebar_conversations WHERE id=$1 AND owner_id=$2 RETURNING id`,
		id, ownerID).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	return err
}

// ---------- 消息与 run ----------

// ListSidebarMessages 先校验会话归属，再按写入顺序返回消息。
func (d *DB) ListSidebarMessages(conversationID string, ownerID int64) ([]SidebarMessage, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM sidebar_conversations WHERE id=$1 AND owner_id=$2`,
		conversationID, ownerID).Scan(&one); err != nil {
		return nil, err // sql.ErrNoRows for missing/foreign
	}
	rows, err := d.Query(`SELECT `+sidebarMessageColumns+`
		FROM sidebar_messages WHERE conversation_id=$1 ORDER BY id`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarMessage{}
	for rows.Next() {
		m, err := scanSidebarMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CreateSidebarTurn 原子地落用户消息与 queued run。
// created=false 表示 clientMessageId 幂等命中，调用方不得再次触发 provider。
func (d *DB) CreateSidebarTurn(ownerID int64, conversationID string, req SidebarTurnRequest) (SidebarMessage, SidebarRun, bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return SidebarMessage{}, SidebarRun{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	var locked string
	if err := tx.QueryRow(`SELECT id FROM sidebar_conversations
		WHERE id=$1 AND owner_id=$2 FOR UPDATE`, conversationID, ownerID).Scan(&locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SidebarMessage{}, SidebarRun{}, false, sql.ErrNoRows
		}
		return SidebarMessage{}, SidebarRun{}, false, err
	}

	if req.ClientMessageID != "" {
		m, merr := scanSidebarMessage(tx.QueryRow(`SELECT `+sidebarMessageColumns+`
			FROM sidebar_messages WHERE conversation_id=$1 AND owner_id=$2 AND client_message_id=$3`,
			conversationID, ownerID, req.ClientMessageID))
		if merr == nil {
			r, rerr := scanSidebarRun(tx.QueryRow(`SELECT `+sidebarRunColumns+`
				FROM sidebar_runs WHERE id=$1 AND owner_id=$2`, m.RunID, ownerID))
			if rerr != nil {
				return SidebarMessage{}, SidebarRun{}, false, rerr
			}
			return m, r, false, nil
		}
		if !errors.Is(merr, sql.ErrNoRows) {
			return SidebarMessage{}, SidebarRun{}, false, merr
		}
	}

	var active string
	err = tx.QueryRow(`SELECT id FROM sidebar_runs
		WHERE conversation_id=$1 AND status IN ('queued','running') LIMIT 1`, conversationID).Scan(&active)
	if err == nil {
		return SidebarMessage{}, SidebarRun{}, false, ErrSidebarRunConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SidebarMessage{}, SidebarRun{}, false, err
	}

	for _, imageID := range req.ImageIDs {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM sidebar_images
			WHERE id=$1 AND conversation_id=$2 AND owner_id=$3`,
			imageID, conversationID, ownerID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return SidebarMessage{}, SidebarRun{}, false, sql.ErrNoRows
			}
			return SidebarMessage{}, SidebarRun{}, false, err
		}
	}

	images := req.ImageIDs
	if images == nil {
		images = []string{}
	}
	imageJSON, err := json.Marshal(images)
	if err != nil {
		return SidebarMessage{}, SidebarRun{}, false, err
	}
	runID := NewSidebarID()
	msg, err := scanSidebarMessage(tx.QueryRow(`INSERT INTO sidebar_messages
		(conversation_id, owner_id, client_message_id, role, content, image_ids, run_id)
		VALUES ($1,$2,$3,'user',$4,$5,$6) RETURNING `+sidebarMessageColumns,
		conversationID, ownerID, req.ClientMessageID, req.Text, imageJSON, runID))
	if err != nil {
		return SidebarMessage{}, SidebarRun{}, false, err
	}

	payload, err := json.Marshal(sidebarRunRequestPayload{
		Fields:       sidebarJSONOrEmpty(req.Fields, `[]`),
		Context:      sidebarJSONOrEmpty(req.Context, `{}`),
		Text:         req.Text,
		ImageIDs:     images,
		LLMProfileID: req.LLMProfileID,
	})
	if err != nil {
		return SidebarMessage{}, SidebarRun{}, false, err
	}
	run, err := scanSidebarRun(tx.QueryRow(`INSERT INTO sidebar_runs
		(id, conversation_id, owner_id, message_id, status, target, base_revision, request)
		VALUES ($1,$2,$3,$4,'queued',$5,$6,$7) RETURNING `+sidebarRunColumns,
		runID, conversationID, ownerID, msg.ID,
		sidebarJSONOrEmpty(req.Target, `{}`), req.BaseRevision, payload))
	if err != nil {
		if isSidebarUniqueViolation(err) {
			return SidebarMessage{}, SidebarRun{}, false, ErrSidebarRunConflict
		}
		return SidebarMessage{}, SidebarRun{}, false, err
	}

	if _, err := tx.Exec(`UPDATE sidebar_conversations SET updated_at=now() WHERE id=$1`, conversationID); err != nil {
		return SidebarMessage{}, SidebarRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		if isSidebarUniqueViolation(err) {
			return SidebarMessage{}, SidebarRun{}, false, ErrSidebarRunConflict
		}
		return SidebarMessage{}, SidebarRun{}, false, err
	}
	return msg, run, true, nil
}

func (d *DB) SidebarRunForOwner(runID string, ownerID int64) (SidebarRun, error) {
	return scanSidebarRun(d.QueryRow(`SELECT `+sidebarRunColumns+`
		FROM sidebar_runs WHERE id=$1 AND owner_id=$2`, runID, ownerID))
}

// ClaimSidebarRun 把 queued 迁移为 running；ok=false 表示已被取消或已终态，调用方应停止。
func (d *DB) ClaimSidebarRun(runID string) (SidebarRun, bool, error) {
	run, err := scanSidebarRun(d.QueryRow(`UPDATE sidebar_runs
		SET status='running', started_at=now(), updated_at=now()
		WHERE id=$1 AND status='queued' RETURNING `+sidebarRunColumns, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return SidebarRun{}, false, nil
	}
	return run, err == nil, err
}

func (d *DB) RunCancelRequested(runID string) (bool, error) {
	var requested bool
	err := d.QueryRow(`SELECT cancel_requested FROM sidebar_runs WHERE id=$1`, runID).Scan(&requested)
	return requested, err
}

// RequestSidebarCancel 对 queued run 立即取消，对 running run 只置取消标记；
// terminalNow 报告本次调用是否已把 run 推进到 cancelled（调用方据此补 run_finished 事件）。
func (d *DB) RequestSidebarCancel(runID string, ownerID int64) (SidebarRun, bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return SidebarRun{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	var status string
	if err := tx.QueryRow(`SELECT status FROM sidebar_runs
		WHERE id=$1 AND owner_id=$2 FOR UPDATE`, runID, ownerID).Scan(&status); err != nil {
		return SidebarRun{}, false, err // sql.ErrNoRows for missing/foreign
	}
	terminalNow := false
	switch status {
	case SidebarRunCompleted, SidebarRunFailed, SidebarRunCancelled:
		run, err := scanSidebarRun(tx.QueryRow(`SELECT `+sidebarRunColumns+`
			FROM sidebar_runs WHERE id=$1 AND owner_id=$2`, runID, ownerID))
		return run, false, errSidebarTerminal(err)
	case SidebarRunQueued:
		if _, err := tx.Exec(`UPDATE sidebar_runs
			SET status='cancelled', error='cancelled', finished_at=now(), updated_at=now()
			WHERE id=$1`, runID); err != nil {
			return SidebarRun{}, false, err
		}
		terminalNow = true
	default: // running
		if _, err := tx.Exec(`UPDATE sidebar_runs SET cancel_requested=true, updated_at=now()
			WHERE id=$1`, runID); err != nil {
			return SidebarRun{}, false, err
		}
	}
	run, err := scanSidebarRun(tx.QueryRow(`SELECT `+sidebarRunColumns+`
		FROM sidebar_runs WHERE id=$1 AND owner_id=$2`, runID, ownerID))
	if err != nil {
		return SidebarRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return SidebarRun{}, false, err
	}
	return run, terminalNow, nil
}

// errSidebarTerminal 让「已是终态」保持可区分：调用方传 nil 时返回哨兵错误。
func errSidebarTerminal(err error) error {
	if err != nil {
		return err
	}
	return ErrSidebarRunTerminal
}

// FinishSidebarRun 只允许 queued/running → 终态；cancel_requested 时强制收敛为
// cancelled。返回实际生效状态（可能因并发取消而不是调用方请求的状态）。
func (d *DB) FinishSidebarRun(runID, status, errMsg string, result json.RawMessage) (string, error) {
	if status != SidebarRunCompleted && status != SidebarRunFailed && status != SidebarRunCancelled {
		return "", fmt.Errorf("sidebar: invalid terminal status %q", status)
	}
	var effective string
	err := d.QueryRow(`UPDATE sidebar_runs
		SET status = CASE WHEN cancel_requested AND $2 <> 'cancelled' THEN 'cancelled' ELSE $2 END,
		    error = $3, result = $4, finished_at = now(), updated_at = now()
		WHERE id=$1 AND status IN ('queued','running')
		RETURNING status`, runID, status, errMsg, sidebarJSONOrEmpty(result, `{}`)).Scan(&effective)
	if err == nil {
		return effective, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// 已是终态：不覆盖，返回当前状态。
	if rerr := d.QueryRow(`SELECT status FROM sidebar_runs WHERE id=$1`, runID).Scan(&effective); rerr != nil {
		return "", rerr
	}
	return effective, nil
}

// RecoverInterruptedSidebarRuns 在启动/恢复时把未终结 run 收敛为 failed/interrupted，
// 不自动重跑。返回受影响行数。
func (d *DB) RecoverInterruptedSidebarRuns() (int64, error) {
	res, err := d.Exec(`UPDATE sidebar_runs
		SET status='failed', error='interrupted', finished_at=now(), updated_at=now()
		WHERE status IN ('queued','running')`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- 事件 ----------

// AppendSidebarEvent 追加一条事件，seq 在 run 内单调递增；run 不存在时由外键报错。
func (d *DB) AppendSidebarEvent(runID, typ string, payload json.RawMessage) (SidebarEvent, error) {
	return scanSidebarEvent(d.QueryRow(`INSERT INTO sidebar_events(event_id, run_id, seq, type, payload)
		SELECT $2, $1, COALESCE(MAX(seq),0)+1, $3, $4 FROM sidebar_events WHERE run_id=$1
		RETURNING `+sidebarEventColumns,
		runID, NewSidebarID(), typ, sidebarJSONOrEmpty(payload, `{}`)))
}

// ListSidebarEvents 先校验 run 归属，再按 seq 升序回放 seq>after 的事件。
func (d *DB) ListSidebarEvents(runID string, ownerID int64, after int64) ([]SidebarEvent, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM sidebar_runs WHERE id=$1 AND owner_id=$2`,
		runID, ownerID).Scan(&one); err != nil {
		return nil, err
	}
	if after < 0 {
		after = 0
	}
	rows, err := d.Query(`SELECT `+sidebarEventColumns+`
		FROM sidebar_events WHERE run_id=$1 AND seq>$2 ORDER BY seq`, runID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarEvent{}
	for rows.Next() {
		e, err := scanSidebarEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- 来源 ----------

func (d *DB) AddSidebarSource(ownerID int64, conversationID string, runID *string, kind, title, url, excerpt, location string) (SidebarSource, error) {
	var runArg any
	if runID != nil && *runID != "" {
		runArg = *runID
	}
	var src SidebarSource
	err := d.QueryRow(`INSERT INTO sidebar_sources
		(id, conversation_id, owner_id, run_id, kind, title, url, excerpt, location)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9
		WHERE EXISTS (SELECT 1 FROM sidebar_conversations WHERE id=$2 AND owner_id=$3)
		RETURNING `+sidebarSourceColumns,
		NewSidebarID(), conversationID, ownerID, runArg, kind, title, url, excerpt, location).
		Scan(&src.ID, &src.ConversationID, &src.OwnerID, &src.RunID, &src.Kind,
			&src.Title, &src.URL, &src.Excerpt, &src.Location, &src.CreatedAt)
	return src, err
}

func (d *DB) ListSidebarSources(conversationID string, ownerID int64) ([]SidebarSource, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM sidebar_conversations WHERE id=$1 AND owner_id=$2`,
		conversationID, ownerID).Scan(&one); err != nil {
		return nil, err
	}
	rows, err := d.Query(`SELECT `+sidebarSourceColumns+`
		FROM sidebar_sources WHERE conversation_id=$1 ORDER BY created_at, id`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarSource{}
	for rows.Next() {
		var s SidebarSource
		if err := rows.Scan(&s.ID, &s.ConversationID, &s.OwnerID, &s.RunID, &s.Kind,
			&s.Title, &s.URL, &s.Excerpt, &s.Location, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SidebarSourceIDs 返回本会话真实来源 ID 集合；提案只能引用其中的 ID。
func (d *DB) SidebarSourceIDs(conversationID string, ownerID int64) (map[string]bool, error) {
	sources, err := d.ListSidebarSources(conversationID, ownerID)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(sources))
	for _, s := range sources {
		ids[s.ID] = true
	}
	return ids, nil
}

// ---------- 提案 ----------

// CreateSidebarProposal 用 INSERT ... SELECT 把归属绑定到 run：他人 run、跨会话 run
// 都插入 0 行并返回 sql.ErrNoRows。
func (d *DB) CreateSidebarProposal(ownerID int64, conversationID, runID string, target json.RawMessage, baseRevision string, fields json.RawMessage) (SidebarProposal, error) {
	p, err := scanSidebarProposal(d.QueryRow(`INSERT INTO sidebar_proposals
		(id, run_id, conversation_id, owner_id, target, base_revision, fields, status)
		SELECT $1,$2,$3,$4,$5,$6,$7,'pending'
		FROM sidebar_runs r
		WHERE r.id=$2 AND r.owner_id=$4 AND r.conversation_id=$3
		  AND r.status='running' AND NOT r.cancel_requested
		RETURNING `+sidebarProposalColumns,
		NewSidebarID(), runID, conversationID, ownerID,
		sidebarJSONOrEmpty(target, `{}`), baseRevision, sidebarJSONOrEmpty(fields, `[]`)))
	if errors.Is(err, sql.ErrNoRows) {
		return SidebarProposal{}, sql.ErrNoRows
	}
	return p, err
}

func (d *DB) SidebarProposalForOwner(id string, ownerID int64) (SidebarProposal, error) {
	return scanSidebarProposal(d.QueryRow(`SELECT `+sidebarProposalColumns+`
		FROM sidebar_proposals WHERE id=$1 AND owner_id=$2`, id, ownerID))
}

func (d *DB) ListSidebarProposalsForRun(runID string, ownerID int64) ([]SidebarProposal, error) {
	rows, err := d.Query(`SELECT `+sidebarProposalColumns+`
		FROM sidebar_proposals WHERE run_id=$1 AND owner_id=$2 ORDER BY created_at, id`, runID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarProposal{}
	for rows.Next() {
		p, err := scanSidebarProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// StaleSidebarProposalsForRun 在 run 取消/失败后把仍 pending 的提案置为 stale，
// 保证终态之后不可再被审核回填；返回受影响条数。
func (d *DB) StaleSidebarProposalsForRun(runID string, ownerID int64) (int64, error) {
	res, err := d.Exec(`UPDATE sidebar_proposals SET status='stale', updated_at=now()
		WHERE run_id=$1 AND owner_id=$2 AND status='pending'`, runID, ownerID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UpdateSidebarProposalStatus 只允许 pending → applied/discarded（回执），重复提交
// 同一状态保持幂等；其它迁移返回 ErrSidebarProposalNotPending。
//
// applied 是终态回填：SQL 层联合校验关联 run 必须已 completed。failed/cancelled/running
// 的 run 一律拒绝，避免「运行没成功却把建议写回表单」。discarded 只丢弃建议，不受限。
func (d *DB) UpdateSidebarProposalStatus(id string, ownerID int64, want string) (SidebarProposal, error) {
	if want != "applied" && want != "discarded" {
		return SidebarProposal{}, fmt.Errorf("sidebar: proposal status %q not allowed", want)
	}
	updateSQL := `UPDATE sidebar_proposals
		SET status=$3, updated_at=now()
		WHERE id=$1 AND owner_id=$2 AND status='pending'`
	if want == "applied" {
		updateSQL = `UPDATE sidebar_proposals
			SET status=$3, updated_at=now()
			WHERE id=$1 AND owner_id=$2 AND status='pending'
			  AND EXISTS (SELECT 1 FROM sidebar_runs r
			              WHERE r.id=sidebar_proposals.run_id AND r.status='completed')`
	}
	p, err := scanSidebarProposal(d.QueryRow(updateSQL+`
		RETURNING `+sidebarProposalColumns, id, ownerID, want))
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SidebarProposal{}, err
	}
	cur, cerr := d.SidebarProposalForOwner(id, ownerID)
	if cerr != nil {
		return SidebarProposal{}, cerr // sql.ErrNoRows for missing/foreign
	}
	if cur.Status == want {
		return cur, nil
	}
	if want == "applied" && cur.Status == "pending" {
		return cur, ErrSidebarProposalRunNotCompleted
	}
	return cur, ErrSidebarProposalNotPending
}

// ---------- 图片 ----------

func (d *DB) AddSidebarImage(ownerID int64, conversationID string, rec SidebarImage) error {
	var id string
	err := d.QueryRow(`INSERT INTO sidebar_images
		(id, conversation_id, owner_id, mime, size_bytes, width, height, stored_path)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8
		WHERE EXISTS (SELECT 1 FROM sidebar_conversations WHERE id=$2 AND owner_id=$3)
		RETURNING id`,
		rec.ID, conversationID, ownerID, rec.Mime, rec.SizeBytes, rec.Width, rec.Height, rec.StoredPath).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	return err
}

func (d *DB) ListSidebarImages(conversationID string, ownerID int64) ([]SidebarImage, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM sidebar_conversations WHERE id=$1 AND owner_id=$2`,
		conversationID, ownerID).Scan(&one); err != nil {
		return nil, err
	}
	rows, err := d.Query(`SELECT `+sidebarImageColumns+`
		FROM sidebar_images WHERE conversation_id=$1 ORDER BY created_at, id`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SidebarImage{}
	for rows.Next() {
		img, err := scanSidebarImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, rows.Err()
}

func (d *DB) SidebarImageForOwner(conversationID, imageID string, ownerID int64) (SidebarImage, error) {
	return scanSidebarImage(d.QueryRow(`SELECT `+sidebarImageColumns+`
		FROM sidebar_images WHERE id=$1 AND conversation_id=$2 AND owner_id=$3`,
		imageID, conversationID, ownerID))
}

// DeleteSidebarImage 删除一行并返回存储相对路径，供调用方清理文件。
func (d *DB) DeleteSidebarImage(conversationID, imageID string, ownerID int64) (string, error) {
	var stored string
	err := d.QueryRow(`DELETE FROM sidebar_images
		WHERE id=$1 AND conversation_id=$2 AND owner_id=$3 RETURNING stored_path`,
		imageID, conversationID, ownerID).Scan(&stored)
	return stored, err
}

// SidebarImageStoredPaths 返回会话下全部图片的相对路径，用于删除会话时清理文件。
func (d *DB) SidebarImageStoredPaths(conversationID string, ownerID int64) ([]string, error) {
	images, err := d.ListSidebarImages(conversationID, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(images))
	for _, img := range images {
		out = append(out, img.StoredPath)
	}
	return out, nil
}
