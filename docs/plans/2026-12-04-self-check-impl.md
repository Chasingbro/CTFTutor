# 服务自检 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 新增 owner-only“服务自检”页面，展示后台循环/依赖状态、脱敏部署配置和可编辑热配置，并提供显式手动探测。

**Architecture:** 在 server 进程内增加并发安全的心跳注册表，现有调度器/评测/提醒/VPN/归档/MCP 循环在每次执行时 Beat；自检 API 聚合注册表、DB ping、LLM/代理/隔离后端和部署配置；前端新增 `/system/self-check` 页面，运行配置复用从现有设置页抽出的共享表单。

**Tech Stack:** Go 1.26.3、PostgreSQL、Next.js 16 + React 19、静态导出、现有 `ownerOnly` 鉴权与 `Settings` API。

**Spec:** [2026-12-04-self-check-design.md](2026-12-04-self-check-design.md)

## Global Constraints

- 新 API 全部 `ownerOnly`；未登录 401，非 owner 403。
- 响应、日志和错误不得包含密码、DSN 密码、API Key、JWT key 正文。
- 不新增数据库表，不改变现有 schema；健康状态只存进程内存。
- 不自动访问 LLM、搜索、VPN、平台或 Docker；手动探测由 owner 点击触发。
- Docker 探测只接受固定 `kind=docker`，使用固定参数和 5 秒超时。
- 本功能走 `./dev.sh` 验收；不重建 `ctf-toolbox-slim:stage-20261204`，不重启开发栈。
- 不提交 `web/pnpm-lock.yaml`；仓库前端使用 `web/package-lock.json`。

## File Structure

| 文件 | 责任 |
|---|---|
| `server/selfcheck.go` | 心跳注册表、服务状态 DTO、超时判定 |
| `server/selfcheck_api.go` | `GET /api/system/self-check`、部署配置聚合、Docker 手动探测 |
| `server/selfcheck_test.go` | 注册表、API、脱敏、权限、探测白名单 |
| `server/server.go` | Server 字段、路由、初始化注册表 |
| `server/evaluation.go` / `scheduler.go` / `review_notify.go` / `vpn_lifecycle.go` / `task_archives.go` / `mcpdiscover.go` | 心跳与失败接入 |
| `web/src/lib/types.ts` | 自检 DTO 类型 |
| `web/src/lib/api.ts` | 自检请求封装 |
| `web/src/lib/self-check.ts` + `.test.mjs` | 状态标签/色调/uptime/分组纯函数 |
| `web/src/components/system/runtime-settings-form.tsx` | 从设置页抽出的共享热配置表单 |
| `web/src/app/(main)/system/settings/page.tsx` | 保留原路由，改为渲染共享表单 |
| `web/src/app/(main)/system/self-check/page.tsx` | 新服务自检页 |
| `web/src/navigation/sidebar/sidebar-items.ts` | “服务自检”导航入口 |
| `docker-compose.yml` / `scripts/start.sh` | 传入 `CTF_TOOL_IMAGE` 运行环境变量 |

---

### Task 1: 心跳注册表

**Files:**
- Create: `server/selfcheck.go`
- Create: `server/selfcheck_test.go`

**Interfaces:**
- Produces: `newSelfCheckRegistry() *selfCheckRegistry`；
  `Register(selfCheckSpec)`、`Beat(key string)`、`Fail(key string, err error)`、
  `Complete(key, detail string)`、`Disable(key, detail string)`、
  `Snapshot() []selfCheckService`。

- [ ] **Step 1: 写失败测试**

```go
package server

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSelfCheckRegistryLifecycle(t *testing.T) {
	now := time.Unix(1000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "scheduler", Label: "触发器调度", Kind: selfCheckInterval, Interval: 5 * time.Second})

	svc := r.Snapshot()[0]
	if svc.Status != selfCheckStarting {
		t.Fatalf("status=%s want starting", svc.Status)
	}

	now = now.Add(5 * time.Second)
	r.Beat("scheduler")
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckOK || svc.LastBeat == "" {
		t.Fatalf("after beat: %+v", svc)
	}

	now = now.Add(16 * time.Second)
	if svc = r.Snapshot()[0]; svc.Status != selfCheckStale {
		t.Fatalf("status=%s want stale", svc.Status)
	}

	r.Fail("scheduler", errors.New("tick failed"))
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckError || svc.LastError != "tick failed" {
		t.Fatalf("after fail: %+v", svc)
	}

	r.Beat("scheduler")
	if svc = r.Snapshot()[0]; svc.Status != selfCheckOK || svc.LastError != "" {
		t.Fatalf("beat must clear error: %+v", svc)
	}
}

func TestSelfCheckRegistryTerminalStates(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "mcp", Label: "MCP 发现", Kind: selfCheckOneShot})
	r.Complete("mcp", "3/3")
	if got := r.Snapshot()[0]; got.Status != selfCheckCompleted || got.Detail != "3/3" {
		t.Fatalf("complete: %+v", got)
	}
	r.Register(selfCheckSpec{Key: "archive", Label: "任务归档", Kind: selfCheckResident})
	r.Disable("archive", "recovery incomplete")
	if got := r.Snapshot()[0]; got.Status != selfCheckDisabled || got.Detail != "recovery incomplete" {
		t.Fatalf("disable: %+v", got)
	}
}

func TestSelfCheckRedactionAndDegrade(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "loop", Label: "循环", Kind: selfCheckInterval, Interval: time.Second})
	errText := "url=postgres://user:" + "test-url-secret" + "@host/db api_key=" + "test-key-value" + " Bearer test-bearer-value"
	r.Fail("loop", errors.New(errText))
	got := r.Snapshot()[0]
	if got.Status != selfCheckError || strings.Contains(got.LastError, "test-url-secret") || strings.Contains(got.LastError, "test-bearer-value") {
		t.Fatalf("error not redacted: %+v", got)
	}
	r.Beat("loop")
	r.Degrade("loop", "partial failure")
	if got = r.Snapshot()[0]; got.Status != selfCheckDegraded || got.Detail != "partial failure" {
		t.Fatalf("degrade: %+v", got)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./server/ -run 'TestSelfCheckRegistry' -count=1`
Expected: FAIL，`undefined: newSelfCheckRegistry`。

- [ ] **Step 3: 实现最小注册表**

