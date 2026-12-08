package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// selfCheckTestSecret 是自检脱敏测试用的假口令：只要它出现在响应里就说明原样回显了
// 连接串，接缝（DB 摘要 / 代理摘要）失效。
const selfCheckTestSecret = "selfcheck-dummy-passphrase"

func TestSelfCheckOwnerAndRedaction(t *testing.T) {
	s, doOwner := newCTFTestServer(t)
	dsn := "postgres://selfcheck:" + selfCheckTestSecret + "@db.example/ctf?sslmode=disable&application_name=selfcheck"
	t.Setenv("CTF_PG_DSN", dsn)

	code, out := doOwner("GET", "/api/system/self-check", nil)
	if code != http.StatusOK {
		t.Fatalf("owner self-check = %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	for _, leak := range []string{selfCheckTestSecret, "postgres://", "selfcheck:", "sslmode", "application_name"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("响应泄漏 DSN 片段 %q: %s", leak, raw)
		}
	}

	var resp selfCheckResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode self-check: %v", err)
	}
	if resp.Overall == "" || resp.CollectedAt == "" {
		t.Fatalf("overall/collected_at 缺失: %+v", resp)
	}
	// 单测里请求发生在同一秒内，uptime 允许为 0；但必须远小于零值时间算出来的量级，
	// 否则说明 startedAt 没在 New 里初始化。
	if resp.UptimeSeconds < 0 || resp.UptimeSeconds > 60 {
		t.Fatalf("uptime_seconds=%d，startedAt 未正确初始化", resp.UptimeSeconds)
	}
	if len(resp.Services) == 0 {
		t.Fatal("services 为空")
	}
	if !resp.Counts.Known {
		t.Fatalf("测试库可 ping，counts 应可信: %+v", resp.Counts)
	}

	byItem := map[string]selfCheckConfigItem{}
	for _, item := range resp.Deployment {
		byItem[item.Key] = item
	}
	if got := byItem["db_target"].Value; got != "db.example:5432/ctf" {
		t.Fatalf("db_target=%q", got)
	}
	if got := byItem["db_source"].Value; got != "环境变量 CTF_PG_DSN" {
		t.Fatalf("db_source=%q", got)
	}
	for _, key := range []string{"tool_image", "jwt_key", "instance_id"} {
		if _, ok := byItem[key]; !ok {
			t.Fatalf("deployment 缺 %s 行: %+v", key, resp.Deployment)
		}
	}

	trainee := newRoleToken(t, s, "selfcheck-trainee", db.RoleTrainee)
	if code := doAsToken(s, trainee, "GET", "/api/system/self-check", nil); code != http.StatusForbidden {
		t.Fatalf("trainee self-check = %d, want 403", code)
	}
}

func TestSelfCheckDeploymentSummaries(t *testing.T) {
	cases := []struct {
		name string
		fn   func(string) string
		raw  string
		want string
	}{
		{"dsn 带端口与 query", selfCheckDBSummary, "postgres://user:" + selfCheckTestSecret + "@db.example:5433/ctf?sslmode=disable", "db.example:5433/ctf"},
		{"dsn 缺省端口", selfCheckDBSummary, "postgres://user:" + selfCheckTestSecret + "@db.example/ctf", "db.example:5432/ctf"},
		{"dsn 缺省库名", selfCheckDBSummary, "postgres://user:" + selfCheckTestSecret + "@db.example", "db.example:5432/postgres"},
		{"dsn 解析失败", selfCheckDBSummary, "postgres://user:" + selfCheckTestSecret + "@host/db%zz", "已配置（无法安全展示）"},
		{"dsn query 非法转义也不回显", selfCheckDBSummary, "postgres://user:" + selfCheckTestSecret + "@host/db?sslmode=%zz", "host:5432/db"},
		{"dsn 无 host", selfCheckDBSummary, "not a dsn", "已配置（无法安全展示）"},
		{"代理带 userinfo 与 path", selfCheckEndpointSummary, "socks5://user:" + selfCheckTestSecret + "@127.0.0.1:1080/ignored?x=1", "socks5://127.0.0.1:1080"},
		{"代理为空", selfCheckEndpointSummary, "  ", ""},
		{"代理不可解析", selfCheckEndpointSummary, "not a url", "已配置（无法安全展示）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.fn(c.raw)
			if got != c.want {
				t.Fatalf("summary=%q want %q", got, c.want)
			}
			if strings.Contains(got, selfCheckTestSecret) {
				t.Fatalf("summary 回显口令: %q", got)
			}
		})
	}
}

