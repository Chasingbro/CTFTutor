package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ChallengeCard 是 tasks.challenge_card 的结构化视图（计划书 §7.1）。
// 出题时填写；L0 摄取、L3 评分、L4 诊断都从这里取参数。
type ChallengeCard struct {
	Category        string   `json:"category,omitempty"`      // web/pwn/rev/crypto/misc/forensics
	Difficulty      string   `json:"difficulty,omitempty"`    // easy/medium/hard
	HintBudget      int      `json:"hint_budget,omitempty"`   // 默认 5
	ShortestPath    int      `json:"shortest_path,omitempty"` // 参考解步数；0=未标注
	CheckpointTotal int      `json:"checkpoint_total,omitempty"`
	Origin          string   `json:"origin,omitempty"`     // manual/ctfd/challenge_card
	FlagRegex       string   `json:"flag_regex,omitempty"` // 如 flag\{[^}]+\}
	FlagHash        string   `json:"flag_hash,omitempty"`  // 预期 flag 的 sha256（hex）；永不回显明文
	Attachments     []string `json:"attachments,omitempty"`
	ConnectionInfo  string   `json:"connection_info,omitempty"`
	Notes           string   `json:"notes,omitempty"`
	// ShortestPathSource 记录最短路径来源：manual / derived（D10 自动推导待确认）。
	ShortestPathSource string `json:"shortest_path_source,omitempty"`
	// VerifiedFlag 只在 flag_match 探针判定通过后写入，供 writeup 输出（计划书 §7.7）。
	// 未验证的候选值永不落库；学员侧的接口也不回显它。
	VerifiedFlag string `json:"verified_flag,omitempty"`
	// HintMode 只在 coach 模式有意义：teaching / hints-only / competition。
	// 非 coach 模式一律留空，避免同一字段出现两套语义。
	HintMode string `json:"hint_mode,omitempty"`
	// VerifyMode 是 checkpoint 的验证方式：manual（平台人工提交，默认）/
	// auto（worker 用 submit_flag 工具自动跑）。仅 solve 模式允许 auto。
	VerifyMode string `json:"verify_mode,omitempty"`
	// DispatchedAt / DispatchedBy 记录首次派发（含 coach 只派发不启动引擎）。
	DispatchedAt string `json:"dispatched_at,omitempty"`
	DispatchedBy int64  `json:"dispatched_by,omitempty"`
	// Benchmark 记录「Agent 无人评测」配置（如 TSecBench 本地评测）；
	// 底层仍归属 tasks.mode='solve'，仅支持内置引擎（内置 LLM / 多策略赛马）。
	Benchmark *BenchmarkEvalConfig `json:"benchmark,omitempty"`
	// Strategy 外置解题策略配置（做题态度倾向、分难度并发路数、L1 Scout、网络隔离模式）。
	Strategy *TaskStrategyConfig `json:"strategy,omitempty"`
	// Arena 记录本题绑定的 Cyber Arena attempt（平台 attempt 响应声明靶场来源）；
	// 多个任务可引用同一个 attempt_db_id（一次 attempt 服务整场比赛）。
	Arena *ArenaAttemptRef `json:"arena,omitempty"`
}

// ArenaAttemptRef 是题卡里对 arena_attempts 的引用（不含任何凭据）。
// CompetitionID 由建题链路（P5）写入来源；AttemptDBID 0 表示「来源已知、尚未绑定 attempt」。
type ArenaAttemptRef struct {
	AttemptDBID   int64  `json:"attempt_db_id"`
	CompetitionID string `json:"competition_id,omitempty"`
	ChallengeID   string `json:"challenge_id"`
	UniqueCode    string `json:"unique_code,omitempty"`
}