```go
package server

import (
	"regexp"
	"sort"
	"sync"
	"time"
)

type selfCheckKind string

const (
	selfCheckInterval   selfCheckKind = "interval"
	selfCheckResident   selfCheckKind = "resident"
	selfCheckOneShot    selfCheckKind = "oneshot"
	selfCheckDependency selfCheckKind = "dependency"
	selfCheckOnDemand   selfCheckKind = "ondemand"
)

type selfCheckStatus string

const (
	selfCheckStarting      selfCheckStatus = "starting"
	selfCheckOK            selfCheckStatus = "ok"
	selfCheckStale         selfCheckStatus = "stale"
	selfCheckError         selfCheckStatus = "error"
	selfCheckCompleted     selfCheckStatus = "completed"
	selfCheckDisabled      selfCheckStatus = "disabled"
	selfCheckNotStarted    selfCheckStatus = "not_started"
	selfCheckNotConfigured selfCheckStatus = "not_configured"
	selfCheckDegraded      selfCheckStatus = "degraded"
)

type selfCheckSpec struct {
	Key      string
	Label    string
	Kind     selfCheckKind
	Interval time.Duration
}

type selfCheckService struct {
	Key             string          `json:"key"`
	Label           string          `json:"label"`
	Kind            selfCheckKind   `json:"kind"`
	Status          selfCheckStatus `json:"status"`
	IntervalSeconds int64           `json:"interval_seconds,omitempty"`
	StartedAt       string          `json:"started_at,omitempty"`
	LastBeat        string          `json:"last_beat,omitempty"`
	LastError       string          `json:"last_error,omitempty"`
	Detail          string          `json:"detail,omitempty"`
}

type selfCheckRecord struct {
	spec      selfCheckSpec
	startedAt time.Time
	lastBeat  time.Time
	lastError string
	detail    string
	finished  bool
	disabled  bool
	degraded  bool
}

type selfCheckRegistry struct {
	mu       sync.RWMutex
	now      func() time.Time
	services map[string]*selfCheckRecord
}

func newSelfCheckRegistry() *selfCheckRegistry {
	return &selfCheckRegistry{now: time.Now, services: map[string]*selfCheckRecord{}}
}

func (r *selfCheckRegistry) Register(spec selfCheckSpec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.services[spec.Key] = &selfCheckRecord{spec: spec, startedAt: now, lastBeat: now}
}

func (r *selfCheckRegistry) Beat(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.lastBeat = r.now()
		rec.lastError = ""
		rec.degraded = false
	}
}

func (r *selfCheckRegistry) Fail(key string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil && err != nil {
		rec.lastError = truncateSelfCheck(redactSelfCheckError(err.Error()), 500)
		rec.lastBeat = r.now()
	}
}

func (r *selfCheckRegistry) Degrade(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.degraded = true
		rec.detail = truncateSelfCheck(redactSelfCheckError(detail), 500)
		rec.lastBeat = r.now()
	}
}

func (r *selfCheckRegistry) Complete(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.finished = true
		rec.detail = truncateSelfCheck(detail, 500)
		rec.lastBeat = r.now()
	}
}

func (r *selfCheckRegistry) Disable(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.disabled = true
		rec.detail = truncateSelfCheck(detail, 500)
	}
}

func (r *selfCheckRegistry) Snapshot() []selfCheckService {
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := r.now()
	out := make([]selfCheckService, 0, len(r.services))
	for key, rec := range r.services {
		status := selfCheckOK
		switch {
		case rec.disabled:
			status = selfCheckDisabled
		case rec.finished && rec.lastError != "":
			status = selfCheckError
		case rec.finished:
			status = selfCheckCompleted
		case rec.lastError != "":
			status = selfCheckError
		case rec.degraded:
			status = selfCheckDegraded
		case rec.spec.Kind == selfCheckResident:
			status = selfCheckOK
		case rec.spec.Kind == selfCheckInterval && now.Sub(rec.lastBeat) > 3*rec.spec.Interval:
			status = selfCheckStale
		case rec.lastBeat.Equal(rec.startedAt):
			status = selfCheckStarting
		}
		svc := selfCheckService{
			Key: key, Label: rec.spec.Label, Kind: rec.spec.Kind, Status: status,
			LastError: rec.lastError, Detail: rec.detail,
			StartedAt: rec.startedAt.Format(time.RFC3339),
			LastBeat: rec.lastBeat.Format(time.RFC3339),
		}
		if rec.spec.Interval > 0 {
			svc.IntervalSeconds = int64(rec.spec.Interval / time.Second)
		}
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func truncateSelfCheck(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

var (
	selfCheckURLSecret   = regexp.MustCompile(`(?i)(://)[^/@\s:]+:[^/@\s]+@`)
	selfCheckKeySecret   = regexp.MustCompile(`(?i)\b(api[_-]?key|token|secret|pass\w*|pwd)\b(\s*[:=]\s*)[^\s,;]+`)
	selfCheckBearer      = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/-]{8,}`)
	selfCheckTokenPrefix = regexp.MustCompile(`\b(sk|ghp|gho|ghu|ghs|github_pat)_[A-Za-z0-9_-]{8,}`)
)

func redactSelfCheckError(s string) string {
	s = selfCheckURLSecret.ReplaceAllString(s, "$1****@")
	s = selfCheckKeySecret.ReplaceAllString(s, "$1$2****")
	s = selfCheckBearer.ReplaceAllString(s, "$1****")
	s = selfCheckTokenPrefix.ReplaceAllString(s, "****")
	return s
}
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./server/ -run 'TestSelfCheckRegistry' -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add server/selfcheck.go server/selfcheck_test.go
git commit -m "feat(self-check): add service heartbeat registry"
```

---

### Task 2: 接入后台循环心跳

**Files:**
- Modify: `server/server.go`
- Modify: `server/evaluation.go`
- Modify: `server/scheduler.go`
- Modify: `server/review_notify.go`
- Modify: `server/vpn_lifecycle.go`
- Modify: `server/task_archives.go`
- Modify: `server/mcpdiscover.go`
- Test: `server/selfcheck_test.go`

**Interfaces:**
- Consumes: Task 1 的 `selfCheckRegistry`。
- Produces: `Server.selfCheck *selfCheckRegistry`；已注册 key：
  `scheduler`、`evaluation`、`review_reminder`、`vpn_lifecycle`、`task_archive`、`mcp_discovery`。

- [ ] **Step 1: 写循环注册测试**

```go
func TestSelfCheckBackgroundLoopsRegister(t *testing.T) {
	s, _ := newCTFTestServer(t)
	deadline := time.Now().Add(2 * time.Second)
	want := map[string]bool{
		"scheduler": false, "evaluation": false, "review_reminder": false,
		"vpn_lifecycle": false, "task_archive": false, "mcp_discovery": false,
	}
	for time.Now().Before(deadline) {
		for _, svc := range s.selfCheck.Snapshot() {
			if _, ok := want[svc.Key]; ok {
				want[svc.Key] = true
			}
		}
		all := true
		for _, ok := range want {
			all = all && ok
		}
		if all {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("missing background services: %+v", want)
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./server/ -run 'TestSelfCheckBackgroundLoopsRegister' -count=1`
Expected: FAIL，`s.selfCheck` 未定义或未注册。

- [ ] **Step 3: 在 Server 初始化注册表**

在 `server/server.go` 的 `Server` 结构体增加：

```go
selfCheck *selfCheckRegistry
```

在 `New` 的 `s := &Server{...}` 初始化中加入：

```go
selfCheck: newSelfCheckRegistry(),
```

- [ ] **Step 4: 接入六个循环**

`server/evaluation.go`：

```go
func (s *Server) evaluationLoop() {
	s.selfCheck.Register(selfCheckSpec{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: evaluationTickInterval})
	if s.m == nil || s.m.pg == nil {
		s.selfCheck.Disable("evaluation", "数据库未连接")
		return
	}
	ticker := time.NewTicker(evaluationTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if err := s.tickEvaluations(); err != nil {
				s.selfCheck.Fail("evaluation", err)
			} else {
				s.selfCheck.Beat("evaluation")
			}
		}
	}
}
```

