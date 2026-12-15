package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	bareChallengeCodeRe    = regexp.MustCompile(`(?i)^([a-z][a-z0-9]{0,12}-[0-9]{1,4})$`)
	extractChallengeCodeRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9]{0,12}-[0-9]{1,4})\b`)
	nonChallengeCodePrefix = map[string]bool{
		"utf": true, "sha": true, "md": true, "aes": true, "rsa": true, "des": true,
		"http": true, "https": true, "tls": true, "ssl": true, "cve": true, "cwe": true,
		"rfc": true, "iso": true, "jwt": true, "base": true, "php": true, "py": true,
		"win": true, "x86": true, "arm": true, "amd": true, "v1": true, "v2": true,
		"pw": true, "step": true, "phase": true, "flag": true, "port": true,
	}
	nonChallengeBareKeys = map[string]bool{
		"default": true, "intent": true, "worker": true, "planner": true,
		"mainagent": true, "scout": true, "solver": true, "unknown": true,
	}
)

// NormalizeChallengeKey 统一归一化题目 key（修复 a-13 vs chal:a-13 与 Planner 漏传 challenge_key 导致的热容器重启/账本分裂）：
// - 裸题号（如 a-13、b-01、bctf2026-16）自动规范为 "chal:<lowercase>"；
// - 过滤掉 "intent"/"worker"/"default" 等非题号占位词，自动回退从 fallbackText 提取题号；
// - 已有 "chal:" / "task:" 前缀或其他有效语义键保留规范形式。
func NormalizeChallengeKey(raw, fallbackText string) string {
	ck := strings.TrimSpace(raw)
	if nonChallengeBareKeys[strings.ToLower(ck)] {
		ck = ""
	}
	if ck != "" {
		low := strings.ToLower(ck)
		if strings.HasPrefix(low, "chal:") {
			rest := strings.TrimSpace(strings.TrimPrefix(low, "chal:"))
			if rest != "" {
				return "chal:" + rest
			}
		}
		if bareChallengeCodeRe.MatchString(low) {
			prefix := strings.SplitN(low, "-", 2)[0]
			if !nonChallengeCodePrefix[prefix] {
				return "chal:" + low
			}
		}
		return ck
	}
	if fb := strings.TrimSpace(fallbackText); fb != "" {
		matches := extractChallengeCodeRe.FindAllStringSubmatch(fb, -1)
		for _, m := range matches {
			if len(m) < 2 {
				continue
			}
			cand := strings.ToLower(m[1])
			prefix := strings.SplitN(cand, "-", 2)[0]
			if nonChallengeCodePrefix[prefix] {
				continue
			}
			return "chal:" + cand
		}
	}
	return ""
}

// ChallengePhase 表示多阶段渗透题目的当前推进阶段（S2/S3）。
const (
	ChallengePhaseReconEntry      = "recon_entry"      // Phase 1：外网破口阶段（允许 2 路异构赛马）
	ChallengePhaseIntranetLateral = "intranet_lateral" // Phase 2：已拿 Foothold/首 Flag，进入内网横向与多 Flag 收割（收敛 1 条主攻长链）
	ChallengePhaseCompleted       = "completed"        // 全部 Flag 槽位已收齐
)

// FootholdEntry 记录一个已控入口/立足点（Webshell / SSH / RCE / DB 等）。
type FootholdEntry struct {
	ID          string `json:"id"`
	Host        string `json:"host"`
	AccessKind  string `json:"access_kind"`            // webshell | ssh | rce | db | panel | other
	Endpoint    string `json:"endpoint,omitempty"`     // URL / 路径 / 端口
	Note        string `json:"note,omitempty"`         // 利用方式或权限说明
	ReproScript string `json:"repro_script,omitempty"` // 恢复脚本路径（如 /work/chal_b-03/foothold.sh）
	Active      bool   `json:"active"`
	AddedBy     string `json:"added_by,omitempty"` // worker | human
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// CredEntry 记录靶场内网有效凭据（仅同任务隔离可见，前端默认遮蔽）。
type CredEntry struct {
	ID        string `json:"id"`
	Host      string `json:"host,omitempty"`
	Service   string `json:"service,omitempty"` // ssh | http | mysql | oa | smb | other
	Username  string `json:"username,omitempty"`
	Secret    string `json:"secret,omitempty"` // password / token / cookie / key path
	Kind      string `json:"kind,omitempty"`   // password | cookie | token | ssh_key
	Note      string `json:"note,omitempty"`
	AddedBy   string `json:"added_by,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// TunnelEntry 记录活跃的代理或端口转发隧道。