func TestSelfCheckOverallStatus(t *testing.T) {
	cases := []struct {
		name string
		svcs []selfCheckService
		want string
	}{
		{"全部正常", []selfCheckService{
			{Key: "postgres", Status: selfCheckOK},
			{Key: "scheduler", Status: selfCheckOK},
			{Key: "llm", Status: selfCheckNotConfigured},
		}, "healthy"},
		{"数据库 error 压过其余降级", []selfCheckService{
			{Key: "scheduler", Status: selfCheckDegraded},
			{Key: "postgres", Status: selfCheckError},
		}, "blocked"},
		{"数据库 disabled 也算 blocked", []selfCheckService{
			{Key: "postgres", Status: selfCheckDisabled},
			{Key: "scheduler", Status: selfCheckOK},
		}, "blocked"},
		{"stale 降级", []selfCheckService{{Key: "postgres", Status: selfCheckOK}, {Key: "scheduler", Status: selfCheckStale}}, "degraded"},
		{"error 降级", []selfCheckService{{Key: "postgres", Status: selfCheckOK}, {Key: "evaluation", Status: selfCheckError}}, "degraded"},
		{"degraded 降级", []selfCheckService{{Key: "postgres", Status: selfCheckOK}, {Key: "mcp_discovery", Status: selfCheckDegraded}}, "degraded"},
		{"not_started 只表示没跑，不算降级", []selfCheckService{{Key: "postgres", Status: selfCheckOK}, {Key: "mcp_discovery", Status: selfCheckNotStarted}}, "healthy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := selfCheckOverallStatus(c.svcs); got != c.want {
				t.Fatalf("overall=%s want %s", got, c.want)
			}
		})
	}
}

func TestSelfCheckPostgresFailureBlocksAndBlanksCounts(t *testing.T) {
	s, _ := newCTFTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out := s.collectSelfCheck(ctx)
	if out.Overall != "blocked" {
		t.Fatalf("overall=%s want blocked", out.Overall)
	}
	if out.Counts.Known {
		t.Fatalf("counts 查询失败时必须 known=false: %+v", out.Counts)
	}
	var pg *selfCheckService
	for _, svc := range out.Services {
		if svc.Key == "postgres" {
			svc := svc
			pg = &svc
		}
	}
	if pg == nil || pg.Status != selfCheckError || pg.LastError == "" {
		t.Fatalf("postgres 行未记录错误: %+v", pg)
	}
	switch pg.LastError {
	case selfCheckPgTimeoutDetail, selfCheckPgCanceledDetail, selfCheckPgFailedDetail:
	default:
		t.Fatalf("postgres last_error 必须是固定安全类别，实际 %q", pg.LastError)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("encode self-check: %v", err)
	}
	for _, leak := range []string{"postgres://", "user=", "host=", "selfcheck:", selfCheckTestSecret} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("数据库失败响应泄漏连接细节 %q: %s", leak, raw)
		}
	}
}