把 `tickEvaluations` 改为返回 `error`：

```go
func (s *Server) tickEvaluations() error {
	batches, err := s.m.pg.ListOwnedRunningBatches(s.instanceID)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		s.advanceEvaluation(batch)
	}
	return nil
}
```

`server/scheduler.go` 的 `Run` 在 `sc.init()` 后注册，并在每 tick 后 Beat：

```go
sc.s.selfCheck.Register(selfCheckSpec{Key: "scheduler", Label: "触发器调度", Kind: selfCheckInterval, Interval: sc.tick})
```

```go
case <-t.C:
	sc.s.reconcileConcurrency()
	sc.step()
	sc.s.selfCheck.Beat("scheduler")
```

`server/review_notify.go` 的 `runReviewReminderLoop` 开头注册，并在每次 tick 后 Beat：

```go
s.selfCheck.Register(selfCheckSpec{Key: "review_reminder", Label: "复习提醒", Kind: selfCheckInterval, Interval: reviewReminderInterval})
```

```go
case <-t.C:
	s.reviewSchedulerTick(ctx)
	s.selfCheck.Beat("review_reminder")
```

`server/vpn_lifecycle.go` 的 `runVPNLifecycle`：

```go
s.selfCheck.Register(selfCheckSpec{Key: "vpn_lifecycle", Label: "VPN 生命周期", Kind: selfCheckInterval, Interval: vpnLifecycleInterval})
```

```go
case <-t.C:
	s.vpnSup().tick(ctx)
	s.selfCheck.Beat("vpn_lifecycle")
```

`server/task_archives.go` 的 `startTaskArchiveWorker` 在函数开头注册：

```go
s.selfCheck.Register(selfCheckSpec{Key: "task_archive", Label: "任务归档 worker", Kind: selfCheckResident})
```

在 `recoveryFailed` 分支：

```go
if recoveryFailed {
	s.selfCheck.Disable("task_archive", "启动恢复未完成，归档 worker 已停用")
	log.Printf("[task-archive] worker disabled because startup recovery is incomplete")
	return
}
```

启动 goroutine 后不再需要额外 Register。goroutine 循环中：

```go
s.selfCheck.Beat("task_archive")
if err := s.runOneTaskArchiveJob(); err != nil {
	s.selfCheck.Fail("task_archive", err)
	log.Printf("[task-archive] worker: %v", err)
}
```

`server/mcpdiscover.go`：

```go
s.selfCheck.Register(selfCheckSpec{Key: "mcp_discovery", Label: "MCP 启动发现", Kind: selfCheckOneShot})
servers, err := s.m.pg.ListMCP()
if err != nil {
	s.selfCheck.Fail("mcp_discovery", err)
	log.Printf("[mcp] 启动自动发现: 读取列表失败: %v", err)
	return
}
failed := 0
for _, m := range servers {
	// 原有过滤与发现逻辑不变
	if err := s.discoverAndCacheMCP(ctx, m); err != nil {
		failed++
		log.Printf("[mcp] 启动自动发现 %s 失败: %v", m.Name, err)
	}
	cancel()
}
if failed > 0 {
	s.selfCheck.Degrade("mcp_discovery", fmt.Sprintf("扫描 %d 个 MCP，失败 %d 个", len(servers), failed))
} else {
	s.selfCheck.Complete("mcp_discovery", fmt.Sprintf("扫描 %d 个 MCP，全部完成", len(servers)))
}
```

`mcpdiscover.go` 如果尚未 import `fmt`，补上。

- [ ] **Step 5: 运行聚焦测试与编译**

Run: `go test ./server/ -run 'TestSelfCheckRegistry|TestSelfCheckBackgroundLoopsRegister' -count=1`
Expected: PASS。

Run: `go test ./server/ -run 'TestEvaluation|TestReviewReminder' -count=1`
Expected: PASS，原循环行为不变。

- [ ] **Step 6: 提交**

```bash
git add server/server.go server/evaluation.go server/scheduler.go server/review_notify.go server/vpn_lifecycle.go server/task_archives.go server/mcpdiscover.go server/selfcheck_test.go
git commit -m "feat(self-check): heartbeat background loops"
```

---

### Task 3: 自检 API、依赖聚合与部署配置

**Files:**
- Create: `server/selfcheck_api.go`
- Modify: `server/server.go`
- Modify: `docker-compose.yml`
- Modify: `scripts/start.sh`
- Test: `server/selfcheck_test.go`

**Interfaces:**
- Consumes: Task 1 注册表、Task 2 已注册的后台服务。
- Produces: `GET /api/system/self-check`；响应类型
  `selfCheckResponse{CollectedAt,Overall,Version,GoVersion,InstanceID,UptimeSeconds,Services,Deployment,Counts}`。

- [ ] **Step 1: 写 API 权限与脱敏测试**

```go
func TestSelfCheckOwnerAndRedaction(t *testing.T) {
	s, doOwner := newCTFTestServer(t)
	dsn := "postgres://selfcheck:" + "unit-test-value" + "@db.example/ctf?sslmode=disable"
	t.Setenv("CTF_PG_DSN", dsn)

	code, out := doOwner("GET", "/api/system/self-check", nil)
	if code != http.StatusOK {
		t.Fatalf("owner self-check = %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "unit-test-value") || strings.Contains(string(raw), "postgres://") {
		t.Fatalf("response leaked raw DSN: %s", raw)
	}

	trainee := newRoleToken(t, s, "selfcheck-trainee", db.RoleTrainee)
	if code := doAsToken(s, trainee, "GET", "/api/system/self-check", nil); code != http.StatusForbidden {
		t.Fatalf("trainee self-check = %d, want 403", code)
	}
}

func TestSelfCheckDeploymentSummaries(t *testing.T) {
	if got := selfCheckDBSummary("postgres://user:" + "test-value" + "@db.example:5433/ctf?sslmode=disable"); got != "db.example:5433/ctf" {
		t.Fatalf("db summary = %q", got)
	}
	if got := selfCheckEndpointSummary("socks5://user:" + "test-value" + "@127.0.0.1:1080"); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("endpoint summary = %q", got)
	}
	if got := selfCheckDBSummary("not a dsn"); got != "已配置（无法安全展示）" {
		t.Fatalf("invalid dsn = %q", got)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./server/ -run 'TestSelfCheckOwnerAndRedaction' -count=1`
Expected: FAIL，路由返回 404。

- [ ] **Step 3: 实现聚合类型与 handler**

创建 `server/selfcheck_api.go`：

