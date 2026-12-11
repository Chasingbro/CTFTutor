package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// SkillProposal 是 benchmark 复盘产出的技能补丁提案（schema Q 段）。
// 表只记账：技能文件的落盘由宿主机脚本完成，因此 status 是唯一的权威状态。
type SkillProposal struct {
	ID                  int64           `json:"id"`
	OwnerID             *int64          `json:"owner_id"`
	BatchID             int64           `json:"batch_id"`
	Finding             json.RawMessage `json:"finding"`
	Skill               string          `json:"skill"`
	Patch               string          `json:"patch"`
	Status              string          `json:"status"`
	RejectReason        string          `json:"reject_reason"`
	VerificationBatchID *int64          `json:"verification_batch_id"`
	AppliedAt           *time.Time      `json:"applied_at"`
	VerifiedAt          *time.Time      `json:"verified_at"`
	CreatedAt           time.Time       `json:"created_at"`
}

// 只允许相邻迁移：未列出的迁移（如 proposed→verified）必须失败，
// 否则可以跳过「应用 + holdout 验证」直接标记成已验证。
var skillProposalTransitions = map[string]map[string]bool{
	"proposed": {"applied": true, "rejected": true},
	"applied":  {"verified": true, "reverted": true},
}

// CanTransitionSkillProposal 报告 from→to 是否为合法相邻迁移。调用方用它做
// 「先校验再改磁盘」的预检，避免非法迁移时已经动了 SKILL.md 才失败。
func CanTransitionSkillProposal(from, to string) bool {
	return skillProposalTransitions[from][to]
}

// 提案状态字面量：与 schema 的 CHECK 约束一致。rejected 由复盘入口直接写入
// （门禁拒绝的建议也要留痕），不是从 proposed 迁过去。
const (
	SkillProposalProposed = "proposed"
	SkillProposalRejected = "rejected"
)

const skillProposalCols = `id,owner_id,batch_id,finding,skill,patch,status,reject_reason,
	verification_batch_id,applied_at,verified_at,created_at`

func scanSkillProposal(scan func(...any) error) (SkillProposal, error) {
	var p SkillProposal
	err := scan(&p.ID, &p.OwnerID, &p.BatchID, &p.Finding, &p.Skill, &p.Patch,
		&p.Status, &p.RejectReason, &p.VerificationBatchID, &p.AppliedAt, &p.VerifiedAt, &p.CreatedAt)
	return p, err
}