func TestSelfCheckReportSynthesizesMissingBackgroundServices(t *testing.T) {
	s := &Server{selfCheck: newSelfCheckRegistry()}
	out := s.collectSelfCheck(context.Background())
	// 没有 Manager 即 postgres disabled：整体必须 blocked，且计数不可信。
	if out.Overall != "blocked" {
		t.Fatalf("overall=%s want blocked", out.Overall)
	}
	if out.Counts.Known {
		t.Fatalf("数据源未初始化时 counts 必须 known=false: %+v", out.Counts)
	}
	byKey := map[string]selfCheckService{}
	for _, svc := range out.Services {
		byKey[svc.Key] = svc
	}
	want := []struct {
		key      string
		label    string
		kind     selfCheckKind
		interval int64
	}{
		{"scheduler", "触发器调度", selfCheckInterval, 5},
		{"evaluation", "评测循环", selfCheckInterval, 5},
		{"review_reminder", "复习提醒", selfCheckInterval, 1800},
		{"vpn_lifecycle", "VPN 生命周期", selfCheckInterval, 30},
		{"task_archive", "任务归档 worker", selfCheckResident, 0},
		{"mcp_discovery", "MCP 启动发现", selfCheckOneShot, 0},
	}
	for _, w := range want {
		svc, ok := byKey[w.key]
		if !ok {
			t.Fatalf("%s 未出现在自检聚合里", w.key)
		}
		if svc.Status != selfCheckNotStarted {
			t.Fatalf("%s status=%s want not_started", w.key, svc.Status)
		}
		if svc.Label != w.label || svc.Kind != w.kind || svc.IntervalSeconds != w.interval {
			t.Fatalf("%s 合成行不对: %+v", w.key, svc)
		}
	}
}

func TestSelfCheckReportKeepsRegisteredServices(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "scheduler", Label: "触发器调度", Kind: selfCheckInterval, Interval: 5 * time.Second})
	s := &Server{selfCheck: r}
	out := s.collectSelfCheck(context.Background())
	seen := 0
	for _, svc := range out.Services {
		if svc.Key != "scheduler" {
			continue
		}
		seen++
		if svc.Status != selfCheckStarting {
			t.Fatalf("已注册服务被合成行覆盖: %+v", svc)
		}
	}
	if seen != 1 {
		t.Fatalf("scheduler 出现 %d 次, want 1", seen)
	}
}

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
	if got := selfCheckSnapshotByKey(t, r, "archive"); got.Status != selfCheckStarting {
		t.Fatalf("resident before first beat: %+v", got)
	}
	r.Beat("archive")
	if got := selfCheckSnapshotByKey(t, r, "archive"); got.Status != selfCheckOK {
		t.Fatalf("resident after first beat: %+v", got)
	}
	r.Disable("archive", "recovery incomplete")
	if got := r.Snapshot()[0]; got.Status != selfCheckDisabled || got.Detail != "recovery incomplete" {
		t.Fatalf("disable: %+v", got)
	}
}

func selfCheckSnapshotByKey(t *testing.T, r *selfCheckRegistry, key string) selfCheckService {
	t.Helper()
	for _, svc := range r.Snapshot() {
		if svc.Key == key {
			return svc
		}
	}
	t.Fatalf("service %q not found", key)
	return selfCheckService{}
}

func TestSelfCheckRedactionAndDegrade(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "loop", Label: "循环", Kind: selfCheckInterval, Interval: time.Second})
	urlUserinfo := "test-url-secret"
	keyValue := "test-key-value"
	bearerValue := "test-bearer-value"
	skToken := "sk-" + strings.Repeat("a", 12)
	sentinels := []struct {
		name  string
		value string
	}{
		{"url userinfo", urlUserinfo},
		{"key/value", keyValue},
		{"bearer", bearerValue},
		{"sk token", skToken},
		{"url userinfo 无口令", "postgres@db.example"},
		{"user= 键值", "user=postgres"},
	}
	errText := "url=postgres://user:" + urlUserinfo + "@host/db api_key=" + keyValue +
		" Bearer " + bearerValue + " " + skToken +
		" raw=postgres://postgres@db.example/ctf lookup user=postgres"
	r.Fail("loop", errors.New(errText))
	got := r.Snapshot()[0]
	if got.Status != selfCheckError {
		t.Fatalf("status=%s want error", got.Status)
	}
	for _, s := range sentinels {
		if strings.Contains(got.LastError, s.value) {
			t.Fatalf("%s sentinel survived redaction in last_error", s.name)
		}
	}
	r.Beat("loop")
	r.Degrade("loop", "partial failure")
	if got = r.Snapshot()[0]; got.Status != selfCheckDegraded || got.Detail != "partial failure" {
		t.Fatalf("degrade: %+v", got)
	}

	r.Register(selfCheckSpec{Key: "mcp", Label: "MCP 发现", Kind: selfCheckOneShot})
	r.Complete("mcp", "api_key="+keyValue)
	r.Register(selfCheckSpec{Key: "archive", Label: "任务归档", Kind: selfCheckResident})
	r.Disable("archive", skToken)
	for _, svc := range r.Snapshot() {
		for _, s := range sentinels {
			if strings.Contains(svc.Detail, s.value) {
				t.Fatalf("%s sentinel survived redaction in detail of %s", s.name, svc.Key)
			}
		}
	}
}