type TunnelEntry struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`                  // socks5 | ssh_dynamic | chisel | gost | port_forward
	LocalAddr  string `json:"local_addr"`            // 如 127.0.0.1:1080
	TargetCIDR string `json:"target_cidr,omitempty"` // 可达内网网段，如 172.20.0.0/24
	Note       string `json:"note,omitempty"`
	Active     bool   `json:"active"`
	AddedBy    string `json:"added_by,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// IntranetHostEntry 记录已发现的内网主机与服务。
type IntranetHostEntry struct {
	IP       string `json:"ip"`
	Hostname string `json:"hostname,omitempty"`
	Ports    string `json:"ports,omitempty"`
	Services string `json:"services,omitempty"`
	Note     string `json:"note,omitempty"`
}

// ChallengeMetrics 记录单题多阶段渗透效能审计指标（供前端效能审计卡展示）。
type ChallengeMetrics struct {
	HotReuses         int `json:"hot_reuses"`
	ContainerRestarts int `json:"container_restarts"`
	AutoContinuations int `json:"auto_continuations"`
	MilestoneBonuses  int `json:"milestone_bonuses"`
	CircuitBreaks     int `json:"circuit_breaks"`
	Phase1Turns       int `json:"phase1_turns"`
	Phase2Turns       int `json:"phase2_turns"`
}

// TaskChallengeState 是题目级「活态战果账本」（S2）。
type TaskChallengeState struct {
	TaskID       int64               `json:"task_id"`
	ChallengeKey string              `json:"challenge_key"`
	Phase        string              `json:"phase"`
	FlagsSolved  int                 `json:"flags_solved"`
	FlagsTotal   int                 `json:"flags_total"`
	HotContainer bool                `json:"hot_container"`
	ReproScript  string              `json:"repro_script,omitempty"`
	// ActiveProfiles 记录本题已激活的能力域 Profile（pentest / binary，D2 热切账本）；
	// 读取时映射自 task_challenge_state.active_profiles TEXT[]。
	ActiveProfiles []string            `json:"active_profiles,omitempty"`
	Footholds      []FootholdEntry     `json:"footholds"`
	Creds          []CredEntry         `json:"creds"`
	Tunnels        []TunnelEntry       `json:"tunnels"`
	Hosts          []IntranetHostEntry `json:"hosts"`
	Metrics        ChallengeMetrics    `json:"metrics"`
	UpdatedAt      time.Time           `json:"updated_at"`
}

// FootholdPatch 描述 Worker 或人工向战果账本增量写入的内容。
type FootholdPatch struct {
	Phase       string              `json:"phase,omitempty"`
	ReproScript string              `json:"repro_script,omitempty"`
	Footholds   []FootholdEntry     `json:"footholds,omitempty"`
	Creds       []CredEntry         `json:"creds,omitempty"`
	Tunnels     []TunnelEntry       `json:"tunnels,omitempty"`
	Hosts       []IntranetHostEntry `json:"hosts,omitempty"`
	AddedBy     string              `json:"added_by,omitempty"`
}

// ChallengeStateManualPatch 描述前端人工纠偏请求（S4）。
// ActiveProfiles 非 nil 时整体覆写本题的 active_profiles（只接受 pentest / binary）。
type ChallengeStateManualPatch struct {
	Phase              string              `json:"phase,omitempty"`
	ReproScript        *string             `json:"repro_script,omitempty"`
	ActiveProfiles     *[]string           `json:"active_profiles,omitempty"`
	ToggleTunnelID     string              `json:"toggle_tunnel_id,omitempty"`
	ToggleTunnelActive *bool               `json:"toggle_tunnel_active,omitempty"`
	ToggleFootholdID   string              `json:"toggle_foothold_id,omitempty"`
	ToggleFootholdAct  *bool               `json:"toggle_foothold_active,omitempty"`
	AddFoothold        *FootholdEntry      `json:"add_foothold,omitempty"`
	AddCred            *CredEntry          `json:"add_cred,omitempty"`
	AddTunnel          *TunnelEntry        `json:"add_tunnel,omitempty"`
	AddHost            *IntranetHostEntry  `json:"add_host,omitempty"`
}

