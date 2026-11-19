package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

const (
	challengeModeSolve = "solve"
	challengeModeCoach = "coach"

	hintModeTeaching    = "teaching"
	hintModeHintsOnly   = "hints-only"
	hintModeCompetition = "competition"

	verifyModeManual = "manual"
	verifyModeAuto   = "auto"

	targetBlockPrefix = "[靶机地址] "
)

var reFlagLikeHint = regexp.MustCompile(`(?i)(flag|ctf)\{[^}\n]{1,200}\}`)

func validTaskMode(mode string) bool {
	return mode == "pentest" || mode == challengeModeSolve || mode == challengeModeCoach
}

func validHintMode(mode string) bool {
	return mode == hintModeTeaching || mode == hintModeHintsOnly || mode == hintModeCompetition
}

// normalizeVerifyMode 把空值收敛为 manual，并拒绝非 solve 模式下显式要求 auto。
// 返回空串 + error 表示请求非法；调用方把合法结果直接写回卡片。
func normalizeVerifyMode(mode, vm string) (string, error) {
	vm = strings.TrimSpace(vm)
	if vm == "" {
		return verifyModeManual, nil
	}
	if vm != verifyModeManual && vm != verifyModeAuto {
		return "", errors.New("verify_mode 只能是 manual / auto")
	}
	if vm == verifyModeAuto && mode != challengeModeSolve {
		return "", errors.New("自动验证仅 solve 模式可用")
	}
	return vm, nil
}

func flagSHA256(flag string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(flag)))
	return hex.EncodeToString(sum[:])
}

func validFlagHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for _, c := range hash {
		if !('0' <= c && c <= '9') && !('a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// injectTargetBlock 把靶机地址放到题面最前面，供 planner/worker 第一眼看到；
// 重复调用不会叠加。地址为空时原样返回。
func injectTargetBlock(description, conn string) string {
	conn = strings.TrimSpace(conn)
	if conn == "" || strings.HasPrefix(strings.TrimSpace(description), targetBlockPrefix) {
		return description
	}
	return targetBlockPrefix + conn + "\n\n" + description
}

// resolveVerifyMode 处理「本次请求没有显式给 verify_mode」的两种情况：
// 老卡按默认 manual；卡片里存着 auto 但模式已切走 solve 时随模式回落 manual。
func resolveVerifyMode(mode, current, explicit string) (string, error) {
	if explicit != "" {
		return normalizeVerifyMode(mode, explicit)
	}
	vm, err := normalizeVerifyMode(mode, current)
	if err != nil {
		return verifyModeManual, nil
	}
	return vm, nil
}

func validateCheckpoints(cps []db.Checkpoint) error {
	seen := map[string]bool{}
	for _, cp := range cps {
		id := strings.TrimSpace(cp.ID)
		if id == "" {
			return errors.New("checkpoint 缺少 id")
		}
		if seen[id] {
			return fmt.Errorf("checkpoint id %q 重复", id)
		}
		seen[id] = true
		if len(cp.Probe) > 0 {
			if _, err := probe.Parse(cp.Probe); err != nil {
				return fmt.Errorf("checkpoint %s 的探针无效: %w", id, err)
			}
		}
	}
	return nil
}

// checkpointsContainPredicate 报告任一 checkpoint 是否携带 predicate 探针。
// 只看 type 字段；probe 合法性由 validateCheckpoints / probe.Parse 负责。
func checkpointsContainPredicate(cps []db.Checkpoint) bool {
	for _, cp := range cps {
		if len(cp.Probe) == 0 {
			continue
		}
		var p struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(cp.Probe, &p); err == nil && p.Type == probe.TypePredicate {
			return true
		}
	}
	return false
}

// ensurePredicateAuthor：predicate 探针以服务器进程权限执行任意 shell，
// 作者权限收紧到 owner-only（去上游计划 §8.3 方案 A，与 plan 006 管理面同口径）。
func (s *Server) ensurePredicateAuthor(w http.ResponseWriter, r *http.Request) bool {
	if v, ok := viewerFrom(r); ok && v.isOwner() {
		return true
	}
	writeErr(w, http.StatusForbidden, "仅 owner 可编写 predicate 探针")
	return false
}

// autoFlagCheckpoint 在已给 flag 时保证题目有一条 flag_match 探针。已有
// flag_match 时只同步哈希，不新增；ID 顺序固定为 flag → flag_verify，
// 避免覆盖用户自定义 checkpoint。
func autoFlagCheckpoint(cps []db.Checkpoint, flagHash string) ([]db.Checkpoint, error) {
	if flagHash == "" {
		return cps, nil
	}
	out := append([]db.Checkpoint(nil), cps...)
	for i, cp := range out {
		if len(cp.Probe) == 0 {
			continue
		}
		p, err := probe.Parse(cp.Probe)
		if err != nil {
			return nil, fmt.Errorf("checkpoint %s 的探针无效: %w", cp.ID, err)
		}
		if p.Type != probe.TypeFlagMatch {
			continue
		}
		// 重新设置 flag 时判定依据必须跟着换，否则旧哈希会一直拒绝新 flag。
		if got, _ := p.Spec["expected_sha256"].(string); got == flagHash {
			return out, nil
		}
		if p.Spec == nil {
			p.Spec = map[string]any{}
		}
		p.Spec["expected_sha256"] = flagHash
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		out[i].Probe = raw
		return out, nil
	}
	used := map[string]bool{}
	maxOrder := 0
	for _, cp := range out {
		used[cp.ID] = true
		if cp.Order > maxOrder {
			maxOrder = cp.Order
		}
	}
	id := "flag"
	if used[id] {
		id = "flag_verify"
	}
	if used[id] {
		return nil, errors.New("checkpoint id flag / flag_verify 均已被占用，无法自动添加 flag checkpoint")
	}
	raw, err := json.Marshal(map[string]any{
		"id": id, "type": probe.TypeFlagMatch,
		"spec": map[string]any{"expected_sha256": flagHash},
	})
	if err != nil {
		return nil, err
	}
	return append(out, db.Checkpoint{
		ID: id, Title: "提交 flag", Weight: 1, Order: maxOrder + 1, Probe: raw,
	}), nil
}

// normalizeConnectionInfo 把连接信息收敛成写库的统一形态：`nc host port` →
// `host:port`（IPv6 补方括号）；URL / 已是 host:port / 纯 host 只去首尾空白。
func normalizeConnectionInfo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	m := reNC.FindStringSubmatch(raw)
	if m == nil {
		return raw
	}
	host := strings.Trim(strings.ToLower(m[1]), "[]")
	port := portOr(m[2], 0)
	if host == "" || port <= 0 {
		return raw
	}
	if strings.Contains(host, ":") {
		return fmt.Sprintf("[%s]:%d", host, port)
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// connectionTarget 只从连接信息里提取主机；空连接信息不算错误。
// loopback 用 probe.AllowedTarget 判定，保证「本机免声明」与探针侧同源。
func connectionTarget(conn string) (host string, loopback bool, err error) {
	conn = strings.TrimSpace(conn)
	if conn == "" {
		return "", false, nil
	}
	_, host, _, ok := parseTarget(conn)
	if !ok || host == "" {
		return "", false, fmt.Errorf("无法从 %q 解析出靶机主机", conn)
	}
	return host, probe.AllowedTarget(host, nil), nil
}

func scopeForHost(host string) (kind, value string) {
	if net.ParseIP(strings.Trim(host, "[]")) != nil {
		return "ip", host
	}
	return "subdomain", host
}

func taskScopeAllowValues(rows []db.TaskScope) []string {
	out := make([]string, 0, len(rows)*2)
	for _, row := range rows {
		if row.Domain != "" {
			out = append(out, row.Domain)
		}
		if row.Net != "" {
			out = append(out, row.Net)
		}
		if row.Value != "" {
			out = append(out, row.Value)
		}
	}
	return out
}

// taskSeedText 让 seed() 一定能看到靶机地址：老任务描述里没有目标块时补一份。
func taskSeedText(task *Task, card db.ChallengeCard) string {
	text := strings.TrimSpace(task.Description + "\n" + task.Goal)
	if conn := strings.TrimSpace(card.ConnectionInfo); conn != "" && !strings.Contains(text, conn) {
		text += "\n" + targetBlockPrefix + conn
	}
	return text
}

// isChallengeManager：owner 全通；coach 只能管理自己可见（被指派学员）的任务；
// trainee 永远不是管理者。
func (s *Server) isChallengeManager(r *http.Request, taskID int64) bool {
	v, ok := viewerFrom(r)
	if !ok {
		return false
	}
	if v.isOwner() {
		return true
	}
	return v.Role == db.RoleCoach && s.canAccessTask(r, taskID)
}

type hintHistoryItem struct {
	ID        int64     `json:"id"`
	Level     int       `json:"level"`
	Text      string    `json:"text"`
	Unlocks   []string  `json:"unlocks"`
	CreatedAt time.Time `json:"created_at"`
}

// hintHistory 永远返回非 nil 切片，保证接口输出 [] 而不是 null。
func (s *Server) hintHistory(task *Task) []hintHistoryItem {
	out := make([]hintHistoryItem, 0)
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return out
	}
	nodes, err := exp.ListByKind(db.KindHint, 1000)
	if err != nil {
		return out
	}
	out = make([]hintHistoryItem, 0, len(nodes))
	for _, n := range nodes {
		if n.State != "consumed" {
			continue
		}
		var payload struct {
			Text    string   `json:"text"`
			Level   int      `json:"level"`
			Unlocks []string `json:"unlocks"`
		}
		if json.Unmarshal(n.Payload, &payload) != nil {
			continue
		}
		if payload.Level <= 0 {
			payload.Level = 1
		}
		unlocks := payload.Unlocks
		if unlocks == nil {
			unlocks = []string{}
		}
		out = append(out, hintHistoryItem{
			ID: n.ID, Level: payload.Level, Text: payload.Text,
			Unlocks: unlocks, CreatedAt: n.CreatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