```go
package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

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
	Overall       string                `json:"overall"`
	Version       string                `json:"version"`
	GoVersion     string                `json:"go_version"`
	InstanceID    string                `json:"instance_id"`
	UptimeSeconds int64                 `json:"uptime_seconds"`
	Services      []selfCheckService    `json:"services"`
	Deployment    []selfCheckConfigItem `json:"deployment"`
	Counts        selfCheckCounts       `json:"counts"`
}

func (s *Server) getSelfCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.collectSelfCheck(r.Context()))
}

func (s *Server) collectSelfCheck(ctx context.Context) selfCheckResponse {
	now := time.Now()
	services := s.selfCheck.Snapshot()
	services = append(services,
		s.selfCheckPostgres(ctx),
		s.selfCheckLLM(),
		s.selfCheckProxy(),
		s.selfCheckIsolated(),
	)

	overall := "healthy"
	for _, svc := range services {
		if svc.Key == "postgres" && (svc.Status == selfCheckError || svc.Status == selfCheckDisabled) {
			overall = "blocked"
			break
		}
		if svc.Status == selfCheckError || svc.Status == selfCheckStale || svc.Status == selfCheckDegraded {
			overall = "degraded"
		}
	}

	return selfCheckResponse{
		CollectedAt:   now.Format(time.RFC3339),
		Overall:       overall,
		Version:       BuildVersion,
		GoVersion:     runtime.Version(),
		InstanceID:    s.instanceID,
		UptimeSeconds: int64(now.Sub(s.startedAt).Seconds()),
		Services:      services,
		Deployment:    s.selfCheckDeployment(),
		Counts:        s.selfCheckCounts(ctx),
	}
}

func (s *Server) selfCheckPostgres(ctx context.Context) selfCheckService {
	svc := selfCheckService{Key: "postgres", Label: "PostgreSQL", Kind: selfCheckDependency}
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
		svc.LastError = truncateSelfCheck(redactSelfCheckError(err.Error()), 500)
		return svc
	}
	stats := s.m.pg.Stats()
	svc.Status = selfCheckOK
	svc.LastBeat = time.Now().Format(time.RFC3339)
	svc.Detail = fmt.Sprintf("ping %dms · 连接 %d/%d", time.Since(start).Milliseconds(), stats.InUse, stats.OpenConnections)
	return svc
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
		svc.Status = selfCheckDisabled
		svc.Detail = "未启用（-proxy 为空）"
	}
	return svc
}

func (s *Server) selfCheckIsolated() selfCheckService {
	svc := selfCheckService{Key: "isolated_execution", Label: "隔离执行后端", Kind: selfCheckDependency}
	var backends []string
	if _, ok := s.isolatedProfile(executor.BackendContainer); ok {
		backends = append(backends, "container")
	}
	if _, ok := s.isolatedProfile(executor.BackendLinuxVM); ok {
		backends = append(backends, "linux_vm")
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
		{Key: "config_path", Label: "配置文件", Value: config.Path()},
		{Key: "data_dir", Label: "数据目录", Value: s.dataDir},
		{Key: "skill_dir", Label: "技能目录", Value: s.skillDir},
		{Key: "jwt_key", Label: "JWT key", Value: "已加载", Note: "只显示存在性，不返回内容"},
		{Key: "http_addr", Label: "HTTP 监听", Value: os.Getenv("CTF_HTTP_ADDR")},
		{Key: "tool_image", Label: "工具镜像", Value: os.Getenv("CTF_TOOL_IMAGE"), Note: "由部署环境传入；开发栈可为空"},
	}
	if s.m != nil {
		items = append(items, selfCheckConfigItem{Key: "proxy_addr", Label: "出站代理", Value: selfCheckEndpointSummary(s.m.ProxyAddr())})
	}
	if dsn, source, err := config.PostgresDSN(); err == nil {
		items = append(items,
			selfCheckConfigItem{Key: "db_source", Label: "数据库配置来源", Value: source},
			selfCheckConfigItem{Key: "db_target", Label: "数据库目标", Value: selfCheckDBSummary(dsn), Note: "仅显示 host/db，不含用户、密码或 query"},
		)
	} else {
		items = append(items, selfCheckConfigItem{Key: "db_source", Label: "数据库配置来源", Value: "未配置", Note: "未提供可用数据库连接配置"})
	}
	return items
}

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
```

- [ ] **Step 4: 注册路由与启动时间**

在 `server/server.go` 的路由区加入：

```go
mux.HandleFunc("GET /api/system/self-check", s.ownerOnly(s.getSelfCheck))
```

在 `Server` 结构体加入：

```go
startedAt time.Time
```

在 `New` 的初始化 literal 加入：

```go
startedAt: time.Now(),
```

- [ ] **Step 5: 透传 `CTF_TOOL_IMAGE`**

`docker-compose.yml` 的 `ctftutor.environment` 增加：

```yaml
CTF_TOOL_IMAGE: ${CTF_APP_IMAGE:-ctf-toolbox-slim:local}
```

`scripts/start.sh` 的 `docker run` 环境参数增加：

```bash
-e "CTF_TOOL_IMAGE=$APP_IMAGE"
```

开发栈不设置该变量，属于合法“未提供”状态。

- [ ] **Step 6: 运行测试与编译**

Run: `go test ./server/ -run 'TestSelfCheckOwnerAndRedaction|TestSelfCheckBackgroundLoopsRegister' -count=1`
Expected: PASS。

Run: `go test ./server/ -run 'TestAdminRoutesRequireOwner' -count=1`
Expected: PASS，现有权限面不变。

- [ ] **Step 7: 提交**

```bash
git add server/selfcheck_api.go server/server.go server/selfcheck_test.go docker-compose.yml scripts/start.sh
git commit -m "feat(self-check): expose owner health and deployment inventory"
```

---

### Task 4: Docker 手动探测

**Files:**
- Modify: `server/selfcheck_api.go`
- Modify: `server/server.go`
- Test: `server/selfcheck_test.go`

**Interfaces:**
- Produces: `POST /api/system/self-check/probe`，body `{"kind":"docker"}`；
  响应 `selfCheckProbeResult{Kind,OK,ElapsedMS,Message,CheckedAt}`。
- Produces: 可替换变量 `selfCheckDockerProbe func(context.Context) (string, error)`，供测试注入。

- [ ] **Step 1: 写失败测试**

```go
func TestSelfCheckDockerProbe(t *testing.T) {
	if want := []string{"version", "--format", "{{.Server.Version}}"}; !reflect.DeepEqual(selfCheckDockerArgs, want) {
		t.Fatalf("docker args = %v, want fixed %v", selfCheckDockerArgs, want)
	}
	old := selfCheckDockerProbe
	t.Cleanup(func() { selfCheckDockerProbe = old })
	selfCheckDockerProbe = func(context.Context) (string, error) { return "29.8.2", nil }

	s, doOwner := newCTFTestServer(t)
	code, out := doOwner("POST", "/api/system/self-check/probe", map[string]any{"kind": "docker"})
	if code != http.StatusOK || out["ok"] != true || out["message"] != "29.8.2" {
		t.Fatalf("docker probe: %d %v", code, out)
	}

	code, _ = doOwner("POST", "/api/system/self-check/probe", map[string]any{"kind": "run-anything"})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid kind = %d, want 400", code)
	}
}

func TestSelfCheckProbeRequiresOwner(t *testing.T) {
	s, _ := newCTFTestServer(t)
	for _, path := range []string{"/api/system/self-check", "/api/system/self-check/probe"} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"kind":"docker"}`))
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d, want 401", path, rec.Code)
		}
	}
	for _, role := range []string{db.RoleTrainee, db.RoleCoach} {
		tok := newRoleToken(t, s, "selfcheck-"+role, role)
		for _, path := range []string{"/api/system/self-check", "/api/system/self-check/probe"} {
			if code := doAsToken(s, tok, "POST", path, map[string]any{"kind": "docker"}); code != http.StatusForbidden {
				t.Fatalf("%s %s = %d, want 403", role, path, code)
			}
		}
	}
}