func defaultTaskChallengeState(taskID int64, ck string) *TaskChallengeState {
	return &TaskChallengeState{
		TaskID:         taskID,
		ChallengeKey:   strings.TrimSpace(ck),
		Phase:          ChallengePhaseReconEntry,
		ActiveProfiles: []string{},
		Footholds:      []FootholdEntry{},
		Creds:          []CredEntry{},
		Tunnels:        []TunnelEntry{},
		Hosts:          []IntranetHostEntry{},
		UpdatedAt:      time.Now().UTC(),
	}
}

func scanTaskChallengeState(row interface {
	Scan(dest ...any) error
}) (*TaskChallengeState, error) {
	var st TaskChallengeState
	var fhRaw, credRaw, tunRaw, hostRaw, metRaw, apRaw []byte
	if err := row.Scan(
		&st.TaskID, &st.ChallengeKey, &st.Phase, &st.FlagsSolved, &st.FlagsTotal,
		&st.HotContainer, &st.ReproScript, &fhRaw, &credRaw, &tunRaw, &hostRaw, &metRaw, &apRaw, &st.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if st.Phase == "" {
		st.Phase = ChallengePhaseReconEntry
	}
	_ = json.Unmarshal(fhRaw, &st.Footholds)
	_ = json.Unmarshal(credRaw, &st.Creds)
	_ = json.Unmarshal(tunRaw, &st.Tunnels)
	_ = json.Unmarshal(hostRaw, &st.Hosts)
	_ = json.Unmarshal(metRaw, &st.Metrics)
	_ = json.Unmarshal(apRaw, &st.ActiveProfiles)
	if st.Footholds == nil {
		st.Footholds = []FootholdEntry{}
	}
	if st.Creds == nil {
		st.Creds = []CredEntry{}
	}
	if st.Tunnels == nil {
		st.Tunnels = []TunnelEntry{}
	}
	if st.Hosts == nil {
		st.Hosts = []IntranetHostEntry{}
	}
	if st.ActiveProfiles == nil {
		st.ActiveProfiles = []string{}
	}
	return &st, nil
}

// GetTaskChallengeState 读取单题的活态战果账本；不存在返回 (nil, nil)。
func (d *DB) GetTaskChallengeState(taskID int64, challengeKey string) (*TaskChallengeState, error) {
	ck := NormalizeChallengeKey(challengeKey, "")
	if ck == "" {
		ck = strings.TrimSpace(challengeKey)
	}
	if taskID <= 0 || ck == "" {
		return nil, nil
	}
	st, err := scanTaskChallengeState(d.QueryRow(`
SELECT task_id, challenge_key, phase, flags_solved, flags_total, hot_container,
       COALESCE(repro_script, ''), footholds, creds, tunnels, hosts, metrics,
       COALESCE(array_to_json(active_profiles)::text, '[]'), updated_at
  FROM task_challenge_state
 WHERE task_id = $1 AND challenge_key = $2`, taskID, ck))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return st, err
}

// ListTaskChallengeStates 列出某任务下所有题目的活态战果账本（按更新时间倒序）。
func (d *DB) ListTaskChallengeStates(taskID int64) ([]*TaskChallengeState, error) {
	if taskID <= 0 {
		return []*TaskChallengeState{}, nil
	}
	rows, err := d.Query(`
SELECT task_id, challenge_key, phase, flags_solved, flags_total, hot_container,
       COALESCE(repro_script, ''), footholds, creds, tunnels, hosts, metrics,
       COALESCE(array_to_json(active_profiles)::text, '[]'), updated_at
  FROM task_challenge_state
 WHERE task_id = $1
 ORDER BY updated_at DESC, challenge_key ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TaskChallengeState{}
	for rows.Next() {
		st, err := scanTaskChallengeState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// UpsertTaskChallengeState 幂等写入/更新单题活态战果账本。
func (d *DB) UpsertTaskChallengeState(st *TaskChallengeState) error {
	if st == nil || st.TaskID <= 0 || strings.TrimSpace(st.ChallengeKey) == "" {
		return fmt.Errorf("invalid task_challenge_state key")
	}
	if norm := NormalizeChallengeKey(st.ChallengeKey, ""); norm != "" {
		st.ChallengeKey = norm
	}
	if st.Phase == "" {
		st.Phase = ChallengePhaseReconEntry
	}
	fhRaw, _ := json.Marshal(st.Footholds)
	credRaw, _ := json.Marshal(st.Creds)
	tunRaw, _ := json.Marshal(st.Tunnels)
	hostRaw, _ := json.Marshal(st.Hosts)
	metRaw, _ := json.Marshal(st.Metrics)
	_, err := d.Exec(`
INSERT INTO task_challenge_state(
    task_id, challenge_key, phase, flags_solved, flags_total, hot_container,
    repro_script, footholds, creds, tunnels, hosts, metrics, active_profiles, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,
    COALESCE(string_to_array(NULLIF($13,''), ','), '{}'::text[]), now())
ON CONFLICT (task_id, challenge_key) DO UPDATE SET
    phase         = EXCLUDED.phase,
    flags_solved  = EXCLUDED.flags_solved,
    flags_total   = EXCLUDED.flags_total,
    hot_container = EXCLUDED.hot_container,
    repro_script  = EXCLUDED.repro_script,
    footholds     = EXCLUDED.footholds,
    creds         = EXCLUDED.creds,
    tunnels       = EXCLUDED.tunnels,
    hosts         = EXCLUDED.hosts,
    metrics       = EXCLUDED.metrics,
    active_profiles = EXCLUDED.active_profiles,
    updated_at    = now()`,
		st.TaskID, strings.TrimSpace(st.ChallengeKey), st.Phase, st.FlagsSolved, st.FlagsTotal,
		st.HotContainer, strings.TrimSpace(st.ReproScript),
		string(fhRaw), string(credRaw), string(tunRaw), string(hostRaw), string(metRaw),
		strings.Join(st.ActiveProfiles, ","))
	return err
}

func makeItemID(prefix string, parts ...string) string {
	var clean []string
	for _, p := range parts {
		if s := strings.TrimSpace(strings.ToLower(p)); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	id := prefix + ":" + strings.Join(clean, "|")
	if len(id) > 120 {
		id = id[:120]
	}
	return id
}

// MergeChallengeFoothold 将增量战果合并进 task_challenge_state；若新增有效 foothold 且当前处于
// recon_entry，自动跃迁到 intranet_lateral。返回更新后的账本以及本次是否发生了首次 foothold 跃迁。
func (d *DB) MergeChallengeFoothold(taskID int64, challengeKey string, patch FootholdPatch) (*TaskChallengeState, bool, error) {
	ck := NormalizeChallengeKey(challengeKey, "")
	if ck == "" {
		ck = strings.TrimSpace(challengeKey)
	}
	if taskID <= 0 || ck == "" {
		return nil, false, fmt.Errorf("task_id 与 challenge_key 不能为空")
	}
	st, err := d.GetTaskChallengeState(taskID, ck)
	if err != nil {
		return nil, false, err
	}
	if st == nil {
		st = defaultTaskChallengeState(taskID, ck)
	}
	prevPhase := st.Phase
	nowStr := time.Now().UTC().Format(time.RFC3339)
	addedBy := strings.TrimSpace(patch.AddedBy)
	if addedBy == "" {
		addedBy = "worker"
	}

	if rs := strings.TrimSpace(patch.ReproScript); rs != "" {
		st.ReproScript = rs
	}

	// 合并 Footholds（按 Host + AccessKind + Endpoint 去重覆盖）。
	for _, f := range patch.Footholds {
		f.Host = strings.TrimSpace(f.Host)
		f.AccessKind = strings.TrimSpace(f.AccessKind)
		f.Endpoint = strings.TrimSpace(f.Endpoint)
		if f.Host == "" && f.Endpoint == "" {
			continue
		}
		if f.ID == "" {
			f.ID = makeItemID("fh", f.Host, f.AccessKind, f.Endpoint)
		}
		f.Active = true
		if f.AddedBy == "" {
			f.AddedBy = addedBy
		}
		f.UpdatedAt = nowStr
		if f.ReproScript != "" && st.ReproScript == "" {
			st.ReproScript = f.ReproScript
		}
		replaced := false
		for i := range st.Footholds {
			if st.Footholds[i].ID == f.ID {
				st.Footholds[i] = f
				replaced = true
				break
			}
		}
		if !replaced && len(st.Footholds) < 32 {
			st.Footholds = append(st.Footholds, f)
		}
	}

	// 合并 Creds（按 Host + Service + Username + Kind 去重）。
	for _, c := range patch.Creds {
		c.Host = strings.TrimSpace(c.Host)
		c.Service = strings.TrimSpace(c.Service)
		c.Username = strings.TrimSpace(c.Username)
		c.Secret = strings.TrimSpace(c.Secret)
		if c.Username == "" && c.Secret == "" {
			continue
		}
		if c.ID == "" {
			c.ID = makeItemID("cred", c.Host, c.Service, c.Username, c.Kind)
		}
		if c.AddedBy == "" {
			c.AddedBy = addedBy
		}
		c.UpdatedAt = nowStr
		replaced := false
		for i := range st.Creds {
			if st.Creds[i].ID == c.ID {
				st.Creds[i] = c
				replaced = true
				break
			}
		}
		if !replaced && len(st.Creds) < 64 {
			st.Creds = append(st.Creds, c)
		}
	}

	// 合并 Tunnels（按 LocalAddr + Kind 去重）。
	for _, t := range patch.Tunnels {
		t.Kind = strings.TrimSpace(t.Kind)
		t.LocalAddr = strings.TrimSpace(t.LocalAddr)
		if t.LocalAddr == "" {
			continue
		}
		if t.ID == "" {
			t.ID = makeItemID("tun", t.Kind, t.LocalAddr)
		}
		t.Active = true
		if t.AddedBy == "" {
			t.AddedBy = addedBy
		}
		t.UpdatedAt = nowStr
		replaced := false
		for i := range st.Tunnels {
			if st.Tunnels[i].ID == t.ID {
				st.Tunnels[i] = t
				replaced = true
				break
			}
		}
		if !replaced && len(st.Tunnels) < 16 {
			st.Tunnels = append(st.Tunnels, t)
		}
	}

	// 合并 Intranet Hosts（按 IP 去重）。
	for _, h := range patch.Hosts {
		h.IP = strings.TrimSpace(h.IP)
		if h.IP == "" {
			continue
		}
		replaced := false
		for i := range st.Hosts {
			if st.Hosts[i].IP == h.IP {
				if h.Hostname != "" {
					st.Hosts[i].Hostname = h.Hostname
				}
				if h.Ports != "" {
					st.Hosts[i].Ports = h.Ports
				}
				if h.Services != "" {
					st.Hosts[i].Services = h.Services
				}
				if h.Note != "" {
					st.Hosts[i].Note = h.Note
				}
				replaced = true
				break
			}
		}
		if !replaced && len(st.Hosts) < 64 {
			st.Hosts = append(st.Hosts, h)
		}
	}

	// 自动阶段跃迁：有任意活跃 Foothold 或隧道时，从 recon_entry 推进到 intranet_lateral。
	if p := strings.TrimSpace(patch.Phase); p == ChallengePhaseReconEntry || p == ChallengePhaseIntranetLateral || p == ChallengePhaseCompleted {
		st.Phase = p
	} else if st.Phase == ChallengePhaseReconEntry && (len(st.Footholds) > 0 || len(st.Tunnels) > 0 || st.FlagsSolved > 0) {
		st.Phase = ChallengePhaseIntranetLateral
	}

	if err := d.UpsertTaskChallengeState(st); err != nil {
		return nil, false, err
	}
	gainedFirstFoothold := prevPhase == ChallengePhaseReconEntry && st.Phase == ChallengePhaseIntranetLateral
	return st, gainedFirstFoothold, nil
}

// PatchTaskChallengeState 执行前端人工纠偏（标记隧道/Foothold 失效、补充凭据/主机、切换阶段）。
func (d *DB) PatchTaskChallengeState(taskID int64, challengeKey string, req ChallengeStateManualPatch) (*TaskChallengeState, error) {
	ck := NormalizeChallengeKey(challengeKey, "")
	if ck == "" {
		ck = strings.TrimSpace(challengeKey)
	}
	if taskID <= 0 || ck == "" {
		return nil, fmt.Errorf("task_id 与 challenge_key 不能为空")
	}
	st, err := d.GetTaskChallengeState(taskID, ck)
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = defaultTaskChallengeState(taskID, ck)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)

	if req.Phase != "" {
		switch req.Phase {
		case ChallengePhaseReconEntry, ChallengePhaseIntranetLateral, ChallengePhaseCompleted:
			st.Phase = req.Phase
		default:
			return nil, fmt.Errorf("非法 phase: %q", req.Phase)
		}
	}
	if req.ReproScript != nil {
		st.ReproScript = strings.TrimSpace(*req.ReproScript)
	}
	if req.ActiveProfiles != nil {
		// 整体覆写（去重 + 只保留 pentest/binary），与 RecordChallengeProfile 的增量
		// array_append 互补：人工纠偏以最后一次显式清单为准。
		seen := map[string]bool{}
		merged := []string{}
		for _, p := range *req.ActiveProfiles {
			p = strings.ToLower(strings.TrimSpace(p))
			if (p != "pentest" && p != "binary") || seen[p] {
				continue
			}
			seen[p] = true
			merged = append(merged, p)
		}
		st.ActiveProfiles = merged
	}
	if req.ToggleTunnelID != "" && req.ToggleTunnelActive != nil {
		for i := range st.Tunnels {
			if st.Tunnels[i].ID == req.ToggleTunnelID {
				st.Tunnels[i].Active = *req.ToggleTunnelActive
				st.Tunnels[i].UpdatedAt = nowStr
			}
		}
	}
	if req.ToggleFootholdID != "" && req.ToggleFootholdAct != nil {
		for i := range st.Footholds {
			if st.Footholds[i].ID == req.ToggleFootholdID {
				st.Footholds[i].Active = *req.ToggleFootholdAct
				st.Footholds[i].UpdatedAt = nowStr
			}
		}
	}

	// 若有新增项，复用 Merge 逻辑保证去重与字段规范化。
	var mp FootholdPatch
	mp.AddedBy = "human"
	if req.AddFoothold != nil {
		mp.Footholds = append(mp.Footholds, *req.AddFoothold)
	}
	if req.AddCred != nil {
		mp.Creds = append(mp.Creds, *req.AddCred)
	}
	if req.AddTunnel != nil {
		mp.Tunnels = append(mp.Tunnels, *req.AddTunnel)
	}
	if req.AddHost != nil {
		mp.Hosts = append(mp.Hosts, *req.AddHost)
	}
	if err := d.UpsertTaskChallengeState(st); err != nil {
		return nil, err
	}
	if len(mp.Footholds) > 0 || len(mp.Creds) > 0 || len(mp.Tunnels) > 0 || len(mp.Hosts) > 0 {
		updated, _, err := d.MergeChallengeFoothold(taskID, ck, mp)
		return updated, err
	}
	return st, nil
}

// RecordChallengeMetric 累加单题多阶段效能审计指标并同步热容器/Flag 进度。
func (d *DB) RecordChallengeMetric(taskID int64, challengeKey string, delta ChallengeMetrics, hotContainer *bool, flagsSolved, flagsTotal *int) error {
	ck := NormalizeChallengeKey(challengeKey, "")
	if ck == "" {
		ck = strings.TrimSpace(challengeKey)
	}
	if taskID <= 0 || ck == "" {
		return nil
	}
	st, err := d.GetTaskChallengeState(taskID, ck)
	if err != nil {
		return err
	}
	if st == nil {
		st = defaultTaskChallengeState(taskID, ck)
	}
	st.Metrics.HotReuses += delta.HotReuses
	st.Metrics.ContainerRestarts += delta.ContainerRestarts
	st.Metrics.AutoContinuations += delta.AutoContinuations
	st.Metrics.MilestoneBonuses += delta.MilestoneBonuses
	st.Metrics.CircuitBreaks += delta.CircuitBreaks
	st.Metrics.Phase1Turns += delta.Phase1Turns
	st.Metrics.Phase2Turns += delta.Phase2Turns
	if hotContainer != nil {
		st.HotContainer = *hotContainer
	}
	if flagsTotal != nil && *flagsTotal > st.FlagsTotal {
		st.FlagsTotal = *flagsTotal
	}
	if flagsSolved != nil && *flagsSolved > st.FlagsSolved {
		st.FlagsSolved = *flagsSolved
		if st.FlagsTotal > 0 && st.FlagsSolved >= st.FlagsTotal {
			st.Phase = ChallengePhaseCompleted
		} else if st.Phase == ChallengePhaseReconEntry && st.FlagsSolved > 0 {
			st.Phase = ChallengePhaseIntranetLateral
		}
	}
	return d.UpsertTaskChallengeState(st)
}