// TaskStrategyConfig 外置的调度与网络策略配置，开测前可指定、盘中可由设置抽屉或主 Agent 热切换。
type TaskStrategyConfig struct {
	// AttitudeStrategy: easy_first(稳分保底) | hard_first(冲刺高分) | score_ratio(性价比优先) | balanced(混排均衡) | custom(自定义意图)
	AttitudeStrategy string `json:"attitude_strategy,omitempty"`
	// CustomDirective: 用户自然语言自定义派题意图（如“优先解 b-03，只解 2 道 Web 题”）；无法理解时 Planner 回退默认策略。
	CustomDirective string `json:"custom_directive,omitempty"`
	// ScoutFirst: 中难题是否先派独立 L1 Scout 侦察兵摸底再分叉
	ScoutFirst *bool `json:"scout_first,omitempty"`
	// 分难度单题内部并发 Worker 上限（共享同一题目容器槽位，不挤占平台容器数）
	EasyConcurrency   int `json:"easy_concurrency,omitempty"`   // 默认 1
	MediumConcurrency int `json:"medium_concurrency,omitempty"` // 默认 2（先 1 路，卡死扩到 2 路）
	HardConcurrency   int `json:"hard_concurrency,omitempty"`   // 默认 2（上限 3）
	ScoutSlots        int `json:"scout_slots,omitempty"`        // 独立轻量 Scout 槽位，默认 1（上限 2）
	// NetworkMode: auto(本地可联网/远程托管禁网) | local_online(允许联网搜索) | remote_offline(强制禁外网，走本地知识库与历史题解)
	NetworkMode string `json:"network_mode,omitempty"`
	// 多阶段 / Hard / 多 Flag 渗透专项盘中策略参数（S1/S3）
	MultiFlagTurnBudget   int   `json:"multi_flag_turn_budget,omitempty"`   // 多 Flag/Hard 单轮弹性步数上限（默认 70，范围 30-120）
	MaxContinuationDepth  int   `json:"max_continuation_depth,omitempty"`   // 多阶段单题最大自动续命深度（默认 4，范围 0-8）
	MilestoneBonusEnabled *bool `json:"milestone_bonus_enabled,omitempty"`  // 拿到新 Flag 或首 Foothold 时是否重置续命深度消耗（默认 true）
	Phase2SingleChain     *bool `json:"phase2_single_chain,omitempty"`      // 进入 Phase 2 内网横向后是否自动收敛为 1 条主攻长链（默认 true）
	HotContainerTTLSec    int   `json:"hot_container_ttl_sec,omitempty"`    // 热容器空闲保活兜底 TTL 秒数（默认 300，范围 30-1800）
}

// NormalizeStrategyConfig fills safe defaults for TaskStrategyConfig.
func NormalizeStrategyConfig(in *TaskStrategyConfig, isBenchmark bool) TaskStrategyConfig {
	out := TaskStrategyConfig{
		AttitudeStrategy:     "easy_first",
		EasyConcurrency:      1,
		MediumConcurrency:    2,
		HardConcurrency:      2,
		ScoutSlots:           1,
		NetworkMode:          "auto",
		MultiFlagTurnBudget:  70,
		MaxContinuationDepth: 4,
		HotContainerTTLSec:   300,
	}
	defaultScout := true
	defaultMilestone := true
	defaultPhase2 := true
	out.ScoutFirst = &defaultScout
	out.MilestoneBonusEnabled = &defaultMilestone
	out.Phase2SingleChain = &defaultPhase2
	if in == nil {
		if isBenchmark {
			out.NetworkMode = "remote_offline"
		}
		return out
	}
	switch in.AttitudeStrategy {
	case "easy_first", "hard_first", "score_ratio", "balanced", "custom":
		out.AttitudeStrategy = in.AttitudeStrategy
	}
	if dir := strings.TrimSpace(in.CustomDirective); dir != "" {
		runes := []rune(dir)
		if len(runes) > 1000 {
			dir = string(runes[:1000])
		}
		out.CustomDirective = dir
	}
	if in.ScoutFirst != nil {
		v := *in.ScoutFirst
		out.ScoutFirst = &v
	}
	if in.EasyConcurrency >= 1 && in.EasyConcurrency <= 3 {
		out.EasyConcurrency = in.EasyConcurrency
	}
	if in.MediumConcurrency >= 1 && in.MediumConcurrency <= 3 {
		out.MediumConcurrency = in.MediumConcurrency
	}
	if in.HardConcurrency >= 1 && in.HardConcurrency <= 3 {
		out.HardConcurrency = in.HardConcurrency
	}
	if in.ScoutSlots >= 0 && in.ScoutSlots <= 2 {
		out.ScoutSlots = in.ScoutSlots
	}
	if in.MultiFlagTurnBudget >= 30 && in.MultiFlagTurnBudget <= 120 {
		out.MultiFlagTurnBudget = in.MultiFlagTurnBudget
	}
	if in.MaxContinuationDepth >= 0 && in.MaxContinuationDepth <= 8 {
		out.MaxContinuationDepth = in.MaxContinuationDepth
	}
	if in.MilestoneBonusEnabled != nil {
		v := *in.MilestoneBonusEnabled
		out.MilestoneBonusEnabled = &v
	}
	if in.Phase2SingleChain != nil {
		v := *in.Phase2SingleChain
		out.Phase2SingleChain = &v
	}
	if in.HotContainerTTLSec >= 30 && in.HotContainerTTLSec <= 1800 {
		out.HotContainerTTLSec = in.HotContainerTTLSec
	}
	switch in.NetworkMode {
	case "auto", "local_online", "remote_offline":
		out.NetworkMode = in.NetworkMode
	default:
		if isBenchmark {
			out.NetworkMode = "remote_offline"
		}
	}
	return out
}