func TestSelfCheckDockerProbeTimeoutAndRedaction(t *testing.T) {
	oldProbe, oldTimeout := selfCheckDockerProbe, selfCheckProbeTimeout
	t.Cleanup(func() { selfCheckDockerProbe, selfCheckProbeTimeout = oldProbe, oldTimeout })
	selfCheckProbeTimeout = 20 * time.Millisecond
	selfCheckDockerProbe = func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", errors.New("api_key=" + "toBeRedacted")
	}
	s, doOwner := newCTFTestServer(t)
	code, out := doOwner("POST", "/api/system/self-check/probe", map[string]any{"kind": "docker"})
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("timeout probe: %d %v", code, out)
	}
	if strings.Contains(fmt.Sprint(out["message"]), "toBeRedacted") {
		t.Fatalf("probe leaked error secret: %v", out)
	}
}
```

测试文件顶部补齐 `context`、`fmt`、`net/http`、`net/http/httptest`、`reflect`、`strings`、`time` 与 `db` import。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./server/ -run 'TestSelfCheckDockerProbe|TestSelfCheckProbeRequiresOwner|TestSelfCheckDockerProbeTimeoutAndRedaction' -count=1`
Expected: FAIL，`selfCheckDockerProbe` 未定义或路由 404。

- [ ] **Step 3: 实现固定白名单探测**

在 `server/selfcheck_api.go` 增加：

```go
type selfCheckProbeResult struct {
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Message   string `json:"message"`
	CheckedAt string `json:"checked_at"`
}

var selfCheckProbeTimeout = 5 * time.Second

var selfCheckDockerArgs = []string{"version", "--format", "{{.Server.Version}}"}

var selfCheckDockerProbe = func(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", selfCheckDockerArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", errors.New(err.Error() + ": " + strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
```

在 `server/selfcheck_api.go` 增加 handler：

```go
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
		Message: msg, CheckedAt: time.Now().Format(time.RFC3339),
	}
	if err != nil {
		result.Message = truncateSelfCheck(redactSelfCheckError(err.Error()), 300)
	}
	writeJSON(w, http.StatusOK, result)
}
```

需要补 import：`encoding/json`、`errors`、`os/exec`、`strings`。

- [ ] **Step 4: 复用现有 LLM/搜索测试时统一脱敏**

在 `server/server.go` 的 `testLLM` 错误响应处，把：

```go
writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
```

改为：

```go
writeJSON(w, 200, map[string]any{"ok": false, "error": redactSelfCheckError(err.Error())})
```

在 `testWebSearch` 的 `WebSearchProbe` 错误分支同样替换为：

```go
writeJSON(w, 200, map[string]any{"ok": false, "error": redactSelfCheckError(err.Error()), "backend": backend})
```

这两个接口仍然只给 owner 使用；本次只收敛错误正文，不改变成功路径。

- [ ] **Step 5: 注册路由**

在 `server/server.go` 增加：

```go
mux.HandleFunc("POST /api/system/self-check/probe", s.ownerOnly(s.postSelfCheckProbe))
```

- [ ] **Step 6: 运行测试**

Run: `go test ./server/ -run 'TestSelfCheckDockerProbe|TestSelfCheckOwnerAndRedaction' -count=1`
Expected: PASS。

- [ ] **Step 7: 提交**

```bash
git add server/selfcheck_api.go server/server.go server/selfcheck_test.go
git commit -m "feat(self-check): add manual docker probe"
```

---

### Task 5: 前端类型、API 与状态纯函数

**Files:**
- Modify: `web/src/lib/types.ts`
- Modify: `web/src/lib/api.ts`
- Create: `web/src/lib/self-check.ts`
- Create: `web/src/lib/self-check.test.mjs`

**Interfaces:**
- Produces: `SelfCheckResponse`、`SelfCheckService`、`SelfCheckConfigItem`、`SelfCheckProbeResult` 类型；
  `api.selfCheck()`、`api.probeSelfCheck("docker")`；
  `selfCheckStatusLabel`、`selfCheckTone`、`overallSelfCheckLabel`、`formatUptime`、`groupSelfCheckServices`。

- [ ] **Step 1: 写状态纯函数失败测试**

```js
import assert from "node:assert/strict";
import test from "node:test";

import {
  formatUptime,
  groupSelfCheckServices,
  overallSelfCheckLabel,
  selfCheckStatusLabel,
  selfCheckTone,
} from "./self-check.ts";

test("状态文案与色调覆盖全部后端枚举", () => {
  assert.equal(selfCheckStatusLabel("not_configured"), "未配置");
  assert.equal(selfCheckStatusLabel("stale"), "心跳超时");
  assert.equal(selfCheckTone("ok"), "ok");
  assert.equal(selfCheckTone("stale"), "warn");
  assert.equal(selfCheckTone("degraded"), "warn");
  assert.equal(selfCheckTone("error"), "danger");
  assert.equal(selfCheckTone("disabled"), "muted");
  assert.equal(overallSelfCheckLabel("blocked"), "阻塞");
});

test("uptime 与分组稳定", () => {
  assert.equal(formatUptime(0), "0 秒");
  assert.equal(formatUptime(3661), "1 小时 1 分");
  const groups = groupSelfCheckServices([
    { key: "db", label: "DB", kind: "dependency", status: "ok" },
    { key: "scheduler", label: "调度", kind: "interval", status: "ok" },
  ]);
  assert.deepEqual(groups.background.map((s) => s.key), ["scheduler"]);
  assert.deepEqual(groups.dependencies.map((s) => s.key), ["db"]);
});
```

- [ ] **Step 2: 运行测试确认失败**

Run: `node --test web/src/lib/self-check.test.mjs`
Expected: FAIL，模块不存在。

- [ ] **Step 3: 增加类型**

在 `web/src/lib/types.ts` 末尾增加：

```ts
// ---- 服务自检 ----
export type SelfCheckStatus =
  | "starting" | "ok" | "stale" | "error" | "completed"
  | "disabled" | "not_started" | "not_configured" | "degraded";

export type SelfCheckKind = "interval" | "resident" | "oneshot" | "dependency" | "ondemand";

export interface SelfCheckService {
  key: string;
  label: string;
  kind: SelfCheckKind;
  status: SelfCheckStatus;
  interval_seconds?: number;
  started_at?: string;
  last_beat?: string;
  last_error?: string;
  detail?: string;
}

export interface SelfCheckConfigItem {
  key: string;
  label: string;
  value: string;
  note?: string;
}

export interface SelfCheckCounts {
  active_tasks: number;
  queued_tasks: number;
  known: boolean;
}

export interface SelfCheckResponse {
  collected_at: string;
  overall: "healthy" | "degraded" | "blocked";
  version: string;
  go_version: string;
  instance_id: string;
  uptime_seconds: number;
  services: SelfCheckService[];
  deployment: SelfCheckConfigItem[];
  counts: SelfCheckCounts;
}

export interface SelfCheckProbeResult {
  kind: "docker";
  ok: boolean;
  elapsed_ms: number;
  message: string;
  checked_at: string;
}
```

