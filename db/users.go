package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RoleOwner / RoleCoach / RoleTrainee 是 CTF 教学场景的三种使用主体
// （计划书 §12.2）：部署者自己、互评同学、学生。owner 与 trainee 由
// role 与 level 正交表达，不单独建表。
const (
	RoleOwner   = "owner"
	RoleCoach   = "coach"
	RoleTrainee = "trainee"

	LevelBeginner     = "beginner"
	LevelIntermediate = "intermediate"
	LevelCompetitor   = "competitor"
)

// User 是 users 表的一行。pass_hash 永不序列化（json:"-"）。
type User struct {
	ID             int64      `json:"id"`
	Username       string     `json:"username"`
	DisplayName    string     `json:"display_name"`
	PassHash       string     `json:"-"`
	Role           string     `json:"role"`
	Level          string     `json:"level"`
	PreferredMode  string     `json:"preferred_mode"`
	HintBudgetPref int        `json:"hint_budget_pref"`
	CreatedAt      time.Time  `json:"created_at"`
	LastLoginAt    *time.Time `json:"last_login_at,omitempty"`
	Disabled       bool       `json:"disabled"`
}

// ValidRole 报告 role 是否在白名单内。DB 侧也有一条 CHECK 约束，但服务层
// 写入前先校验能给出可读的中文错误而不是 23514 约束冲突。
func ValidRole(role string) bool {
	return role == RoleOwner || role == RoleCoach || role == RoleTrainee
}

// ValidLevel 同 ValidRole。
func ValidLevel(level string) bool {
	return level == LevelBeginner || level == LevelIntermediate || level == LevelCompetitor
}

const userCols = `id, username, display_name, pass_hash, role, level,
COALESCE(preferred_mode,'teaching'), COALESCE(hint_budget_pref,5),
created_at, last_login_at, disabled`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	var u User
	if err := sc.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PassHash, &u.Role, &u.Level,
		&u.PreferredMode, &u.HintBudgetPref, &u.CreatedAt, &u.LastLoginAt, &u.Disabled); err != nil {
		return nil, err
	}
	return &u, nil
}

// CreateUser 插入一行并返回。username 唯一约束冲突会以可以读得懂的方式返回。
func (d *DB) CreateUser(u User) (*User, error) {
	if u.Role == "" {
		u.Role = RoleTrainee
	}
	if u.Level == "" {
		u.Level = LevelBeginner
	}
	if u.PreferredMode == "" {
		u.PreferredMode = "teaching"
	}
	if u.HintBudgetPref <= 0 {
		u.HintBudgetPref = 5
	}
	row := d.QueryRow(`
INSERT INTO users(username, display_name, pass_hash, role, level, preferred_mode, hint_budget_pref)
VALUES ($1,$2,$3,$4,$5,$6,$7)
RETURNING `+userCols, u.Username, u.DisplayName, u.PassHash, u.Role, u.Level, u.PreferredMode, u.HintBudgetPref)
	out, err := scanUser(row)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("用户名 %q 已存在", u.Username)
		}
		return nil, err
	}
	return out, nil
}

