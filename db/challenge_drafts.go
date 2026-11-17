package db

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// 草稿在用户确认前只属于 owner；一旦建题即冻结（committed_at 不可回退，
// 任务删除也不会让草稿复活）。
// 越权与不存在一律返回 ErrDraftNotFound，不泄漏他人草稿的存在性。
var (
	ErrDraftNotFound         = errors.New("challenge draft not found")
	ErrDraftRevisionConflict = errors.New("challenge draft revision conflict")
	ErrDraftCommitted        = errors.New("challenge draft already committed to a task")
)

// ChallengeDraft 是 challenge_drafts 的一行；Input 结构由上层解释。
type ChallengeDraft struct {
	ID           string          `json:"id"`
	OwnerID      int64           `json:"owner_id"`
	Input        json.RawMessage `json:"input"`
	Revision     int64           `json:"revision"`
	ConnectionID *int64          `json:"connection_id"`
	TaskID       *int64          `json:"task_id"`
	CommittedAt  *time.Time      `json:"committed_at"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

type ChallengeDraftMessage struct {
	ID        int64     `json:"id"`
	DraftID   string    `json:"draft_id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

const challengeDraftColumns = `id,owner_id,input,revision,connection_id,task_id,committed_at,created_at,updated_at`

// NewDraftID 生成 16 字节随机 hex 主键。crypto/rand.Read 在 Go 1.24+ 不再返回
// 错误（熵源异常时直接 panic），因此这里没有 error 返回值。
func NewDraftID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (d *DB) CreateChallengeDraft(ownerID int64, input json.RawMessage) (ChallengeDraft, error) {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	return d.scanChallengeDraft(d.QueryRow(`INSERT INTO challenge_drafts(id, owner_id, input)
		VALUES ($1,$2,$3) RETURNING `+challengeDraftColumns, NewDraftID(), ownerID, input))
}

func (d *DB) ChallengeDraftForOwner(id string, ownerID int64) (ChallengeDraft, error) {
	draft, err := d.scanChallengeDraft(d.QueryRow(`SELECT `+challengeDraftColumns+`
		FROM challenge_drafts WHERE id=$1 AND owner_id=$2`, id, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return ChallengeDraft{}, ErrDraftNotFound
	}
	return draft, err
}

// UpdateChallengeDraft 用单个条件 UPDATE 完成「归属 + 版本 + 未提交」三重校验，
// 成功后 revision 单调加一；connectionID 为 nil 表示清空关联。
func (d *DB) UpdateChallengeDraft(id string, ownerID, revision int64, input json.RawMessage, connectionID *int64) (ChallengeDraft, error) {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	draft, err := d.scanChallengeDraft(d.QueryRow(`UPDATE challenge_drafts
		SET input=$4, connection_id=$5, revision=revision+1
		WHERE id=$1 AND owner_id=$2 AND revision=$3 AND task_id IS NULL AND committed_at IS NULL
		RETURNING `+challengeDraftColumns, id, ownerID, revision, input, connectionID))
	if err == nil {
		return draft, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ChallengeDraft{}, err
	}
	return ChallengeDraft{}, d.draftUpdateMiss(id, ownerID)
}

// draftUpdateMiss 把条件 UPDATE 未命中翻译成可区分的业务错误：先按 owner 重读，
// 无行 → 不存在（含他人草稿）；已提交 → ErrDraftCommitted；否则是版本过期。
func (d *DB) draftUpdateMiss(id string, ownerID int64) error {
	cur, err := d.ChallengeDraftForOwner(id, ownerID)
	if errors.Is(err, ErrDraftNotFound) {
		return ErrDraftNotFound
	}
	if err != nil {
		return err
	}
	if cur.CommittedAt != nil {
		return ErrDraftCommitted
	}
	return ErrDraftRevisionConflict
}

func (d *DB) scanChallengeDraft(row *sql.Row) (ChallengeDraft, error) {
	var c ChallengeDraft
	err := row.Scan(&c.ID, &c.OwnerID, &c.Input, &c.Revision, &c.ConnectionID, &c.TaskID, &c.CommittedAt,
		&c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// AddChallengeDraftMessage 用 INSERT ... SELECT 把归属校验交给数据库：他人的
// 或已删除的草稿插入 0 行，表现为 ErrDraftNotFound。
func (d *DB) AddChallengeDraftMessage(draftID string, ownerID int64, role, content string) (int64, error) {
	if role != "user" && role != "assistant" {
		return 0, fmt.Errorf("challenge draft message role %q: 只允许 user 或 assistant", role)
	}
	var id int64
	err := d.QueryRow(`INSERT INTO challenge_draft_messages(draft_id, role, content)
		SELECT $1,$3,$4 FROM challenge_drafts WHERE id=$1 AND owner_id=$2
		RETURNING id`, draftID, ownerID, role, content).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrDraftNotFound
	}
	return id, err
}

// ListChallengeDraftMessages 先单独校验归属，再拉消息：空列表与「无权查看」
// 必须给出不同结果。
func (d *DB) ListChallengeDraftMessages(draftID string, ownerID int64) ([]ChallengeDraftMessage, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM challenge_drafts WHERE id=$1 AND owner_id=$2`,
		draftID, ownerID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDraftNotFound
		}
		return nil, err
	}
	rows, err := d.Query(`SELECT id,draft_id,role,content,created_at
		FROM challenge_draft_messages WHERE draft_id=$1 ORDER BY id`, draftID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChallengeDraftMessage{}
	for rows.Next() {
		var m ChallengeDraftMessage
		if err := rows.Scan(&m.ID, &m.DraftID, &m.Role, &m.Content, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LockChallengeDraft 在事务内按 owner 锁定草稿行，供提交路径串行化并发请求：
// 拿到 FOR UPDATE 之后读到的 task_id / committed_at 才是最终判定依据。
// 越权与不存在一律 ErrDraftNotFound，不泄漏他人草稿的存在性。
func (d *DB) LockChallengeDraft(tx *sql.Tx, id string, ownerID int64) (ChallengeDraft, error) {
	draft, err := d.scanChallengeDraft(tx.QueryRow(`SELECT `+challengeDraftColumns+`
		FROM challenge_drafts WHERE id=$1 AND owner_id=$2 FOR UPDATE`, id, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return ChallengeDraft{}, ErrDraftNotFound
	}
	return draft, err
}

// LockDraftPlatformChallenge 将同一平台题的不同草稿提交串行化，避免先建任务再争抢账本。
func (d *DB) LockDraftPlatformChallenge(tx *sql.Tx, remoteKey string) (PlatformChallenge, error) {
	pc, err := d.scanPlatformChallenge(tx.QueryRow(`SELECT id, account_id, practice_ground_id, challenge_id, remote_key,
		raw_payload, payload_sha256, COALESCE(local_task_id,0), alignment_status, alignment, suite_mode, submission_type,
		environment_id, environment_status, environment_urls, environment_expires_at
		FROM platform_challenges WHERE remote_key=$1 FOR UPDATE`, remoteKey))
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformChallenge{}, ErrNotFound
	}
	return pc, err
}

// CompleteChallengeDraftTaskTx 在持有草稿行锁的建题事务内完成全部绑定。
// 任一步失败必须回滚整个事务，不能提交仅有 tasks/explorations 的半成品。
func (d *DB) CompleteChallengeDraftTaskTx(tx *sql.Tx, draftID string, ownerID, revision, taskID int64, card ChallengeCard, mode string, cps []Checkpoint) error {
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tasks SET challenge_card=$2::jsonb, mode=$3, owner_id=$4 WHERE id=$1`, taskID, string(cardJSON), mode, ownerID); err != nil {
		return err
	}
	for i, cp := range cps {
		probe := cp.Probe
		if len(probe) == 0 {
			probe = json.RawMessage(`{}`)
		}
		ord, weight := cp.Order, cp.Weight
		if ord == 0 {
			ord = i
		}
		if weight <= 0 {
			weight = 1
		}
		if _, err := tx.Exec(`INSERT INTO task_checkpoints(task_id, checkpoint_id, title, weight, concept, probe, ord)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, taskID, cp.ID, cp.Title, weight, cp.Concept, string(probe), ord); err != nil {
			return err
		}
	}
	return d.SetChallengeDraftTaskTx(tx, draftID, ownerID, revision, taskID)
}

// SetChallengeDraftTaskTx 仅冻结调用者已锁定并校验版本的草稿。
func (d *DB) SetChallengeDraftTaskTx(tx *sql.Tx, id string, ownerID, revision, taskID int64) error {
	res, err := tx.Exec(`UPDATE challenge_drafts SET task_id=$4, committed_at=now()
		WHERE id=$1 AND owner_id=$2 AND revision=$3 AND task_id IS NULL AND committed_at IS NULL`, id, ownerID, revision, taskID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDraftRevisionConflict
	}
	return nil
}

// SetChallengeDraftTask 由建题事务调用：草稿只能被提交一次。committed_at 与
// task_id 同写，之后即使任务被删除（task_id 置空）也不再可写。
func (d *DB) SetChallengeDraftTask(id string, ownerID, taskID int64) error {
	res, err := d.Exec(`UPDATE challenge_drafts SET task_id=$3, committed_at=COALESCE(committed_at, now())
		WHERE id=$1 AND owner_id=$2 AND committed_at IS NULL`, id, ownerID, taskID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	return d.draftUpdateMiss(id, ownerID)
}