- [ ] **Step 4: 增加 API 封装**

在 `web/src/lib/api.ts` 的 settings 区域附近加入：

```ts
selfCheck: () => get<SelfCheckResponse>("/system/self-check"),
probeSelfCheck: (kind: "docker") =>
  post<SelfCheckProbeResult>("/system/self-check/probe", { kind }),
```

并把 `SelfCheckProbeResult`、`SelfCheckResponse` 加入文件顶部从 `@/lib/types` 的 import 列表。

- [ ] **Step 5: 实现纯函数**

创建 `web/src/lib/self-check.ts`：

```ts
import type { SelfCheckKind, SelfCheckService, SelfCheckStatus } from "./types";

const STATUS_LABELS: Record<SelfCheckStatus, string> = {
  starting: "启动中",
  ok: "正常",
  stale: "心跳超时",
  error: "错误",
  degraded: "降级",
  completed: "已完成",
  disabled: "已停用",
  not_started: "未启动",
  not_configured: "未配置",
};

export function selfCheckStatusLabel(status: SelfCheckStatus): string {
  return STATUS_LABELS[status] ?? status;
}

export function selfCheckTone(status: SelfCheckStatus): "ok" | "warn" | "danger" | "muted" {
  if (status === "ok" || status === "completed") return "ok";
  if (status === "starting") return "warn";
  if (status === "stale" || status === "degraded") return "warn";
  if (status === "error") return "danger";
  return "muted";
}

export function overallSelfCheckLabel(overall: string): string {
  if (overall === "healthy") return "正常";
  if (overall === "degraded") return "降级";
  if (overall === "blocked") return "阻塞";
  return overall;
}

export function formatUptime(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const days = Math.floor(s / 86400);
  const hours = Math.floor((s % 86400) / 3600);
  const minutes = Math.floor((s % 3600) / 60);
  const secs = s % 60;
  if (days > 0) return `${days} 天 ${hours} 小时`;
  if (hours > 0) return `${hours} 小时 ${minutes} 分`;
  if (minutes > 0) return `${minutes} 分 ${secs} 秒`;
  return `${secs} 秒`;
}

const BACKGROUND_KINDS = new Set<SelfCheckKind>(["interval", "resident", "oneshot", "ondemand"]);

export function groupSelfCheckServices(services: SelfCheckService[]): {
  background: SelfCheckService[];
  dependencies: SelfCheckService[];
} {
  return {
    background: services.filter((s) => BACKGROUND_KINDS.has(s.kind)),
    dependencies: services.filter((s) => s.kind === "dependency"),
  };
}
```

- [ ] **Step 6: 运行测试**

Run: `node --test web/src/lib/self-check.test.mjs`
Expected: PASS。

Run: `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`
Expected: PASS。

- [ ] **Step 7: 提交**

```bash
git add web/src/lib/types.ts web/src/lib/api.ts web/src/lib/self-check.ts web/src/lib/self-check.test.mjs
git commit -m "feat(self-check): add frontend data layer"
```

---

### Task 6: 抽出共享热配置表单

**Files:**
- Create: `web/src/components/system/runtime-settings-form.tsx`
- Modify: `web/src/app/(main)/system/settings/page.tsx`

**Interfaces:**
- Produces: `<RuntimeSettingsForm showHeading?: boolean />`，默认显示“系统配置”标题。
- 行为不变：所有现有配置项、保存/测试逻辑、localStorage 发送键位偏好原样保留。

- [ ] **Step 1: 复制现有页面为共享组件**

把 `web/src/app/(main)/system/settings/page.tsx` 完整复制到
`web/src/components/system/runtime-settings-form.tsx`，并做三处机械修改：

1. `export default function SystemSettingsPage()` 改为：

```tsx
export function RuntimeSettingsForm({ showHeading = true }: { showHeading?: boolean }) {
```

2. 把页面头改为条件渲染：

```tsx
{showHeading && (
  <div>
    <h1 className="text-xl font-semibold tracking-tight">系统配置</h1>
    <p className="text-muted-foreground text-sm">全局运行时开关</p>
  </div>
)}
```

3. 其余 JSX 与状态逻辑保持原样；文件顶部保留 `"use client";`。

- [ ] **Step 2: 把原设置页改为薄包装**

`web/src/app/(main)/system/settings/page.tsx` 替换为：

```tsx
import { RuntimeSettingsForm } from "@/components/system/runtime-settings-form";

export default function SystemSettingsPage() {
  return <RuntimeSettingsForm />;
}
```

- [ ] **Step 3: 类型检查**

Run: `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`
Expected: PASS。

- [ ] **Step 4: 构建静态导出**

Run: `cd web && NEXT_EXPORT=1 node node_modules/next/dist/bin/next build`
Expected: exit 0，`web/out/system/settings/index.html` 仍生成。

- [ ] **Step 5: 提交**

```bash
git add web/src/components/system/runtime-settings-form.tsx web/src/app/'(main)'/system/settings/page.tsx
git commit -m "refactor(settings): share runtime settings form"
```

---

### Task 7: 服务自检页面与导航

**Files:**
- Create: `web/src/app/(main)/system/self-check/page.tsx`
- Modify: `web/src/navigation/sidebar/sidebar-items.ts`
- Modify: `web/src/lib/auth.ts`
- Modify: `web/src/app/(main)/_components/sidebar/app-sidebar.tsx`
- Modify: `web/src/app/(main)/_components/sidebar/search-dialog.tsx`

**Interfaces:**
- Consumes: Task 5 的 `api.selfCheck()` / `api.probeSelfCheck()`、Task 6 的 `RuntimeSettingsForm`。
- Produces: `/system/self-check` 页面；“系统与配置 → 配置中心 → 服务自检”。

- [ ] **Step 1: 写页面**

创建 `web/src/app/(main)/system/self-check/page.tsx`：

