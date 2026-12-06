package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/config"
	"github.com/Chasingbro/ctftutor/executor"
)

type selfCheckConfigItem struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	Note  string `json:"note,omitempty"`
}

type selfCheckCounts struct {
	ActiveTasks int64 `json:"active_tasks"`
	QueuedTasks int64 `json:"queued_tasks"`
	Known       bool  `json:"known"`
}

type selfCheckResponse struct {
	CollectedAt   string                `json:"collected_at"`
	StartedAt     string                `json:"started_at"`
	Overall       string                `json:"overall"`
	Version       string                `json:"version"`
	GoVersion     string                `json:"go_version"`
	InstanceID    string                `json:"instance_id"`
	UptimeSeconds int64                 `json:"uptime_seconds"`
	Services      []selfCheckService    `json:"services"`
	Deployment    []selfCheckConfigItem `json:"deployment"`
	Counts        selfCheckCounts       `json:"counts"`
}

// selfCheckExpectedBackground 是「应当在册」的后台服务的元数据，用于在 registry
// 里查不到该 key 时合成一行 not_started：数据库未连接或循环未接线时，自检面板要能
// 说清「这活儿没跑」，而不是静默少一行。label/kind/interval 必须与实际注册处一致。
const selfCheckPostgresKey = "postgres"

var selfCheckExpectedBackground = []selfCheckSpec{
	{Key: "scheduler", Label: "触发器调度", Kind: selfCheckInterval, Interval: 5 * time.Second},
	{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: evaluationTickInterval},
	{Key: "review_reminder", Label: "复习提醒", Kind: selfCheckInterval, Interval: reviewReminderInterval},
	{Key: "vpn_lifecycle", Label: "VPN 生命周期", Kind: selfCheckInterval, Interval: vpnLifecycleInterval},
	{Key: "task_archive", Label: "任务归档 worker", Kind: selfCheckResident},
	{Key: "mcp_discovery", Label: "MCP 启动发现", Kind: selfCheckOneShot},
}

func (s *Server) getSelfCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.collectSelfCheck(r.Context()))
}

func (s *Server) collectSelfCheck(ctx context.Context) selfCheckResponse {
	now := time.Now()
	services := append(s.selfCheck.Snapshot(),
		s.selfCheckHTTP(),
		s.selfCheckPostgres(ctx),
		s.selfCheckLLM(),
		s.selfCheckProxy(),
		s.selfCheckIsolated(),
	)
	services = withSelfCheckNotStarted(services)

	return selfCheckResponse{
		CollectedAt:   now.Format(time.RFC3339),
		StartedAt:     s.startedAt.Format(time.RFC3339),
		Overall:       selfCheckOverallStatus(services),
		Version:       BuildVersion,
		GoVersion:     runtime.Version(),
		InstanceID:    s.instanceID,
		UptimeSeconds: int64(now.Sub(s.startedAt).Seconds()),
		Services:      services,
		Deployment:    s.selfCheckDeployment(),
		Counts:        s.selfCheckCounts(ctx),
	}
}

// selfCheckOverallStatus 把逐行状态压成整体结论。数据库是硬依赖：它 error/disabled
// 时其余结论都不可信，直接 blocked；其余 error/stale/degraded 只降级。
func selfCheckOverallStatus(services []selfCheckService) string {
	overall := "healthy"
	for _, svc := range services {
		switch {
		case svc.Key == selfCheckPostgresKey && (svc.Status == selfCheckError || svc.Status == selfCheckDisabled):
			return "blocked"
		case svc.Status == selfCheckError || svc.Status == selfCheckStale || svc.Status == selfCheckDegraded:
			overall = "degraded"
		}
	}
	return overall
}

// withSelfCheckNotStarted 给缺失的预期后台服务补 not_started 行，并保持按 key 排序。
func withSelfCheckNotStarted(services []selfCheckService) []selfCheckService {
	present := make(map[string]bool, len(services))
	for _, svc := range services {
		present[svc.Key] = true
	}
	for _, spec := range selfCheckExpectedBackground {
		if present[spec.Key] {
			continue
		}
		svc := selfCheckService{
			Key: spec.Key, Label: spec.Label, Kind: spec.Kind, Status: selfCheckNotStarted,
			Detail: "未注册（数据库未连接或该循环未启动）",
		}
		if spec.Interval > 0 {
			svc.IntervalSeconds = int64(spec.Interval / time.Second)
		}
		services = append(services, svc)
	}
	sort.Slice(services, func(i, j int) bool { return services[i].Key < services[j].Key })
	return services
}