func TestSelfCheckRedactionKeepsPassSemantics(t *testing.T) {
	for _, raw := range []string{"passed: 3 checks", "passing: true"} {
		if got := redactSelfCheckError(raw); got != raw {
			t.Fatalf("benign text was masked: %q -> %q", raw, got)
		}
	}
	for _, raw := range []string{"pass=value-one", "passwd=value-two", "passphrase=value-three"} {
		got := redactSelfCheckError(raw)
		if !strings.Contains(got, "****") || strings.Contains(got, "value-") {
			t.Fatalf("credential key was not masked: %q -> %q", raw, got)
		}
	}
}

func TestSelfCheckRedactErrorMasksUsernameWithoutSecret(t *testing.T) {
	// DSN 写法可以不给口令（peer/trust 认证），此时用户名仍必须被遮蔽。
	// URL 用例的断言落在 userinfo 位置：scheme 名同样是 postgres，无法只断言裸用户名。
	cases := []struct {
		name string
		in   string
		leak string
	}{
		{"URL userinfo 无口令", "ping failed: dial postgres://postgres@db.example/ctf: connection refused", "postgres@db.example"},
		{"user= 键值", "ping failed: host=db.example user=postgres database=ctf", "user=postgres"},
		{"username= 键值", "connect: username=postgres dbname=ctf", "username=postgres"},
		{"JSON 双引号 api_key", `{"api_key": "sk-abcdef12345678", "status": "ok"}`, "sk-abcdef12345678"},
		{"单引号 api_key", `error: 'api_key': 'verylongsecretvalue'; retry`, "verylongsecretvalue"},
		{"空白分隔 api_key", "api_key some-long-secret-value here", "some-long-secret-value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := redactSelfCheckError(c.in)
			if strings.Contains(got, c.leak) {
				t.Fatalf("脱敏后仍含敏感值 %q: %q", c.leak, got)
			}
			if !strings.Contains(got, "****") {
				t.Fatalf("脱敏后未出现掩码: %q", got)
			}
		})
	}
	// 正常非敏感键不被误遮。
	if got := redactSelfCheckError(`{"status": "ok", "model": "gpt-4"}`); strings.Contains(got, "****") {
		t.Fatalf("非敏感 JSON 被误遮: %q", got)
	}
}

func TestSelfCheckPostgresFailureCategoryHidesConnectionDetail(t *testing.T) {
	// pgx 的原始错误会原样带出目标信息；喂给分类器的 sentinel 必须一个都不出现在输出里。
	raw := errors.New("failed to connect to `host=db.example user=postgres database=ctf`: " +
		"dial error: postgres://postgres@db.example/ctf: connection refused")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"超时", context.DeadlineExceeded, selfCheckPgTimeoutDetail},
		{"超时（包装）", fmt.Errorf("ping: %w", context.DeadlineExceeded), selfCheckPgTimeoutDetail},
		{"请求取消", context.Canceled, selfCheckPgCanceledDetail},
		{"其他连接错误", raw, selfCheckPgFailedDetail},
	}
	leaks := []string{"postgres", "db.example", "user=", "host=", "database=", "://", "connection refused"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := selfCheckPostgresFailureCategory(c.err)
			if got != c.want {
				t.Fatalf("category=%q want %q", got, c.want)
			}
			for _, leak := range leaks {
				if strings.Contains(got, leak) {
					t.Fatalf("类别泄漏连接细节 %q: %q", leak, got)
				}
			}
		})
	}
}