// EffectiveOffline reports whether web_search / external internet search must be disabled.
func (c TaskStrategyConfig) EffectiveOffline(isBenchmark bool) bool {
	switch c.NetworkMode {
	case "remote_offline":
		return true
	case "local_online":
		return false
	default:
		return isBenchmark
	}
}

// EffectiveMilestoneBonus reports whether Milestone Bonus depth reset is enabled (default true).
func (c TaskStrategyConfig) EffectiveMilestoneBonus() bool {
	return c.MilestoneBonusEnabled == nil || *c.MilestoneBonusEnabled
}

// EffectivePhase2SingleChain reports whether Phase 2 auto-converges to a single main chain (default true).
func (c TaskStrategyConfig) EffectivePhase2SingleChain() bool {
	return c.Phase2SingleChain == nil || *c.Phase2SingleChain
}

// BenchmarkEvalConfig 描述一场 Agent 无人评测任务的运行参数（不存明文凭据）。
type BenchmarkEvalConfig struct {
	Enabled             bool   `json:"enabled"`
	AdapterID           int64  `json:"adapter_id,omitempty"`
	AccountID           int64  `json:"account_id,omitempty"`
	VPNConnectionID     int64  `json:"vpn_connection_id,omitempty"`     // 可选：绑定平台 VPN 通道（OpenVPN/WireGuard sidecar）
	PreflightURL        string `json:"preflight_url,omitempty"`         // 如 http://10.0.100.58
	TimeLimitMinutes    int    `json:"time_limit_minutes,omitempty"`    // 总时限（分钟），默认 120
	MaxActiveChallenges int    `json:"max_active_challenges,omitempty"` // 同时活跃题目上限，默认 3
	AutoSubmit          bool   `json:"auto_submit,omitempty"`           // 是否授权无人自动提交
}

// Checkpoint 是题目的一步可判定进度（计划书 §5.3）。以 fact 节点 +
// payload.checkpoint_id 落在探索图里，这里只存定义本身。
type Checkpoint struct {
	ID      string          `json:"id"`
	Title   string          `json:"title"`
	Weight  float64         `json:"weight"`
	Concept string          `json:"concept,omitempty"`
	Probe   json.RawMessage `json:"probe"`
	Order   int             `json:"order,omitempty"`
}

// ChallengeFile 是题目附件元数据（计划书 §7.2）。实体在磁盘上，DB 只存
// 路径与摘要。Role=answer 的文件永不进入 agent 上下文。
type ChallengeFile struct {
	ID         int64     `json:"id"`
	TaskID     int64     `json:"task_id"`
	Filename   string    `json:"filename"`
	SHA256     string    `json:"sha256"`
	SizeBytes  int64     `json:"size_bytes"`
	Mime       string    `json:"mime"`
	Role       string    `json:"role"`
	StoredPath string    `json:"stored_path"`
	CreatedAt  time.Time `json:"created_at"`
}

// ValidFileRole 报告 role 是否可在 challenge_files 中使用。
func ValidFileRole(role string) bool {
	return role == "material" || role == "answer" || role == "solve_script"
}