// GetUser 按 id 取用户；不存在返回 (nil, nil)。
func (d *DB) GetUser(id int64) (*User, error) {
	u, err := scanUser(d.QueryRow(`SELECT `+userCols+` FROM users WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// GetUserByUsername 按用户名取用户；不存在返回 (nil, nil)。
func (d *DB) GetUserByUsername(username string) (*User, error) {
	u, err := scanUser(d.QueryRow(`SELECT `+userCols+` FROM users WHERE username=$1`, username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// ListUsers 返回全部用户，新用户在前。
func (d *DB) ListUsers() ([]*User, error) {
	rows, err := d.Query(`SELECT ` + userCols + ` FROM users ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserPatch 是 users 的局部更新载荷；nil 字段保持原值。
type UserPatch struct {
	DisplayName    *string
	Role           *string
	Level          *string
	PreferredMode  *string
	HintBudgetPref *int
	Disabled       *bool
	PassHash       *string
}

// UpdateUser 局部更新；nil 字段不动。返回更新后的行，id 不存在返回 (nil, nil)。
func (d *DB) UpdateUser(id int64, p UserPatch) (*User, error) {
	row := d.QueryRow(`
UPDATE users SET
    display_name   = COALESCE($2, display_name),
    role           = COALESCE($3, role),
    level          = COALESCE($4, level),
    preferred_mode = COALESCE($5, preferred_mode),
    hint_budget_pref = COALESCE($6, hint_budget_pref),
    disabled       = COALESCE($7, disabled),
    pass_hash      = COALESCE($8, pass_hash)
WHERE id=$1
RETURNING `+userCols,
		id, p.DisplayName, p.Role, p.Level, p.PreferredMode, p.HintBudgetPref, p.Disabled, p.PassHash)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// TouchUserLogin 记录最近登录时间。
func (d *DB) TouchUserLogin(id int64) error {
	_, err := d.Exec(`UPDATE users SET last_login_at=now() WHERE id=$1`, id)
	return err
}

// CountUsers 返回用户总数。启动时用它判断是否需要从历史管理员设置迁移 owner。
func (d *DB) CountUsers() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// CountOwners 返回启用的 owner 数量。最后一个 owner 不允许降级或禁用。
func (d *DB) CountOwners() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM users WHERE role='owner' AND disabled=false`).Scan(&n)
	return n, err
}

// ---------- coach 指派 ----------

// AssignCoach 建立 coach → trainee 关系；已存在则幂等成功。
func (d *DB) AssignCoach(coachID, traineeID int64) error {
	if coachID == traineeID {
		return fmt.Errorf("不能把教练指派给自己")
	}
	_, err := d.Exec(`INSERT INTO coach_assignments(coach_id, trainee_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, coachID, traineeID)
	return err
}

// UnassignCoach 解除指派关系。
func (d *DB) UnassignCoach(coachID, traineeID int64) error {
	_, err := d.Exec(`DELETE FROM coach_assignments WHERE coach_id=$1 AND trainee_id=$2`, coachID, traineeID)
	return err
}

// ListCoachTrainees 返回某 coach 的全部学员 id。
func (d *DB) ListCoachTrainees(coachID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT trainee_id FROM coach_assignments WHERE coach_id=$1 ORDER BY trainee_id`, coachID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListTraineeCoaches 返回某 trainee 的全部教练 id（反向查询，权限判断用）。
func (d *DB) ListTraineeCoaches(traineeID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT coach_id FROM coach_assignments WHERE trainee_id=$1 ORDER BY coach_id`, traineeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// isUniqueViolation 判断 Postgres 23505（唯一约束冲突）。用错误文本而非
// 引入 pgconn 依赖：pgx 的 *pgconn.PgError 在 database/sql 包装后需要
// errors.As，这里只用于给出可读提示，不值得为它增加耦合。
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "23505") || strings.Contains(s, "duplicate key value")
}

// LegacyAdminUsername 是 ARTEX 单管理员时代的用户名，迁移后成为首个 owner。
const LegacyAdminUsername = "ARTEX"

// legacyAuthPassKey 与 server 侧 authPassKey 必须一致（见 server/auth.go）。
const legacyAuthPassKey = "auth.password_hash"

// ensureOwnerUser 落实计划书 §12.2 的迁移第 2 条：users 为空且有历史管理员
// 密码哈希时，建立 id=1 的 owner 并原样复用该哈希，密码不变、无需重新设置。
// 幂等：已有任何用户时什么都不做。
func (d *DB) ensureOwnerUser() error {
	n, err := d.CountUsers()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	hash, _, err := d.GetSetting(legacyAuthPassKey)
	if err != nil {
		return err
	}
	// 没有历史密码的首次部署：不建行，让 /api/auth/init 或 /setup 走首次设置
	// 流程，否则会生成一个没有密码却已存在的 owner，把初始化入口堵死。
	if hash == "" {
		return nil
	}
	_, err = d.Exec(`
INSERT INTO users(username, display_name, pass_hash, role, level)
VALUES ($1, $1, $2, $3, $4)
ON CONFLICT (username) DO NOTHING`,
		LegacyAdminUsername, hash, RoleOwner, LevelIntermediate)
	return err
}

// EnsureOwnerUser 暴露给服务层，便于测试和显式迁移场景。
func (d *DB) EnsureOwnerUser() error { return d.ensureOwnerUser() }