// CreateSkillProposal 落一条 proposed 提案；ownerID 为 0 时存 NULL（无主提案）。
func (d *DB) CreateSkillProposal(ownerID, batchID int64, finding json.RawMessage, skill, patch string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO skill_proposals(owner_id,batch_id,finding,skill,patch)
		VALUES (NULLIF($1,0),$2,$3,$4,$5) RETURNING id`, ownerID, batchID, finding, skill, patch).Scan(&id)
	return id, err
}

// SkillProposalReq 是批量落库的一条提案输入。Status 为空时落 'proposed'；
// 复盘入口把被门禁拒绝的 finding 以 Status='rejected' + RejectReason 一并写入，
// 这样整批全被拒时重试能读到上次结论，而不是再付一次模型调用。
type SkillProposalReq struct {
	Finding      json.RawMessage
	Skill        string
	Patch        string
	Status       string
	RejectReason string
}

// CreateSkillProposals 在一个事务里落多条提案（proposed 或 rejected）：全部成功或
// 一条都不落。复盘入口依赖这个原子性——部分落库会让幂等分支只看到残缺集合，
// 缺席的 finding 就再也不会被重放。返回的 id 与 items 顺序一一对应；
// items 为空时不建事务，返回空切片。
func (d *DB) CreateSkillProposals(ownerID, batchID int64, items []SkillProposalReq) ([]int64, error) {
	ids := make([]int64, 0, len(items))
	if len(items) == 0 {
		return ids, nil
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, it := range items {
		status := it.Status
		if status == "" {
			status = SkillProposalProposed
		}
		var id int64
		if err := tx.QueryRow(`INSERT INTO skill_proposals(owner_id,batch_id,finding,skill,patch,status,reject_reason)
			VALUES (NULLIF($1,0),$2,$3,$4,$5,$6,$7) RETURNING id`,
			ownerID, batchID, it.Finding, it.Skill, it.Patch, status, it.RejectReason).Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// ListSkillProposals 按 owner 列出提案，batchID 非 nil 时再按批次过滤。
func (d *DB) ListSkillProposals(ownerID int64, batchID *int64) ([]SkillProposal, error) {
	q := `SELECT ` + skillProposalCols + ` FROM skill_proposals WHERE owner_id=$1`
	args := []any{ownerID}
	if batchID != nil {
		q += ` AND batch_id=$2`
		args = append(args, *batchID)
	}
	rows, err := d.Query(q+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillProposal{}
	for rows.Next() {
		p, err := scanSkillProposal(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SkillProposalByID 找不到时返回 (nil,nil)：HTTP 层把 nil 统一映射成 404。
func (d *DB) SkillProposalByID(id int64) (*SkillProposal, error) {
	p, err := scanSkillProposal(d.QueryRow(`SELECT `+skillProposalCols+` FROM skill_proposals WHERE id=$1`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// SkillProposalApplyBaseline 读取某提案的回写回滚基线（skill_path / pre_apply_body /
// applied_body_sha256）。未 apply 的提案三列为空串。
func (d *DB) SkillProposalApplyBaseline(id int64) (path, preBody, appliedSha string, err error) {
	err = d.QueryRow(`SELECT skill_path, pre_apply_body, applied_body_sha256
		FROM skill_proposals WHERE id=$1`, id).Scan(&path, &preBody, &appliedSha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	return path, preBody, appliedSha, err
}

// SetSkillProposalApplyBaseline 在 applied 落盘后写入回滚基线。只更新该列，
// 不动 status（状态由 SetSkillProposalState 负责）。
func (d *DB) SetSkillProposalApplyBaseline(id int64, path, preBody, appliedSha string) error {
	_, err := d.Exec(`UPDATE skill_proposals SET skill_path=$2, pre_apply_body=$3,
		applied_body_sha256=$4 WHERE id=$1`, id, path, preBody, appliedSha)
	return err
}

// SkillProposalHalfApplied 描述一条「磁盘已落盘、但状态未推进」的半应用提案：
// 基线三列非空（表示改过盘），但状态仍是 proposed（没成功提交 applied）。
// 用于启动对账识别崩溃窗口。
type SkillProposalHalfApplied struct {
	ID         int64
	Skill      string
	Path       string
	PreBody    string
	AppliedSHA string
}

// ListHalfAppliedSkillProposals 返回所有「已写基线、状态仍 proposed」的提案。
// applied 成功后状态会离开 proposed，所以仍停在 proposed 且有基线的，只可能是
// 改盘后、改状态前崩溃的残留。
func (d *DB) ListHalfAppliedSkillProposals() ([]SkillProposalHalfApplied, error) {
	rows, err := d.Query(`SELECT id, skill, skill_path, pre_apply_body, applied_body_sha256
		FROM skill_proposals
		WHERE status='proposed' AND applied_body_sha256 <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillProposalHalfApplied{}
	for rows.Next() {
		var h SkillProposalHalfApplied
		if err := rows.Scan(&h.ID, &h.Skill, &h.Path, &h.PreBody, &h.AppliedSHA); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SetSkillProposalState 只允许相邻合法迁移；不匹配返回 (false,nil)。
// 存在性由调用方先行判定，所以「查不到当前状态」也是 (false,nil)；
// 其他数据库错误必须原样上抛，不能伪装成「迁移被拒绝」。
func (d *DB) SetSkillProposalState(id int64, status, reason string, verificationBatchID *int64) (bool, error) {
	var cur string
	if err := d.QueryRow(`SELECT status FROM skill_proposals WHERE id=$1`, id).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if !skillProposalTransitions[cur][status] {
		return false, nil
	}
	var vb any // 直接传 (*int64)(nil) 会被驱动拒绝，nil 时传 untyped nil
	if verificationBatchID != nil {
		vb = *verificationBatchID
	}
	// status=$5 让并发迁移只有一个能命中，避免两次调用都成功。
	res, err := d.Exec(`UPDATE skill_proposals SET status=$2, reject_reason=$3,
		verification_batch_id=COALESCE($4,verification_batch_id),
		applied_at=CASE WHEN $2='applied' THEN now() ELSE applied_at END,
		verified_at=CASE WHEN $2 IN ('verified','reverted') THEN now() ELSE verified_at END
		WHERE id=$1 AND status=$5`, id, status, reason, vb, cur)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}