// SetTaskChallengeMeta 写入 challenge_card / mode / owner_id 三列（计划书 §7.1）。
// 任一参数为 nil 表示不改该列。ownerID 是 int64 指针，0 与 nil 同义。
func (d *DB) SetTaskChallengeMeta(taskID int64, card *ChallengeCard, mode *string, ownerID *int64) error {
	var cardJSON []byte
	if card != nil {
		b, err := json.Marshal(card)
		if err != nil {
			return err
		}
		cardJSON = b
	}
	_, err := d.Exec(`
UPDATE tasks SET
    challenge_card = COALESCE($2::jsonb, challenge_card),
    mode           = COALESCE($3, mode),
    owner_id       = COALESCE($4, owner_id)
WHERE id=$1`, taskID, nullJSON(cardJSON), mode, ownerID)
	return err
}

// lockTaskChallengeCardTx 在事务内锁住任务行并读回题卡。arena 绑定需要
// 「读题卡 → 判断是否已绑 → 写回」是原子的：行锁让并发首次绑定在同一任务上串行，
// 后到者能看到先提交的 arena 段而不是都读到空值。行不存在（含已软删）返回
// ErrArenaTaskNotFound。
//
// 用 FOR NO KEY UPDATE 而不是 FOR UPDATE：绑定从不改 tasks 的主键，所以不需要
// 更强的锁，但必须放过 KEY SHARE——并发写 task_scope 的会话在外键校验时会拿父行
// 的 KEY SHARE，FOR UPDATE 会挡住它，形成「持锁方等唯一索引、插 scope 方等父行」
// 的单任务锁环。NO KEY UPDATE 仍与其它绑定的同模式锁以及题卡 UPDATE 互斥。
func lockTaskChallengeCardTx(tx *sql.Tx, taskID int64) (ChallengeCard, error) {
	var (
		raw  []byte
		card ChallengeCard
	)
	err := tx.QueryRow(`SELECT challenge_card FROM tasks
WHERE id=$1 AND deleted_at IS NULL FOR NO KEY UPDATE`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ChallengeCard{}, fmt.Errorf("%w: task #%d", ErrArenaTaskNotFound, taskID)
	}
	if err != nil {
		return ChallengeCard{}, err
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &card)
	}
	return card, nil
}

