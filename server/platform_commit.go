package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

// ---------- commit 建题（spec §7.3） ----------

type platformCommitReq struct {
	RemoteKeys []string `json:"remote_keys"`
	Mode       string   `json:"mode"`
}

func (s *Server) pgPlatformPullCommit(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	if !s.pullEnabled() {
		writeErr(w, 503, "拉题功能未启用")
		return
	}
	var req platformCommitReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Mode != "solve" && req.Mode != "coach" {
		writeErr(w, 400, "平台题只支持 solve/coach")
		return
	}
	if len(req.RemoteKeys) == 0 {
		writeErr(w, 400, "remote_keys 不能为空")
		return
	}
	v, _ := viewerFrom(r)
	created := []int64{}
	rollback := func() {
		for _, id := range created {
			if _, err := s.m.DeleteTask(strconv.FormatInt(id, 10), DeleteTaskOptions{}); err != nil {
				logf("platform commit rollback task %d: %v", id, err)
			}
		}
	}
	results := []map[string]any{}
	for _, key := range req.RemoteKeys {
		pc, err := s.m.pg.PlatformChallengeByRemoteKey(key)
		if err != nil {
			rollback()
			writeErr(w, 404, "未知 remote_key")
			return
		}
		if pc.AlignmentStatus != "aligned" {
			rollback()
			writeErr(w, 422, "存在未对齐字段，请先 override")
			return
		}
		if pc.SubmissionType != "flag" {
			rollback()
			writeErr(w, 422, "v1 仅支持 flag 题")
			return
		}
		if pc.LocalTaskID != 0 {
			results = append(results, map[string]any{"remote_key": key, "task_id": pc.LocalTaskID, "idempotent": true})
			continue
		}
		task, err := s.m.CreateTaskWithOptions(pc.DescriptionText(), pc.Goal(), db.TaskCreateOptions{Name: pc.Title()})
		if err != nil {
			rollback()
			writeErr(w, 500, "建题失败: "+err.Error())
			return
		}
		taskID := mustParseInt64(task.ID)
		created = append(created, taskID)
		card := pc.CardForCommit(req.Mode)
		card.CheckpointTotal = 1
		if ref := arenaCardSource(pc); ref != nil {
			card.Arena = ref
		}
		if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &req.Mode, &v.ID); err != nil {
			rollback()
			writeErr(w, 500, "写题目元数据失败: "+err.Error())
			return
		}
		if err := s.downloadPlatformAttachments(r.Context(), taskID, pc); err != nil {
			rollback()
			writeErr(w, 502, "附件下载失败，已回滚: "+err.Error())
			return
		}
		if err := s.m.pg.ReplaceCheckpoints(taskID, []db.Checkpoint{pc.PlatformCheckpoint()}); err != nil {
			rollback()
			writeErr(w, 500, "写 checkpoint 失败: "+err.Error())
			return
		}
		claimed, err := s.m.pg.ClaimPlatformChallengeTask(pc.ID, taskID)
		if err != nil {
			rollback()
			writeErr(w, 500, "更新账本失败: "+err.Error())
			return
		}
		if !claimed {
			// 另一入口已完成建题；先删除本请求的落败任务，再重放赢家。
			if _, err := s.m.DeleteTask(task.ID, DeleteTaskOptions{}); err != nil {
				rollback()
				writeErr(w, 500, "清理并发建题失败")
				return
			}
			created = created[:len(created)-1]
			winner, err := s.m.pg.PlatformChallengeByRemoteKey(key)
			if err != nil || winner.LocalTaskID == 0 {
				rollback()
				writeErr(w, 409, "平台题关联已变化，请重试")
				return
			}
			results = append(results, map[string]any{"remote_key": key, "task_id": winner.LocalTaskID, "idempotent": true})
			continue
		}
		results = append(results, map[string]any{"remote_key": key, "task_id": taskID})
	}
	writeJSON(w, 200, map[string]any{"items": results})
}

// ---------- 附件 ----------

// arenaCardSource 生成建题时题卡的 arena 来源段（计划 §3.5）：比赛 id 用账本里的
// ground（Arena 的 ground 就是比赛 id），unique_code 从题面 payload 取。
// attempt 尚未创建，所以 attempt_db_id 留 0，由之后的 attempt 绑定补上。
//
// P1 待校准：unique_code 的真实字段位置未经平台确认，这里按题单/详情条目的顶层
// unique_code 读取；字段位置变化只会让该值留空，不影响建题。
func arenaCardSource(pc db.PlatformChallenge) *db.ArenaAttemptRef {
	if pc.AdapterKey != arena.AdapterKey {
		return nil
	}
	var payload struct {
		UniqueCode string `json:"unique_code"`
	}
	_ = json.Unmarshal(pc.RawPayload, &payload)
	return &db.ArenaAttemptRef{
		CompetitionID: pc.PracticeGroundID,
		ChallengeID:   pc.ChallengeID,
		UniqueCode:    strings.TrimSpace(payload.UniqueCode),
	}
}

type platformFileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime_type"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

func (s *Server) downloadPlatformAttachments(ctx context.Context, taskID int64, pc db.PlatformChallenge) error {
	var files []platformFileRef
	if len(pc.RawPayloadFiles()) > 0 {
		_ = json.Unmarshal(pc.RawPayloadFiles(), &files)
	}
	if len(files) == 0 {
		return nil
	}
	cli, _, err := s.platformClientFor(pc.AccountID)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.dataDir, "files", strconv.FormatInt(taskID, 10))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	persist := func(f platformFileRef, data []byte) error {
		sum := sha256.Sum256(data)
		hexSum := hex.EncodeToString(sum[:])
		stored := filepath.Join(dir, hexSum[:16]+"-"+sanitizeFileName(f.Name))
		if err := os.WriteFile(stored, data, 0o644); err != nil {
			return err
		}
		_, err := s.m.pg.AddChallengeFile(db.ChallengeFile{
			TaskID: taskID, Filename: f.Name, SHA256: hexSum, SizeBytes: int64(len(data)),
			Mime: f.Mime, Role: "material", StoredPath: stored,
		})
		return err
	}

	if cli.AdapterKey() == "ctf2" {
		client, _, err := s.platformClient(pc.AccountID)
		if err != nil {
			return err
		}
		hc := &http.Client{Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		for _, f := range files {
			var fd ctf2.FileDownload
			if err := s.platformGateway().Do(ctx, pc.AccountID, "user_get_file_download", func() error {
				var e error
				fd, e = client.FileDownload(ctx, pc.PracticeGroundID, pc.ChallengeID, f.ID)
				return e
			}); err != nil {
				return err
			}
			// 平台返回的下载地址同样要过信任校验：私网/回环地址一律拒绝。
			if err := spec.ValidateBaseURL(fd.URL, platformAllowLocalBase()); err != nil {
				return fmt.Errorf("附件地址不可信: %w", err)
			}
			// 签名 URL 不再带 Authorization（5 分钟有效、与调用者绑定）。
			resp, err := hc.Get(fd.URL)
			if err != nil {
				// 错误文案不带原始 URL：签名 query 等于短时凭证。
				return fmt.Errorf("下载附件失败: %s", platformErrCode(err))
			}
			data, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
			resp.Body.Close()
			if resp.StatusCode >= 300 || rerr != nil {
				return fmt.Errorf("下载附件 %s 失败: status=%d", f.Name, resp.StatusCode)
			}
			if err := persist(f, data); err != nil {
				return err
			}
		}
		return nil
	}

	// spec 适配器：下载统一走 OpenAttachment（内含 host 校验与网关熔断）。
	for _, f := range files {
		rc, _, err := cli.OpenAttachment(ctx, platform.AttachmentRef{
			ID: f.ID, Name: f.Name, Mime: f.Mime, Size: f.Size, URL: f.URL,
		})
		if err != nil {
			return err
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, 64<<20))
		rc.Close()
		if rerr != nil {
			return rerr
		}
		if err := persist(f, data); err != nil {
			return err
		}
	}
	return nil
}

func sanitizeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ---------- 环境生命周期（spec §7.4） ----------