func TestSelfCheckTaskArchiveWorkerDisablesWithoutDatabase(t *testing.T) {
	s := &Server{selfCheck: newSelfCheckRegistry()}
	s.startTaskArchiveWorker()

	var got *selfCheckService
	for _, svc := range s.selfCheck.Snapshot() {
		if svc.Key == "task_archive" {
			svc := svc
			got = &svc
		}
	}
	if got == nil {
		t.Fatal("task_archive 未注册")
	}
	if got.Status != selfCheckDisabled || got.Detail != "数据库未连接" {
		t.Fatalf("task_archive: status=%s detail=%q", got.Status, got.Detail)
	}
}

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

// selfCheckHistorySecret 只用于断言历史失败字段同样走脱敏，不依赖 API 测试的共享常量。
const selfCheckHistorySecret = "selfcheck-history-passphrase"

func TestSelfCheckFailureHistorySurvivesBeat(t *testing.T) {
	now := time.Unix(2000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: 5 * time.Second})

	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed api_key="+selfCheckHistorySecret))
	svc := r.Snapshot()[0]
	if svc.Status != selfCheckError {
		t.Fatalf("status=%s want error", svc.Status)
	}
	if svc.FailureCount != 1 || svc.LastFailureAt == "" {
		t.Fatalf("first failure history: %+v", svc)
	}
	if svc.LastFailure == "" || strings.Contains(svc.LastFailure, selfCheckHistorySecret) {
		t.Fatalf("last_failure 未记录或未脱敏: %q", svc.LastFailure)
	}

	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed again"))
	if svc = r.Snapshot()[0]; svc.FailureCount != 2 || svc.LastFailure != "tick failed again" {
		t.Fatalf("second failure history: %+v", svc)
	}

	now = now.Add(5 * time.Second)
	r.Beat("evaluation")
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckOK || svc.LastError != "" {
		t.Fatalf("beat must clear active error: %+v", svc)
	}
	if svc.FailureCount != 2 || svc.LastFailure != "tick failed again" || svc.LastFailureAt == "" {
		t.Fatalf("beat must keep failure history: %+v", svc)
	}
}

func TestSelfCheckDegradeDoesNotCountAsFailure(t *testing.T) {
	now := time.Unix(3000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "review_reminder", Label: "复习提醒", Kind: selfCheckInterval, Interval: 30 * time.Second})

	now = now.Add(30 * time.Second)
	r.Degrade("review_reminder", "notifier 未配置")
	svc := r.Snapshot()[0]
	if svc.Status != selfCheckDegraded {
		t.Fatalf("status=%s want degraded", svc.Status)
	}
	if svc.FailureCount != 0 || svc.LastFailure != "" || svc.LastFailureAt != "" {
		t.Fatalf("degrade 不应计入失败历史: %+v", svc)
	}
}