func (s *Server) selfCheckPostgres(ctx context.Context) selfCheckService {
	svc := selfCheckService{Key: selfCheckPostgresKey, Label: "PostgreSQL", Kind: selfCheckDependency}
	if s.m == nil || s.m.pg == nil {
		svc.Status = selfCheckDisabled
		svc.Detail = "数据源未初始化"
		return svc
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := s.m.pg.PingContext(pingCtx); err != nil {
		svc.Status = selfCheckError
		svc.LastError = selfCheckPostgresFailureCategory(err)
		return svc
	}
	stats := s.m.pg.Stats()
	svc.Status = selfCheckOK
	svc.LastBeat = time.Now().Format(time.RFC3339)
	svc.Detail = fmt.Sprintf("ping %dms · 连接 %d/%d", time.Since(start).Milliseconds(), stats.InUse, stats.OpenConnections)
	return svc
}

// selfCheckPostgresFailureCategory 把 ping 失败压成固定文案。pgx 的原始错误会原样
// 带出连接目标（host、用户名、库名，甚至整条 DSN），这些不属于自检面板该展示的信息，
// 所以只暴露类别，不回显 err 文本。
func selfCheckPostgresFailureCategory(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return selfCheckPgTimeoutDetail
	case errors.Is(err, context.Canceled):
		return selfCheckPgCanceledDetail
	default:
		return selfCheckPgFailedDetail
	}
}

const (
	selfCheckPgTimeoutDetail  = "连接超时（2s 内未完成）"
	selfCheckPgCanceledDetail = "请求已取消"
	selfCheckPgFailedDetail   = "连接失败"
)

func (s *Server) selfCheckHTTP() selfCheckService {
	addr := strings.TrimSpace(os.Getenv("CTF_HTTP_ADDR"))
	if addr == "" {
		addr = ":8787"
	}
	return selfCheckService{
		Key: "http", Label: "HTTP 服务", Kind: selfCheckDependency, Status: selfCheckOK,
		LastBeat: time.Now().Format(time.RFC3339), Detail: addr,
	}
}

func (s *Server) selfCheckLLM() selfCheckService {
	svc := selfCheckService{Key: "llm", Label: "LLM 引擎", Kind: selfCheckDependency}
	if s.engine != nil && s.engine.Ready() {
		svc.Status = selfCheckOK
		svc.Detail = "全局 LLM 已就绪"
	} else {
		svc.Status = selfCheckNotConfigured
		svc.Detail = "engine idle，未配置全局 LLM"
	}
	return svc
}

func (s *Server) selfCheckProxy() selfCheckService {
	svc := selfCheckService{Key: "egress_proxy", Label: "出站代理", Kind: selfCheckDependency}
	if s.m == nil {
		svc.Status = selfCheckNotConfigured
		return svc
	}
	if addr := s.m.ProxyAddr(); addr != "" {
		svc.Status = selfCheckOK
		svc.Detail = selfCheckEndpointSummary(addr)
	} else {
		svc.Status = selfCheckNotConfigured
		svc.Detail = "未配置（-proxy 为空）"
	}
	return svc
}

func (s *Server) selfCheckIsolated() selfCheckService {
	svc := selfCheckService{Key: "isolated_execution", Label: "隔离执行后端", Kind: selfCheckDependency}
	var backends []string
	for _, backend := range []string{executor.BackendContainer, executor.BackendLinuxVM} {
		if _, ok := s.isolatedProfile(backend); ok {
			backends = append(backends, backend)
		}
	}
	if len(backends) == 0 {
		svc.Status = selfCheckNotConfigured
		svc.Detail = "未登记（不会回退宿主执行）"
		return svc
	}
	svc.Status = selfCheckOK
	svc.Detail = fmt.Sprintf("已登记：%v", backends)
	return svc
}

func (s *Server) selfCheckCounts(ctx context.Context) selfCheckCounts {
	if s.m == nil || s.m.pg == nil {
		return selfCheckCounts{}
	}
	countCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var out selfCheckCounts
	err := s.m.pg.QueryRowContext(countCtx, `SELECT
		count(*) FILTER (WHERE status='running'),
		count(*) FILTER (WHERE queued)
		FROM tasks WHERE deleted_at IS NULL`).Scan(&out.ActiveTasks, &out.QueuedTasks)
	out.Known = err == nil
	return out
}