// startPlatformEnvironment 启动平台题环境并轮询到 access_ready、回写账本与
// scope；HTTP 与 CLI 派发共用（CLI 派发在环境未 running 时调用）。
func (s *Server) startPlatformEnvironment(ctx context.Context, pc db.PlatformChallenge) (ctf2.Environment, error) {
	if pc.AdapterKey != "ctf2" {
		return ctf2.Environment{}, errLifecycleUnsupported
	}
	client, _, err := s.platformClient(pc.AccountID)
	if err != nil {
		return ctf2.Environment{}, err
	}
	var env ctf2.Environment
	if err := s.platformGateway().Do(ctx, pc.AccountID, "user_post_environment_start", func() error {
		var e error
		env, e = client.EnvStart(ctx, pc.PracticeGroundID, pc.ChallengeID)
		return e
	}); err != nil {
		return env, err
	}
	// 轮询到 access_ready（最多 ~20s）。
	for i := 0; i < 10 && !env.AccessReady; i++ {
		select {
		case <-ctx.Done():
			return env, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		var next ctf2.Environment
		if err := s.platformGateway().Do(ctx, pc.AccountID, "user_get_environment", func() error {
			var e error
			next, e = client.EnvGet(ctx, pc.PracticeGroundID, pc.ChallengeID)
			return e
		}); err != nil {
			return env, err
		}
		env = next
	}
	expires := strings.TrimSpace(env.ExpiresAt)
	if err := s.m.pg.UpdatePlatformEnvironment(pc.ID, env.EnvironmentID, env.Status, env.URLStrings(), &expires); err != nil {
		return env, err
	}
	if env.AccessReady && pc.LocalTaskID > 0 {
		if err := s.applyPlatformConnection(pc, env); err != nil {
			return env, err
		}
	}
	return env, nil
}

func (s *Server) pgPlatformEnvStart(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	pc, ok := s.platformChallengeForManager(w, r)
	if !ok {
		return
	}
	env, err := s.startPlatformEnvironment(r.Context(), pc)
	if err != nil {
		if errors.Is(err, errLifecycleUnsupported) {
			writeErr(w, 422, err.Error())
			return
		}
		writeErr(w, 502, "启动环境失败: "+platformErrCode(err))
		return
	}
	writeJSON(w, 200, map[string]any{"environment": env})
}

// applyPlatformConnection 先逐 host 登记 scope，再写卡（R7 裁定：失败只会多登记 scope）。
func (s *Server) applyPlatformConnection(pc db.PlatformChallenge, env ctf2.Environment) error {
	mainURL, hosts, err := parseAccessHosts(env.AccessURLs)
	if err != nil {
		return err
	}
	if mainURL == "" {
		return fmt.Errorf("环境未提供可用的 http 地址")
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(pc.LocalTaskID)
	if err != nil {
		return err
	}
	if card.DispatchedAt != "" && card.ConnectionInfo != mainURL {
		return fmt.Errorf("已派发任务的环境地址变更，请完成或软删重建")
	}
	as := s.m.Assets()
	if as == nil {
		return fmt.Errorf("asset store 未启用")
	}
	for _, h := range hosts {
		if _, err := as.AddAgentScope(pc.LocalTaskID, h.kind, h.value, "ctf2 env "+env.EnvironmentID, "manual"); err != nil {
			return fmt.Errorf("登记 scope %s 失败: %w", h.value, err)
		}
	}
	card.ConnectionInfo = mainURL
	if err := s.m.pg.SetTaskChallengeMeta(pc.LocalTaskID, &card, nil, nil); err != nil {
		return fmt.Errorf("写卡失败: %w", err)
	}
	return nil
}

type scopeHost struct{ kind, value string }

// parseAccessHosts 从 access_urls 提取主地址与逐 host 登记项；CIDR/通配直接拒绝。
// 平台 access_urls 元素是对象 {type:"http"|"nc", url:"...", nc_ssl:bool}，
// nc 形态的 url 是裸 "host:port"。
func parseAccessHosts(accessURLs []ctf2.AccessURL) (string, []scopeHost, error) {
	var mainURL string
	hosts := []scopeHost{}
	seen := map[string]bool{}
	for _, au := range accessURLs {
		u := strings.TrimSpace(au.URL)
		if u == "" {
			continue
		}
		host := ""
		switch {
		case strings.HasPrefix(u, "http://"), strings.HasPrefix(u, "https://"):
			parsed, err := url.Parse(u)
			if err != nil || parsed.Hostname() == "" {
				return "", nil, fmt.Errorf("无法解析地址: %s", u)
			}
			host = parsed.Hostname()
			if mainURL == "" {
				mainURL = u
			}
		case strings.HasPrefix(u, "nc://"):
			parsed, err := url.Parse(u)
			if err != nil || parsed.Hostname() == "" {
				return "", nil, fmt.Errorf("无法解析 nc 地址: %s", u)
			}
			host = parsed.Hostname()
		default:
			hp := u
			if h, _, err := net.SplitHostPort(hp); err == nil {
				host = h
			} else {
				host = hp
			}
		}
		if host == "" || strings.ContainsAny(host, "*/") {
			return "", nil, fmt.Errorf("环境地址必须是精确 host（禁 CIDR/通配）: %s", u)
		}
		if mainURL == "" {
			// 无 http 地址时（如纯 nc 题）用裸 host:port 作为卡上地址。
			mainURL = strings.TrimPrefix(u, "nc://")
		}
		kind := "subdomain"
		if net.ParseIP(host) != nil {
			kind = "ip"
		}
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, scopeHost{kind: kind, value: host})
		}
	}
	return mainURL, hosts, nil
}