```tsx
"use client";

import * as React from "react";

import { ActivityIcon, RefreshCwIcon, ShieldCheckIcon } from "lucide-react";
import { toast } from "sonner";

import { RuntimeSettingsForm } from "@/components/system/runtime-settings-form";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import {
  formatUptime,
  groupSelfCheckServices,
  overallSelfCheckLabel,
  selfCheckStatusLabel,
  selfCheckTone,
} from "@/lib/self-check";
import type { SelfCheckProbeResult, SelfCheckResponse, SelfCheckService } from "@/lib/types";

function toneClass(status: SelfCheckService["status"]): string {
  const tone = selfCheckTone(status);
  if (tone === "ok") return "border-emerald-500/40 bg-emerald-500/10 text-emerald-600";
  if (tone === "warn") return "border-amber-500/40 bg-amber-500/10 text-amber-600";
  if (tone === "danger") return "border-red-500/40 bg-red-500/10 text-red-600";
  return "border-border bg-muted text-muted-foreground";
}

function ServiceRow({ svc }: { svc: SelfCheckService }) {
  return (
    <div className="flex flex-col gap-1 rounded-md border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{svc.label}</span>
        <Badge variant="outline" className={toneClass(svc.status)}>
          {selfCheckStatusLabel(svc.status)}
        </Badge>
      </div>
      <div className="text-muted-foreground text-xs">
        {svc.kind}
        {svc.interval_seconds ? ` · 周期 ${svc.interval_seconds}s` : ""}
        {svc.last_beat ? ` · 心跳 ${svc.last_beat}` : ""}
      </div>
      {svc.detail && <p className="text-sm">{svc.detail}</p>}
      {svc.last_error && <p className="text-xs text-red-600">{svc.last_error}</p>}
    </div>
  );
}

export default function SelfCheckPage() {
  const [data, setData] = React.useState<SelfCheckResponse | null>(null);
  const [error, setError] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const [probe, setProbe] = React.useState<SelfCheckProbeResult | null>(null);
  const [probeBusy, setProbeBusy] = React.useState("");

  const load = React.useCallback(() => {
    setLoading(true);
    return api
      .selfCheck()
      .then((next) => {
        setData(next);
        setError("");
      })
      .catch((cause: unknown) => setError(cause instanceof Error ? cause.message : String(cause)))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    void load();
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") void load();
    }, 10_000);
    return () => window.clearInterval(timer);
  }, [load]);

  const runDocker = async () => {
    setProbeBusy("docker");
    try {
      setProbe(await api.probeSelfCheck("docker"));
    } catch (cause) {
      toast.error("Docker 探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const runLLM = async () => {
    setProbeBusy("llm");
    try {
      const cfg = await api.getLLM();
      const result = await api.testLLM(
        cfg.provider, cfg.model, cfg.base_url, "", cfg.proxy ?? "",
        cfg.thinking_type ?? "", cfg.reasoning_effort ?? "",
      );
      if (result.ok) toast.success(`LLM 可用 · ${result.latency_ms ?? 0}ms`);
      else toast.error(result.error || "LLM 不可用");
    } catch (cause) {
      toast.error("LLM 探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const runSearch = async () => {
    setProbeBusy("search");
    try {
      const result = await api.testWebSearch({});
      if (result.ok) toast.success(`搜索可用 · ${result.count ?? 0} 条`);
      else toast.error(result.error || "搜索不可用");
    } catch (cause) {
      toast.error("搜索探测失败：" + (cause instanceof Error ? cause.message : String(cause)));
    } finally {
      setProbeBusy("");
    }
  };

  const groups = groupSelfCheckServices(data?.services ?? []);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 text-xl font-semibold tracking-tight">
            <ShieldCheckIcon className="size-5" /> 服务自检
          </h1>
          <p className="text-muted-foreground text-sm">
            {data ? `整体 ${overallSelfCheckLabel(data.overall)} · 运行 ${formatUptime(data.uptime_seconds)} · 任务 ${data.counts.known ? `${data.counts.active_tasks} 运行 / ${data.counts.queued_tasks} 排队` : "计数未知"} · ${data.collected_at}` : "正在采集服务状态"}
          </p>
        </div>
        <Button variant="outline" onClick={() => void load()} disabled={loading}>
          <RefreshCwIcon className={loading ? "animate-spin" : ""} /> 刷新
        </Button>
      </div>

      {error && <div className="rounded-md border border-red-500/40 bg-red-500/10 p-3 text-sm text-red-600">采集失败：{error}（显示上次成功数据）</div>}

      <Tabs defaultValue="overview">
        <TabsList>
          <TabsTrigger value="overview">概览</TabsTrigger>
          <TabsTrigger value="config">运行配置</TabsTrigger>
        </TabsList>
        <TabsContent value="overview" className="mt-4 flex flex-col gap-4">
          <div className="grid gap-4 md:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base"><ActivityIcon className="size-4" /> 后台服务</CardTitle>
                <CardDescription>定时循环超过 3 个周期无心跳会显示“心跳超时”。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {groups.background.map((svc) => <ServiceRow key={svc.key} svc={svc} />)}
                {groups.background.length === 0 && <p className="text-muted-foreground text-sm">暂无已注册后台服务。</p>}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">依赖与执行</CardTitle>
                <CardDescription>DB、LLM、代理与隔离后端只读状态。</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {groups.dependencies.map((svc) => <ServiceRow key={svc.key} svc={svc} />)}
              </CardContent>
            </Card>
          </div>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">部署配置（只读）</CardTitle>
              <CardDescription>密钥只显示存在性；DSN 密码已脱敏。</CardDescription>
            </CardHeader>
            <CardContent className="grid gap-2 md:grid-cols-2">
              {(data?.deployment ?? []).map((item) => (
                <div key={item.key} className="rounded border p-2 text-sm">
                  <div className="text-muted-foreground text-xs">{item.label}</div>
                  <div className="break-all">{item.value || "未提供"}</div>
                  {item.note && <div className="text-muted-foreground text-xs">{item.note}</div>}
                </div>
              ))}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">手动探测</CardTitle>
              <CardDescription>会向外部服务发真实请求；只在需要时点击。</CardDescription>
            </CardHeader>
            <CardContent className="flex flex-wrap items-center gap-2">
              <Button variant="outline" onClick={() => void runDocker()} disabled={probeBusy !== ""}>Docker daemon</Button>
              <Button variant="outline" onClick={() => void runLLM()} disabled={probeBusy !== ""}>LLM 连通性</Button>
              <Button variant="outline" onClick={() => void runSearch()} disabled={probeBusy !== ""}>网络搜索</Button>
              {probe && <span className="text-xs">{probe.ok ? "Docker 可用" : "Docker 不可用"} · {probe.elapsed_ms}ms · {probe.message}</span>}
              {probeBusy && <span className="text-muted-foreground text-xs">探测中…</span>}
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value="config" className="mt-4">
          <RuntimeSettingsForm showHeading={false} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
```

- [ ] **Step 2: 从 JWT 读取真实角色**

`web/src/lib/auth.ts` 的 `getCurrentUser()` 当前把 role 固定为 `"operator"`，导致前端无法隐藏 owner-only 导航。
把返回对象中的 role 改为：

```ts
role: typeof payload.role === "string" && payload.role !== "" ? payload.role : "operator",
```

后端 JWT 已包含 `role` claim，不需要新增接口。

- [ ] **Step 3: 加入 ownerOnly 导航与过滤函数**

在 `web/src/navigation/sidebar/sidebar-items.ts`：

1. `NavSubItem` 与 `NavItemBase` 增加 `ownerOnly?: boolean`。
2. `settings-root.subItems` 中，在“系统配置”之前加入：

```ts
{ id: "self-check", title: "服务自检", url: "/system/self-check", ownerOnly: true },
```

3. 在文件末尾加入：