func (s *Server) selfCheckDeployment() []selfCheckConfigItem {
	items := []selfCheckConfigItem{
		{Key: "version", Label: "构建版本", Value: BuildVersion},
		{Key: "go_version", Label: "Go 版本", Value: runtime.Version()},
		{Key: "instance_id", Label: "实例 ID", Value: s.instanceID},
		{Key: "config_path", Label: "配置文件", Value: config.Path(), Note: selfCheckPathNote(config.Path())},
		{Key: "data_dir", Label: "数据目录", Value: s.dataDir, Note: selfCheckPathNote(s.dataDir)},
		{Key: "skill_dir", Label: "技能目录", Value: s.skillDir, Note: selfCheckPathNote(s.skillDir)},
		{Key: "jwt_key", Label: "JWT key", Value: "已加载", Note: "只显示存在性，不返回内容"},
		{Key: "http_addr", Label: "HTTP 监听", Value: os.Getenv("CTF_HTTP_ADDR")},
		{Key: "tool_image", Label: "应用/工具镜像", Value: os.Getenv("CTF_TOOL_IMAGE"), Note: "由部署环境传入；开发栈可为空"},
	}
	if s.m != nil {
		items = append(items, selfCheckConfigItem{Key: "proxy_addr", Label: "出站代理", Value: selfCheckEndpointSummary(s.m.ProxyAddr())})
	}
	if dsn, source, err := config.PostgresDSN(); err == nil {
		items = append(items,
			selfCheckConfigItem{Key: "db_source", Label: "数据库配置来源", Value: source},
			selfCheckConfigItem{Key: "db_target", Label: "数据库目标", Value: selfCheckDBSummary(dsn), Note: "仅显示 host/db，不含用户、口令或 query"},
		)
	} else {
		items = append(items, selfCheckConfigItem{Key: "db_source", Label: "数据库配置来源", Value: "未配置", Note: "未提供可用数据库连接配置"})
	}
	return items
}

func selfCheckPathNote(path string) string {
	if strings.TrimSpace(path) == "" {
		return "未配置"
	}
	if _, err := os.Stat(path); err != nil {
		return "不存在或不可读"
	}
	return "存在"
}

// selfCheckDBSummary 把 DSN 压成 host:port/db；解析不出 host 时只说「已配置」，
// 绝不回显原文（原文头部常带用户名与口令）。
func selfCheckDBSummary(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" {
		return "已配置（无法安全展示）"
	}
	dbname := strings.TrimPrefix(u.Path, "/")
	if dbname == "" {
		dbname = "postgres"
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	return u.Hostname() + ":" + port + "/" + dbname
}

// selfCheckEndpointSummary 只保留 scheme://host（去掉 userinfo/path/query）。
func selfCheckEndpointSummary(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "已配置（无法安全展示）"
	}
	return u.Scheme + "://" + u.Host
}

type selfCheckProbeResult struct {
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Message   string `json:"message"`
	CheckedAt string `json:"checked_at"`
}

var selfCheckProbeTimeout = 5 * time.Second

// selfCheckDockerArgs 是固定白名单：手写探测只跑这一条只读命令，参数不来自请求体，
// 因此无法借 kind 之外的自由文本注入子命令或改变输出目标。
var selfCheckDockerArgs = []string{"version", "--format", "{{.Server.Version}}"}

var selfCheckDockerProbe = func(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", selfCheckDockerArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", errors.New(err.Error() + ": " + strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// 两个「测试连接」错误响应都接入了 redactSelfCheckError，但它们要真的打到上游才
// 会返回错误，单测无法覆盖。这两个变量让测试能注入含 api_key= 的失败，锁住
// 「测试面板不回显凭据」这条回归。
var (
	selfCheckLLMTest        = agent.TestConnection
	selfCheckWebSearchProbe = actool.WebSearchProbe
)

// postSelfCheckProbe 只做只读探活：不执行 shell、不拉镜像、不创建容器；失败仍然是
// 200 + ok=false，因为「docker 没装/没起」是面板要展示的事实，不是请求错误。
func (s *Server) postSelfCheckProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if req.Kind != "docker" {
		writeErr(w, http.StatusBadRequest, "不支持的探测类型")
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), selfCheckProbeTimeout)
	defer cancel()
	msg, err := selfCheckDockerProbe(ctx)
	result := selfCheckProbeResult{
		Kind: req.Kind, OK: err == nil, ElapsedMS: time.Since(start).Milliseconds(),
		Message: truncateSelfCheck(msg, 300), CheckedAt: time.Now().Format(time.RFC3339),
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.Message = "探测超时"
		} else {
			result.Message = truncateSelfCheck(redactSelfCheckError(err.Error()), 300)
		}
	}
	writeJSON(w, http.StatusOK, result)
}