// errLifecycleUnsupported 表示适配器没有靶机生命周期能力（哨兵错误，供
// HTTP 422 与 MCP 错误文案共用；不要靠字符串比较分支）。
var errLifecycleUnsupported = errors.New("该适配器不支持靶机生命周期")

// extendPlatformEnvironment 续期平台题环境并回写账本；HTTP 与 MCP 共用。
func (s *Server) extendPlatformEnvironment(ctx context.Context, pc db.PlatformChallenge) (ctf2.Environment, error) {
	if pc.AdapterKey != "ctf2" {
		return ctf2.Environment{}, errLifecycleUnsupported
	}
	client, _, err := s.platformClient(pc.AccountID)
	if err != nil {
		return ctf2.Environment{}, err
	}
	var env ctf2.Environment
	if err := s.platformGateway().Do(ctx, pc.AccountID, "user_post_environment_extend", func() error {
		var e error
		env, e = client.EnvExtend(ctx, pc.PracticeGroundID, pc.ChallengeID)
		return e
	}); err != nil {
		return ctf2.Environment{}, err
	}
	expires := strings.TrimSpace(env.ExpiresAt)
	_ = s.m.pg.UpdatePlatformEnvironment(pc.ID, env.EnvironmentID, env.Status, env.URLStrings(), &expires)
	return env, nil
}

func (s *Server) pgPlatformEnvExtend(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	pc, ok := s.platformChallengeForManager(w, r)
	if !ok {
		return
	}
	env, err := s.extendPlatformEnvironment(r.Context(), pc)
	if err != nil {
		if errors.Is(err, errLifecycleUnsupported) {
			writeErr(w, 422, err.Error())
			return
		}
		writeErr(w, 502, "续期失败: "+platformErrCode(err))
		return
	}
	writeJSON(w, 200, map[string]any{"environment": env})
}

func (s *Server) pgPlatformEnvStop(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	pc, ok := s.platformChallengeForManager(w, r)
	if !ok {
		return
	}
	if pc.LocalTaskID > 0 {
		card, _, _, err := s.m.pg.TaskChallengeMeta(pc.LocalTaskID)
		if err == nil && card.DispatchedAt != "" {
			writeErr(w, 409, "任务已派发，停止环境会使地址失效；请完成或软删重建")
			return
		}
	}
	if pc.AdapterKey != "ctf2" {
		writeErr(w, 422, "该适配器不支持靶机生命周期")
		return
	}
	client, _, err := s.platformClient(pc.AccountID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := s.platformGateway().Do(r.Context(), pc.AccountID, "user_delete_environment", func() error {
		return client.EnvStop(r.Context(), pc.PracticeGroundID, pc.ChallengeID)
	}); err != nil {
		writeErr(w, 502, "停止环境失败: "+platformErrCode(err))
		return
	}
	_ = s.m.pg.UpdatePlatformEnvironment(pc.ID, "", "stopped", nil, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// platformChallengeForManager 加载账本行并校验 owner/coach 权限。
func (s *Server) platformChallengeForManager(w http.ResponseWriter, r *http.Request) (db.PlatformChallenge, bool) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "平台题 id 无效")
		return db.PlatformChallenge{}, false
	}
	pc, err := s.m.pg.PlatformChallengeByID(id)
	if err != nil {
		writeErr(w, 404, "平台题不存在")
		return db.PlatformChallenge{}, false
	}
	if pc.LocalTaskID == 0 || !s.isChallengeManager(r, pc.LocalTaskID) {
		writeErr(w, 404, "任务不存在")
		return db.PlatformChallenge{}, false
	}
	return pc, true
}

// ---------- 任务平台摘要 ----------

func (s *Server) pgPlatformTaskSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.isChallengeManager(r, taskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	pc, found, err := s.m.pg.PlatformChallengeByTask(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !found {
		writeErr(w, 404, "该任务不是平台题")
		return
	}
	var urls []string
	_ = json.Unmarshal(pc.EnvironmentURLs, &urls)
	writeJSON(w, 200, map[string]any{
		"id": pc.ID, "challenge_id": pc.ChallengeID, "remote_key": pc.RemoteKey,
		"title": pc.Title(), "suite_mode": pc.SuiteMode, "status": pc.AlignmentStatus,
		"environment": map[string]any{
			"id": pc.EnvironmentID, "status": pc.EnvironmentStatus, "urls": urls,
		},
	})
}

func logf(format string, args ...any) {
	// 平台路径的日志只写非敏感上下文（题目 id、错误码）。
	log.Printf("[platform] "+format, args...)
}