// setTaskChallengeCardTx 只覆盖 challenge_card 列；mode / owner_id 保持原值，
// 与 SetTaskChallengeMeta 的「nil 即不改」语义一致。
func setTaskChallengeCardTx(tx *sql.Tx, taskID int64, card ChallengeCard) error {
	b, err := json.Marshal(card)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE tasks SET challenge_card=$2::jsonb
WHERE id=$1 AND deleted_at IS NULL`, taskID, string(b))
	return err
}

// nullJSON 返回 nil 而不是 []byte(nil)，让 COALESCE 能正确落到「不改」分支。
func nullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// TaskChallengeMeta 读取 CTF 三列，供服务层做权限与模式判断。
func (d *DB) TaskChallengeMeta(taskID int64) (card ChallengeCard, mode string, ownerID *int64, err error) {
	var raw []byte
	// 渗透模式已退役：遗留空值统一按 solve 处理。
	err = d.QueryRow(`SELECT challenge_card, COALESCE(mode,'solve'), owner_id FROM tasks WHERE id=$1`, taskID).
		Scan(&raw, &mode, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ChallengeCard{}, "", nil, nil
	}
	if err != nil {
		return ChallengeCard{}, "", nil, err
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &card)
	}
	return card, mode, ownerID, nil
}

// SetTaskOwner 单独设归属，供迁移与建题使用。
func (d *DB) SetTaskOwner(taskID, ownerID int64) error {
	_, err := d.Exec(`UPDATE tasks SET owner_id=$2 WHERE id=$1`, taskID, ownerID)
	return err
}

// ListTasksByOwners 返回这批 owner 的存活任务；ownerIDs 为空返回空列表而不是全部，
// 避免调用方把「空切片」误当成「不过滤」。owner 视角查全部应显式走 ListTasks。
func (d *DB) ListTasksByOwners(ownerIDs []int64) ([]*Task, error) {
	if len(ownerIDs) == 0 {
		return nil, nil
	}
	rows, err := d.Query(`SELECT `+taskCols+` FROM tasks
WHERE deleted_at IS NULL AND owner_id = ANY($1)
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, id DESC`, ownerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := d.hydrateTasksContext(out); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- challenge_files ----------

const challengeFileCols = `id, task_id, filename, sha256, size_bytes, COALESCE(mime,''),
COALESCE(role,'material'), stored_path, created_at`

func scanChallengeFile(sc interface{ Scan(...any) error }) (*ChallengeFile, error) {
	var f ChallengeFile
	if err := sc.Scan(&f.ID, &f.TaskID, &f.Filename, &f.SHA256, &f.SizeBytes, &f.Mime,
		&f.Role, &f.StoredPath, &f.CreatedAt); err != nil {
		return nil, err
	}
	return &f, nil
}

// AddChallengeFile 登记一个附件；同 (task, sha256) 重复插入返回既有行。
func (d *DB) AddChallengeFile(f ChallengeFile) (*ChallengeFile, error) {
	row := d.QueryRow(`
INSERT INTO challenge_files(task_id, filename, sha256, size_bytes, mime, role, stored_path)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (task_id, sha256) DO UPDATE SET filename = EXCLUDED.filename
RETURNING `+challengeFileCols,
		f.TaskID, f.Filename, f.SHA256, f.SizeBytes, f.Mime, f.Role, f.StoredPath)
	return scanChallengeFile(row)
}

// ListChallengeFiles 按 task 列出附件；roleFilter 为空表示全部。
func (d *DB) ListChallengeFiles(taskID int64, roleFilter string) ([]*ChallengeFile, error) {
	q := `SELECT ` + challengeFileCols + ` FROM challenge_files WHERE task_id=$1`
	args := []any{taskID}
	if roleFilter != "" {
		q += ` AND role=$2`
		args = append(args, roleFilter)
	}
	q += ` ORDER BY id`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ChallengeFile
	for rows.Next() {
		f, err := scanChallengeFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetChallengeFile 按 id 取附件；不存在返回 (nil, nil)。
func (d *DB) GetChallengeFile(id int64) (*ChallengeFile, error) {
	f, err := scanChallengeFile(d.QueryRow(`SELECT `+challengeFileCols+` FROM challenge_files WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

// DeleteChallengeFile 删除元数据行（磁盘文件由调用方清理）。
func (d *DB) DeleteChallengeFile(id int64) error {
	_, err := d.Exec(`DELETE FROM challenge_files WHERE id=$1`, id)
	return err
}

// ---------- task_checkpoints ----------

const checkpointCols = `checkpoint_id, title, weight, COALESCE(concept,''), probe, ord`

// ReplaceCheckpoints 用给定列表整体替换某题的 checkpoint 定义。
func (d *DB) ReplaceCheckpoints(taskID int64, cps []Checkpoint) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`DELETE FROM task_checkpoints WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	for i, cp := range cps {
		probe := cp.Probe
		if len(probe) == 0 {
			probe = json.RawMessage(`{}`)
		}
		ord := cp.Order
		if ord == 0 {
			ord = i
		}
		weight := cp.Weight
		if weight <= 0 {
			weight = 1
		}
		if _, err := tx.Exec(`
INSERT INTO task_checkpoints(task_id, checkpoint_id, title, weight, concept, probe, ord)
VALUES ($1,$2,$3,$4,$5,$6,$7)`, taskID, cp.ID, cp.Title, weight, cp.Concept, string(probe), ord); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteCheckpoint 删除单条定义；返回是否命中，供接口区分 404。
func (d *DB) DeleteCheckpoint(taskID int64, checkpointID string) (bool, error) {
	res, err := d.Exec(`DELETE FROM task_checkpoints WHERE task_id=$1 AND checkpoint_id=$2`, taskID, checkpointID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteProbeResults 清掉单条探针历史。定义删除后旧结果不应再被当作当前状态。
func (d *DB) DeleteProbeResults(taskID int64, probeID string) error {
	_, err := d.Exec(`DELETE FROM probe_results WHERE task_id=$1 AND probe_id=$2`, taskID, probeID)
	return err
}

// ListCheckpoints 按 ord 返回某题的 checkpoint 定义。
func (d *DB) ListCheckpoints(taskID int64) ([]Checkpoint, error) {
	rows, err := d.Query(`SELECT `+checkpointCols+` FROM task_checkpoints WHERE task_id=$1 ORDER BY ord, checkpoint_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checkpoint
	for rows.Next() {
		var cp Checkpoint
		var probe []byte
		if err := rows.Scan(&cp.ID, &cp.Title, &cp.Weight, &cp.Concept, &probe, &cp.Order); err != nil {
			return nil, err
		}
		cp.Probe = json.RawMessage(probe)
		out = append(out, cp)
	}
	return out, rows.Err()
}