// TestSelfCheckReportJSONIncludesHistoryAndSynthesizedRows 锁住前端依赖的 JSON 形状：
// 历史失败字段要出现且脱敏，failure_count 为 0 也必须显式出现（不能被 omitempty 吞掉）。
func TestSelfCheckReportJSONIncludesHistoryAndSynthesizedRows(t *testing.T) {
	now := time.Unix(4000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: 5 * time.Second})

	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed api_key="+selfCheckHistorySecret))
	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed again"))
	now = now.Add(5 * time.Second)
	r.Beat("evaluation")

	s := &Server{selfCheck: r}
	raw, err := json.Marshal(s.collectSelfCheck(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), selfCheckHistorySecret) {
		t.Fatalf("响应含未脱敏历史失败: %s", raw)
	}
	var doc struct {
		Overall  string           `json:"overall"`
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Overall == "" {
		t.Fatalf("overall 缺失: %s", raw)
	}
	byKey := map[string]map[string]any{}
	for _, svc := range doc.Services {
		key, _ := svc["key"].(string)
		byKey[key] = svc
	}

	evaluation, ok := byKey["evaluation"]
	if !ok {
		t.Fatalf("evaluation 未出现在 services: %s", raw)
	}
	if got := evaluation["status"]; got != string(selfCheckOK) {
		t.Fatalf("beat 后 status=%v want ok", got)
	}
	if got := evaluation["failure_count"]; got != float64(2) {
		t.Fatalf("failure_count=%v want 2", got)
	}
	if got := evaluation["last_failure"]; got != "tick failed again" {
		t.Fatalf("last_failure=%v", got)
	}
	if _, ok := evaluation["last_failure_at"]; !ok {
		t.Fatalf("last_failure_at 未序列化: %v", evaluation)
	}
	if _, ok := evaluation["last_error"]; ok {
		t.Fatalf("beat 后不应残留 last_error: %v", evaluation)
	}

	// 0 次失败的行同样要带 failure_count，否则前端区分不了「0 次」与「没有该字段」。
	for key, svc := range byKey {
		if _, ok := svc["failure_count"]; !ok {
			t.Fatalf("%s 缺 failure_count（0 被 omitempty 吞掉）: %v", key, svc)
		}
	}

	scheduler, ok := byKey["scheduler"]
	if !ok {
		t.Fatalf("scheduler 未合成: %s", raw)
	}
	if got := scheduler["status"]; got != string(selfCheckNotStarted) {
		t.Fatalf("合成 scheduler status=%v want not_started", got)
	}
	if got := scheduler["kind"]; got != string(selfCheckInterval) {
		t.Fatalf("合成 scheduler kind=%v", got)
	}
	if got := scheduler["interval_seconds"]; got != float64(5) {
		t.Fatalf("合成 scheduler interval_seconds=%v want 5", got)
	}
	if _, ok := scheduler["last_failure"]; ok {
		t.Fatalf("合成行不应编造失败历史: %v", scheduler)
	}
}

