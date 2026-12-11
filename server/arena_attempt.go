package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
)

// Cyber Arena attempt 装配层（计划 §3.4 / §4）：把平台账号解析成 typed client，
// 并把平台声明的接入端点收敛成 task_scope 范围行。不做 HTTP 编解码（那是
// platform/arena）也不做持久化（那是 db）。

// arenaClientFactoryFunc 供测试注入关闭限频的 client（arena.Client.MinInterval=0）。
// 生产路径为空，走 arena.New 默认 200ms 间隔。
type arenaClientFactoryFunc func(baseURL, token string) *arena.Client

var (
	errPlatformNotArena = platformLocalErr("该平台账号不是 Arena 账号")
)

// isArenaAccount 只认 adapter=arena（或存量行 platform='arena'）的账号，
// 避免把 ctf2 账号当作 Arena 端点打出去。
func (s *Server) isArenaAccount(a db.PlatformAccount) bool {
	if a.Platform == "arena" {
		return true
	}
	if a.AdapterID > 0 {
		if ad, err := s.m.pg.PlatformAdapterByID(a.AdapterID); err == nil && ad.Key == "arena" {
			return true
		}
	}
	return false
}

// arenaClientForAccount 构造账号专属 Arena client。token 只在此进程内出现，
// 不进日志、不进响应。
func (s *Server) arenaClientForAccount(accountID int64) (*arena.Client, db.PlatformAccount, error) {
	a, err := s.m.pg.PlatformAccountByID(accountID)
	if err != nil {
		return nil, a, err
	}
	if a.Status == "disabled" {
		return nil, a, errPlatformDisabled
	}
	if !s.isArenaAccount(a) {
		return nil, a, errPlatformNotArena
	}
	tok, err := s.platformToken(a)
	if err != nil {
		return nil, a, err
	}
	base := strings.TrimSpace(a.BaseURL)
	if base == "" {
		base = arena.DefaultBaseURL
	}
	if s.arenaClientFactory != nil {
		return s.arenaClientFactory(base, tok), a, nil
	}
	return arena.New(base, tok, nil), a, nil
}

// errArenaRebindForbidden 表示任务已绑定到另一个 attempt：本轮不支持改绑。
var errArenaRebindForbidden = errors.New("任务已绑定其它 arena attempt，本轮不支持改绑")

// arenaScopeHosts 从平台接入信息里取出要登记进 task_scope 的主机。
// 只认平台下发的端点，不接受调用方追加地址：WireGuard endpoint 与 SOCKS5 出口
// 是 CTFTutor 实际会连的地址；靶场内部服务的转发目标由客户端经通道访问。
func arenaScopeHosts(acc platform.AttemptAccess) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(raw string) {
		host := strings.TrimSpace(strings.Trim(raw, "[]"))
		if host == "" {
			return
		}
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host == "" || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, host)
	}
	if acc.WireGuard != nil {
		add(acc.WireGuard.Endpoint)
	}
	for _, ep := range acc.SOCKS5 {
		add(ep.Host)
	}
	return out
}

// arenaAccessSnapshot 生成落库用的脱敏快照：只有端点与类型。
// WireGuard 私钥、SOCKS5 密码/用户名一律丢弃（DB 侧还有 CHECK 兜底）。
func arenaAccessSnapshot(acc platform.AttemptAccess) ([]byte, error) {
	types := []string{}
	snap := map[string]any{}
	if acc.WireGuard != nil {
		types = append(types, "wireguard")
		snap["wireguard"] = map[string]any{"endpoint": acc.WireGuard.Endpoint}
	}
	if len(acc.SOCKS5) > 0 {
		types = append(types, "socks5")
		eps := make([]map[string]any, 0, len(acc.SOCKS5))
		for _, ep := range acc.SOCKS5 {
			eps = append(eps, map[string]any{"host": ep.Host, "port": ep.Port})
		}
		snap["socks5"] = eps
	}
	snap["types"] = types
	return json.Marshal(snap)
}

// parseArenaTime 解析平台时间戳；空串/不可解析都按「无期限」处理，
// 不把解析失败当成无限期——调用方只在窗口约束（评测批次）里消费它。
func parseArenaTime(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			utc := t.UTC()
			return &utc
		}
	}
	return nil
}

// arenaTaskExists 确认任务存在（GetTask 对缺失行返回 nil, nil）。
func (s *Server) arenaTaskExists(taskID int64) (bool, error) {
	task, err := s.m.pg.GetTask(taskID)
	if err != nil {
		return false, err
	}
	return task != nil, nil
}

// bindArenaTask 把 attempt 写进题卡 arena 段。任务不存在返回错误（UPDATE 影响
// 0 行时 TaskChallengeMeta 读不出错误，这里显式校验）。
//
// 本轮只允许绑定到同一 attempt：改绑到另一个 attempt 需要同事务删旧来源的
// task_scope，否则题卡指向 B 而 A 的地址授权仍留着（旧地址重分配后就成了
// 非当前靶场的许可）。同一 attempt 重复绑定是幂等操作。
func (s *Server) bindArenaTask(taskID int64, attempt db.ArenaAttempt, challengeID, uniqueCode string) error {
	if taskID <= 0 {
		return errors.New("task_id 必须为正整数")
	}
	if strings.TrimSpace(challengeID) == "" {
		return errors.New("challenge_id 不能为空")
	}
	if ok, err := s.arenaTaskExists(taskID); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("任务 #%d 不存在", taskID)
	}
	card, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return err
	}
	if card.Arena != nil {
		if card.Arena.AttemptDBID != attempt.ID {
			return errArenaRebindForbidden
		}
		return nil
	}
	card.Arena = &db.ArenaAttemptRef{
		AttemptDBID: attempt.ID,
		ChallengeID: strings.TrimSpace(challengeID),
		UniqueCode:  strings.TrimSpace(uniqueCode),
	}
	return s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, ownerID)
}

// addArenaScopes 把接入端点登记到任务范围，返回新增行数。
// 登记在 db 层按 attempt 行锁串行化：attempt 已关闭或地址已被其它来源占用时整体失败。
func (s *Server) addArenaScopes(taskIDs []int64, attemptID int64, hosts []string) (int, error) {
	return s.m.pg.AddArenaScopes(taskIDs, attemptID, hosts)
}

// parsePositiveID 解析路径/查询参数里的正整数编号（attempt、账号）。
func parsePositiveID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("编号必须为正整数")
	}
	return id, nil
}