```ts
export function filterSidebarItems(groups: NavGroup[], isOwner: boolean): NavGroup[] {
  if (isOwner) return groups;
  const out: NavGroup[] = [];
  for (const group of groups) {
    const items: NavMainItem[] = [];
    for (const item of group.items) {
      if (item.ownerOnly) continue;
      if ("subItems" in item && item.subItems) {
        const subItems = item.subItems.filter((sub) => !sub.ownerOnly);
        if (subItems.length > 0) items.push({ ...item, subItems });
      } else {
        items.push(item);
      }
    }
    if (items.length > 0) out.push({ ...group, items });
  }
  return out;
}
```

- [ ] **Step 4: 侧边栏使用过滤结果**

`web/src/app/(main)/_components/sidebar/app-sidebar.tsx`：

```tsx
import { useMemo } from "react";
import { filterSidebarItems, sidebarItems } from "@/navigation/sidebar/sidebar-items";
```

在组件内：

```tsx
const visibleItems = useMemo(
  () => filterSidebarItems(sidebarItems, currentUser.role === "owner"),
  [currentUser.role],
);
```

用 `<NavMain items={visibleItems} />` 替换 `<NavMain items={sidebarItems} />`。

- [ ] **Step 5: 搜索面板同步过滤**

`web/src/app/(main)/_components/sidebar/search-dialog.tsx`：

1. 引入 `useCurrentUser`、`filterSidebarItems` 和 `NavGroup`。
2. 把模块级 `const searchItems: SearchItem[] = sidebarItems.flatMap(...)` 改成函数：

```ts
function flattenSidebarItems(groups: NavGroup[]): SearchItem[] {
  return groups.flatMap((group) =>
    group.items.flatMap((item) => {
      if (item.subItems) {
        return item.subItems.map((sub) => ({
          id: sub.id,
          group: getSubItemGroup(group.label, item.title),
          label: sub.title,
          url: sub.url,
          icon: item.icon,
          disabled: sub.disabled,
          newTab: sub.newTab,
        }));
      }
      return [{
        id: item.id,
        group: group.label ?? "其他",
        label: item.title,
        url: item.url,
        icon: item.icon,
        disabled: item.disabled,
        newTab: item.newTab,
      }];
    }),
  );
}
```

3. 在 `SearchDialog` 内按当前角色计算：

```tsx
const currentUser = useCurrentUser();
const visible = React.useMemo(
  () => flattenSidebarItems(filterSidebarItems(sidebarItems, currentUser.role === "owner")),
  [currentUser.role],
);
const available = getAvailableItems(visible);
```

4. 把渲染中的 `renderGroups(searchItems)` / `renderGroups(recommendations)` 改为
   `renderGroups(visible)` / `renderGroups(available)`；删除模块级 `recommendations`。

- [ ] **Step 6: 类型检查与静态导出**

Run: `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`
Expected: PASS。

Run: `cd web && NEXT_EXPORT=1 node node_modules/next/dist/bin/next build`
Expected: exit 0，`web/out/system/self-check/index.html` 存在。

- [ ] **Step 7: 提交**

```bash
git add web/src/app/'(main)'/system/self-check/page.tsx web/src/navigation/sidebar/sidebar-items.ts web/src/lib/auth.ts web/src/app/'(main)'/_components/sidebar/app-sidebar.tsx web/src/app/'(main)'/_components/sidebar/search-dialog.tsx
git commit -m "feat(self-check): add service self-check page"
```

---

### Task 8: 回归、浏览器验收与文档

**Files:**
- Modify: `docs/plans/2026-12-04-self-check-design.md`
- Modify: `docs/index.md`
- Modify: `.context/PROJECT_STATE.md`
- Modify: `CHANGELOG.md`
- Test: 全部新增

**Interfaces:**
- 无新接口；收口状态与验收证据。

- [ ] **Step 1: 后端聚焦与包回归**

Run:

```bash
CTF_PG_DSN='postgres://postgres@127.0.0.1:5432/artex_test?sslmode=disable' \
  go test ./server/ -run 'TestSelfCheck' -count=1
CTF_PG_DSN='postgres://postgres@127.0.0.1:5432/artex_test?sslmode=disable' \
  go test ./server/ -count=1
go vet ./server/
```

Expected: 全部 PASS；若本机 DSN 不同，使用仓库约定的独立测试库，不能指向开发库。

- [ ] **Step 2: 前端检查**

Run:

```bash
node --test web/src/lib/self-check.test.mjs
node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false
cd web && NEXT_EXPORT=1 node node_modules/next/dist/bin/next build
```

Expected: 全 PASS；`web/out/system/self-check/index.html` 存在。

- [ ] **Step 3: 启动开发栈做浏览器验收**

Run: `./dev.sh`（保持唯一实例；不重建冻结镜像）

验收步骤：

1. owner 登录，打开“系统与配置 → 配置中心 → 服务自检”。
2. 概览显示后台服务/依赖/部署配置，整体状态可见；刷新不报错。
3. 点击 Docker/LLM/网络搜索探测，显示耗时与结果；失败也只在探测区显示。
4. 切到“运行配置”，修改一个安全项（如并发数）并保存，刷新页面后仍保留。
5. 用 trainee 账号复查：导航无“服务自检”，直接请求 `/api/system/self-check` 返回 403。
6. 浏览器 Network 响应中搜索 DSN 密码、API Key、jwt key，均不出现正文。

- [ ] **Step 4: 更新文档**

- 设计稿状态改为“已实施，待用户验收”；
- `docs/index.md` 进行中计划加入本计划；
- `.context/PROJECT_STATE.md` 用不超过 4096 字节记录当前阶段；
- `CHANGELOG.md` 记录新增服务自检页与手动探测；
- 不修改冻结镜像标签或镜像文档。

- [ ] **Step 5: 文档门禁与 diff 检查**

Run:

```bash
node scripts/check-docs.mjs
node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root .
git diff --check
```

Expected: PASS；`.context/PROJECT_STATE.md` ≤4096 字节。

- [ ] **Step 6: 提交**

```bash
git add docs/plans/2026-12-04-self-check-design.md docs/plans/2026-12-04-self-check-impl.md docs/index.md .context/PROJECT_STATE.md CHANGELOG.md
git commit -m "docs(self-check): record service self-check acceptance"
```

---

## Self-Review

- **Spec coverage**：服务注册表/心跳（Task 1–2）、聚合 API/部署配置/脱敏（Task 3）、Docker 手动探测（Task 4）、前端数据层（Task 5）、共享热配置（Task 6）、页面与导航（Task 7）、验收与文档（Task 8）。
- **权限/脱敏**：Task 3 测试 owner 200 / trainee 403 / DSN 摘要不含凭据；Task 4 测试匿名 401、trainee/coach 403、固定 argv、超时与错误脱敏；Task 7 按 JWT role 过滤导航与搜索。
- **不重建镜像**：Global Constraints 与 Task 8 明确使用 `./dev.sh`。
- **类型一致性**：`selfCheckService`、`SelfCheckResponse`、`SelfCheckProbeResult` 在前后端命名一致；`showHeading` 由 Task 6 产出、Task 7 消费。