// TestSelfCheckExpectedBackgroundMatchesRegistrations 防止合成元数据与真实注册漂移：
// not_started 行的 label/kind/interval 抄错，面板就会把「5 秒一跳」说成别的东西。
func TestSelfCheckExpectedBackgroundMatchesRegistrations(t *testing.T) {
	s, _ := newCTFTestServer(t)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		live := map[string]selfCheckSpec{}
		for _, svc := range s.selfCheck.Snapshot() {
			live[svc.Key] = selfCheckSpec{
				Key: svc.Key, Label: svc.Label, Kind: svc.Kind,
				Interval: time.Duration(svc.IntervalSeconds) * time.Second,
			}
		}
		missing, mismatch := 0, ""
		for _, want := range selfCheckExpectedBackground {
			got, ok := live[want.Key]
			if !ok {
				missing++
				continue
			}
			if got.Label != want.Label || got.Kind != want.Kind || got.Interval != want.Interval {
				mismatch = fmt.Sprintf("%s: 注册 %+v 与合成元数据 %+v 不一致", want.Key, got, want)
			}
		}
		if missing == 0 {
			if mismatch != "" {
				t.Fatal(mismatch)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("2 秒内后台循环未全部注册，无法校验合成元数据")
}

func TestSelfCheckDockerProbe(t *testing.T) {
	if want := []string{"version", "--format", "{{.Server.Version}}"}; !reflect.DeepEqual(selfCheckDockerArgs, want) {
		t.Fatalf("docker args = %v, want fixed %v", selfCheckDockerArgs, want)
	}
	old := selfCheckDockerProbe
	t.Cleanup(func() { selfCheckDockerProbe = old })
	selfCheckDockerProbe = func(context.Context) (string, error) { return "29.8.2", nil }

	_, doOwner := newCTFTestServer(t)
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
		// 两条路由的方法各自固定（GET 读面板 / POST 探活）；用错方法会先被 mux 拦成
		// 405，测不到 owner 闸门，所以这里按真实方法调用。
		for _, call := range []struct{ method, path string }{
			{"GET", "/api/system/self-check"},
			{"POST", "/api/system/self-check/probe"},
		} {
			body := map[string]any(nil)
			if call.method == "POST" {
				body = map[string]any{"kind": "docker"}
			}
			if code := doAsToken(s, tok, call.method, call.path, body); code != http.StatusForbidden {
				t.Fatalf("%s %s %s = %d, want 403", role, call.method, call.path, code)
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
	_, doOwner := newCTFTestServer(t)
	code, out := doOwner("POST", "/api/system/self-check/probe", map[string]any{"kind": "docker"})
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("timeout probe: %d %v", code, out)
	}
	if strings.Contains(fmt.Sprint(out["message"]), "toBeRedacted") {
		t.Fatalf("probe leaked error secret: %v", out)
	}
	if got := fmt.Sprint(out["message"]); got != "探测超时" {
		t.Fatalf("timeout message=%q", got)
	}

	selfCheckProbeTimeout = 5 * time.Second
	selfCheckDockerProbe = func(context.Context) (string, error) { return strings.Repeat("x", 500), nil }
	_, doOwner = newCTFTestServer(t)
	code, out = doOwner("POST", "/api/system/self-check/probe", map[string]any{"kind": "docker"})
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("success probe: %d %v", code, out)
	}
	if got := fmt.Sprint(out["message"]); len([]rune(got)) != 301 {
		t.Fatalf("success message length=%d", len([]rune(got)))
	}
}

func TestSelfCheckHTTPPathAndProxySemantics(t *testing.T) {
	httpSvc := (&Server{}).selfCheckHTTP()
	if httpSvc.Key != "http" || httpSvc.Status != selfCheckOK || httpSvc.Detail == "" {
		t.Fatalf("http service: %+v", httpSvc)
	}
	proxySvc := (&Server{m: &Manager{}}).selfCheckProxy()
	if proxySvc.Status != selfCheckNotConfigured {
		t.Fatalf("proxy status=%s want not_configured", proxySvc.Status)
	}
	dir := t.TempDir()
	if got := selfCheckPathNote(dir); got != "存在" {
		t.Fatalf("existing path note=%q", got)
	}
	if got := selfCheckPathNote(dir + "/missing"); got != "不存在或不可读" {
		t.Fatalf("missing path note=%q", got)
	}
	if got := selfCheckPathNote(""); got != "未配置" {
		t.Fatalf("empty path note=%q", got)
	}
}

// selfCheckProbeSecret 是注入给两个真实探测的假口令：它一旦出现在 HTTP 响应里，
// 就说明 /api/llm/test 或 /api/settings/web-search/test 的错误文本没走脱敏。
const selfCheckProbeSecret = "selfcheck-probe-error-secret"

func selfCheckProbeFailure() error {
	return errors.New("upstream rejected: api_key=" + selfCheckProbeSecret)
}

// assertNoProbeSecret 只报字段名与长度，绝不回显可能含 sentinel 的响应体。
func assertNoProbeSecret(t *testing.T, what string, out map[string]any) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("%s: 序列化响应用于脱敏断言失败: %v", what, err)
	}
	if strings.Contains(string(raw), selfCheckProbeSecret) {
		t.Fatalf("%s: 响应泄漏探测错误里的口令（未打印响应体，避免二次泄露）", what)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "****") {
		t.Fatalf("%s: 错误字段未出现掩码，长度 %d", what, len(msg))
	}
}