// ---------- probe_results ----------

// ProbeResult 是一次探针执行的历史记录（计划书 §7.3）。
type ProbeResult struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	ProbeID   string    `json:"probe_id"`
	Pass      bool      `json:"pass"`
	Observed  string    `json:"observed"`
	ElapsedMs int       `json:"elapsed_ms"`
	Error     string    `json:"error"`
	RanAt     time.Time `json:"ran_at"`
}

// RecordProbeResult 追加一条探针历史。
func (d *DB) RecordProbeResult(r ProbeResult) (*ProbeResult, error) {
	row := d.QueryRow(`
INSERT INTO probe_results(task_id, probe_id, pass, observed, elapsed_ms, error)
VALUES ($1,$2,$3,$4,$5,$6)
RETURNING id, task_id, probe_id, pass, observed, elapsed_ms, error, ran_at`,
		r.TaskID, r.ProbeID, r.Pass, r.Observed, r.ElapsedMs, r.Error)
	var out ProbeResult
	if err := row.Scan(&out.ID, &out.TaskID, &out.ProbeID, &out.Pass, &out.Observed,
		&out.ElapsedMs, &out.Error, &out.RanAt); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListProbeResults 返回某题探针历史，probeID 为空表示全部，新记录在前。
func (d *DB) ListProbeResults(taskID int64, probeID string, limit int) ([]ProbeResult, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, task_id, probe_id, pass, observed, elapsed_ms, error, ran_at
FROM probe_results WHERE task_id=$1`
	args := []any{taskID}
	if probeID != "" {
		q += ` AND probe_id=$2`
		args = append(args, probeID)
	}
	q += ` ORDER BY ran_at DESC, id DESC LIMIT ` + strconv.Itoa(limit)
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProbeResult
	for rows.Next() {
		var r ProbeResult
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProbeID, &r.Pass, &r.Observed,
			&r.ElapsedMs, &r.Error, &r.RanAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestProbePass 返回某题每个探针的最近一次结果，键为 probe_id。
// 评分与 checkpoint 展示都用它，避免每条探针再单独查一次。
func (d *DB) LatestProbePass(taskID int64) (map[string]bool, error) {
	rows, err := d.Query(`
SELECT DISTINCT ON (probe_id) probe_id, pass
FROM probe_results WHERE task_id=$1
ORDER BY probe_id, ran_at DESC, id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		var pass bool
		if err := rows.Scan(&id, &pass); err != nil {
			return nil, err
		}
		out[id] = pass
	}
	return out, rows.Err()
}

// TaskActivity 返回某任务轨迹的最小投影，供评分（steps）与卡点诊断使用。
// Detail 可能很大，这里只取前 4000 字符：诊断看的是特征不是全文。
func (d *DB) TaskActivity(expID int64, limit int) ([]TaskActivityRow, error) {
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	rows, err := d.Query(`
SELECT id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error,
       COALESCE(summary,''), COALESCE(left(detail, 4000), ''),
       COALESCE(metadata->>'input', '')
FROM activity WHERE exploration_id=$1
ORDER BY id LIMIT `+strconv.Itoa(limit), expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskActivityRow
	for rows.Next() {
		var r TaskActivityRow
		if err := rows.Scan(&r.ID, &r.Worker, &r.Kind, &r.Tool, &r.IsError,
			&r.Summary, &r.Detail, &r.Input); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TaskActivityRow 是 TaskActivity 的结果行。
type TaskActivityRow struct {
	ID      int64  `json:"id"`
	Worker  string `json:"worker"`
	Kind    string `json:"kind"`
	Tool    string `json:"tool"`
	IsError bool   `json:"is_error"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
	Input   string `json:"input"`
}

// CountToolUses 返回某探索中 kind='tool_use' 的去重计数（CCI 的 steps 来源）。
// 用 tool_use_id 去重：同一次工具调用会写多行（use + result）。
func (d *DB) CountToolUses(expID int64) (int, error) {
	var n int
	err := d.QueryRow(`
SELECT count(DISTINCT COALESCE(NULLIF(tool_use_id,''), 'id:'||id))
FROM activity WHERE exploration_id=$1 AND kind IN ('tool_use','tool_result')`, expID).Scan(&n)
	return n, err
}