func TestSelfCheckLLMTestRedactsProbeError(t *testing.T) {
	old := selfCheckLLMTest
	t.Cleanup(func() { selfCheckLLMTest = old })
	calls := 0
	selfCheckLLMTest = func(context.Context, agent.Config) (time.Duration, string, error) {
		calls++
		return 0, "", selfCheckProbeFailure()
	}

	_, doOwner := newCTFTestServer(t)
	code, out := doOwner("POST", "/api/llm/test", map[string]any{
		"provider": "openai",
		"model":    "unit-test-model",
		// 回环地址：若测试路径回归成直连 agent.TestConnection，也只会被本机拒连。
		"base_url": "http://127.0.0.1:1/v1",
		"api_key":  "unit-test-api-key",
	})
	if calls != 1 {
		t.Fatalf("注入的 LLM 探测被调用 %d 次，测试路径绕过了 selfCheckLLMTest", calls)
	}
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("LLM 测试响应 code=%d ok=%v, want 200/false", code, out["ok"])
	}
	assertNoProbeSecret(t, "LLM 测试", out)
}

func TestSelfCheckWebSearchTestRedactsProbeError(t *testing.T) {
	old := selfCheckWebSearchProbe
	t.Cleanup(func() { selfCheckWebSearchProbe = old })
	calls := 0
	selfCheckWebSearchProbe = func(context.Context, actool.WebSearchConfig, string, int) ([]actool.SearchResult, error) {
		calls++
		return nil, selfCheckProbeFailure()
	}

	_, doOwner := newCTFTestServer(t)
	code, out := doOwner("POST", "/api/settings/web-search/test", map[string]any{
		"web_search_backend": "ddgs",
		// 同上：代理指向已关闭的本机端口，直连回归时不会打出真实外网请求。
		"web_search_proxy": "http://127.0.0.1:1",
	})
	if calls != 1 {
		t.Fatalf("注入的搜索探测被调用 %d 次，测试路径绕过了 selfCheckWebSearchProbe", calls)
	}
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("搜索测试响应 code=%d ok=%v, want 200/false", code, out["ok"])
	}
	assertNoProbeSecret(t, "搜索测试", out)
}

func TestSelfCheckFeatureFlagsToggle(t *testing.T) {
	_, doOwner := newCTFTestServer(t)

	// 1. 初始获取：应包含全部 7 个后台功能开关。
	code, out := doOwner("GET", "/api/system/self-check", nil)
	if code != http.StatusOK {
		t.Fatalf("self-check = %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	var resp selfCheckResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode self-check: %v", err)
	}
	if len(resp.FeatureFlags) != 7 {
		t.Fatalf("feature_flags count = %d, want 7", len(resp.FeatureFlags))
	}

	// 2. 通过 PUT /api/settings 开启 platform_adapters_enabled 与 connector_allow_bypass，关闭 agent_hub_enabled。
	code, setOut := doOwner("PUT", "/api/settings", map[string]any{
		"platform_adapters_enabled": true,
		"connector_allow_bypass":    true,
		"agent_hub_enabled":         false,
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d %v", code, setOut)
	}
	if setOut["platform_adapters_enabled"] != true || setOut["connector_allow_bypass"] != true || setOut["agent_hub_enabled"] != false {
		t.Fatalf("unexpected settings payload: adapters=%v bypass=%v hub=%v",
			setOut["platform_adapters_enabled"], setOut["connector_allow_bypass"], setOut["agent_hub_enabled"])
	}

	// 3. 再次读取 /api/system/self-check，状态必须与设置一致。
	code, out2 := doOwner("GET", "/api/system/self-check", nil)
	if code != http.StatusOK {
		t.Fatalf("self-check after toggle = %d %v", code, out2)
	}
	raw2, _ := json.Marshal(out2)
	var resp2 selfCheckResponse
	if err := json.Unmarshal(raw2, &resp2); err != nil {
		t.Fatalf("decode self-check 2: %v", err)
	}
	got := map[string]bool{}
	for _, f := range resp2.FeatureFlags {
		got[f.Key] = f.Enabled
	}
	if !got["platform_adapters_enabled"] || !got["connector_allow_bypass"] || got["agent_hub_enabled"] {
		t.Fatalf("self-check feature_flags mismatch: %+v", got)
	}
}
