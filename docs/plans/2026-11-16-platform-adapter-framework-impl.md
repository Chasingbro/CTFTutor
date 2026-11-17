# CTF 平台适配层框架 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 CTFTutor 现有的「CTF2 单平台出站接入」泛化成数据驱动的多平台适配层：新增平台只需写一份 JSON spec（内置预设或 LLM 从用户粘贴的文档正文生成），不重编译。

**Architecture:** 三层解耦——① Adapter Spec（JSONB 数据：认证器 × 能力面 × Op 提取规则）；② 中立 DTO（`platform.Challenge` 等，由 `platform/align` 吃）；③ 执行器（`platform/spec.Client` 解释 spec，`platform/ctf2adapt` 包装既有 typed 客户端）。两者都实现 `platform.PlatformClient`，server 层按账号所属 adapter 分派。出站全过 `platform/gateway`（熔断 + runs 流水），凭据全过 `platform/credential.Box`（AES-256-GCM）。

**Tech Stack:** Go 1.26.3（stdlib + `net/http/httptest`，不新增第三方依赖）、Postgres（幂等 `schema.sql`）、Next.js 16 / React 19 静态导出、既有 LLM provider 抽象（`s.globalProvider()`）。

**Spec:** [2026-11-16-platform-adapter-framework.md](2026-11-16-platform-adapter-framework.md)（设计稿，含调研来源与已拍板前提）。任务卡：[tasks/2026-11-16-platform-adapter-framework/card.md](../../tasks/2026-11-16-platform-adapter-framework/card.md)。

## Global Constraints

每个 Task 的要求都隐含包含本节，不再逐条重复。

- **零行为变化（P0 专属硬约束）**：P0 的 6 个 Task 只搬代码与放宽约束，不改任何既有 D2 行为。验收门是既有测试真绿，不是「新测试绿」。
- **测试库隔离**：任何碰 DB 的测试必须走 `db.TestDSN()` / `openTestDB(t)`（[db/testdsn.go:32](../../db/testdsn.go#L32)），库名不含 `test`/`e2e` 时整体 skip。**假绿陷阱**：`ARTEX_PG_DSN` 密码写错会静默 skip，收尾必须确认输出里有真实 PASS 计数而不是 `no tests to run`。
- **schema 幂等**：新表用 `CREATE TABLE IF NOT EXISTS`，新列用 `ADD COLUMN IF NOT EXISTS`，改 CHECK 照抄 [upstream/artex/db/schema.sql:204](../../upstream/artex/db/schema.sql#L204) 的 `DO $$` 条件重建模式，禁止裸 `ALTER ... DROP CONSTRAINT`。
- **凭据纪律**：Go 结构体里承载明文凭据的字段一律 `json:"-"`；凭据不进日志、不进 `platform_runs`、不进 LLM 消息、不进前端响应（只回尾 4 位 hint）；`sign.expr` 的 `{secret}` 只在签名器内部上下文求值，永不进模板变量表。
- **`platform_runs` 不得新增 URL / 查询串明文列**（签名式认证的 query 含 `sign`，入库即泄漏）。该表现有列只有 `request_sha256`（当前 `db.InsertPlatformRun` 留空），本计划由调用方填请求指纹，仍不加 URL 列。
- **模板变量白名单封闭**：`base_url`、`credential:<name>`、`collection_id`、`challenge_id`、`challenge_id_json`、`file_id`、`flag`、`flag_json`、`page`、`limit`、`search`、`category`、`difficulty`、`timestamp`、`nonce`、`sign`。白名单外的变量在**校验期**报错，不是运行期。
- **裁决哲学不变**：平台返回的 `accepted` 只驱动 `platform_submissions` 状态机；flag 正确性唯一由 `probe/platform_submission.go` + `flag_match`（哈希）判定。
- **合规**：不做登录自动化、不绕验证码、不批量注册；`provenance: reverse-engineered` 的适配器 UI 必须黄色警示；不内置 adworld / CTFHub / 春秋云境 / ctfshow 预设。
- **开关默认关**：新增 settings 键 `platform.adapters_enabled`（env `ARTEX_PLATFORM_ADAPTERS_ENABLED`），关闭时整组适配器路由 404，读取方式沿用 `platformSwitch`（[server/platform_api.go:22](../../server/platform_api.go#L22)）。
- **只读区**：`upstream/artex/` 不改；`platform/ctf2/` 本体不改（只加包装层）。
- **路由权限**：适配器写路由 `requirePlatform` + `requireOwner`；越权一律 404（不暴露资源是否存在），与既有 D2 一致。
- **提交风格**：conventional commits + 中文描述，如 `refactor(platform): 抽出 tpl 共享模板引擎`。每个 Task 收尾一次 commit，不跨 Task 攒改动。
- **并发冲突预警**：另一轮「去上游依赖与自建镜像」（[2026-11-16-de-upstream-self-hosted-image.md](2026-11-16-de-upstream-self-hosted-image.md)，待拍板）会改 `AGENTS.md`、`docs/deploy.md`、`Dockerfile`、`scripts/`。本计划只有 Task 21 碰这些文件；执行 Task 21 前先确认那一轮是否已落地，避免互相覆盖。

## File Structure

新建（Go）：

| 文件 | 职责 |
|---|---|
| `platform/tpl/tpl.go` | 共享模板引擎：`Render` / `CheckVars` / `JSONPathGet` / `SplitLiteral` / `Extract`。从 `agenthub/http_template.go` 抽出，避免 `agenthub` ↔ `platform` 互相 import |
| `platform/tpl/tpl_test.go` | 渲染、白名单校验、JSONPath、比较式求值的表驱动单测 |
| `platform/client.go` | `package platform`：`PlatformClient` 接口 + 中立 DTO + `ErrCapabilityUnsupported` |
| `platform/client_test.go` | DTO 转换辅助（`RawToString`）与接口哨兵断言 |
| `platform/ctf2adapt/ctf2adapt.go` | `ctf2.Client` → `PlatformClient` 的薄包装（字段映射 + 能力面裁剪） |
| `platform/ctf2adapt/ctf2adapt_test.go` | FlexString / RawMessage / SubFlags / Files 的映射对照测试 |
| `platform/spec/spec.go` | Spec 结构体 + `Parse` + `Validate`（纯校验，不发请求） |
| `platform/spec/auth.go` | 四型认证器 + 签名器（`applyAuth`） |
| `platform/spec/client.go` | `spec.Client`：Op 执行、envelope、extract、分页、限频、error_map |
| `platform/spec/attachments.go` | `signed_url` / `direct_url` 两模式附件下载 |
| `platform/spec/probe.go` | `DryRun` 体检与 `ProbeReport` 组装 |
| `platform/spec/presets/{ctfd,gzctf,nssctf-arena,nssctf-balderich,ctf2}.json` | 五个内置预设（`go:embed`） |
| `platform/spec/*_test.go` | 上述各文件的单测（`httptest.Server` 驱动） |
| `db/platform_adapter.go` | `platform_adapters` 表 CRUD + 预设幂等 upsert + 账号 `adapter_id` 关联查询 |
| `db/platform_adapter_test.go` | upsert 幂等、删除保护（被账号引用不可删）的 DB 测试 |
| `server/platform_adapter_api.go` | 8 条适配器路由 + `adaptersEnabled()` 开关 + 客户端分派器 |
| `server/platform_adapter_suggest.go` | LLM 生成 spec 草稿（系统 prompt / 解析 / 证据降级 / 不落库） |
| `server/platform_adapter_api_test.go`、`server/platform_adapter_suggest_test.go` | 路由权限、开关、校验清单、草稿降级的 httptest 单测 |
| `server/platform_leak_test.go` | 泄漏扫描：runs 无 URL 明文、响应与日志无凭据、签名参数不入库 |

新建（前端）：

| 文件 | 职责 |
|---|---|
| `web/src/app/(main)/ctf/platform/adapters/` 区（并入既有 `/ctf/platform` 页） | 预设卡 + custom 卡 + 「粘贴文档让 AI 生成」入口 |
| `web/src/components/ctf/platform/adapter-workbench.tsx` | spec 分节表单 + 校验错误清单 + probe 对照视图 |
| `web/src/components/ctf/platform/credential-fields.tsx` | 按 `credential_fields` 动态渲染凭据表单 |

修改（P0，全部是搬移或放宽，不改行为）：

| 文件 | 改动 |
|---|---|
| `agenthub/http_template.go` | `renderTemplate` / `checkTemplateVars` / `jsonPathGet` / `splitJSONPath` / `splitDoneLiteral` 改为调用 `platform/tpl`，保留同名包内薄包装以维持既有调用点与错误文案 |
| `platform/align/align.go:48` | `Evaluate(ch ctf2.Challenge)` → `Evaluate(ch platform.Challenge)`；`align_test.go` 同步 |
| `db/platform_challenge.go:41` | `UpsertPlatformChallenge(..., ch ctf2.Challenge, ...)` → `platform.Challenge`；`:46` 的 `remote_key` 前缀由硬编码 `ctf2:` 改为参数化 `<adapter_key>:` |
| `db/platform_card.go:76` | `CardForCommit` 的 `Origin: "ctf2"` 改为按账本行的 adapter key 取 |
| `db/schema.sql` | 新表 `platform_adapters`；`platform_accounts` / `platform_challenges` / `platform_runs` / `platform_audit` / `platform_submissions` / `mcp_grants` 的 CHECK 放宽（`DO $$`） |
| `server/platform_api.go`（8 处）、`server/platform_commit.go`（5 处）、`server/platform_review.go`（3 处）、`server/platform_submit.go:41`、`server/server.go:57` | 16 处 `ctf2.*` 直接引用改走 `platform.PlatformClient` 分派器 |

---

## Milestone P0 — 中立化重构（零行为变化）

**阶段验收门**：`go test ./platform/... ./agenthub/... ./db/... ./server/...` 真绿（DB 用例有真实 PASS 计数）+ `go vet ./...` 通过 + 既有 D2 手工路径（账号探活 → 拉题预览 → commit 建题）行为不变。

### Task 1: `platform/tpl` 共享模板引擎

**Files:**
- Create: `platform/tpl/tpl.go`
- Create: `platform/tpl/tpl_test.go`
- Modify: `agenthub/http_template.go`（`checkTemplateVars:93`、`renderTemplate:110`、`jsonPathGet:326`、`splitJSONPath:361`、`splitDoneLiteral:287`）

**Interfaces:**
- Consumes: 无（纯 stdlib）
- Produces:
  - `tpl.VarRe *regexp.Regexp`（`\{\{\s*([a-z_]+)\s*\}\}`）
  - `tpl.Render(s string, vars map[string]string) string`
  - `tpl.CheckVars(s string, check func(name string) error) error`
  - `tpl.JSONPathGet(obj any, path string) (any, bool)`
  - `tpl.SplitLiteral(expr string) (path, value string, ok bool)`
  - `tpl.Extract(obj any, expr string) (any, error)`

- [ ] **Step 1: 写失败测试**

`platform/tpl/tpl_test.go`：

```go
package tpl

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRenderLeavesUnknownVarIntact(t *testing.T) {
	got := Render("{{base_url}}/x/{{nope}}", map[string]string{"base_url": "https://a.test"})
	if got != "https://a.test/x/{{nope}}" {
		t.Fatalf("got %q", got)
	}
}

func TestCheckVarsRejectsUnknown(t *testing.T) {
	allow := map[string]bool{"base_url": true}
	err := CheckVars("{{base_url}}{{secret}}", func(name string) error {
		if !allow[name] {
			return errors.New("模板变量不支持: " + name)
		}
		return nil
	})
	if err == nil || err.Error() != "模板变量不支持: secret" {
		t.Fatalf("got %v", err)
	}
}

func TestJSONPathGetNestedAndIndex(t *testing.T) {
	var obj any
	if err := json.Unmarshal([]byte(`{"data":{"items":[{"id":"7"}]}}`), &obj); err != nil {
		t.Fatal(err)
	}
	v, ok := JSONPathGet(obj, "$.data.items[0].id")
	if !ok || v != "7" {
		t.Fatalf("got %v %v", v, ok)
	}
	if _, ok := JSONPathGet(obj, "$.data.missing"); ok {
		t.Fatal("expected miss")
	}
}

func TestExtractPredicateAndPlainPath(t *testing.T) {
	var obj any
	_ = json.Unmarshal([]byte(`{"success":true,"data":{"status":"correct","message":"ok"}}`), &obj)

	v, err := Extract(obj, "$.data.status == 'correct'")
	if err != nil || v != true {
		t.Fatalf("predicate: %v %v", v, err)
	}
	v, err = Extract(obj, "$.success")
	if err != nil || v != true {
		t.Fatalf("bool path: %v %v", v, err)
	}
	v, err = Extract(obj, "$.data.message")
	if err != nil || v != "ok" {
		t.Fatalf("string path: %v %v", v, err)
	}
	if _, err := Extract(obj, "$.nope.missing"); err == nil {
		t.Fatal("expected error for missing path")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/tpl/ -run 'TestRender|TestCheckVars|TestJSONPath|TestExtract' -v`
Expected: 编译失败 `undefined: Render`（包尚未建立）

- [ ] **Step 3: 建包，把 agenthub 的实现原样搬过来**

`platform/tpl/tpl.go` —— `Render` 抄 `agenthub/http_template.go:110` 的 `renderTemplate` 全文，`JSONPathGet` / `splitJSONPath` / `jsonPathSeg` 抄 `:326`–`:380` 全文，`VarRe` 抄该文件的 `templateVarRe` 定义，`SplitLiteral` 抄 `:287` 的 `splitDoneLiteral`（把返回类型改成 `(path, value string, ok bool)`，逻辑不变）。新增两个函数：

```go
// CheckVars 遍历模板串里的变量，逐个交给 check 判定；check 返回的错误原样上抛，
// 以便调用方保留自己的错误文案（agenthub 的 {{id}} 特例即靠此实现）。
func CheckVars(s string, check func(name string) error) error {
	for _, m := range VarRe.FindAllStringSubmatch(s, -1) {
		if err := check(m[1]); err != nil {
			return err
		}
	}
	return nil
}

// Extract 求值一条 extract 表达式：形如 "$.a.b == 'v'" 的比较式返回 bool，
// 纯 JSONPath 返回原值；路径取不到即报错（提取不出就是不通，不做静默零值）。
func Extract(obj any, expr string) (any, error) {
	expr = strings.TrimSpace(expr)
	if path, want, ok := SplitLiteral(expr); ok {
		got, found := JSONPathGet(obj, path)
		if !found {
			return nil, fmt.Errorf("提取路径不存在: %s", path)
		}
		return fmt.Sprint(got) == want, nil
	}
	v, found := JSONPathGet(obj, expr)
	if !found {
		return nil, fmt.Errorf("提取路径不存在: %s", expr)
	}
	return v, nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./platform/tpl/ -v`
Expected: PASS（4 个用例）

- [ ] **Step 5: agenthub 改为调用 tpl，删掉重复实现**

`agenthub/http_template.go`：删掉 `templateVarRe`、`renderTemplate`、`jsonPathGet`、`splitJSONPath`、`jsonPathSeg`、`splitDoneLiteral` 的定义，改为

```go
func checkTemplateVars(s string, allowID bool) error {
	return tpl.CheckVars(s, func(name string) error {
		if name == "id" {
			if allowID {
				return nil
			}
			return errors.New("{{id}} 只能出现在 poll.url")
		}
		if !allowedTemplateVars[name] {
			return fmt.Errorf("模板变量不支持: %s", name)
		}
		return nil
	})
}

func renderTemplate(s string, vars map[string]string) string { return tpl.Render(s, vars) }

func jsonPathGet(obj any, path string) (any, bool) { return tpl.JSONPathGet(obj, path) }
```

`doneLiteral` 与 `(t *HTTPTemplate) extract` 里的字面量拆分改调 `tpl.SplitLiteral`。import 加 `"github.com/Autumn-27/artex/platform/tpl"`。

- [ ] **Step 6: 跑 agenthub 全套测试确认零回归**

Run: 用 `go list ./agenthub/...` 枚举后按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 逐包 `go test -json -count=1 <单个包>`，保存退出码及测试级 PASS/FAIL/SKIP。
Expected: 与改动前同法采集的用例计数对照；全 SKIP 不算通过，不以 `=== RUN` 数冒充真实 PASS。

- [ ] **Step 7: Commit**

```bash
git add platform/tpl agenthub/http_template.go
git commit -m "refactor(platform): 抽出 platform/tpl 共享模板引擎"
```

### Task 2: 中立 DTO 与 `PlatformClient` 接口

**Files:**
- Create: `platform/client.go`
- Create: `platform/client_test.go`

**Interfaces:**
- Consumes: 无
- Produces（后续 Task 全部依赖这些确切名字）:
  - `platform.Collection{ID, Name string}`
  - `platform.SubFlag{ID string; Index, Points int; IsSolved bool}`
  - `platform.AttachmentRef{ID, Name, Mime, URL string; Size int64}`
  - `platform.AttachmentMeta{Name, Mime string; Size int64; SHA256 string}`
  - `platform.Challenge{ID, Name, Description, Category, Difficulty, SubmissionType, FlagCompletionMode, CollectionID string; Points, MaxAttempts, Solved int; IsSolved, RequiresTarget bool; SubFlags []SubFlag; Attachments []AttachmentRef; Raw json.RawMessage}`
  - `platform.ChallengePage{Items []Challenge; Page, PageSize, Total, TotalPage int}`
  - `platform.ChallengeQuery{Page, Limit int; UnsolvedOnly bool; Category, Difficulty string}`
  - `platform.SubmitResult{Accepted bool; SubmissionID string; Attempt int; IsSolved bool; Message string}`
  - `platform.ProbeStep{Capability, Method, URL string; HTTPStatus int; RawSnippet string; Extracted map[string]any; Err string}`
  - `platform.ProbeReport{AdapterKey string; OK bool; Steps []ProbeStep}`
  - `platform.ErrCapabilityUnsupported`（`errors.New`）
  - `platform.PlatformClient` 接口（设计稿 §4.6 原文）
  - `platform.RawToString(raw json.RawMessage) string`

- [ ] **Step 1: 写失败测试**

`platform/client_test.go`：

```go
package platform

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRawToStringUnquotesJSONString(t *testing.T) {
	cases := map[string]string{
		`"hello"`:        "hello",
		`"line\nbreak"`:  "line\nbreak",
		`{"a":1}`:        `{"a":1}`,
		``:               "",
		`not json at all`: "not json at all",
	}
	for in, want := range cases {
		if got := RawToString(json.RawMessage(in)); got != want {
			t.Errorf("RawToString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestErrCapabilityUnsupportedIsSentinel(t *testing.T) {
	err := errors.Join(ErrCapabilityUnsupported, errors.New("list_collections"))
	if !errors.Is(err, ErrCapabilityUnsupported) {
		t.Fatal("errors.Is 必须能识别包装后的哨兵错误")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/ -v`
Expected: 编译失败 `undefined: RawToString`

- [ ] **Step 3: 写 `platform/client.go`**

```go
// Package platform 定义 CTF 平台出站接入的中立数据模型与客户端接口。
// 本包不得 import platform/ctf2、platform/align 或任何子包：
// 子包 import 本包，反过来会成环。
package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// ErrCapabilityUnsupported 表示适配器声明不支持该能力（spec 里为 null 或列入 unsupported）。
// 调用方必须据此显示灰态，不得回退到「猜一个端点」。
var ErrCapabilityUnsupported = errors.New("适配器不支持该能力")

type Collection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SubFlag struct {
	ID       string `json:"id"`
	Index    int    `json:"index"`
	Points   int    `json:"points"`
	IsSolved bool   `json:"is_solved"`
}

type AttachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime_type"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

type AttachmentMeta struct {
	Name   string `json:"name"`
	Mime   string `json:"mime_type"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Challenge struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Description        string          `json:"description"`
	Category           string          `json:"category"`
	Difficulty         string          `json:"difficulty"`
	SubmissionType     string          `json:"submission_type"`
	FlagCompletionMode string          `json:"flag_completion_mode"`
	CollectionID       string          `json:"collection_id"`
	Points             int             `json:"points"`
	MaxAttempts        int             `json:"max_attempts"`
	Solved             int             `json:"solved"`
	IsSolved           bool            `json:"is_solved"`
	RequiresTarget     bool            `json:"requires_target"`
	SubFlags           []SubFlag       `json:"sub_flags"`
	Attachments        []AttachmentRef `json:"attachments"`
	Raw                json.RawMessage `json:"-"`
}

type ChallengePage struct {
	Items     []Challenge `json:"items"`
	Page      int         `json:"page"`
	PageSize  int         `json:"page_size"`
	Total     int         `json:"total"`
	TotalPage int         `json:"total_page"`
}

type ChallengeQuery struct {
	Page         int
	Limit        int
	UnsolvedOnly bool
	Category     string
	Difficulty   string
	Search       string
}

type SubmitResult struct {
	Accepted     bool   `json:"accepted"`
	SubmissionID string `json:"submission_id"`
	Attempt      int    `json:"attempt"`
	IsSolved     bool   `json:"is_solved"`
	Message      string `json:"message"`
}

type ProbeStep struct {
	Capability string         `json:"capability"`
	Method     string         `json:"method"`
	URL        string         `json:"url"`
	HTTPStatus int            `json:"http_status"`
	RawSnippet string         `json:"raw_snippet"`
	Extracted  map[string]any `json:"extracted"`
	Err        string         `json:"err,omitempty"`
}

type ProbeReport struct {
	AdapterKey string      `json:"adapter_key"`
	OK         bool        `json:"ok"`
	Steps      []ProbeStep `json:"steps"`
}

// PlatformClient 是平台出站接入的唯一抽象：ctf2adapt（typed 客户端包装）
// 与 spec.Client（数据驱动解释器）各自实现它，server 层按账号所属 adapter 分派。
type PlatformClient interface {
	AdapterKey() string
	Capabilities() []string
	ListCollections(ctx context.Context, limit int, search string) ([]Collection, error)
	ListChallenges(ctx context.Context, collectionID string, q ChallengeQuery) (ChallengePage, error)
	ChallengeDetail(ctx context.Context, collectionID, challengeID string) (Challenge, error)
	OpenAttachment(ctx context.Context, ref AttachmentRef) (io.ReadCloser, AttachmentMeta, error)
	SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (SubmitResult, error)
	DryRun(ctx context.Context) (ProbeReport, error)
}

// RawToString 把平台返回的 description 归一成字符串：JSON 字符串去引号并解转义，
// 对象/数组原样保留，非法 JSON 当纯文本。
func RawToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return ""
	}
	var out string
	if err := json.Unmarshal(raw, &out); err == nil {
		return out
	}
	return s
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./platform/ -v`
Expected: PASS（2 个用例）

- [ ] **Step 5: Commit**

```bash
git add platform/client.go platform/client_test.go
git commit -m "feat(platform): 新增中立 DTO 与 PlatformClient 接口"
```

### Task 3: `platform/ctf2adapt` 包装既有 typed 客户端

**Files:**
- Create: `platform/ctf2adapt/ctf2adapt.go`
- Create: `platform/ctf2adapt/ctf2adapt_test.go`

**Interfaces:**
- Consumes: `platform.PlatformClient`（Task 2）、`ctf2.Client` 的既有方法 `PracticeList(ctx, limit, search) (ctf2.PracticeList, error)`、`PracticeChallenges(ctx, ground, cq) (ctf2.ChallengePage, error)`、`ChallengeDetail(ctx, ground, cid) (ctf2.Challenge, error)`、`FileDownload(ctx, ground, cid, fileID) (ctf2.FileDownload, error)`、`SubmitFlag(...)`
- Produces:
  - `ctf2adapt.New(c *ctf2.Client) *Client`
  - `(*Client) 实现 platform.PlatformClient`
  - `ctf2adapt.ToChallenge(ch ctf2.Challenge, collectionID string) platform.Challenge`
  - `ctf2adapt.ToPage(p ctf2.ChallengePage, collectionID string) platform.ChallengePage`
  - `ctf2adapt.ToQuery(q platform.ChallengeQuery) ctf2.ChallengeQuery`

**能力面裁剪（照抄，别自行发挥）**：CTF2 支持 `list_collections`、`list_challenges`、`challenge_detail`、`attachments`（`signed_url` 模式）、`submit_flag`；**不支持** `container_lifecycle` 之外的扩展，`DryRun` 走 `PracticeList(limit=1)`。

- [ ] **Step 1: 写失败测试**

`platform/ctf2adapt/ctf2adapt_test.go`：

```go
package ctf2adapt

import (
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/platform"
	"github.com/Autumn-27/artex/platform/ctf2"
)

func TestToChallengeMapsFlexStringAndRawDescription(t *testing.T) {
	src := ctf2.Challenge{
		ID:          "42",
		Name:        "babyweb",
		Description: json.RawMessage(`"请访问 {{url}}"`),
		Category:    ctf2.FlexString(`{"zh":"Web","en":"web"}`),
		Difficulty:  ctf2.FlexString("medium"),
		SubFlags:    []ctf2.SubFlag{{ID: "f1", Index: 1, Points: 100}},
		Points:      200, MaxAttempts: 20,
		FlagCompletionMode:             "all",
		RequiresRunningTargetForSubmit: true,
		Files:                          json.RawMessage(`[{"id":"9","name":"a.zip","mime_type":"application/zip","size":12}]`),
	}
	got := ToChallenge(src, "ground-7")

	if got.Category != "Web" && got.Category != "web" {
		t.Fatalf("FlexString 未归一: %q", got.Category)
	}
	if got.Description != "请访问 {{url}}" {
		t.Fatalf("description 未去引号: %q", got.Description)
	}
	if got.CollectionID != "ground-7" || got.RequiresTarget != true || got.MaxAttempts != 20 {
		t.Fatalf("字段丢失: %+v", got)
	}
	if len(got.SubFlags) != 1 || got.SubFlags[0].ID != "f1" {
		t.Fatalf("sub_flags 未映射: %+v", got.SubFlags)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "a.zip" || got.Attachments[0].Size != 12 {
		t.Fatalf("files → attachments 未映射: %+v", got.Attachments)
	}
}

func TestToChallengeToleratesMalformedFiles(t *testing.T) {
	got := ToChallenge(ctf2.Challenge{ID: "1", Files: json.RawMessage(`not json`)}, "")
	if len(got.Attachments) != 0 {
		t.Fatalf("非法 files 必须忽略而不是报错: %+v", got.Attachments)
	}
}

func TestToQueryCarriesFilters(t *testing.T) {
	q := ToQuery(platform.ChallengeQuery{Page: 2, Limit: 50, UnsolvedOnly: true, Category: "web", Difficulty: "easy"})
	if q.Page != 2 || q.Limit != 50 || !q.UnsolvedOnly || q.Category != "web" || q.Difficulty != "easy" {
		t.Fatalf("query 未透传: %+v", q)
	}
}

func TestCapabilitiesAndUnsupported(t *testing.T) {
	c := New(ctf2.New(ctf2.DefaultBaseURL, "ctf2_test", nil))
	if c.AdapterKey() != "ctf2" {
		t.Fatalf("AdapterKey = %q", c.AdapterKey())
	}
	want := []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}
	got := c.Capabilities()
	if len(got) != len(want) {
		t.Fatalf("capabilities = %v", got)
	}
	if c.platform == nil {
		t.Fatal("包装器必须持有原客户端")
	}
}
```

> 注：`ctf2.FlexString` 的取值规则见 [platform/ctf2/types.go:11](../../platform/ctf2/types.go#L11)——先按字符串解，失败再按对象的 `zh`/`en`/`name`/`label`/`key`/`title` 取。测试对 `Category` 接受 `Web` 或 `web` 两种结果，因为归一规则由 `FlexString.String()` 决定，包装层不得自己重写它。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/ctf2adapt/ -v`
Expected: 编译失败 `undefined: ToChallenge`

- [ ] **Step 3: 写 `platform/ctf2adapt/ctf2adapt.go`**

```go
// Package ctf2adapt 让既有 typed 客户端 ctf2.Client 满足 platform.PlatformClient。
// ctf2 包本体不改：所有平台专名（Practice / ground / FlexString）在这里翻译成中立 DTO。
package ctf2adapt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Autumn-27/artex/platform"
	"github.com/Autumn-27/artex/platform/ctf2"
)

type Client struct {
	platform *ctf2.Client
}

func New(c *ctf2.Client) *Client { return &Client{platform: c} }

func (c *Client) AdapterKey() string { return "ctf2" }

func (c *Client) Capabilities() []string {
	return []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}
}

func (c *Client) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	pl, err := c.platform.PracticeList(ctx, limit, search)
	if err != nil {
		return nil, err
	}
	out := make([]platform.Collection, 0, len(pl.Items))
	for _, p := range pl.Items {
		out = append(out, platform.Collection{ID: p.ID, Name: p.Name.String()})
	}
	return out, nil
}

func (c *Client) ListChallenges(ctx context.Context, collectionID string, q platform.ChallengeQuery) (platform.ChallengePage, error) {
	page, err := c.platform.PracticeChallenges(ctx, collectionID, ToQuery(q))
	if err != nil {
		return platform.ChallengePage{}, err
	}
	return ToPage(page, collectionID), nil
}

func (c *Client) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	ch, err := c.platform.ChallengeDetail(ctx, collectionID, challengeID)
	if err != nil {
		return platform.Challenge{}, err
	}
	return ToChallenge(ch, collectionID), nil
}

func (c *Client) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	// CTF2 是 signed_url 模式：先换短时签名 URL，再无 Authorization 下载。
	// collectionID / challengeID 由调用方塞进 ref.ID 之外的上下文，这里用 ref.URL 已换取的形态。
	return nil, platform.AttachmentMeta{}, fmt.Errorf("%w: ctf2 附件走 FileDownload 换取签名 URL，由 server 层调用", platform.ErrCapabilityUnsupported)
}

func (c *Client) SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	res, err := c.platform.SubmitFlag(ctx, collectionID, challengeID, flag, subFlagID)
	if err != nil {
		return platform.SubmitResult{}, err
	}
	return platform.SubmitResult{
		Accepted: res.Accepted, SubmissionID: res.SubmissionID,
		Attempt: res.Attempt, IsSolved: res.IsSolved,
	}, nil
}

func (c *Client) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	rep := platform.ProbeReport{AdapterKey: "ctf2"}
	_, err := c.platform.PracticeList(ctx, 1, "")
	step := platform.ProbeStep{Capability: "list_collections", Method: "GET", URL: "/api/user/practice"}
	if err != nil {
		step.Err = err.Error()
	} else {
		step.HTTPStatus = 200
	}
	rep.Steps = append(rep.Steps, step)
	rep.OK = step.Err == ""
	return rep, nil
}

func ToQuery(q platform.ChallengeQuery) ctf2.ChallengeQuery {
	return ctf2.ChallengeQuery{
		Page: q.Page, Limit: q.Limit, UnsolvedOnly: q.UnsolvedOnly,
		Category: q.Category, Difficulty: q.Difficulty,
	}
}

func ToPage(p ctf2.ChallengePage, collectionID string) platform.ChallengePage {
	out := platform.ChallengePage{
		Page: p.Page, PageSize: p.PageSize, Total: p.Total, TotalPage: p.TotalPage,
	}
	for _, ch := range p.Items {
		out.Items = append(out.Items, ToChallenge(ch, collectionID))
	}
	return out
}

func ToChallenge(ch ctf2.Challenge, collectionID string) platform.Challenge {
	out := platform.Challenge{
		ID: ch.ID, Name: ch.Name,
		Description:        platform.RawToString(ch.Description),
		Category:           ch.Category.String(),
		Difficulty:         ch.Difficulty.String(),
		SubmissionType:     ch.EffectiveSubmissionType(),
		FlagCompletionMode: ch.FlagCompletionMode,
		CollectionID:       collectionID,
		Points:             ch.Points, MaxAttempts: ch.MaxAttempts,
		IsSolved: ch.IsSolved, RequiresTarget: ch.RequiresRunningTargetForSubmit,
		Raw: ch.RawPayload(),
	}
	for _, sf := range ch.SubFlags {
		out.SubFlags = append(out.SubFlags, platform.SubFlag{
			ID: sf.ID, Index: sf.Index, Points: sf.Points, IsSolved: sf.IsSolved,
		})
	}
	var files []platform.AttachmentRef
	if len(ch.Files) > 0 {
		_ = json.Unmarshal(ch.Files, &files) // 非法 files 忽略：附件缺失不该让整题拉不下来
	}
	out.Attachments = files
	return out
}
```

> 两处需在实现时核对真实签名，不一致就以代码为准并同步改测试：
> ① `ctf2.Client.SubmitFlag` 的参数顺序与是否有 `confirmation` 入参（[platform/ctf2/client.go](../../platform/ctf2/client.go) 里 `SubmitFlag` 恒传 `confirmation: true`）；
> ② `ctf2.Challenge` 是否有 `RawPayload()` 方法——没有就用 `json.Marshal(ch)` 的结果填 `Raw`。

- [ ] **Step 4: 跑测试确认通过 + 接口哨兵断言**

在 `ctf2adapt.go` 末尾加编译期断言：

```go
var _ platform.PlatformClient = (*Client)(nil)
```

Run: `go test ./platform/... -v && go vet ./platform/...`
Expected: PASS，vet 无输出

- [ ] **Step 5: Commit**

```bash
git add platform/ctf2adapt
git commit -m "feat(platform): ctf2adapt 包装 typed 客户端为 PlatformClient"
```

### Task 4: `platform/align` 与 `db` 层解耦 ctf2

**Files:**
- Modify: `platform/align/align.go:8`（import）、`:48`（`Evaluate` 签名）、`:50-86`（字段访问）
- Modify: `platform/align/align_test.go`（构造中立 DTO 而非 `ctf2.Challenge`）
- Modify: `db/platform_challenge.go:41`（`UpsertPlatformChallenge` 签名）、`:46`（`remote_key` 拼装）
- Modify: `db/platform_card.go:76`（`CardForCommit` 的 `Origin`）
- Modify: `server/platform_api.go:545`（`align.Evaluate(ch)` 调用点，改吃映射后的中立 DTO）

**Interfaces:**
- Consumes: `platform.Challenge`（Task 2）、`ctf2adapt.ToChallenge`（Task 3）
- Produces:
  - `align.Evaluate(ch platform.Challenge) align.Result`
  - `db.UpsertPlatformChallenge(adapterKey string, accountID int64, sourceKind, collectionID string, ch platform.Challenge, res align.Result, raw []byte) (db.PlatformChallenge, error)`
  - `db.RemoteKey(adapterKey string, accountID int64, sourceKind, collectionID, challengeID string) string`

- [ ] **Step 1: 写失败测试（remote_key 存量兼容是重点）**

追加到 `db/platform_challenge_test.go`（无该文件则新建，纯函数测试不需要 DB）：

```go
package db

import "testing"

func TestRemoteKeyKeepsLegacyCTF2Format(t *testing.T) {
	// 存量行的 key 形如 ctf2:3:practice:ground-7:42，泛化后必须逐字节相同，
	// 否则已建的题会与账本失联。
	got := RemoteKey("ctf2", 3, "practice", "ground-7", "42")
	if got != "ctf2:3:practice:ground-7:42" {
		t.Fatalf("got %q", got)
	}
}

func TestRemoteKeyForOtherAdapters(t *testing.T) {
	cases := map[string]string{
		RemoteKey("ctfd", 1, "collection", "", "9"):          "ctfd:1:collection::9",
		RemoteKey("nssctf-arena", 2, "arena_attempt", "a-1", "7"): "nssctf-arena:2:arena_attempt:a-1:7",
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./db/ -run TestRemoteKey -v`
Expected: 编译失败 `undefined: RemoteKey`

- [ ] **Step 3: 实现 `RemoteKey` 并改造 `UpsertPlatformChallenge`**

`db/platform_challenge.go`：

```go
// RemoteKey 拼装账本主键。<adapter_key>:<account_id>:<source_kind>:<collection_id>:<challenge_id>
// ——ctf2 存量格式（ctf2:3:practice:ground-7:42）是该式在 adapter=ctf2、source=practice 下的特例。
func RemoteKey(adapterKey string, accountID int64, sourceKind, collectionID, challengeID string) string {
	return fmt.Sprintf("%s:%d:%s:%s:%s", adapterKey, accountID, sourceKind, collectionID, challengeID)
}

func (d *DB) UpsertPlatformChallenge(adapterKey string, accountID int64, sourceKind, collectionID string,
	ch platform.Challenge, res align.Result, raw []byte) (PlatformChallenge, error) {
	remoteKey := RemoteKey(adapterKey, accountID, sourceKind, collectionID, ch.ID)
	// ……其余逻辑不变
}
```

import 从 `"github.com/Autumn-27/artex/platform/ctf2"` 换成 `"github.com/Autumn-27/artex/platform"`；函数体里所有 `ch.Category.String()` 之类的 FlexString 访问改成 `ch.Category`（中立 DTO 已是 string）。

`db/platform_card.go:76`：`Origin: "ctf2"` 改为 `Origin: adapterKey`——`PlatformChallenge` 结构体新增 `AdapterKey string`（由 `scanPlatformChallenge` 从 `platform_accounts.platform` 或新列 `adapter_id` 反查填充；P0 阶段 ctf2 行仍恒为 `"ctf2"`）。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./db/ -run TestRemoteKey -v`
Expected: PASS（2 个用例）

- [ ] **Step 5: align 改吃中立 DTO**

`platform/align/align.go`：import 换 `platform`；签名改 `func Evaluate(ch platform.Challenge) Result`；函数体三处替换——

| 原 | 新 |
|---|---|
| `ch.Category.String()` | `ch.Category` |
| `ch.Difficulty.String()` | `ch.Difficulty` |
| `ch.EffectiveSubmissionType()` | `ch.SubmissionType`（映射时已由 `ctf2adapt.ToChallenge` 调 `EffectiveSubmissionType()` 填好） |

`ch.SubFlags` / `ch.FlagCompletionMode` 字段名不变，无需改。`align_test.go` 里的 fixture 从 `ctf2.Challenge{Category: ctf2.FlexString("web")}` 改成 `platform.Challenge{Category: "web"}`，**用例数与断言一条不减**。

- [ ] **Step 6: 修 server 调用点并跑全套**

`server/platform_api.go:530-550`（`pgPlatformPullPreview`）：原来 `align.Evaluate(ch)` 直接吃 `ctf2.Challenge`，改为

```go
neutral := ctf2adapt.ToChallenge(ch, req.Ground)
res := align.Evaluate(neutral)
remoteKey := db.RemoteKey("ctf2", req.AccountID, "practice", req.Ground, cid)
// ……
pc, err := s.m.pg.UpsertPlatformChallenge("ctf2", req.AccountID, "practice", req.Ground, neutral, res, raw)
```

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: build/vet 干净；测试全 PASS 或按既有规则 skip（DB 用例须有真实 PASS 计数，见 Global Constraints 的假绿陷阱）

- [ ] **Step 7: Commit**

```bash
git add platform/align db/platform_challenge.go db/platform_card.go server/platform_api.go
git commit -m "refactor(platform): align 与账本改吃中立 DTO，remote_key 前缀泛化"
```

### Task 5: schema — `platform_adapters` 表与既有 CHECK 放宽

**Files:**
- Modify: `db/schema.sql`（`platform_accounts` 段 [db/schema.sql:1644](../../db/schema.sql#L1644)、`platform_challenges` 段 [:1668](../../db/schema.sql#L1668)、`platform_runs` 段 [:1698](../../db/schema.sql#L1698)，以及文件末尾新增一段）
- Modify: `db/ctf_schema_test.go`（追加约束断言）

**Interfaces:**
- Produces: 表 `platform_adapters`；列 `platform_accounts.adapter_id BIGINT NULL`；`platform_accounts.identity_kind` 允许 `'api_token'`/`'cookie'`/`'signed_key'`；`platform_challenges.source_kind` 允许 `'collection'`/`'arena_attempt'`/`'exercise'`

- [ ] **Step 1: 先查真实约束名（不要猜）**

Run（对着开发库执行，只读）:

```bash
docker exec ctftutor-postgres psql -U artex -d artex -c \
"SELECT conrelid::regclass AS tbl, conname, pg_get_constraintdef(oid)
   FROM pg_constraint
  WHERE conrelid::regclass::text LIKE 'platform_%' OR conrelid::regclass::text = 'mcp_grants'
  ORDER BY 1, 2;"
```

Expected: 打出各表 CHECK 约束的真实名字与定义。把结果贴进 commit message 或任务卡，作为下一步 `DO $$` 里 `conname` 的依据。

- [ ] **Step 2: 写新表 DDL**

在 `db/schema.sql` 的 `platform_accounts` 段**之前**插入（外键要求被引用表先存在）：

```sql
-- 平台适配器：一份 spec = 一个平台怎么调（设计稿 §5.1）。
-- preset 由 go:embed 内置并在启动时幂等 upsert；custom 由用户生成。
CREATE TABLE IF NOT EXISTS platform_adapters (
    id              BIGSERIAL PRIMARY KEY,
    key             TEXT NOT NULL UNIQUE,
    label           TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('preset','custom')),
    provenance      TEXT NOT NULL DEFAULT 'custom'
                    CHECK (provenance IN ('official','opensource','reverse-engineered','custom')),
    spec            JSONB NOT NULL,
    capabilities    TEXT[] NOT NULL DEFAULT '{}',
    unsupported     TEXT[] NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'unverified'
                    CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code TEXT NOT NULL DEFAULT '',
    last_probe_at   TIMESTAMPTZ,
    created_by      BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_adapters_kind ON platform_adapters(kind);
```

- [ ] **Step 3: 放宽既有 CHECK（照抄 upstream 的 `DO $$` 条件重建模式）**

`platform_accounts`：`CREATE TABLE` 内联 CHECK 同步改成新形态（让全新库一步到位），并追加升级块——

```sql
ALTER TABLE platform_accounts ADD COLUMN IF NOT EXISTS adapter_id BIGINT REFERENCES platform_adapters(id);

-- platform 的取值从 IN ('ctf2') 放宽为非空：CHECK 不能跨表引用 platform_adapters.key，
-- key 的有效性由 adapter_id 外键 + 应用层校验保证（设计稿 §5.2）。
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_accounts_platform_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%<> ''''%' THEN
        ALTER TABLE platform_accounts DROP CONSTRAINT platform_accounts_platform_check;
        ALTER TABLE platform_accounts ADD CONSTRAINT platform_accounts_platform_check
            CHECK (platform <> '');
    END IF;

    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_accounts_identity_kind_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%signed_key%' THEN
        ALTER TABLE platform_accounts DROP CONSTRAINT platform_accounts_identity_kind_check;
        ALTER TABLE platform_accounts ADD CONSTRAINT platform_accounts_identity_kind_check
            CHECK (identity_kind IN ('agent','pat','api_token','cookie','signed_key'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'platform_accounts_adapter_check') THEN
        ALTER TABLE platform_accounts ADD CONSTRAINT platform_accounts_adapter_check
            CHECK (platform <> 'ctf2' OR adapter_id IS NULL OR adapter_id > 0);
    END IF;
END $$;
```

`platform_challenges`（`source_kind` 放宽；`practice_ground_id` **保留列名**，语义泛化为集合 id）：

```sql
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_challenges_source_kind_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%arena_attempt%' THEN
        ALTER TABLE platform_challenges DROP CONSTRAINT platform_challenges_source_kind_check;
        ALTER TABLE platform_challenges ADD CONSTRAINT platform_challenges_source_kind_check
            CHECK (source_kind IN ('practice','collection','arena_attempt','exercise'));
    END IF;
END $$;
```

> `platform_runs` / `platform_audit` / `platform_submissions` / `mcp_grants` 的 `operation` / `event` 枚举若存在 CHECK，同样按上面的条件重建模式放宽到 spec 能力面（`spec.list_challenges`、`spec.challenge_detail`、`spec.submit_flag`、`spec.attachments`、`spec.dry_run`、`adapter_created`、`adapter_updated`、`adapter_probed`、`adapter_disabled`）。Step 1 的查询结果里没有 CHECK 的表就跳过——**不要凭想象加约束**。

- [ ] **Step 4: 写约束断言测试**

追加到 `db/ctf_schema_test.go`（沿用该文件既有的 `openTestDB(t)` 风格；DB 不可达即 skip）：

```go
func TestPlatformAdaptersSchema(t *testing.T) {
	d := openTestDB(t)

	if _, err := d.exec(`INSERT INTO platform_adapters (key, label, kind, provenance, spec)
		VALUES ('tpl-test', 'tpl', 'custom', 'custom', '{"spec_version":1}'::jsonb)`); err != nil {
		t.Fatalf("插入合法行失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.exec(`DELETE FROM platform_adapters WHERE key = 'tpl-test'`) })

	if _, err := d.exec(`INSERT INTO platform_adapters (key, label, kind, provenance, spec)
		VALUES ('tpl-bad', 'x', 'weird', 'custom', '{}'::jsonb)`); err == nil {
		t.Fatal("kind 的 CHECK 未生效")
	}
	if _, err := d.exec(`INSERT INTO platform_adapters (key, label, kind, spec)
		VALUES ('tpl-bad2', 'x', 'custom', '{}'::jsonb)`); err == nil {
		t.Fatal("provenance 缺省值应生效且不允许非法值——此插入应成功，失败说明 DEFAULT 丢了")
	}
}

func TestPlatformAccountsAcceptsNewIdentityKinds(t *testing.T) {
	d := openTestDB(t)
	for _, kind := range []string{"agent", "pat", "api_token", "cookie", "signed_key"} {
		if _, err := d.exec(`INSERT INTO platform_accounts (platform, label, identity_kind, status, credential_ref)
			VALUES ('ctfd', 'k-'+$1, $1, 'active', 'env:NOPE')`, kind); err != nil {
			t.Fatalf("identity_kind=%s 被拒: %v", kind, err)
		}
	}
	t.Cleanup(func() { _, _ = d.exec(`DELETE FROM platform_accounts WHERE platform = 'ctfd'`) })

	if _, err := d.exec(`INSERT INTO platform_accounts (platform, label, identity_kind, status, credential_ref)
		VALUES ('', 'empty', 'agent', 'active', 'env:NOPE')`); err == nil {
		t.Fatal("platform 空串必须被 CHECK 拒绝")
	}
}
```

> `d.exec` 用该测试文件里既有的执行辅助名（可能是 `d.db.ExecContext`）；`platform_accounts` 的必填列以 `db/schema.sql:1644` 实际定义为准，缺列就补进 INSERT。

- [ ] **Step 5: 跑测试确认通过（含幂等重跑）**

Run: `go test ./db/ -run 'TestPlatform' -v`
Expected: PASS。**再跑一次**确认幂等（`DO $$` 第二次执行不报错、不重复加约束）：
`go test ./db/ -run 'TestPlatform' -v -count=1` 后手动重启一次后端（`./dev.sh` 或 `docker compose restart artex`），看日志无 schema 报错。

- [ ] **Step 6: Commit**

```bash
git add db/schema.sql db/ctf_schema_test.go
git commit -m "feat(db): platform_adapters 表与平台账号约束放宽（幂等）"
```

### Task 6: server 分派器与 16 处耦合点

**Files:**
- Create: `server/platform_dispatch.go`
- Create: `server/platform_dispatch_test.go`
- Modify: `db/platform.go`（`PlatformAccount` 加 `Platform` 字段；`PlatformAccountByID`:72-78 与 `ListPlatformAccounts`:94-110 的 SELECT+Scan 补 `platform` 列——列已存在，见 schema:1646）
- Modify: `server/platform_api.go`（`:102`、`:153`、`:168`、`:352`、`:446`、`:482`、`:487`、`:531`）
- Modify: `server/platform_commit.go`（`:145`、`:213`、`:230`、`:256`、`:358`）
- Modify: `server/platform_review.go`（`:123`、`:140`、`:243`）
- Modify: `server/platform_submit.go:41`
- Modify: `server/server.go:57`

**Interfaces:**
- Consumes: `platform.PlatformClient`、`ctf2adapt.New`、既有 `s.platformClient(accountID)`（[server/platform_api.go:153](../../server/platform_api.go#L153)）
- Produces:
  - `(*Server) platformClientFor(accountID int64) (platform.PlatformClient, db.PlatformAccount, error)`
  - `(*Server) adapterKeyFor(a db.PlatformAccount) string`

- [ ] **Step 1: 写失败测试**

`server/platform_dispatch_test.go`：

```go
package server

import (
	"errors"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform"
)

func TestAdapterKeyForAccount(t *testing.T) {
	s := &Server{}
	cases := []struct{ acct db.PlatformAccount; want string }{
		{db.PlatformAccount{Platform: "ctf2"}, "ctf2"},
		{db.PlatformAccount{Platform: ""}, "ctf2"}, // 存量行 platform 列可能为空，按 ctf2 兜底
		{db.PlatformAccount{Platform: "ctfd"}, "ctfd"},
	}
	for _, c := range cases {
		if got := s.adapterKeyFor(c.acct); got != c.want {
			t.Errorf("adapterKeyFor(%q) = %q, want %q", c.acct.Platform, got, c.want)
		}
	}
}

func TestPlatformClientForUnknownAdapterIsNotPanic(t *testing.T) {
	// P0 只认 ctf2；spec.Client 在 P1 才接上。未知 adapter 必须返回可判定错误，
	// 不能 nil 解引用 panic。
	s := &Server{}
	_, err := s.clientForAdapterKey("ctfd", nil)
	if err == nil || !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("got %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./server/ -run 'TestAdapterKey|TestPlatformClientFor' -v`
Expected: 编译失败 `s.adapterKeyFor undefined`

- [ ] **Step 3: 写 `server/platform_dispatch.go`**

```go
package server

import (
	"fmt"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform"
	"github.com/Autumn-27/artex/platform/ctf2adapt"
)

// adapterKeyFor 决定账号走哪个适配器。空 platform 列按 ctf2 兜底：
// D2 存量行早于 adapter_id 列存在，不能因为放宽约束就把它们判成未知平台。
func (s *Server) adapterKeyFor(a db.PlatformAccount) string {
	if a.Platform == "" {
		return "ctf2"
	}
	return a.Platform
}
```

> **前置改动**：`db.PlatformAccount` 现在**没有** `Platform` 字段（结构体见 [db/platform.go:17-27](../../db/platform.go#L17)，`PlatformAccountByID` 的 Scan 见 [:76](../../db/platform.go#L76)），但表里有 `platform` 列（[db/schema.sql:1646](../../db/schema.sql#L1646)，Task 5 已把它的 CHECK 从 `IN ('ctf2')` 放宽成 `<> ''`）。本 Step 必须先把 `Platform string \`json:"platform"\`` 加进结构体，并在 `PlatformAccountByID` 与 `ListPlatformAccounts`（[:94-110](../../db/platform.go#L94)）的 SELECT + Scan 里补上这一列——**列已存在，只是没被读出来**。`json:"platform"` 可以回给前端（它只是平台名，不是凭据）。

```go

// clientForAdapterKey 按 adapter key 造客户端。P0 只有 ctf2；
// P1 的 Task 14 在此接上 spec.Client。
func (s *Server) clientForAdapterKey(key string, c any) (platform.PlatformClient, error) {
	switch key {
	case "ctf2":
		cc, ok := c.(interface{ /* *ctf2.Client */ })
		_ = cc
		if !ok {
			return nil, fmt.Errorf("%w: ctf2 客户端未就绪", platform.ErrCapabilityUnsupported)
		}
		return nil, nil // 实现时替换为 ctf2adapt.New(c.(*ctf2.Client))
	default:
		return nil, fmt.Errorf("%w: 适配器 %s 尚未启用", platform.ErrCapabilityUnsupported, key)
	}
}

// platformClientFor 是既有 s.platformClient 的中立化版本：
// 解凭据 → 造 typed 客户端 → 按 adapter key 包装成 PlatformClient。
func (s *Server) platformClientFor(accountID int64) (platform.PlatformClient, db.PlatformAccount, error) {
	c, a, err := s.platformClient(accountID)
	if err != nil {
		return nil, a, err
	}
	key := s.adapterKeyFor(a)
	if key != "ctf2" {
		return nil, a, fmt.Errorf("%w: 适配器 %s 尚未启用", platform.ErrCapabilityUnsupported, key)
	}
	return ctf2adapt.New(c), a, nil
}
```

> `clientForAdapterKey` 的 `any` 形参只是为了让 P0 的单测能在不连 DB 的情况下断言「未知 adapter 不 panic」。P1 Task 14 把它换成真实签名 `clientForAdapterKey(key string, spec *spec.Spec, cred map[string]string) (platform.PlatformClient, error)`，届时同步改测试——**这是计划内的一次签名变更，不是遗留 TODO**。实现时若发现该抽象多余，直接删掉这个函数，只保留 `platformClientFor`，并把测试改成断言 `platformClientFor` 对未知 key 的错误。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./server/ -run 'TestAdapterKey|TestPlatformClientFor' -v`
Expected: PASS

- [ ] **Step 5: 逐个替换 16 处耦合点**

按下表把 `s.platformClient(id)` 的返回值用法改成走 `platformClientFor(id)`；**只改数据获取路径，不改错误码与文案**（前端与既有测试依赖它们）：

| 文件:行 | 现状 | 改成 |
|---|---|---|
| `server/platform_api.go:352` | `client.AgentMe(ctx)`（agent 探活） | 保持 typed 调用（探活是 ctf2 专有能力，不进中立接口）；仅在其外层加 `if s.adapterKeyFor(acct) != "ctf2" { writeErr(w, 422, "该适配器不支持 agent 探活"); return }` |
| `server/platform_api.go:446` | `client.PracticeList(...)` | `cli.ListCollections(ctx, limit, search)` |
| `server/platform_api.go:482-487` | `client.PracticeChallenges(...)` | `cli.ListChallenges(ctx, ground, q)` |
| `server/platform_api.go:531` | `client.ChallengeDetail(...)` | `cli.ChallengeDetail(ctx, req.Ground, cid)` |
| `server/platform_commit.go:145` | `client.FileDownload(...)` | 保持 typed（`signed_url` 模式），外层加 `attachments.mode` 判定，P1 Task 10 再接 `OpenAttachment` |
| `server/platform_commit.go:213/230/256/358` | 环境生命周期 `EnvStart/EnvGet/EnvExtend/EnvStop` | 保持 typed + 外层 `if key != "ctf2" → 422 "该适配器不支持靶机生命周期"`（设计稿 §3：v1 显式 unsupported） |
| `server/platform_review.go:123/140/243` | `client.SubmitFlag(...)` | `cli.SubmitFlag(ctx, collectionID, challengeID, flag, subFlagID)` |
| `server/platform_submit.go:41` | 同上 | 同上 |
| `server/server.go:57` | 构造期引用 `ctf2.DefaultBaseURL` | 保留，另加 `platformBase` 为空时按 adapter 的 `spec.base_url` 取值（P1 Task 14 落实） |

每改 3–4 处就跑一次 `go build ./...`，不要一次改完再编。

- [ ] **Step 6: 全套回归**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: 全绿。**P0 验收门**：`server/platform_tools_test.go`、`platform/align`、`platform/gateway`、`platform/credential` 的用例数与 P0 开工前完全一致（用 `go test ./... -v 2>&1 | grep -c '=== RUN'` 前后对照，写进 commit message）。

- [ ] **Step 7: Commit**

```bash
git add server/platform_dispatch.go server/platform_dispatch_test.go server/platform_api.go \
        server/platform_commit.go server/platform_review.go server/platform_submit.go server/server.go
git commit -m "refactor(server): 平台出站改走 PlatformClient 分派器（P0 零行为变化）"
```

---

## Milestone P1 — spec 引擎与预设库

**阶段验收门**：① 单测覆盖四型认证器的头注入与签名、变量白名单越界拒绝、extract 对照表、附件两模式；② 本机 docker 起一个 CTFd，用 `ctfd` 预设跑通「探活 → 拉题 → 建题 → 交 flag」正负例（Task 19 做端到端，本阶段的门是单测 + CRUD API 通）。

### Task 7: `platform/spec` 结构与 `Validate`

**Files:**
- Create: `platform/spec/spec.go`
- Create: `platform/spec/spec_test.go`

**Interfaces:**
- Consumes: `tpl.CheckVars` / `tpl.VarRe`（Task 1）
- Produces:
  - `spec.Spec`、`spec.Auth`、`spec.CredentialField`、`spec.SignSpec`、`spec.Op`、`spec.Envelope`、`spec.Attachments`、`spec.Pagination`、`spec.Limits`
  - `spec.Parse(raw []byte) (*Spec, error)`
  - `(*Spec) Validate() []error`（返回全部问题，不只第一条——UI 要一次列全）
  - `(*Spec) Supported(capability string) bool`
  - `spec.Capabilities`（`[]string{"list_collections","list_challenges","challenge_detail","attachments","submit_flag"}`）
  - `spec.AllowedVars`（白名单 map，Global Constraints 里那 16 个）
  - `spec.ValidateBaseURL(raw string, allowLocal bool) error`

- [ ] **Step 1: 写失败测试**

`platform/spec/spec_test.go`：

```go
package spec

import "testing"

const minimalCTFd = `{
  "spec_version": 1,
  "key": "ctfd",
  "label": "CTFd",
  "provenance": "opensource",
  "base_url": "https://ctf.example.com",
  "auth": {
    "mode": "token-prefix",
    "header": "Authorization",
    "prefix": "Token",
    "credential_fields": [{"name": "api_token", "label": "API Token", "secret": true}]
  },
  "capabilities": {
    "list_collections": null,
    "list_challenges": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges",
      "envelope": {"ok_path": "$.success", "data_path": "$.data"},
      "extract": {"items": "$.data"}
    },
    "challenge_detail": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges/{{challenge_id}}"
    },
    "attachments": {"mode": "direct_url", "auth": "inherit", "op": null},
    "submit_flag": {
      "method": "POST",
      "url": "{{base_url}}/api/v1/challenges/attempt",
      "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
      "extract": {"accepted": "$.data.status == 'correct'", "message": "$.data.message"},
      "error_map": {"401": "credential_invalid", "429": "rate_limited"}
    }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": {"mode": "none"},
  "limits": {"min_interval_ms": 500, "max_page_size": 100},
  "evidence": {"list_challenges": "GET /api/v1/challenges", "submit_flag": "POST /api/v1/challenges/attempt"}
}`

func TestParseMinimalCTFdIsClean(t *testing.T) {
	s, err := Parse([]byte(minimalCTFd))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	if s.Supported("list_collections") {
		t.Fatal("null capability 必须判为不支持")
	}
	if !s.Supported("submit_flag") {
		t.Fatal("submit_flag 应支持")
	}
}

func TestValidateRejectsUnknownTemplateVar(t *testing.T) {
	s, err := Parse([]byte(minimalCTFd))
	if err != nil {
		t.Fatal(err)
	}
	op := s.CapabilitiesOps["list_challenges"]
	op.URL = "{{base_url}}/api?token={{secret}}"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("白名单外变量必须在校验期报错")
	}
}

func TestValidateRejectsBadAuthMode(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "oauth2"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("未知 auth.mode 必须报错")
	}
}

func TestValidateRequiresCredentialFieldsPerMode(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "signed-query"
	s.Auth.CredentialFields = nil
	errs := s.Validate()
	if len(errs) == 0 {
		t.Fatal("signed-query 缺 key/secret 字段必须报错")
	}
}

func TestValidateCollectsAllProblemsNotJustFirst(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "oauth2"
	s.Key = ""
	if errs := s.Validate(); len(errs) < 2 {
		t.Fatalf("应一次列出全部问题，got %d: %v", len(errs), errs)
	}
}

func TestValidateBaseURLRejectsLoopbackWithoutOptIn(t *testing.T) {
	if err := ValidateBaseURL("http://127.0.0.1:8080", false); err == nil {
		t.Fatal("回环 + http 未勾选本地端点必须拒绝")
	}
	if err := ValidateBaseURL("http://127.0.0.1:8080", true); err != nil {
		t.Fatalf("勾选本地端点后应放行: %v", err)
	}
	if err := ValidateBaseURL("ftp://ctf.example.com", true); err == nil {
		t.Fatal("非 http(s) scheme 必须拒绝")
	}
	if err := ValidateBaseURL("https://ctf.example.com", false); err != nil {
		t.Fatalf("正常 https 应放行: %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -v`
Expected: 编译失败 `undefined: Parse`

- [ ] **Step 3: 写 `platform/spec/spec.go`**

结构体字段严格对应设计稿 §4.1–§4.3 的 JSON 键（用 tag 固定），要点：

```go
package spec

type Spec struct {
	SpecVersion    int                    `json:"spec_version"`
	Key            string                 `json:"key"`
	Label          string                 `json:"label"`
	Provenance     string                 `json:"provenance"`
	BaseURL        string                 `json:"base_url"`
	Auth           Auth                   `json:"auth"`
	Capabilities   map[string]*Op         `json:"capabilities"` // attachments 走独立字段
	Attachments    *Attachments           `json:"-"`
	Unsupported    []string               `json:"unsupported"`
	Pagination     Pagination             `json:"pagination"`
	Limits         Limits                 `json:"limits"`
	TermsNote      string                 `json:"terms_note"`
	Evidence       map[string]string      `json:"evidence"`

	// 解析后填充：list_collections / list_challenges / challenge_detail / submit_flag 四个 Op
	CapabilitiesOps map[string]*Op `json:"-"`
}

type Auth struct {
	Mode             string            `json:"mode"`
	CredentialFields []CredentialField `json:"credential_fields"`
	Header           string            `json:"header"`
	Prefix           string            `json:"prefix"`
	Sign             *SignSpec         `json:"sign"`
}

type CredentialField struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	Secret       bool   `json:"secret"`
	RequiredWhen string `json:"required_when"`
}

type SignSpec struct {
	Algo   string            `json:"algo"`
	Expr   string            `json:"expr"`
	Params map[string]string `json:"params"`
}

type Op struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	Query    map[string]string `json:"query"`
	Body     string            `json:"body"`
	Envelope *Envelope         `json:"envelope"`
	Extract  map[string]string `json:"extract"`
	ItemMap  map[string]string `json:"item_map"` // 列表数组元素 → 中立字段（key=中立字段，value=平台键名）
	ErrorMap map[string]string `json:"error_map"`
}

type Envelope struct {
	OKPath   string `json:"ok_path"`
	DataPath string `json:"data_path"`
}

type Attachments struct {
	Mode string `json:"mode"` // signed_url | direct_url
	Auth string `json:"auth"` // inherit | none
	Op   *Op    `json:"op"`
}

type Pagination struct {
	Mode         string `json:"mode"` // none | page | offset | cursor
	PageSizeKey  string `json:"page_size_key"`
	CursorPath   string `json:"cursor_path"`
	MaxPages     int    `json:"max_pages"`
}

type Limits struct {
	MinIntervalMs int `json:"min_interval_ms"`
	MaxPageSize   int `json:"max_page_size"`
}
```

`Parse` 需要一段自定义解码：`capabilities.attachments` 的形状是 `{mode, auth, op}` 而不是 Op，所以先解到 `map[string]json.RawMessage`，把 `attachments` 单独解成 `*Attachments`，其余四个解成 `*Op` 填进 `CapabilitiesOps`（值为 `null` 时不填）。

`Validate` 按顺序收集**全部**问题（每条 `error` 前缀带上节名，如 `auth.mode: 未知值 oauth2`）：

1. `spec_version == 1`；`key` 非空且匹配 `^[a-z0-9][a-z0-9-]{1,40}$`；`label` 非空
2. `provenance ∈ {official, opensource, reverse-engineered, custom}`
3. `ValidateBaseURL(BaseURL, false)`
4. `auth.mode ∈ {bearer, token-prefix, cookie-csrf, signed-query, custom-header, none}`；`token-prefix`/`custom-header` 必须有 `header`；`token-prefix` 必须有 `prefix`；`signed-query` 必须有 `sign.algo == "sha256"`、`sign.expr` 非空、`credential_fields` 里同时有 `key`（secret=false）与 `secret`（secret=true）；`cookie-csrf` 必须有 `credential_fields` 里的 `cookie` 与 `csrf_token`
5. `credential_fields[].name` 匹配 `^[a-z_]{1,32}$` 且不重复；`secret` 字段名不得叫 `secret` 以外的……**修正**：`secret` 是允许的字段名（signed-query 用），但 `secret: true` 的字段不得出现在任何 Op 的 `url`/`query`/`headers` 模板里（只能被签名器消费）
6. 每个非 nil Op：`method ∈ {GET,POST,PUT,DELETE}`；`url` 必须以 `{{base_url}}` 开头；`tpl.CheckVars` 对 `url`/`body`/`headers` 的每个值/`query` 的每个值用 `AllowedVars` 校验
7. `extract` 的值必须是 `$.` 开头的路径或比较式；`error_map` 的 key 必须是三位数字串
8. `unsupported` 里出现的名字必须在 `spec.Capabilities` 全集（含 v1 之外的 `container_lifecycle`、`scoreboard`）内
9. `pagination.mode ∈ {none, page, offset, cursor}`；非 none 时 `list_challenges` 的 Op 必须存在
10. `limits.min_interval_ms >= 0`（缺省填 500）、`max_page_size ∈ [1, 200]`（缺省填 100）
11. **证据闸门**：`CapabilitiesOps` 里每个非 nil 能力，`Evidence[cap]` 必须非空且长度 ≥ 20 字符；缺失即报错 `evidence.<cap>: 缺文档原文摘录，该能力将被降级为 unsupported`（`suggest` 路径靠这条把幻觉端点挤出去，见 Task 15）

`Supported(cap)` = `CapabilitiesOps[cap] != nil`（`attachments` 特判 `Attachments != nil && Attachments.Mode != ""`）。

`ValidateBaseURL` 从 `agenthub` 的 `validateAgentHubBaseURL` 抽出共用逻辑（Global Constraints §9.4）：scheme 必须 http/https；host 非空；回环或私网 IP 段（`127.0.0.0/8`、`10/8`、`172.16/12`、`192.168/16`、`::1`）在 `allowLocal == false` 时拒绝。**agenthub 侧改为调用本函数**，删掉重复实现。

- [ ] **Step 4: 跑测试确认通过**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: spec 全 PASS；agenthub 仍全绿（`ValidateBaseURL` 抽公用后行为不变）

- [ ] **Step 5: Commit**

```bash
git add platform/spec/spec.go platform/spec/spec_test.go agenthub
git commit -m "feat(platform): adapter spec 结构与 Validate（含证据闸门）"
```

### Task 8: 四型认证器与签名器

**Files:**
- Create: `platform/spec/auth.go`
- Create: `platform/spec/auth_test.go`

**Interfaces:**
- Consumes: `spec.Spec` / `spec.Auth` / `spec.SignSpec`（Task 7）
- Produces:
  - `spec.ApplyAuth(req *http.Request, a Auth, path string, creds map[string]string) error`
  - `spec.Signer`（内部）+ `spec.SignParams(a Auth, path string, creds map[string]string, now time.Time) (map[string]string, error)`
  - `spec.BearerField(a Auth) (CredentialField, error)`
  - `spec.RequiredCredNames(a Auth) []string`

**规则（照抄，不要自行发挥）**：

- `bearer` / `token-prefix` / `custom-header` 三型取 **`credential_fields` 里第一个 `secret: true` 的字段**作为 token（声明顺序即优先级，确定性且不需要额外配置项）。
- `bearer` → `Authorization: Bearer <token>`（`auth.header` 非空时用它代替 `Authorization`）；`token-prefix` → `<header>: <prefix> <token>`；`custom-header` → `<header>: <token>`（无空格无前缀）。
- `cookie-csrf` → `Cookie: <名为 cookie 的字段>` + `<auth.header 或 "CSRF-Token">: <名为 csrf_token 的字段>`。
- `signed-query` → 用 `SignParams` 算出 query 参数并加到 `req.URL.Query()`；**不加任何认证头**。
- `none` → 什么都不做。
- `{secret}` 只在签名器内部求值，**永不进模板变量表**（`spec.Client` 构造 vars 时不调用本文件的任何函数拿 secret）。

- [ ] **Step 1: 写失败测试**

`platform/spec/auth_test.go`：

```go
package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func req(t *testing.T, raw string) *http.Request {
	t.Helper()
	r, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestApplyAuthBearerAndPrefixAndCustom(t *testing.T) {
	cases := []struct {
		mode, header, prefix, want string
	}{
		{"bearer", "", "", "Authorization=Bearer tok"},
		{"bearer", "X-Auth", "", "X-Auth=Bearer tok"},
		{"token-prefix", "Authorization", "Token", "Authorization=Token tok"},
		{"custom-header", "Authentication", "", "Authentication=tok"},
	}
	for _, c := range cases {
		a := Auth{Mode: c.mode, Header: c.header, Prefix: c.prefix,
			CredentialFields: []CredentialField{{Name: "api_token", Secret: true}}}
		r := req(t, "https://ctf.test/api")
		if err := ApplyAuth(r, a, "/api", map[string]string{"api_token": "tok"}); err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		name, val, _ := strings.Cut(c.want, "=")
		if got := r.Header.Get(name); got != val {
			t.Errorf("%s: header %s = %q, want %q", c.mode, name, got, val)
		}
	}
}

func TestApplyAuthCookieCSRF(t *testing.T) {
	a := Auth{Mode: "cookie-csrf", CredentialFields: []CredentialField{
		{Name: "cookie", Secret: true}, {Name: "csrf_token", Secret: true}}}
	r := req(t, "https://ctf.test/api/game/1")
	err := ApplyAuth(r, a, "/api/game/1", map[string]string{"cookie": "sid=abc", "csrf_token": "zzz"})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Header.Get("Cookie"); got != "sid=abc" {
		t.Errorf("Cookie = %q", got)
	}
	if got := r.Header.Get("CSRF-Token"); got != "zzz" {
		t.Errorf("CSRF-Token = %q", got)
	}
}

func TestApplyAuthMissingCredentialIsError(t *testing.T) {
	a := Auth{Mode: "bearer", CredentialFields: []CredentialField{{Name: "api_token", Secret: true}}}
	err := ApplyAuth(req(t, "https://ctf.test/api"), a, "/api", map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "api_token") {
		t.Fatalf("缺凭据必须点名缺哪个字段，got %v", err)
	}
}

func TestSignParamsKnownAnswer(t *testing.T) {
	a := Auth{
		Mode: "signed-query",
		Sign: &SignSpec{
			Algo:   "sha256",
			Expr:   "/v2/api/{path}#{key}#{timestamp}#{secret}",
			Params: map[string]string{"key": "key", "timestamp": "time", "sign": "sign"},
		},
		CredentialFields: []CredentialField{
			{Name: "key", Secret: false}, {Name: "secret", Secret: true}},
	}
	creds := map[string]string{"key": "K", "secret": "S"}
	now := time.Unix(1700000000, 0)

	params, err := SignParams(a, "/problem/get", creds, now)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("/v2/api//problem/get#K#1700000000#S"))
	if params["sign"] != hex.EncodeToString(want[:]) {
		t.Fatalf("sign = %s", params["sign"])
	}
	if params["key"] != "K" || params["time"] != "1700000000" {
		t.Fatalf("params = %v", params)
	}
	if _, leaked := params["secret"]; leaked {
		t.Fatal("secret 不得作为 query 参数出现")
	}
}

func TestApplyAuthSignedQueryPutsParamsInURLNotHeaders(t *testing.T) {
	a := Auth{
		Mode: "signed-query",
		Sign: &SignSpec{Algo: "sha256", Expr: "{path}#{key}#{timestamp}#{secret}",
			Params: map[string]string{"key": "key", "timestamp": "time", "sign": "sign"}},
		CredentialFields: []CredentialField{{Name: "key"}, {Name: "secret", Secret: true}},
	}
	r := req(t, "https://ctf.test/v2/api/problem/get")
	if err := ApplyAuth(r, a, "/v2/api/problem/get", map[string]string{"key": "K", "secret": "S"}); err != nil {
		t.Fatal(err)
	}
	q := r.URL.Query()
	if q.Get("sign") == "" || q.Get("time") == "" || q.Get("key") != "K" {
		t.Fatalf("query = %v", q)
	}
	if strings.Contains(r.URL.String(), "S") && !strings.Contains(r.URL.String(), "sign=") {
		t.Fatal("secret 明文不得进 URL")
	}
	if len(r.Header) != 0 {
		t.Fatalf("signed-query 不应加认证头: %v", r.Header)
	}
}

func TestRequiredCredNamesCoversDeclaredFields(t *testing.T) {
	a := Auth{Mode: "cookie-csrf", CredentialFields: []CredentialField{
		{Name: "cookie", Secret: true}, {Name: "csrf_token", Secret: true}}}
	got := RequiredCredNames(a)
	if len(got) != 2 || got[0] != "cookie" || got[1] != "csrf_token" {
		t.Fatalf("got %v", got)
	}
}

var _ = url.Values{}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -run 'TestApplyAuth|TestSignParams|TestRequiredCred' -v`
Expected: 编译失败 `undefined: ApplyAuth`

- [ ] **Step 3: 写 `platform/spec/auth.go`**

```go
package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// BearerField 返回承载 token 的字段：声明顺序里第一个 secret 字段。
func BearerField(a Auth) (CredentialField, error) {
	for _, f := range a.CredentialFields {
		if f.Secret {
			return f, nil
		}
	}
	return CredentialField{}, fmt.Errorf("auth.%s 需要至少一个 secret 凭据字段", a.Mode)
}

// RequiredCredNames 列出该认证器要求用户填写的凭据字段名（前端据此渲染表单）。
func RequiredCredNames(a Auth) []string {
	out := make([]string, 0, len(a.CredentialFields))
	for _, f := range a.CredentialFields {
		out = append(out, f.Name)
	}
	return out
}

func ApplyAuth(req *http.Request, a Auth, path string, creds map[string]string) error {
	pick := func(name string) (string, error) {
		v := strings.TrimSpace(creds[name])
		if v == "" {
			return "", fmt.Errorf("缺少凭据字段 %s", name)
		}
		return v, nil
	}
	header := a.Header
	if header == "" {
		header = "Authorization"
	}
	switch a.Mode {
	case "none", "":
		return nil
	case "bearer", "token-prefix", "custom-header":
		f, err := BearerField(a)
		if err != nil {
			return err
		}
		tok, err := pick(f.Name)
		if err != nil {
			return err
		}
		switch a.Mode {
		case "bearer":
			req.Header.Set(header, "Bearer "+tok)
		case "token-prefix":
			prefix := a.Prefix
			if prefix == "" {
				prefix = "Token"
			}
			req.Header.Set(header, prefix+" "+tok)
		default:
			req.Header.Set(header, tok)
		}
		return nil
	case "cookie-csrf":
		ck, err := pick("cookie")
		if err != nil {
			return err
		}
		csrf, err := pick("csrf_token")
		if err != nil {
			return err
		}
		req.Header.Set("Cookie", ck)
		csrfHeader := a.Header
		if csrfHeader == "" {
			csrfHeader = "CSRF-Token"
		}
		req.Header.Set(csrfHeader, csrf)
		return nil
	case "signed-query":
		params, err := SignParams(a, path, creds, time.Now())
		if err != nil {
			return err
		}
		q := req.URL.Query()
		for k, v := range params {
			q.Set(k, v)
		}
		req.URL.RawQuery = q.Encode()
		return nil
	default:
		return fmt.Errorf("未知 auth.mode: %s", a.Mode)
	}
}

// SignParams 按 sign.expr 求值并把结果映射成 query 参数。
// Sign.Params 的语义是 token → query 参数名，token 只认 key / secret / timestamp / sign。
// {secret} 只在这里出现，调用方拿不到、模板渲染器也拿不到。
func SignParams(a Auth, path string, creds map[string]string, now time.Time) (map[string]string, error) {
	if a.Sign == nil || a.Sign.Algo != "sha256" {
		return nil, fmt.Errorf("signed-query 需要 sign.algo=sha256")
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	tokens := map[string]string{
		"path":      path,
		"key":       creds["key"],
		"secret":    creds["secret"],
		"timestamp": ts,
	}
	for name, val := range tokens {
		if name != "path" && val == "" && name != "timestamp" {
			// key / secret 缺一个都算不出签名；path 为空是合法的（根路径）
			if name == "key" || name == "secret" {
				return nil, fmt.Errorf("缺少凭据字段 %s", name)
			}
		}
	}
	expr := a.Sign.Expr
	for name, val := range tokens {
		expr = strings.ReplaceAll(expr, "{"+name+"}", val)
	}
	if strings.Contains(expr, "{") {
		return nil, fmt.Errorf("sign.expr 含未知 token: %s", expr)
	}
	sum := sha256.Sum256([]byte(expr))
	tokens["sign"] = hex.EncodeToString(sum[:])

	out := map[string]string{}
	for token, paramName := range a.Sign.Params {
		v, ok := tokens[token]
		if !ok {
			return nil, fmt.Errorf("sign.params 含未知 token: %s", token)
		}
		if token == "secret" {
			return nil, fmt.Errorf("sign.params 不得把 secret 作为 query 参数下发")
		}
		out[paramName] = v
	}
	return out, nil
}
```

> `TestSignParamsKnownAnswer` 里 expr 是 `/v2/api/{path}#...` 而 `path` 传的是 `/problem/get`，所以拼出来是 `/v2/api//problem/get`（双斜杠）——这正是 Balderich 官方 SDK 的行为（base 里带 `/v2/api/`，签名串里再写一次前缀）。**不要"顺手修正"成单斜杠**，否则签名对不上；预设 JSON 里按平台文档原文写 expr，path 传 `req.URL.Path`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./platform/spec/ -v`
Expected: Task 7 + Task 8 的用例全 PASS

- [ ] **Step 5: Commit**

```bash
git add platform/spec/auth.go platform/spec/auth_test.go
git commit -m "feat(platform): spec 四型认证器与 signed-query 签名器"
```

### Task 9: `spec.Client` — Op 执行、envelope、extract、分页、限频

**Files:**
- Create: `platform/spec/client.go`
- Create: `platform/spec/client_test.go`

**Interfaces:**
- Consumes: `tpl.Render` / `tpl.Extract` / `tpl.JSONPathGet`（Task 1）、`ApplyAuth`（Task 8）、`platform.PlatformClient`（Task 2）、`gateway.Gateway.Do`（既有，[platform/gateway/gateway.go:61](../../platform/gateway/gateway.go#L61)）
- Produces:
  - `spec.New(s *Spec, creds map[string]string, gw *gateway.Gateway, accountID int64, hc *http.Client) *Client`
  - `spec.Client` 实现 `platform.PlatformClient`（`var _ platform.PlatformClient = (*Client)(nil)`）
  - `spec.APIError{HTTPStatus int; Code, Message string; Retryable bool; RetryAfterMs int}`，方法 `Error() string` / `HTTPStatus() int` / `ErrCode() string` / `IsRetryable() bool` / `RetryAfterMs() int`（**照抄 `agenthub.APIError` 的形状**，让它满足 `gateway.StatusError`，见 [platform/gateway/gateway.go:33](../../platform/gateway/gateway.go#L33)）
  - `(*Client) Vars(capability string, extra map[string]string) map[string]string`（导出以便 Task 18 的泄漏扫描断言 vars 里没有 secret）

**执行流程（每个 Op 固定七步）**：

1. 限频：距上次同 Op 调用不足 `limits.min_interval_ms` 则 `time.Sleep` 补足（用 `sync.Mutex` + `map[string]time.Time` 记每 Op 上次时间）
2. 构造 vars：白名单 16 个变量，`credential:<name>` 展开为**非 secret** 字段的值；`secret` 字段**不进 vars**
3. `tpl.Render` 出 URL 与 body；`tpl.CheckVars` 已在 Validate 做过，运行期不重复校验
4. `http.NewRequest` + `ApplyAuth(req, s.Auth, req.URL.Path, creds)`
5. `gw.Do(ctx, accountID, "spec."+capability, func() error { … })` 包住实际发送
6. envelope：`ok_path` 存在且求值为 false → 按 `error_map` 归一成 `APIError`；否则 `data_path` 存在时取其子树作为 extract 的根，缺省用整个响应体
7. extract：逐条 `tpl.Extract`，映射进中立 DTO

- [ ] **Step 1: 写失败测试**

`platform/spec/client_test.go`：

```go
package spec

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/platform"
)

const ctfdLikeSpec = `{
  "spec_version": 1, "key": "ctfd-test", "label": "CTFd test", "provenance": "opensource",
  "base_url": "%s",
  "auth": {"mode": "token-prefix", "header": "Authorization", "prefix": "Token",
           "credential_fields": [{"name": "api_token", "secret": true}]},
  "capabilities": {
    "list_collections": null,
    "list_challenges": {
      "method": "GET", "url": "{{base_url}}/api/v1/challenges",
      "query": {"page": "{{page}}", "limit": "{{limit}}"},
      "envelope": {"ok_path": "$.success", "data_path": "$.data"},
      "extract": {"items": "$.data", "total": "$.meta.pagination.total", "page": "$.meta.pagination.page"}
    },
    "challenge_detail": {
      "method": "GET", "url": "{{base_url}}/api/v1/challenges/{{challenge_id}}",
      "extract": {"id": "$.data.id", "name": "$.data.name", "category": "$.data.category",
                  "description": "$.data.description", "points": "$.data.value"}
    },
    "attachments": {"mode": "direct_url", "auth": "inherit", "op": null},
    "submit_flag": {
      "method": "POST", "url": "{{base_url}}/api/v1/challenges/attempt",
      "headers": {"Content-Type": "application/json"},
      "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
      "extract": {"accepted": "$.data.status == 'correct'", "message": "$.data.message"},
      "error_map": {"401": "credential_invalid", "429": "rate_limited"}
    }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": {"mode": "none"},
  "limits": {"min_interval_ms": 0, "max_page_size": 100},
  "evidence": {"list_challenges": "GET /api/v1/challenges 列出全部题目",
               "challenge_detail": "GET /api/v1/challenges/<id> 返回题面",
               "submit_flag": "POST /api/v1/challenges/attempt 提交 flag"}
}`

func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	raw := []byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", srv.URL, 1))
	s, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	s.BaseURL = srv.URL
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	return New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client()), srv
}

func TestListChallengesExtractsItems(t *testing.T) {
	var gotAuth, gotQuery string
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery = r.Header.Get("Authorization"), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"name":"a","category":"web","value":100}],
			"meta":{"pagination":{"page":1,"total":1}}}`))
	})
	page, err := cli.ListChallenges(context.Background(), "", platform.ChallengeQuery{Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Token tok" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if !strings.Contains(gotQuery, "page=1") || !strings.Contains(gotQuery, "limit=20") {
		t.Errorf("query = %q", gotQuery)
	}
	if len(page.Items) != 1 || page.Items[0].Name != "a" || page.Items[0].Category != "web" {
		t.Fatalf("items = %+v", page.Items)
	}
	if page.Total != 1 || page.Page != 1 {
		t.Fatalf("pagination = %+v", page)
	}
}

func TestSubmitFlagPredicateExtractAndBody(t *testing.T) {
	var body string
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := json.Marshal(map[string]any{})
		_ = b
		buf := make([]byte, 1024)
		n, _ := r.Body.Read(buf)
		body = string(buf[:n])
		_, _ = w.Write([]byte(`{"success":true,"data":{"status":"correct","message":"ok"}}`))
	})
	res, err := cli.SubmitFlag(context.Background(), "", "7", `flag{a"b}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted || res.Message != "ok" {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(body, `"challenge_id": 7`) {
		t.Errorf("challenge_id_json 未渲染成裸数字: %s", body)
	}
	if !strings.Contains(body, `"submission": "flag{a\"b}"`) {
		t.Errorf("flag_json 未做 JSON 转义: %s", body)
	}
}

func TestEnvelopeNotOKMapsToAPIError(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"success":false,"message":"slow down"}`))
	})
	_, err := cli.SubmitFlag(context.Background(), "", "7", "x", "")
	var ae *APIError
	if !asAPIError(err, &ae) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if ae.Code != "rate_limited" || ae.HTTPStatus != 429 {
		t.Fatalf("ae = %+v", ae)
	}
	if !ae.IsRetryable() {
		t.Fatal("429 应判为可重试，交给 gateway 熔断计数")
	}
}

func TestUnsupportedCapabilityReturnsSentinel(t *testing.T) {
	cli, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("不该发出请求") })
	_, err := cli.ListCollections(context.Background(), 10, "")
	if err == nil || !strings.Contains(err.Error(), platform.ErrCapabilityUnsupported.Error()) {
		t.Fatalf("got %v", err)
	}
}

func TestVarsNeverContainSecret(t *testing.T) {
	s, err := Parse([]byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", "https://ctf.test", 1)))
	if err != nil {
		t.Fatal(err)
	}
	cli := New(s, map[string]string{"api_token": "SUPERSECRET", "key": "K", "secret": "S"}, nil, 1, http.DefaultClient)
	vars := cli.Vars("submit_flag", map[string]string{"challenge_id": "7", "flag": "f"})
	for k, v := range vars {
		if strings.Contains(v, "SUPERSECRET") || strings.Contains(v, "S") && k == "credential:secret" {
			t.Fatalf("vars 泄漏凭据: %s=%s", k, v)
		}
		if k == "credential:secret" || k == "secret" {
			t.Fatalf("secret 不得出现在 vars 里: %s", k)
		}
	}
	if vars["challenge_id_json"] != "7" || vars["flag_json"] != `"f"` {
		t.Fatalf("vars = %v", vars)
	}
}
```

> `asAPIError` 用 `errors.As` 包一层即可（`func asAPIError(err error, target **APIError) bool { return errors.As(err, target) }`），或直接写 `errors.As`——测试里保持与仓库既有风格一致（[platform/gateway/gateway_test.go](../../platform/gateway/gateway_test.go) 用的写法）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -run 'TestListChallenges|TestSubmitFlag|TestEnvelope|TestUnsupportedCapability|TestVars' -v`
Expected: 编译失败 `undefined: New`

- [ ] **Step 3: 写 `platform/spec/client.go`**

要点（完整实现按上面的七步流程写，这里给必须一致的部分）：

```go
type Client struct {
	spec      *Spec
	creds     map[string]string
	gw        *gateway.Gateway
	accountID int64
	hc        *http.Client

	mu   sync.Mutex
	last map[string]time.Time // 每 Op 上次调用时间，用于 min_interval_ms
}

func New(s *Spec, creds map[string]string, gw *gateway.Gateway, accountID int64, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{spec: s, creds: creds, gw: gw, accountID: accountID, hc: hc,
		last: map[string]time.Time{}}
}

func (c *Client) AdapterKey() string { return c.spec.Key }

func (c *Client) Capabilities() []string {
	out := []string{}
	for _, cap := range Capabilities {
		if c.spec.Supported(cap) {
			out = append(out, cap)
		}
	}
	return out
}

// Vars 构造白名单模板变量。credential:<name> 只展开 secret=false 的字段；
// secret 字段由 ApplyAuth / SignParams 在请求构造阶段单独消费，永不进这张表。
func (c *Client) Vars(capability string, extra map[string]string) map[string]string {
	vars := map[string]string{
		"base_url":  strings.TrimRight(c.spec.BaseURL, "/"),
		"timestamp": strconv.FormatInt(time.Now().Unix(), 10),
		"nonce":     strconv.FormatInt(time.Now().UnixNano(), 36),
		"page":      "1", "limit": "50", "search": "", "category": "", "difficulty": "",
		"collection_id": "", "challenge_id": "", "challenge_id_json": "null",
		"file_id": "", "flag": "", "flag_json": `""`,
	}
	for _, f := range c.spec.Auth.CredentialFields {
		if f.Secret {
			continue
		}
		vars["credential:"+f.Name] = c.creds[f.Name]
	}
	for k, v := range extra {
		vars[k] = v
	}
	if id := vars["challenge_id"]; id != "" {
		vars["challenge_id_json"] = jsonNumberOrString(id) // 数字则裸输出，否则 JSON 字符串
	}
	if f := vars["flag"]; f != "" {
		if b, err := json.Marshal(f); err == nil {
			vars["flag_json"] = string(b)
		}
	}
	return vars
}
```

`doOp(ctx, capability, extra map[string]string) (any, error)` 是唯一的出站点：限频 → 渲染 → 建请求 → `ApplyAuth` → `gw.Do` 包裹 `hc.Do` → 读 body（`io.LimitReader(resp.Body, 8<<20)`）→ envelope → 返回解析后的 `any`。`gw == nil` 时直接调用（单测与 dry-run 用），非 nil 时 operation 名为 `"spec." + capability`。

四个能力的映射：

| 方法 | Op | extract → DTO |
|---|---|---|
| `ListChallenges` | `list_challenges` | `items` → `[]platform.Challenge`（逐条按 §4.5 目标键填字段，未知键忽略）；`total`/`page`/`page_size` → `ChallengePage` |
| `ChallengeDetail` | `challenge_detail` | 直接填 `platform.Challenge`，`CollectionID` 用入参 |
| `SubmitFlag` | `submit_flag` | `accepted`/`submission_id`/`attempt`/`is_solved`/`message` → `platform.SubmitResult` |
| `ListCollections` | `list_collections` | `items` → `[]platform.Collection` |

extract 的目标键必须是设计稿 §4.5 表里的字段名；出现表外键时 `Validate` 就该拦下（Task 7 第 6 条），运行期再遇到直接忽略并记一条 `log.Printf("[platform] spec %s: 未知 extract 键 %s", …)`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./platform/spec/ -v && go vet ./platform/...`
Expected: 全 PASS

- [ ] **Step 5: Commit**

```bash
git add platform/spec/client.go platform/spec/client_test.go
git commit -m "feat(platform): spec.Client 解释器（Op/envelope/extract/限频）"
```

### Task 10: 附件两模式

**Files:**
- Create: `platform/spec/attachments.go`
- Create: `platform/spec/attachments_test.go`
- Modify: `server/platform_commit.go:127-178`（`downloadPlatformAttachments` 增加 `direct_url` 分支）

**Interfaces:**
- Consumes: `spec.Attachments`（Task 7）、`ApplyAuth`（Task 8）
- Produces:
  - `(*Client) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error)`
  - `(*Client) FetchSignedURL(ctx context.Context, collectionID, challengeID, fileID string) (string, error)`（`signed_url` 模式：`attachments.op` 换短时 URL）
  - `server.fetchAttachment(ctx, cli platform.PlatformClient, ref platform.AttachmentRef) ([]byte, platform.AttachmentMeta, error)`

**规则**：`mode: signed_url` 时先打 `attachments.op` 拿 URL，再**不带认证**下载（签名 URL 与调用者绑定，加 Authorization 会被拒——CTF2 实测行为，见 [server/platform_commit.go:153](../../server/platform_commit.go#L153) 注释）；`mode: direct_url` 时直接用 `ref.URL` 下载，`auth: inherit` 则带认证头、`auth: none` 则不带。两种模式都走 `io.LimitReader(resp.Body, 64<<20)` 与 sha256。

- [ ] **Step 1: 写失败测试**

`platform/spec/attachments_test.go`：

```go
package spec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/platform"
)

func signedURLSpec(base string) string {
	return strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", base, 1)
}

func TestOpenAttachmentDirectURLWithInheritedAuth(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/a.zip":
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("ZIPDATA"))
		default:
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	s, err := Parse([]byte(signedURLSpec(srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	s.BaseURL = srv.URL
	s.Attachments = &Attachments{Mode: "direct_url", Auth: "inherit"}
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, meta, err := cli.OpenAttachment(context.Background(),
		platform.AttachmentRef{Name: "a.zip", URL: srv.URL + "/files/a.zip"})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	if string(data) != "ZIPDATA" {
		t.Fatalf("body = %q", data)
	}
	if gotAuth != "Token tok" {
		t.Errorf("inherit 模式必须带认证头，got %q", gotAuth)
	}
	sum := sha256.Sum256(data)
	if meta.SHA256 != hex.EncodeToString(sum[:]) || meta.Size != 7 || meta.Name != "a.zip" {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestOpenAttachmentDirectURLWithoutAuth(t *testing.T) {
	var gotAuth = "unset"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("x"))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	s.Attachments = &Attachments{Mode: "direct_url", Auth: "none"}
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, _, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{URL: srv.URL + "/a"})
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if gotAuth != "" {
		t.Fatalf("auth:none 不得带认证头，got %q", gotAuth)
	}
}

func TestOpenAttachmentSignedURLTwoStep(t *testing.T) {
	var steps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		steps = append(steps, r.URL.Path+"?"+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v1/files/9/url":
			_, _ = w.Write([]byte(`{"success":true,"data":{"url":"` + "http://" + r.Host + `/signed/9?sig=abc" + `"}}`))
		case "/signed/9":
			if r.Header.Get("Authorization") != "" {
				t.Error("签名 URL 下载不得带 Authorization")
			}
			_, _ = w.Write([]byte("PAYLOAD"))
		default:
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	s.Attachments = &Attachments{Mode: "signed_url", Auth: "none", Op: &Op{
		Method: "GET",
		URL:    "{{base_url}}/api/v1/files/{{file_id}}/url",
		Extract: map[string]string{"url": "$.data.url"},
	}}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rc, meta, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "9", Name: "p.bin"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if string(data) != "PAYLOAD" || meta.Size != 7 {
		t.Fatalf("data=%q meta=%+v", data, meta)
	}
	if len(steps) != 2 || !strings.HasPrefix(steps[0], "/api/v1/files/9/url?Token tok") {
		t.Fatalf("两步调用顺序或认证头不对: %v", steps)
	}
}

func TestOpenAttachmentUnsupportedMode(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.test")))
	s.BaseURL = "https://ctf.test"
	s.Attachments = nil
	cli := New(s, nil, nil, 1, nil)
	_, _, err := cli.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "1"})
	if err == nil || !strings.Contains(err.Error(), platform.ErrCapabilityUnsupported.Error()) {
		t.Fatalf("got %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -run TestOpenAttachment -v`
Expected: FAIL `OpenAttachment 未实现` 或编译失败

- [ ] **Step 3: 实现 `attachments.go`**

`OpenAttachment`：`s.Attachments == nil` → `ErrCapabilityUnsupported`；`direct_url` 且 `ref.URL == ""` → 报错 `附件缺少 URL`；`signed_url` 且 `ref.ID == ""` → 报错 `附件缺少 file_id`。下载后算 sha256、填 `AttachmentMeta{Name: ref.Name, Mime: ref.Mime, Size: int64(len(data)), SHA256: hex}`，返回 `io.NopCloser(bytes.NewReader(data))`（64MB 上限下全量入内存可接受，与既有 `downloadPlatformAttachments` 一致）。

- [ ] **Step 4: server 侧接上 `direct_url` 分支**

`server/platform_commit.go:127` 的 `downloadPlatformAttachments` 改成先取 `cli, _, _ := s.platformClientFor(pc.AccountID)`，然后：

```go
for _, f := range files {
	data, meta, err := s.fetchAttachment(r.Context(), cli, platform.AttachmentRef{
		ID: f.ID, Name: f.Name, Mime: f.Mime, Size: f.Size,
	})
	if err != nil {
		return err
	}
	// ……落盘与 AddChallengeFile 逻辑不变，sha256 用 meta.SHA256
}
```

`fetchAttachment` 内部：`cli.OpenAttachment` → `io.ReadAll(io.LimitReader(rc, 64<<20))` → 返回 bytes + meta。CTF2 路径的行为必须完全不变（`signed_url` 两步、第二步无 Authorization），既有测试与手工验收是唯一判据。

- [ ] **Step 5: 跑测试确认通过**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add platform/spec/attachments.go platform/spec/attachments_test.go server/platform_commit.go
git commit -m "feat(platform): 附件 signed_url / direct_url 两模式"
```

### Task 11: `DryRun` 体检（纯函数层）

**Files:**
- Create: `platform/spec/probe.go`
- Create: `platform/spec/probe_test.go`
- Modify: `platform/client.go`（Task 2 建的文件，追加 `Snippet`）
- Modify: `platform/ctf2adapt/ctf2adapt.go`（`DryRun` 已在 Task 3 给出，此处补 `ProbeStep.RawSnippet`）

**Interfaces:**
- Produces:
  - `(*Client) DryRun(ctx context.Context) (platform.ProbeReport, error)`
  - `(*Client) doOpRaw(ctx context.Context, capability string, extra map[string]string) ([]byte, int, error)`
  - `(*Client) extractAll(capability string, raw []byte) (map[string]any, error)`
  - `platform.Snippet(raw []byte, max int, creds map[string]string) string`（截断 + 脱敏：把 `creds` 里出现过的非空值全部替换成 `***`）

> **HTTP probe 路由不在本 Task**：它需要「用适配器行 + 解密凭据构造 `spec.Client`」，那是 Task 13 的产物；
> 路由与 `adapters_enabled` 开关落在 Task 14。本 Task 只交付纯函数层的体检能力，可独立编译与测试。

- [ ] **Step 1: 写失败测试**

`platform/spec/probe_test.go`：

```go
package spec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDryRunReportsRawAndExtractedSideBySide(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"name":"a","category":"web","value":100}]}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(rep.Steps) != 1 {
		t.Fatalf("rep = %+v", rep)
	}
	st := rep.Steps[0]
	if st.Capability != "list_challenges" || st.HTTPStatus != 200 {
		t.Fatalf("step = %+v", st)
	}
	if !strings.Contains(st.RawSnippet, `"name":"a"`) {
		t.Errorf("原始响应片段缺失: %q", st.RawSnippet)
	}
	if len(st.Extracted) == 0 {
		t.Error("提取结果必须并排给出，空 map 等于没体检")
	}
}

func TestDryRunFailsWhenExtractMisses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
	}))
	t.Cleanup(srv.Close)
	s, _ := Parse([]byte(signedURLSpec(srv.URL)))
	s.BaseURL = srv.URL
	cli := New(s, map[string]string{"api_token": "tok"}, nil, 1, srv.Client())

	rep, _ := cli.DryRun(context.Background())
	if rep.OK {
		t.Fatal("提取不出就必须判不通——这是防幻觉的第三闸门")
	}
	if rep.Steps[0].Err == "" {
		t.Fatal("失败原因必须回给人看")
	}
}

func TestDryRunSkipsUnsupportedCapability(t *testing.T) {
	s, _ := Parse([]byte(signedURLSpec("https://ctf.test")))
	s.BaseURL = "https://ctf.test"
	s.CapabilitiesOps = map[string]*Op{} // 一个能力都没有
	cli := New(s, nil, nil, 1, nil)
	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || len(rep.Steps) != 0 {
		t.Fatalf("无只读能力时 OK 必须为 false 且不发请求: %+v", rep)
	}
}

func TestSnippetRedactsCredentials(t *testing.T) {
	raw := []byte(`{"token":"SUPERSECRET","ok":true}`)
	got := Snippet(raw, 4096, map[string]string{"api_token": "SUPERSECRET"})
	if strings.Contains(got, "SUPERSECRET") {
		t.Fatalf("凭据必须被替换: %q", got)
	}
	if !strings.Contains(got, "***") {
		t.Fatalf("应留 *** 占位: %q", got)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -run 'TestDryRun|TestSnippet' -v`
Expected: 编译失败 `undefined: DryRun`

- [ ] **Step 3: 实现 `probe.go`**

```go
// DryRun 只打只读能力（list_collections 优先，退化到 list_challenges），
// 把原始响应片段与提取结果并排返回。不发任何写请求、不提交 flag。
func (c *Client) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	rep := platform.ProbeReport{AdapterKey: c.spec.Key}
	target := ""
	for _, cap := range []string{"list_collections", "list_challenges"} {
		if c.spec.Supported(cap) {
			target = cap
			break
		}
	}
	if target == "" {
		return rep, nil // OK 保持 false：没有只读能力就无法体检
	}
	raw, status, err := c.doOpRaw(ctx, target, map[string]string{"page": "1", "limit": "1"})
	step := platform.ProbeStep{Capability: target, Method: c.op(target).Method,
		URL: c.op(target).URL, HTTPStatus: status, RawSnippet: platform.Snippet(raw, 2048, c.creds)}
	if err != nil {
		step.Err = err.Error()
	} else if extracted, xerr := c.extractAll(target, raw); xerr != nil {
		step.Err = xerr.Error()
	} else {
		step.Extracted = extracted
	}
	rep.Steps = append(rep.Steps, step)
	rep.OK = step.Err == ""
	return rep, nil
}
```

`doOpRaw` 是 `doOp` 的裸版本（返回原始 body 而不是解析后的 `any`），`extractAll` 逐条跑 `tpl.Extract` 并把结果收进 `map[string]any`——任一条失败即整体失败（提取不出就是不通）。`platform.Snippet` 放到 `platform/client.go`（Task 2 的文件）里，签名 `Snippet(raw []byte, max int, creds map[string]string) string`：截断到 max，然后把 `creds` 里所有非空值替换成 `***`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./platform/spec/ -run 'TestDryRun|TestSnippet' -v && go test ./platform/ -v`
Expected: PASS

- [ ] **Step 5: 全量跑测试确认通过**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: `platform`、`platform/spec`、`platform/align`、`platform/ctf2adapt`、`platform/gateway`、`platform/credential` 全绿（确认输出里有真实 PASS 计数，不是 `no tests to run`）

- [ ] **Step 6: Commit**

```bash
git add platform/spec/probe.go platform/spec/probe_test.go platform/client.go platform/ctf2adapt/ctf2adapt.go
git commit -m "feat(platform): spec DryRun 体检（原始响应与提取值并排）"
```

### Task 12: 预设库与适配器账本（db 层）

**Files:**
- Create: `platform/spec/presets/ctfd.json`、`gzctf.json`、`nssctf-arena.json`、`nssctf-balderich.json`、`ctf2.json`
- Create: `platform/spec/presets.go`
- Create: `db/platform_adapter.go`
- Create: `db/platform_adapter_test.go`
- Modify: `db/db.go`（启动幂等 seed 处，紧跟 `schema.sql` 重跑之后）

**Interfaces:**
- Consumes: `spec.Parse` / `(*Spec).Validate`（Task 7）、Task 5 的 `platform_adapters` 表
- Produces:
  - `spec.PresetFiles() (map[string][]byte, error)`（key = 文件名去 `.json`）
  - `spec.Presets() ([]*Spec, error)`（逐个 `Parse` + `Validate`；任一不合法即整体报错——启动期硬失败，不带病上线）
  - `db.PlatformAdapter{ID int64; Key, Label, Kind, Provenance string; Spec []byte; Capabilities, Unsupported []string; Status, LastErrorCode string; LastProbeAt *time.Time; CreatedBy *int64; CreatedAt, UpdatedAt time.Time}`
  - `db.PlatformAdapterByID(id int64) (PlatformAdapter, error)`
  - `db.PlatformAdapterByKey(key string) (PlatformAdapter, error)`
  - `db.ListPlatformAdapters() ([]PlatformAdapter, error)`
  - `db.SeedPlatformAdapters(presets map[string][]byte) error`
  - `db.CreatePlatformAdapter(key, label, kind, provenance string, specJSON []byte, createdBy int64) (int64, error)`
  - `db.UpdatePlatformAdapter(id int64, label string, specJSON []byte) error`
  - `db.DeletePlatformAdapter(id int64) error`
  - `db.SetPlatformAdapterProbe(id int64, ok bool, errCode string) error`
  - `db.CountAccountsByAdapter(adapterID int64) (int, error)`

**覆盖策略（照抄，不要自行发挥）**：`kind='preset'` 的行**只读**——每次启动用 embed 内容整体覆盖 `spec`/`capabilities`/`unsupported`/`label`/`provenance`，`status` 与 `last_*` 保留（用户的体检结果与停用状态不能被升级抹掉）；`kind='custom'` 的行 seed 永不动。预设不可改也不可删（Task 14 的 PUT/DELETE 对 preset 返回 409），所以覆盖是安全的；用户要改预设就「复制为自定义」。

- [ ] **Step 1: 写失败测试**

`db/platform_adapter_test.go`：

```go
package db

import (
	"testing"

	"github.com/Autumn-27/artex/platform/spec"
)

func TestSeedPlatformAdaptersIsIdempotent(t *testing.T) {
	d := openTestDB(t)
	presets, err := spec.PresetFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) < 5 {
		t.Fatalf("预设少于 5 个: %d", len(presets))
	}
	if err := d.SeedPlatformAdapters(presets); err != nil {
		t.Fatal(err)
	}
	first, err := d.ListPlatformAdapters()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SeedPlatformAdapters(presets); err != nil {
		t.Fatal(err)
	}
	second, _ := d.ListPlatformAdapters()
	if len(first) != len(second) {
		t.Fatalf("重复 seed 产生新行: %d → %d", len(first), len(second))
	}
}

func TestSeedOverwritesPresetButNotCustom(t *testing.T) {
	d := openTestDB(t)
	_ = d.SeedPlatformAdapters(map[string][]byte{"ctfd": []byte(ctfdPresetV1)})
	id, err := d.CreatePlatformAdapter("my-ctf", "自建", "custom", "custom", []byte(customSpecV1), 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.SeedPlatformAdapters(map[string][]byte{"ctfd": []byte(ctfdPresetV2), "my-ctf": []byte(ctfdPresetV2)})

	ad, _ := d.PlatformAdapterByKey("ctfd")
	if string(ad.Spec) != ctfdPresetV2 {
		t.Errorf("preset 应被 embed 内容覆盖")
	}
	cu, _ := d.PlatformAdapterByID(id)
	if string(cu.Spec) != customSpecV1 || cu.Kind != "custom" {
		t.Errorf("custom 行不得被 seed 触碰: %+v", cu)
	}
}

func TestDeleteAndProbeBookkeeping(t *testing.T) {
	d := openTestDB(t)
	id, err := d.CreatePlatformAdapter("tmp-key", "临时", "custom", "custom", []byte(customSpecV1), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlatformAdapterProbe(id, false, "probe_failed"); err != nil {
		t.Fatal(err)
	}
	ad, _ := d.PlatformAdapterByID(id)
	if ad.Status != "error" || ad.LastErrorCode != "probe_failed" || ad.LastProbeAt == nil {
		t.Fatalf("体检结果未落库: %+v", ad)
	}
	n, err := d.CountAccountsByAdapter(id)
	if err != nil || n != 0 {
		t.Fatalf("CountAccountsByAdapter = %d, %v", n, err)
	}
	if err := d.DeletePlatformAdapter(id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PlatformAdapterByID(id); err == nil {
		t.Fatal("删除后仍可读到")
	}
}
```

`ctfdPresetV1` / `ctfdPresetV2` / `customSpecV1` 是本测试文件里的三个 JSON 字符串常量：V1 与 V2 只差 `label`（用来证明覆盖发生），`customSpecV1` 是一个能过 `Validate` 的最小 spec（照抄 Task 9 测试里的 `ctfdLikeSpec`，把 `base_url` 写成 `https://ctf.example`）。

- [ ] **Step 2: 跑测试确认失败**

Run: `ARTEX_PG_DSN=<测试库 DSN> go test ./db/ -run 'TestSeedPlatformAdapters|TestSeedOverwrites|TestDeleteAndProbe' -v`
Expected: 编译失败 `undefined: openTestDB` 不会发生（既有），实际报 `d.SeedPlatformAdapters undefined`

- [ ] **Step 3: 写 `db/platform_adapter.go`**

`SeedPlatformAdapters` 的核心 SQL（每个预设一次，整体包在一个事务里）：

```sql
INSERT INTO platform_adapters (key, label, kind, provenance, spec, capabilities, unsupported, status, created_by)
VALUES ($1,$2,'preset',$3,$4::jsonb,$5,$6,'unverified',NULL)
ON CONFLICT (key) DO UPDATE SET
  label = EXCLUDED.label, provenance = EXCLUDED.provenance, spec = EXCLUDED.spec,
  capabilities = EXCLUDED.capabilities, unsupported = EXCLUDED.unsupported, updated_at = now()
WHERE platform_adapters.kind = 'preset';
```

`label`/`provenance`/`capabilities`/`unsupported` 从 `spec.Parse` 的结果取，不要从 JSON 里二次解析。`WHERE kind='preset'` 是「不覆盖 custom」的唯一保障——**不要删掉这个 WHERE**。

`SetPlatformAdapterProbe`：`UPDATE platform_adapters SET status = CASE WHEN $2 THEN 'ok' ELSE 'error' END, last_error_code = $3, last_probe_at = now() WHERE id = $1`（`status='disabled'` 的行不覆盖：加 `AND status <> 'disabled'`）。

- [ ] **Step 4: 写 `platform/spec/presets.go` 与五个预设 JSON**

```go
package spec

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed presets/*.json
var presetFS embed.FS

func PresetFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	entries, err := fs.ReadDir(presetFS, "presets")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := presetFS.ReadFile("presets/" + e.Name())
		if err != nil {
			return nil, err
		}
		out[strings.TrimSuffix(e.Name(), ".json")] = raw
	}
	return out, nil
}

func Presets() ([]*Spec, error) {
	files, err := PresetFiles()
	if err != nil {
		return nil, err
	}
	out := make([]*Spec, 0, len(files))
	for key, raw := range files {
		s, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("预设 %s 解析失败: %w", key, err)
		}
		if errs := s.Validate(); len(errs) != 0 {
			return nil, fmt.Errorf("预设 %s 校验失败: %v", key, errs)
		}
		out = append(out, s)
	}
	return out, nil
}
```

`presets/ctfd.json` 全文（其余四个按下面的事实表同构填写）：

```json
{
  "spec_version": 1,
  "key": "ctfd",
  "label": "CTFd（开源，自托管）",
  "provenance": "opensource",
  "base_url": "",
  "auth": {
    "mode": "token-prefix",
    "header": "Authorization",
    "prefix": "Token",
    "credential_fields": [{ "name": "api_token", "label": "API Token", "secret": true }]
  },
  "capabilities": {
    "list_collections": null,
    "list_challenges": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges",
      "query": { "page": "{{page}}", "limit": "{{limit}}", "category": "{{category}}" },
      "envelope": { "ok_path": "$.success", "data_path": "$.data" },
      "extract": {
        "items": "$.data",
        "total": "$.meta.pagination.total",
        "page": "$.meta.pagination.page",
        "page_size": "$.meta.pagination.results"
      },
      "item_map": {
        "id": "id", "name": "name", "category": "category", "difficulty": "difficulty",
        "description": "description", "points": "value", "solved": "solved_by",
        "submission_type": "type", "attachments": "files"
      }
    },
    "challenge_detail": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges/{{challenge_id}}",
      "envelope": { "ok_path": "$.success", "data_path": "$.data" },
      "extract": {
        "id": "$.data.id", "name": "$.data.name", "category": "$.data.category",
        "description": "$.data.description", "points": "$.data.value",
        "attachments": "$.data.files", "submission_type": "$.data.type"
      }
    },
    "attachments": { "mode": "direct_url", "auth": "inherit", "op": null },
    "submit_flag": {
      "method": "POST",
      "url": "{{base_url}}/api/v1/challenges/attempt",
      "headers": { "Content-Type": "application/json" },
      "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
      "envelope": { "ok_path": "$.success" },
      "extract": { "accepted": "$.data.status == 'correct'", "message": "$.data.message" },
      "error_map": { "401": "credential_invalid", "429": "rate_limited" }
    }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": { "mode": "page", "page_size_key": "limit", "max_pages": 20 },
  "limits": { "min_interval_ms": 300, "max_page_size": 100 },
  "terms_note": "CTFd 为 AGPL 开源平台，自托管实例的接入由实例管理员授权。",
  "evidence": {
    "list_challenges": "CTFd 官方 REST 文档 GET /api/v1/challenges：返回 {success, data[], meta.pagination}，选手态可见已解锁题目",
    "challenge_detail": "GET /api/v1/challenges/<id>：返回 data.name/category/description/value/files",
    "submit_flag": "POST /api/v1/challenges/attempt，body {challenge_id, submission}；data.status ∈ correct/incorrect/already_solved"
  }
}
```

> `item_map` 是 Task 7 的 `Op` 里必须有的字段（列表接口返回数组元素 → 中立字段的键名映射）。**回去把它补进 Task 7 的 `Op` 结构与 `Validate` 的第 6 条规则**（`item_map` 的值必须是 §4.5 目标键，未知键报错）；`extract` 用于「单值/数组整体」，`item_map` 用于「数组元素内部字段」，两者不混用。

其余四个预设的事实表（出处见设计稿 §7 的调研表；`evidence` 字段逐条抄「出处」列，**不得少于 20 字符、不得编造**）：

| key | provenance | auth.mode | 关键端点 | 备注 |
|---|---|---|---|---|
| `gzctf` | opensource | `bearer`（`Authorization: Bearer <token>`，字段名 `api_token`） | `GET /api/v1`（比赛列表，充当 `list_collections`）、`GET /api/v1/game/{id}/challenges`（`list_challenges`，`collection_id`=game id）、`POST /api/v1/game/{id}/submit`（`submit_flag`，body `{challenge_id, flag}`，响应 `data.solved`） | GZCTF 官方 OpenAPI；`envelope.data_path = "$.data"`，无 `ok_path` |
| `nssctf-arena` | official | `custom-header`（`Authentication: <agent token>`，字段名 `agent_token`） | `GET /api/arena/{arena_id}/problems`（`list_challenges`）、`GET /api/problem/get?id={{challenge_id}}`（`challenge_detail`）、`POST /api/problem/submit`（`submit_flag`） | Arena 题目按场次组织，`list_collections` = `GET /api/arena/list`；响应外层是 `{status, data}`，`ok_path = "$.status == 200"` |
| `nssctf-balderich` | official | `signed-query`（`sign.expr` 与 `sign.params` 见设计稿 §7.3；字段 `key` 非 secret、`secret` secret） | `GET /v2/api/problem/get`、`POST /v2/api/problem/submit`、附件走 `signed_url` | 签名串里的 `{path}` 传 `req.URL.Path`；expr 前缀按官方 SDK 原文抄，**不要合并重复斜杠**（见 Task 8 的说明） |
| `ctf2` | official | `token-prefix`（`prefix` 见 D2 spec） | 五项能力全部由既有 `platform/ctf2` typed client 承担 | 这个预设的 `capabilities` 全部写 `null` 并把五项列进 `unsupported`，`label` 注明「由内置 typed client 提供，spec 仅用于展示」；`db.SeedPlatformAdapters` 之后 `adapterKeyFor` 命中 `ctf2` 时走 `ctf2adapt`，**不构造 `spec.Client`** |

> `ctf2` 预设是「账本对齐」用的：`platform_accounts.adapter_id` 要能指向一行，前端才能统一渲染。**不要**试图用 spec 复刻 CTF2 的签名与环境生命周期——那是 typed client 的活。

- [ ] **Step 5: 启动期接上 seed**

`db/db.go` 里既有「重跑 `schema.sql`」的位置之后加：

```go
if presets, err := spec.PresetFiles(); err != nil {
	return fmt.Errorf("读取平台适配器预设失败: %w", err)
} else if err := d.SeedPlatformAdapters(presets); err != nil {
	return fmt.Errorf("写入平台适配器预设失败: %w", err)
}
```

> `db` 包 import `platform/spec` 会不会成环？`platform/spec` 只依赖 `platform` 与 `platform/tpl`，不依赖 `db`——**先用 `go list -deps ./platform/spec | grep -c artex/db` 确认为 0 再写**；若非 0，把 `PresetFiles` 挪到 `platform/spec/presets` 子包，由 `db` 与 `server` 各自调用。

- [ ] **Step 6: 跑测试确认通过**

Run: `ARTEX_PG_DSN=<测试库 DSN> go test ./db/ -run PlatformAdapter -v && go test ./platform/spec/ -run Preset -v && go build ./...`
Expected: PASS；另加一条断言 `spec.Presets()` 返回 5 个且每个的 `evidence` 覆盖其全部 supported capability（写进 `platform/spec/presets_test.go`）

- [ ] **Step 7: Commit**

```bash
git add platform/spec/presets.go platform/spec/presets/ platform/spec/presets_test.go \
        db/platform_adapter.go db/platform_adapter_test.go db/db.go db/schema.sql
git commit -m "feat(platform): 五个平台预设与 platform_adapters 账本"
```

### Task 13: 账号动态凭据与 `spec.Client` 分派

**Files:**
- Modify: `db/platform.go:17-27`（`PlatformAccount` 加字段）、`:65`（`CreatePlatformAccount` 加 `adapterID`）、`:72-78`（`PlatformAccountByID` 的 Scan）、`:86-110`（`PlatformAccountRow` 与 `ListPlatformAccounts`）、`:111`（`UpdatePlatformAccount`）
- Create: `server/platform_adapter_client.go`
- Create: `server/platform_adapter_client_test.go`
- Modify: `server/platform_api.go`（账号创建/更新接 `adapter_key` + `credentials`；替换 Task 6 的临时 `clientForAdapterKey` 签名）
- Modify: `server/platform_dispatch.go`（Task 6 建的分派器：按 `adapterKeyFor` 结果选 typed / spec）

**Interfaces:**
- Consumes: `db.PlatformAdapter`（Task 12）、`spec.New`（Task 9）、`credential.Box.Encrypt/Decrypt`（既有，[platform/credential/credential.go:72](../../platform/credential/credential.go#L72)）、`s.platformBox()`（既有，[server/platform_api.go:69](../../server/platform_api.go#L69)）
- Produces:
  - `db.PlatformAccount.AdapterID int64`（`json:"adapter_id"`）
  - `db.CreatePlatformAccount(label, kind, enc, ref string, adapterID, createdBy int64) (int64, error)`
  - `(*Server) encodeCredentials(creds map[string]string) (string, error)` / `(*Server) credsForAccount(a db.PlatformAccount) (map[string]string, error)`
  - `(*Server) specClientForAdapter(ad db.PlatformAdapter, creds map[string]string, baseURL string) (platform.PlatformClient, error)`
  - `(*Server) clientForAdapterKey(key string, ad *db.PlatformAdapter, creds map[string]string) (platform.PlatformClient, error)`（**替换 Task 6 的 `(key string, c any)` 临时签名**）
  - `(*Server) adapterKeyFor(a db.PlatformAccount) string`（Task 6 定义并读 `a.Platform`；本 Task 把优先级改成 `adapter_id` → `platform_adapters.key` 优先、`platform` 列兜底、都为空时 `"ctf2"`）

**凭据存储规则（照抄）**：多字段凭据整体 JSON 化后用 `Box.Encrypt` 存进**既有** `credential_enc` 列，不新增列。解密后按形态判定：能解析成 JSON 对象 → 当作 `map[string]string`；否则 → 存量单 token，包成 `{"api_token": v}`。`PlatformAccount.CredentialEnc` 的 `json:"-"` 保持不变；账号列表响应只回 `credential_tail`（尾 4 位，复用 D2 既有做法）。

- [ ] **Step 1: 写失败测试**

`server/platform_adapter_client_test.go`：

```go
package server

import (
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform/spec"
)

func TestEncodeAndDecodeMultiFieldCredentials(t *testing.T) {
	s := newPlatformTestServer(t)
	enc, err := s.encodeCredentials(map[string]string{"key": "K", "secret": "S", "api_token": "T"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.credsForAccount(db.PlatformAccount{CredentialEnc: enc})
	if err != nil {
		t.Fatal(err)
	}
	if got["key"] != "K" || got["secret"] != "S" || got["api_token"] != "T" {
		t.Fatalf("round-trip 失败: %v", got)
	}
}

func TestCredsForAccountFallsBackToLegacySingleToken(t *testing.T) {
	s := newPlatformTestServer(t)
	box, err := s.platformBox()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Encrypt("legacy-token-value")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.credsForAccount(db.PlatformAccount{CredentialEnc: enc})
	if err != nil {
		t.Fatal(err)
	}
	if got["api_token"] != "legacy-token-value" || len(got) != 1 {
		t.Fatalf("存量单 token 兼容失败: %v", got)
	}
}

func TestSpecClientForAdapterRejectsUnknownAndDisabled(t *testing.T) {
	s := newPlatformTestServer(t)
	if _, err := s.clientForAdapterKey("nope", nil, nil); err == nil {
		t.Fatal("未知 adapter 必须报错而不是 panic")
	}
	raw, _ := spec.PresetFiles()
	ad := db.PlatformAdapter{Key: "ctfd", Spec: raw["ctfd"], Status: "disabled"}
	if _, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "https://ctf.example"); err == nil {
		t.Fatal("disabled 适配器不得构造客户端")
	}
	ad.Status = "ok"
	if _, err := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "https://ctf.example"); err != nil {
		t.Fatalf("正常路径应成功: %v", err)
	}
}

func TestSpecClientForAdapterRejectsPrivateBaseURL(t *testing.T) {
	s := newPlatformTestServer(t)
	raw, _ := spec.PresetFiles()
	ad := db.PlatformAdapter{Key: "ctfd", Spec: raw["ctfd"], Status: "ok"}
	err := func() error {
		_, e := s.specClientForAdapter(ad, map[string]string{"api_token": "t"}, "http://127.0.0.1:9787")
		return e
	}()
	if err == nil {
		t.Fatal("私网 base_url 必须被 ValidateBaseURL 拒绝")
	}
}
```

> `newPlatformTestServer(t)` 沿用 Task 11 说明里的既有测试辅助；若仓库里没有，照 [server/platform_tools_test.go](../../server/platform_tools_test.go) 造（**不要新建一套基础设施**）。`specClientForAdapter` 的私网校验走 `spec.ValidateBaseURL(baseURL, false)`——生产环境不允许把适配器指向内网；本机联调时用 `ARTEX_PLATFORM_ALLOW_LOCAL_BASE=1` 放开（该 env 只在 `adaptersEnabled()` 之外单独判定，默认关）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./server/ -run 'TestEncodeAndDecode|TestCredsForAccount|TestSpecClientForAdapter' -v`
Expected: 编译失败 `s.encodeCredentials undefined`

- [ ] **Step 3: 改 db 层**

`db/platform.go`：`PlatformAccount` 结构体加 `AdapterID int64 \`json:"adapter_id"\``（放在 `IdentityKind` 之后）；`PlatformAccountByID` 的 SELECT 与 Scan 加 `adapter_id`；`CreatePlatformAccount` 加 `adapterID` 参数并写进 INSERT；`PlatformAccountRow` 加 `AdapterKey string \`json:"adapter_key"\``，`ListPlatformAccounts` 用 `LEFT JOIN platform_adapters pa ON pa.id = a.adapter_id` 取 `COALESCE(pa.key,'ctf2')`。**`CredentialEnc` 的 `json:"-"` 一个字都不要动。**

- [ ] **Step 4: 写 `server/platform_adapter_client.go`**

```go
func (s *Server) encodeCredentials(creds map[string]string) (string, error) {
	raw, err := json.Marshal(creds)
	if err != nil {
		return "", err
	}
	box, err := s.platformBox()
	if err != nil {
		return "", err
	}
	return box.Encrypt(string(raw))
}

func (s *Server) credsForAccount(a db.PlatformAccount) (map[string]string, error) {
	box, err := s.platformBox()
	if err != nil {
		return nil, err
	}
	plain, err := box.Decrypt(a.CredentialEnc)
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(plain), &m); err == nil && len(m) > 0 {
		return m, nil
	}
	return map[string]string{"api_token": plain}, nil // 存量单 token 账号
}

func (s *Server) specClientForAdapter(ad db.PlatformAdapter, creds map[string]string, baseURL string) (platform.PlatformClient, error) {
	if ad.Status == "disabled" {
		return nil, fmt.Errorf("适配器 %s 已停用", ad.Key)
	}
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseURL) != "" {
		sp.BaseURL = strings.TrimSpace(baseURL)
	}
	if err := spec.ValidateBaseURL(sp.BaseURL, platformAllowLocalBase()); err != nil {
		return nil, err
	}
	if errs := sp.Validate(); len(errs) != 0 {
		return nil, errs[0]
	}
	return spec.New(sp, creds, s.platformGateway(), ad.ID, nil), nil
}
```

> `s.platformGateway()` 是既有 D2 代码里构造 `*gateway.Gateway` 的地方（`grep -n "gateway.New" server/`）；若 D2 是在调用点临时 new 的，就照同样方式 new，**不要为了这个函数改 D2 的调用链**。`platformAllowLocalBase()` 读 `ARTEX_PLATFORM_ALLOW_LOCAL_BASE`，默认 false。

- [ ] **Step 5: 换掉 Task 6 的临时签名**

`server/platform_dispatch.go` 里 `clientForAdapterKey(key string, c any)` 改为：

```go
func (s *Server) clientForAdapterKey(key string, ad *db.PlatformAdapter, creds map[string]string) (platform.PlatformClient, error) {
	if key == "ctf2" || key == "" {
		return s.ctf2Client(creds) // 既有 typed client 构造，保持 D2 行为逐字节不变
	}
	if ad == nil {
		return nil, fmt.Errorf("未知适配器: %s", key)
	}
	return s.specClientForAdapter(*ad, creds, "")
}
```

`platformClientFor(accountID)` 随之改成：读账号 → `credsForAccount` → `adapterKeyFor` → `db.PlatformAdapterByKey`（`ctf2` 时跳过）→ `clientForAdapterKey`。**Task 6 那条「未知 adapter 不 panic」的测试要跟着改签名**，断言不变。

- [ ] **Step 6: 账号 API 接受 `adapter_key` + `credentials`**

`server/platform_api.go` 的账号创建/更新 handler：请求体从 `{"token": "…"}` 扩成 `{"adapter_key": "ctfd", "credentials": {"api_token": "…"}, "base_url": "…"}`；`token` 字段保留为兼容入口（等价于 `credentials.api_token`）。校验：`adapter_key` 必须命中 `db.PlatformAdapterByKey`，否则 422 `未知适配器`；`credentials` 必须覆盖该适配器 `spec.Auth.CredentialFields` 里所有 `required_when` 为空的字段，缺字段 422 并点名缺哪个（用 `spec.RequiredCredNames`）。**响应体永远不回 credentials 明文，只回尾 4 位。**

- [ ] **Step 7: 跑测试确认通过**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: PASS，且 D2 既有平台用例（`TestPlatform*`）全绿——**这一步是「CTF2 行为零变化」的验收门**

- [ ] **Step 8: Commit**

```bash
git add db/platform.go server/platform_adapter_client.go server/platform_adapter_client_test.go \
        server/platform_api.go server/platform_dispatch.go
git commit -m "feat(platform): 账号多字段凭据与 spec.Client 分派"
```

### Task 14: 适配器 HTTP 路由与开关

**Files:**
- Create: `server/platform_adapter_api.go`
- Create: `server/platform_adapter_api_test.go`
- Modify: `server/platform_api.go:588`（`registerPlatformRoutes` 末尾追加 `registerPlatformAdapterRoutes(mux, s)`）

**Interfaces:**
- Consumes: Task 12 的 db 方法、Task 13 的 `specClientForAdapter`、既有 `platformSwitch`（[server/platform_api.go:22](../../server/platform_api.go#L22)）、`s.ownerOnly`（[server/auth.go:214](../../server/auth.go#L214)）、`pathInt`（[server/server_mgmt.go:76](../../server/server_mgmt.go#L76)，返回 `int64`）、`writeJSON` / `writeErr`（[server/server.go:4215](../../server/server.go#L4215)）、`platformErrCode`（[server/platform_api.go:411](../../server/platform_api.go#L411)）
- Produces:
  - `(*Server) adaptersEnabled() bool`、`(*Server) requireAdapters(w http.ResponseWriter) bool`
  - 7 条路由（见下表）+ `registerPlatformAdapterRoutes(mux *http.ServeMux, s *Server)`

| 路由 | 行为 | 失败码 |
|---|---|---|
| `GET /api/platform/adapters` | 列出全部适配器（不含 spec 正文，只回 key/label/kind/provenance/capabilities/unsupported/status/last_error_code/last_probe_at） | — |
| `GET /api/platform/adapters/{id}` | 单个详情，**含 spec 正文**（前端工作台要渲染表单） | 404 |
| `POST /api/platform/adapters` | 新建 custom：body `{key,label,provenance,spec}`；`Parse`+`Validate` 不过 → 422 并回错误清单 | 409（key 重复）/ 422 |
| `PUT /api/platform/adapters/{id}` | 改 custom 的 label/spec | 409（preset 只读）/ 422 |
| `DELETE /api/platform/adapters/{id}` | 删 custom | 409（preset 或被账号引用，回 `CountAccountsByAdapter` 的数）|
| `POST /api/platform/adapters/validate` | body `{spec}`，只校验不落库，回 `{errors:[…]}` | 422 |
| `POST /api/platform/adapters/{id}/probe` | body `{base_url?, credentials:{…}}`（一次性明文，**不落库、不写日志**）或 `{account_id}`（用已存账号凭据）；回 `ProbeReport` | 404 / 502 |

全部 7 条在注册处包 `s.ownerOnly(...)`（必须挂在 `requireAuth` 内层，见 [server/auth.go:212](../../server/auth.go#L212) 的注释）；handler 第一行统一是 `if !s.requireAdapters(w) { return }`。

- [ ] **Step 1: 写失败测试**

`server/platform_adapter_api_test.go`：

```go
package server

import (
	"strings"
	"testing"
)

func TestAdapterRoutesAre404WhenSwitchOff(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")

	if code := srv.do("GET", "/api/platform/adapters", nil, ownerToken(t, srv)); code != 404 {
		t.Fatalf("适配器开关关闭时应 404，got %d", code)
	}
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")
	if code := srv.do("GET", "/api/platform/adapters", nil, ownerToken(t, srv)); code != 200 {
		t.Fatalf("开关打开后应 200，got %d", code)
	}
	if code := srv.do("GET", "/api/platform/adapters", nil, coachToken(t, srv)); code != 403 {
		t.Fatalf("非 owner 应 403（ownerOnly），got %d", code)
	}
}

func TestAdapterValidateReturnsEvidenceErrors(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	body := `{"spec":{"spec_version":1,"key":"x","label":"x","provenance":"custom",
		"base_url":"https://ctf.example","auth":{"mode":"none"},
		"capabilities":{"list_challenges":{"method":"GET","url":"{{base_url}}/c","extract":{"items":"$.data"}}},
		"evidence":{}}}`
	code, resp := srv.doBody("POST", "/api/platform/adapters/validate", body, ownerToken(t, srv))
	if code != 200 {
		t.Fatalf("validate 自身应 200，got %d", code)
	}
	if !strings.Contains(resp, "evidence") {
		t.Fatalf("无 evidence 的 capability 必须被点名: %s", resp)
	}
}

func TestPresetAdapterIsReadOnly(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	id := srv.presetAdapterID(t, "ctfd")
	if code := srv.do("PUT", "/api/platform/adapters/"+id, `{"label":"改名"}`, ownerToken(t, srv)); code != 409 {
		t.Fatalf("preset 不可改，got %d", code)
	}
	if code := srv.do("DELETE", "/api/platform/adapters/"+id, nil, ownerToken(t, srv)); code != 409 {
		t.Fatalf("preset 不可删，got %d", code)
	}
}

func TestProbeRejectsPrivateBaseURL(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	id := srv.presetAdapterID(t, "ctfd")
	body := `{"base_url":"http://192.168.1.10","credentials":{"api_token":"t"}}`
	code, resp := srv.doBody("POST", "/api/platform/adapters/"+id+"/probe", body, ownerToken(t, srv))
	if code != 400 || !strings.Contains(resp, "base_url") {
		t.Fatalf("私网 base_url 应 400 并说明原因，got %d %s", code, resp)
	}
}
```

> `srv.do` / `srv.doBody` / `ownerToken` / `coachToken` / `srv.presetAdapterID` 若仓库没有同名辅助，按 [server/platform_tools_test.go](../../server/platform_tools_test.go) 与 [server/challenge_card_api_test.go](../../server/challenge_card_api_test.go) 的既有做法补齐（`presetAdapterID` 就是 `GET /api/platform/adapters` 里按 key 找 id）。断言重点是四件事：开关关 = 404、非 owner = 403、preset 只读 = 409、私网 base_url = 400。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./server/ -run 'TestAdapterRoutes|TestAdapterValidate|TestPresetAdapter|TestProbeRejects' -v`
Expected: FAIL（路由未注册 → 404 与期望的 200 不符）

- [ ] **Step 3: 写 `server/platform_adapter_api.go`**

```go
package server

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform/spec"
)

func (s *Server) adaptersEnabled() bool {
	return platformSwitch("ARTEX_PLATFORM_ADAPTERS_ENABLED", "platform.adapters_enabled", s.m.pg)
}

func (s *Server) requireAdapters(w http.ResponseWriter) bool {
	if !s.requirePlatform(w) {
		return false
	}
	if !s.adaptersEnabled() {
		writeErr(w, 404, "适配器功能未启用") // 开关关闭时整组路由 404，与 D2 一致
		return false
	}
	return true
}

func (s *Server) pgPlatformAdapterProbe(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "适配器 id 无效")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(id)
	if err != nil {
		writeErr(w, 404, "适配器不存在")
		return
	}
	var body struct {
		BaseURL     string            `json:"base_url"`
		Credentials map[string]string `json:"credentials"`
		AccountID   int64             `json:"account_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	creds := body.Credentials
	if body.AccountID > 0 {
		acct, err := s.m.pg.PlatformAccountByID(body.AccountID)
		if err != nil {
			writeErr(w, 404, "账号不存在")
			return
		}
		if creds, err = s.credsForAccount(acct); err != nil {
			writeErr(w, 500, "凭据解密失败")
			return
		}
		if body.BaseURL == "" {
			body.BaseURL = acct.BaseURL // 账号上登记的 base_url
		}
	}
	cli, err := s.specClientForAdapter(ad, creds, body.BaseURL)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	rep, err := cli.DryRun(r.Context())
	if err != nil {
		writeErr(w, 502, "体检失败: "+platformErrCode(err))
		return
	}
	code := ""
	if !rep.OK {
		code = "probe_failed"
	}
	if err := s.m.pg.SetPlatformAdapterProbe(id, rep.OK, code); err != nil {
		writeErr(w, 500, "保存体检结果失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	// 审计只记 ok 与否，不记 base_url、不记凭据（platform_runs 不得新增 URL 明文列）
	_ = s.m.pg.InsertPlatformAudit("adapter_probed", v.ID, "adapter", id,
		`{"ok":`+strconv.FormatBool(rep.OK)+`}`)
	writeJSON(w, 200, map[string]any{"report": rep})
}

func registerPlatformAdapterRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/platform/adapters", s.ownerOnly(s.pgListPlatformAdapters))
	mux.HandleFunc("POST /api/platform/adapters", s.ownerOnly(s.pgCreatePlatformAdapter))
	mux.HandleFunc("POST /api/platform/adapters/validate", s.ownerOnly(s.pgValidatePlatformAdapter))
	mux.HandleFunc("GET /api/platform/adapters/{id}", s.ownerOnly(s.pgGetPlatformAdapter))
	mux.HandleFunc("PUT /api/platform/adapters/{id}", s.ownerOnly(s.pgUpdatePlatformAdapter))
	mux.HandleFunc("DELETE /api/platform/adapters/{id}", s.ownerOnly(s.pgDeletePlatformAdapter))
	mux.HandleFunc("POST /api/platform/adapters/{id}/probe", s.ownerOnly(s.pgPlatformAdapterProbe))
}
```

> `acct.BaseURL` 需要 `db.PlatformAccount` 上有 base_url 字段。**先 `grep -n "base_url" db/schema.sql db/platform.go` 确认存量列名**：D2 的账号表若把 base_url 存在别处（如 `quota` JSONB 或 `platform_endpoints` 表），就照存量位置读，**不要为这个功能新增列**。确认结果写进本 Task 的提交信息里。

其余 6 个 handler 按上表实现，共同纪律：写操作成功后 `InsertPlatformAudit`（事件名 `adapter_created` / `adapter_updated` / `adapter_deleted`），审计 detail 只放 `{key,label,provenance}`；任何响应与日志都不得出现 spec 里的凭据字段名对应的值（spec 本身不含凭据，只含字段声明，可以回）。

- [ ] **Step 4: 跑测试确认通过**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add server/platform_adapter_api.go server/platform_adapter_api_test.go server/platform_api.go
git commit -m "feat(platform): 适配器 CRUD / validate / probe 路由与 adapters_enabled 开关"
```

## Milestone P1 验收门

① 单测覆盖四型认证器的头注入与签名（含 known-answer）、模板变量白名单越界拒绝、extract 对照表、附件两模式、DryRun 的「提取不出即不通」；② 五个预设全部过 `Validate` 且每个 supported capability 都有 ≥20 字符的 evidence；③ 适配器 CRUD/validate/probe 七条路由通，开关关 = 404、非 owner = 403、preset 只读 = 409；④ **D2 既有平台用例全绿**（CTF2 行为零变化）；⑤ `go test ./...` 有用例数前后对照（`go test ./... -v 2>&1 | grep -c '=== RUN'`），确认不是静默 skip。

## Milestone P2 — 生成式接入与前端工作台

### Task 15: 一句话 / 文档正文 → spec 草稿

**Files:**
- Create: `server/platform_adapter_suggest.go`
- Create: `server/platform_adapter_suggest_test.go`
- Modify: `server/platform_adapter_api.go`（`registerPlatformAdapterRoutes` 追加一条 `POST /api/platform/adapters/suggest`）
- Modify: `platform/spec/spec.go`（追加 `(*Spec) MustMarshal() []byte`，供 `TestSanitizeDraftDropsCredentialValues` 使用）

**Interfaces:**
- Consumes: `spec.Parse` / `(*Spec).Validate` / `spec.AllowedVars`（Task 7）、AgentPlatformHub 既有的一次性 suggest LLM 调用方式（`grep -n "suggest" server/agenthub_api.go`，复用同一个 helper，**不要新建 LLM 客户端**）
- Produces:
  - `(*Server) pgSuggestPlatformAdapter(w http.ResponseWriter, r *http.Request)` → `POST /api/platform/adapters/suggest`
  - `spec.SanitizeDraft(raw []byte) (*Spec, []string, error)`（返回净化后的 spec、被丢弃/降级项的说明清单、解析错误）

**硬规则（照抄）**：

1. 入参上限：`docs` ≤ 32KB、`text` ≤ 2000 字；超限直接 422，不截断后偷偷继续。
2. **后端不 fetch 任何 URL**（规避 SSRF）：`docs` 必须是用户粘贴的正文；请求体里出现 `url`/`doc_url` 字段一律忽略。
3. 系统 prompt 只放**常量知识**：spec 的 JSON 结构、16 个模板变量白名单、evidence 规则、「没有把握就写进 `unsupported`」。用户粘贴的文档正文只进 user 消息。
4. LLM 输出先剥代码围栏（```json … ```）→ `spec.Parse` → `Validate`。解析失败回 422 并把 `Validate` 的错误清单原样回给前端（草稿**不落库、不写审计、不写日志正文**）。
5. **证据闸门**：`capabilities` 里任一能力若在 `evidence` 中没有 ≥20 字符的对应条目，`SanitizeDraft` 把它从 `capabilities` 移到 `unsupported`，并在说明清单里写「`<cap>` 无证据，已降级为 unsupported」。这是防幻觉的核心，**不可配置、不可跳过**。
6. **凭据形状字段一律丢弃**：LLM 若给出 `credential_fields[].value` 或任何看起来像真实 token 的字符串，删掉该键；`credential_fields` 只保留 `name`/`label`/`secret`/`required_when` 四键。
7. 未配置 LLM（`engine idle`）→ 503 `未配置 LLM，无法生成草稿`，不回退到「猜一个」。

- [ ] **Step 1: 写失败测试**

`server/platform_adapter_suggest_test.go`：

```go
package server

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/platform/spec"
)

const draftWithOneBlindCapability = `{
  "spec_version": 1, "key": "demo", "label": "Demo", "provenance": "custom",
  "base_url": "https://ctf.example",
  "auth": {"mode": "bearer", "credential_fields": [
     {"name": "api_token", "label": "Token", "secret": true, "value": "sk-should-be-dropped"}]},
  "capabilities": {
    "list_challenges": {"method": "GET", "url": "{{base_url}}/api/challenges",
      "extract": {"items": "$.data"}},
    "submit_flag": {"method": "POST", "url": "{{base_url}}/api/submit",
      "body": "{\"flag\": {{flag_json}}}", "extract": {"accepted": "$.ok"}}
  },
  "evidence": {"list_challenges": "官方文档 §3.2：GET /api/challenges 返回 {data:[…]}，含 id/name/category"}
}`

func TestSanitizeDraftDemotesUnevidencedCapability(t *testing.T) {
	s, notes, err := spec.SanitizeDraft([]byte(draftWithOneBlindCapability))
	if err != nil {
		t.Fatal(err)
	}
	if s.Supported("submit_flag") {
		t.Fatal("无 evidence 的 submit_flag 必须降级为 unsupported")
	}
	if !s.Supported("list_challenges") {
		t.Fatal("有 evidence 的能力不得被误伤")
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "submit_flag") {
		t.Fatalf("必须告诉用户降级了哪个能力: %v", notes)
	}
}

func TestSanitizeDraftDropsCredentialValues(t *testing.T) {
	s, _, err := spec.SanitizeDraft([]byte(draftWithOneBlindCapability))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(s.MustMarshal())
	if strings.Contains(raw, "sk-should-be-dropped") || strings.Contains(raw, `"value"`) {
		t.Fatalf("LLM 给的凭据值必须被丢弃: %s", raw)
	}
}

func TestSuggestRouteRejectsOversizedDocs(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	big := strings.Repeat("a", 33*1024)
	code, resp := srv.doBody("POST", "/api/platform/adapters/suggest",
		`{"text":"接一下","docs":"`+big+`"}`, ownerToken(t, srv))
	if code != 422 || !strings.Contains(resp, "32") {
		t.Fatalf("超限必须 422 并说明上限，got %d %s", code, resp)
	}
}

func TestSuggestRouteIs503WithoutLLM(t *testing.T) {
	srv := newPlatformTestServer(t) // 该辅助构造的 server 不配 LLM
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	code, resp := srv.doBody("POST", "/api/platform/adapters/suggest",
		`{"text":"接一下 CTFd","docs":"GET /api/v1/challenges 返回题目列表"}`, ownerToken(t, srv))
	if code != 503 || !strings.Contains(resp, "LLM") {
		t.Fatalf("无 LLM 应 503，got %d %s", code, resp)
	}
}
```

> `s.MustMarshal()` 需要 `*Spec` 上有 `MustMarshal() []byte`（`json.Marshal` 忽略错误的薄封装）——加在 `platform/spec/spec.go`，一并写进 Task 15 的提交。`SanitizeDraft` 放在 `platform/spec` 包（纯函数，便于单测），server 只负责路由与 LLM 调用。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./platform/spec/ -run TestSanitize -v && go test ./server/ -run TestSuggest -v`
Expected: 编译失败 `spec.SanitizeDraft undefined`

- [ ] **Step 3: 实现 `platform/spec/sanitize.go`**

```go
// SanitizeDraft 净化 LLM 草稿：丢凭据值、按证据闸门降级能力，返回可解释的处置清单。
func SanitizeDraft(raw []byte) (*Spec, []string, error) {
	var probe struct {
		Auth struct {
			CredentialFields []map[string]any `json:"credential_fields"`
		} `json:"auth"`
	}
	notes := []string{}
	if err := json.Unmarshal(raw, &probe); err == nil {
		for _, f := range probe.Auth.CredentialFields {
			for k := range f {
				switch k {
				case "name", "label", "secret", "required_when":
				default:
					delete(f, k)
					notes = append(notes, "凭据字段丢弃了非法键 "+k)
				}
			}
		}
	}
	// 用净化后的 auth 重组原始 JSON，再走 Parse + Validate
	s, err := Parse(rebuildWithCleanAuth(raw, probe))
	if err != nil {
		return nil, notes, err
	}
	for cap := range s.CapabilitiesOps {
		ev := strings.TrimSpace(s.Evidence[cap])
		if len([]rune(ev)) < 20 {
			delete(s.CapabilitiesOps, cap)
			s.Unsupported = append(s.Unsupported, cap)
			notes = append(notes, cap+" 无证据，已降级为 unsupported")
		}
	}
	if errs := s.Validate(); len(errs) != 0 {
		return s, notes, errs[0]
	}
	return s, notes, nil
}
```

`rebuildWithCleanAuth` 用 `map[string]any` 反序列化整体、替换 `auth.credential_fields`、再 `json.Marshal`——不要用正则改 JSON。

- [ ] **Step 4: 实现路由 handler**

`server/platform_adapter_suggest.go`：解码 body → 长度上限校验（422）→ 无 LLM 判 503 → 组 system prompt（常量）+ user prompt（`text` + `docs`）→ 调既有 suggest helper → `spec.SanitizeDraft` → `writeJSON(w, 200, map[string]any{"draft": s, "notes": notes})`。**日志只记 `len(docs)`、`len(text)`、notes 条数，不记正文。**

- [ ] **Step 5: 跑测试确认通过 + Commit**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: PASS

```bash
git add platform/spec/sanitize.go platform/spec/spec.go server/platform_adapter_suggest.go \
        server/platform_adapter_suggest_test.go server/platform_adapter_api.go
git commit -m "feat(platform): 一句话生成 spec 草稿（证据闸门 + 凭据值丢弃）"
```

### Task 16: 前端适配器工作台

**Files:**
- Create: `web/src/components/ctf/platform/adapter-workbench.tsx`
- Create: `web/src/components/ctf/platform/adapter-card.tsx`
- Modify: `web/src/app/(main)/ctf/platform/page.tsx`（新增「适配器」tab；先 `grep -rn "platform" web/src/app/\(main\)/ctf/ --include=page.tsx` 确认真实路径与既有 tab 结构）

**Interfaces:**
- Consumes: Task 14 的 7 条路由 + Task 15 的 suggest 路由
- Produces: `AdapterWorkbench`（props: `{ adapterId?: number; onSaved: (id: number) => void; onClose: () => void }`）、`AdapterCard`（props: `{ adapter: AdapterSummary; onOpen: () => void }`）、`type AdapterSummary`

**界面要素（照抄，不要增项）**：

1. 预设卡列表：`provenance` 徽标——`official` 绿 / `opensource` 蓝 / `reverse-engineered` 黄 + 一行警示文案「该预设来自逆向观察，未经平台官方确认，接入前请核对服务条款」/ `custom` 灰。
2. 新建入口三选一：**从预设复制** / **粘贴文档正文 + 一句话生成**（调 suggest）/ **空白手写**。
3. spec 分节表单：基础（key/label/provenance/base_url）、认证（mode 下拉 + 按 mode 显示对应字段）、能力（五个 capability 各一个折叠块：method/url/headers/query/body/envelope/extract/**evidence 必填输入框**）、unsupported 多选、limits。
4. 「校验」按钮 → `POST /validate`，把 `errors[]` 渲染成红色清单；有错时「保存」禁用。
5. 「体检」按钮 → `POST /{id}/probe`，**左右并排**显示 `RawSnippet`（原始响应片段，`<pre>`）与 `Extracted`（提取值表格），`OK=false` 时整块红边 + `Err` 文案。这是给用户「亲眼确认字段对不对」的唯一手段，不能折叠隐藏。
6. 所有可交互元素带稳定选择器：`data-testid="adapter-card-<key>"`、`data-testid="adapter-validate"`、`data-testid="adapter-probe"`、`data-testid="probe-raw"`、`data-testid="probe-extracted"`。

- [ ] **Step 1: 写类型与数据获取**

`adapter-workbench.tsx` 顶部：

```tsx
export type AdapterSummary = {
  id: number; key: string; label: string; kind: "preset" | "custom";
  provenance: "official" | "opensource" | "reverse-engineered" | "custom";
  capabilities: string[]; unsupported: string[]; status: string;
  last_error_code: string; last_probe_at: string | null;
};

export type ProbeStep = {
  capability: string; method: string; url: string; http_status: number;
  raw_snippet: string; extracted: Record<string, unknown>; err: string;
};

const CAPS = ["list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"] as const;
```

`fetchJSON` 沿用仓库既有的前端请求封装（`grep -rn "export async function fetchJSON\|apiFetch" web/src/lib/ | head`），**不要新写一套 fetch 包装**。

- [ ] **Step 2: 实现两个组件**

按上面 6 条要素实现；表单状态用一个 `spec` 对象 + `setSpec` 局部更新，evidence 与 capability 一一绑定（`spec.evidence[cap]`）。切 capability 的「支持」开关时：关掉 → 从 `capabilities` 删除并加进 `unsupported`；打开 → 反向。

- [ ] **Step 3: 接进平台页**

`/ctf/platform` 页加 tab「适配器」，内容 = `AdapterCard` 网格 + 「新建适配器」按钮（打开 `AdapterWorkbench`）。tab 仅在管理者角色可见（照既有页面的角色判定方式，`grep -rn "isOwner\|role ===" web/src/app/\(main\)/ctf/ | head`）。

- [ ] **Step 4: 类型检查与 lint**

Run: `cd web && npm run check`
Expected: 0 error（既有告警数不增加）

- [ ] **Step 5: 真实浏览器验收（必做）**

Run: `./dev.sh`（后端 :9787 + 前端 :5174），登录后进 `/ctf/platform` → 适配器 tab：

1. 五个预设卡都在，`ctfd` 是蓝色 `opensource`、`ctf2` 显示「由内置 typed client 提供」；
2. 点 `ctfd` → 详情能渲染出 spec 分节表单；点「校验」→ 绿色通过；
3. 复制为自定义 → 把 `base_url` 改成 `http://192.168.1.10` → 校验或体检必须报私网拒绝；
4. 删掉一个 capability 的 evidence → 校验必须报「evidence」相关错误且「保存」禁用；
5. 对 preset 点删除 → 必须 409 且前端显示可读原因。

**验收判据**：五条都符合预期才算通过；不符合就修，不要用「后端已测」替代界面验收（用户明确要求真实界面验收）。截图不入库，结论写进任务卡。

- [ ] **Step 6: Commit**

```bash
git add web/src/components/ctf/platform/adapter-workbench.tsx web/src/components/ctf/platform/adapter-card.tsx \
        "web/src/app/(main)/ctf/platform/page.tsx"
git commit -m "feat(web): 平台适配器工作台（预设卡 / spec 表单 / 校验 / 体检对照）"
```

### Task 17: 动态凭据表单与导入弹窗的集合层

**Files:**
- Create: `web/src/components/ctf/platform/credential-fields.tsx`
- Modify: `web/src/components/ctf/platform/import-platform-dialog.tsx`（先 `ls web/src/components/ctf/platform/` 确认真实文件名；若导入弹窗在别处，用 `grep -rln "platform/accounts\|list_collections" web/src/ | head` 定位）
- Modify: 账号新建/编辑表单所在文件（同上定位）

**Interfaces:**
- Produces: `CredentialFields`（props: `{ fields: {name,label,secret,required_when}[]; value: Record<string,string>; onChange: (v: Record<string,string>) => void; savedTail?: Record<string,string> }`）

- [ ] **Step 1: 实现 `CredentialFields`**

规则：按 `fields` 顺序渲染；`secret: true` → `<input type="password" autoComplete="off">`；`required_when` 非空 → label 后加「（条件必填）」并在提交前按条件校验；已保存的账号只显示 `savedTail[name]`（形如 `••••abcd`），**编辑框留空表示不修改**，placeholder 写「留空则保持不变」。任何情况下都不把已有密文或明文回填进 input。

- [ ] **Step 2: 账号表单接上**

账号新建/编辑表单：先选适配器（下拉 = `GET /api/platform/adapters` 的 key+label），选中后用该适配器 spec 的 `auth.credential_fields` 渲染 `CredentialFields`，外加 `base_url` 输入框。提交体 = `{adapter_key, base_url, credentials}`（编辑时未填的 secret 字段不出现在 `credentials` 里）。

- [ ] **Step 3: 导入弹窗的集合层条件渲染**

`import-platform-dialog.tsx` 里「选择练习场/集合」那一步：若所选适配器 `unsupported` 含 `list_collections`，整步跳过并把 `collection_id` 固定为 `""`（后端按「无集合」处理）；否则照原逻辑拉列表。判据只看接口返回的 `unsupported` 数组，**不要按 key 硬编码平台名**。

- [ ] **Step 4: 类型检查 + 浏览器验收**

Run: `cd web && npm run check`，然后 `./dev.sh` 手工验收三条：① 新建 `ctfd` 账号时只出现一个 `api_token` 密码框；② 保存后重开编辑，密码框为空且显示尾 4 位；③ 选 `ctfd`（`list_collections` unsupported）时导入弹窗不出现集合选择步。

- [ ] **Step 5: Commit**

```bash
git add web/src/components/ctf/platform/credential-fields.tsx web/src/components/ctf/platform/import-platform-dialog.tsx
git commit -m "feat(web): 适配器驱动的凭据表单与集合层条件渲染"
```

### Task 18: 泄漏防线回归测试

**Files:**
- Create: `server/platform_leak_test.go`
- Create: `platform/spec/vars_test.go`

**Interfaces:**
- Consumes: `(*Client).Vars`（Task 9）、`platform.Snippet`（Task 11）、`db.InsertPlatformRun`（既有，[db/platform.go:146](../../db/platform.go#L146)）

**这一组测试是安全回归网，改任何出站点都必须重跑。**

- [ ] **Step 1: 写测试**

`platform/spec/vars_test.go`：

```go
func TestVarsWhitelistIsClosed(t *testing.T) {
	s, _ := Parse([]byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", "https://ctf.test", 1)))
	cli := New(s, map[string]string{"api_token": "T", "key": "K", "secret": "S"}, nil, 1, nil)
	vars := cli.Vars("submit_flag", map[string]string{"challenge_id": "1", "flag": "f"})
	allowed := map[string]bool{}
	for _, v := range []string{"base_url", "collection_id", "challenge_id", "challenge_id_json",
		"file_id", "flag", "flag_json", "page", "limit", "search", "category", "difficulty",
		"timestamp", "nonce", "sign", "credential:key"} {
		allowed[v] = true
	}
	for k := range vars {
		if !allowed[k] {
			t.Fatalf("vars 出现白名单外的键: %s", k)
		}
	}
	for _, v := range vars {
		if strings.Contains(v, "S") && v != "" && len(v) == 1 {
			t.Fatalf("secret 值泄漏进 vars: %q", v)
		}
	}
}

func TestCheckVarsRejectsUnknownVariable(t *testing.T) {
	err := tpl.CheckVars("{{base_url}}/{{evil}}", func(name string) error {
		if !spec.AllowedVars[name] {
			return fmt.Errorf("模板变量不支持: %s", name)
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "evil") {
		t.Fatalf("白名单外的变量必须被拒: %v", err)
	}
}
```

`server/platform_leak_test.go`：

```go
func TestPlatformRunsHasNoURLColumn(t *testing.T) {
	d := openTestDBLikeServerTest(t) // 复用既有测试库辅助
	rows, err := d.Query(`SELECT column_name FROM information_schema.columns
		WHERE table_name = 'platform_runs'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		_ = rows.Scan(&name)
		switch strings.ToLower(name) {
		case "url", "request_url", "query", "query_string", "raw_url", "body", "request_body":
			t.Fatalf("platform_runs 不得新增 URL/请求体明文列: %s", name)
		}
	}
}

func TestAdapterAPIResponsesNeverContainCredentials(t *testing.T) {
	srv := newPlatformTestServer(t)
	t.Setenv("ARTEX_PLATFORM_ENABLED", "1")
	t.Setenv("ARTEX_PLATFORM_ADAPTERS_ENABLED", "1")

	id := srv.createCustomAdapter(t, ctfdLikeSpecJSON) // 测试辅助：POST /api/platform/adapters
	srv.createAccount(t, id, map[string]string{"api_token": "SUPERSECRETVALUE"})

	for _, path := range []string{"/api/platform/adapters", "/api/platform/adapters/" + id, "/api/platform/accounts"} {
		_, resp := srv.doBody("GET", path, "", ownerToken(t, srv))
		if strings.Contains(resp, "SUPERSECRETVALUE") {
			t.Fatalf("%s 泄漏凭据明文", path)
		}
	}
	if _, resp := srv.doBody("GET", "/api/platform/accounts", "", ownerToken(t, srv)); !strings.Contains(resp, "CRET") {
		t.Logf("提示：账号列表未回尾 4 位（%s）——若 D2 既有行为如此则忽略", resp)
	}
}

func TestSnippetRedactsEveryCredentialValue(t *testing.T) {
	raw := []byte(`{"a":"T1","b":"T2","nested":{"c":"T1"}}`)
	got := platform.Snippet(raw, 4096, map[string]string{"x": "T1", "y": "T2"})
	if strings.Contains(got, "T1") || strings.Contains(got, "T2") {
		t.Fatalf("脱敏不彻底: %q", got)
	}
}
```

> `TestPlatformRunsHasNoURLColumn` 的意图是**防未来的自己**：任何人给 `platform_runs` 加 URL 列都会立刻红。若 `information_schema` 查询在测试库里不可用，改成 `SELECT * FROM platform_runs LIMIT 0` 取 `rows.ColumnTypes()` 的列名，效果相同。

- [ ] **Step 2: 跑测试**

Run: 按 [逐包 JSON 验证步骤](../architecture.md#验证命令) 对本 Task 涉及的包串行 `go test -json -count=1 <单个包>`，保留各包退出码与 PASS/FAIL/SKIP；数据库仅用独立 test/e2e 库。另执行本 Task 要求的 build/vet，失败不得被摘要掩盖。
Expected: PASS（若 `platform_runs` 已有 URL 列，说明 Task 5/6 走偏了，回去修 schema 而不是改测试）

- [ ] **Step 3: Commit**

```bash
git add platform/spec/vars_test.go server/platform_leak_test.go
git commit -m "test(platform): 凭据与 URL 泄漏防线回归网"
```

## Milestone P2 验收门

① suggest 的三条硬规则（长度上限 422 / 无 LLM 503 / 无证据降级）有测试且在真实界面上演示过一次；② 前端五条浏览器验收全过（Task 16 Step 5）+ 三条凭据表单验收全过（Task 17 Step 4）；③ 泄漏回归网全绿；④ `cd web && npm run check` 0 error。

## Milestone P3 — 真实平台验证与文档收尾

### Task 19: 本机 CTFd 端到端

**Files:**
- Create: `docs/checkpoints/2026-11-16-ctfd-e2e.md`（验证记录：命令、观察、结论；不入库截图）
- Modify: `platform/spec/presets/ctfd.json`（实测发现字段不符时改这里，**只改事实，不猜**）

**前置**：本机 Docker 可用；`ARTEX_PLATFORM_ALLOW_LOCAL_BASE=1`（Task 13 引入的 env，默认关；本 Task 必须显式打开，否则 `ValidateBaseURL` 会拒 `127.0.0.1`）。

- [ ] **Step 1: 起 CTFd 并建一道题**

```bash
docker pull ctfd/ctfd:latest
docker run -d --name ctfd-e2e -p 8000:8000 -e SECRET_KEY=e2e-local-only ctfd/ctfd:latest
# 等健康：
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8000/
```

Expected: `200`（首次可能 `302` 到 `/setup`）。浏览器打开 `http://127.0.0.1:8000/setup` 建管理员（用户名/密码只写进本机密码管理器，**不写进 checkpoint 文档**）；登录后在 `/settings` → API Keys 生成一个 token；在 admin 面板建一道 static flag 题（category `web`、flag `flag{e2e_ok}`、附一个 txt 附件）。

- [ ] **Step 2: 在 CTFTutor 里体检**

```bash
ARTEX_PLATFORM_ALLOW_LOCAL_BASE=1 ./dev.sh
```

界面路径：`/ctf/platform` → 适配器 → `ctfd` → 「复制为自定义」→ `base_url` 填 `http://127.0.0.1:8000` → 保存 → 「体检」，`credentials.api_token` 粘贴 Step 1 的 token。

Expected: `probe-raw` 显示 CTFd 的原始 JSON（含 `"success":true`），`probe-extracted` 显示 `items`/`total`/`page` 三个键且 `items` 非空；`OK=true`。

- [ ] **Step 3: 建账号 → 拉题 → 建本地题**

用同一 token 建 `ctfd` 账号（`identity_kind` 选 `api_token`），走既有导入弹窗拉题；确认 `platform_challenges` 新增行的 `remote_key` 形如 `ctfd:<账号id>::<题目id>`（`source_kind` 按 Task 5 放宽后的取值），`alignment_status` 为 `aligned`（category `web` 在 `align` 的映射表里）。

Run: `docker exec ctftutor-postgres psql -U artex -d artex -c "select remote_key, alignment_status, suite_mode from platform_challenges order by id desc limit 3"`
Expected: 三列都有值，`alignment_status='aligned'`

- [ ] **Step 4: 交 flag 正负例**

把该题派发成 CTF 任务（`defer_start` + `POST /tasks/{id}/start`），人工提交两次：

1. 错误 flag `flag{nope}` → 平台回 `incorrect`，`SubmitResult.Accepted=false`，`platform_submissions` 记一行 `status='incorrect'`，**本地 `flag_match` 探针仍判未通过**（裁决哲学：平台状态只驱动状态机）；
2. 正确 flag `flag{e2e_ok}` → `Accepted=true`，`platform_submissions.status='accepted'`，且**人工确认**后才进后续状态（D2 的提交状态机不变）。

Expected: 两次都在 `platform_submissions` 留痕；`platform_runs` 里对应两行**没有 URL 明文列**（Task 18 的测试是自动网，这里再肉眼确认一次）。

- [ ] **Step 5: 附件下载**

对带附件的题走一次「导入附件」，确认落盘文件 sha256 与 CTFd 下载的一致（`direct_url` + `auth: inherit` 路径）。

- [ ] **Step 6: 记录与清理**

把 Step 2–5 的观察写进 `docs/checkpoints/2026-11-16-ctfd-e2e.md`（命令 + 期望 + 实际 + 结论；**不含 token、不含管理员密码**）；预设 JSON 若有字段修正，一并 commit。

```bash
docker rm -f ctfd-e2e
git add docs/checkpoints/2026-11-16-ctfd-e2e.md platform/spec/presets/ctfd.json
git commit -m "test(platform): 本机 CTFd 端到端验证记录"
```

### Task 20: NSSCTF Arena / GZCTF 真实接入实测

**Files:**
- Create: `docs/checkpoints/2026-11-16-nssctf-gzctf-probe.md`
- Modify: `platform/spec/presets/nssctf-arena.json`、`nssctf-balderich.json`、`gzctf.json`（按实测修正端点、envelope、extract 与 evidence）

**合规前提（硬规则）**：只用**用户本人有权访问的账号与比赛环境**；不做登录自动化、不绕验证码、不批量注册、不高频轮询（`limits.min_interval_ms` ≥ 300）。Balderich 的签名接入若需要用户账号的 `key/secret`，由用户本人粘贴，agent 不索取、不回显、不写进任何文档。

- [ ] **Step 1: 确认待实测项（设计稿 §14 的四个开放问题）**

逐条落实并写进 checkpoint：① NSSCTF agent token 的自助生成入口是否存在（若无 → `nssctf-arena` 预设标 `status='unverified'` 并在 `terms_note` 写明「需人工申请 token」）；② GZCTF `POST /api/tokens` 的 `[RequireAdmin]` 对选手态自动化的影响（若选手无法自签 token → `gzctf` 预设的 `provenance` 保持 `opensource`，`terms_note` 补一句「token 需管理员签发」）；③ BUUCTF 登录验证码形态（**只做记录，不做绕过**；结论大概率是「不内置预设」）；④ ctfshow.com 可达性（仅 HEAD 一次，不做任何登录尝试）。

- [ ] **Step 2: NSSCTF Arena 陪跑实测**

用户持 token 执行、agent 陪跑（沿用 CTF2 验收的协作方式）：在适配器工作台把 `nssctf-arena` 复制为自定义 → 填 base_url → 体检 → 拉一个 arena 的题目列表 → 取一题详情 → 交一次 flag（用户自有账号、已授权的比赛）。

Expected: 每一步的 `probe-raw` 与 `probe-extracted` 并排可见；不一致处**当场改预设 JSON 的 extract/envelope**，并把真实出处补进 `evidence`（不允许保留「看起来像」的字段）。

- [ ] **Step 3: 本机 GZCTF 验未验证项**

```bash
docker pull gzctf/gzctf:latest   # 镜像名以 GZCTF 官方文档为准，pull 失败就换成文档里的名字
docker run -d --name gzctf-e2e -p 8001:80 gzctf/gzctf:latest
```

用管理员身份签一个 token，验证 `list_collections`（`GET /api/v1`）与 `list_challenges`（`GET /api/v1/game/{id}/challenges`）的真实响应形状；把结果回写 `gzctf.json`。**验不通的能力就进 `unsupported`，不要留着一个「理论上应该可以」的 extract。**

- [ ] **Step 4: 记录与 commit**

```bash
docker rm -f gzctf-e2e
git add docs/checkpoints/2026-11-16-nssctf-gzctf-probe.md platform/spec/presets/
git commit -m "test(platform): NSSCTF / GZCTF 真实接入实测与预设修正"
```

### Task 21: 文档与状态收尾

> **执行前先确认并发轮次**：另一会话的 `docs/plans/2026-11-16-de-upstream-self-hosted-image.md` 也会改 `AGENTS.md` / `docs/deploy.md` / `Dockerfile` / `scripts/`。开工前 `git log --oneline -15 && git status`，若那轮已落地，本 Task 的编辑要基于**它的结果**追加，不要覆盖。

**Files:**
- Modify: `AGENTS.md`（文档地图 + 落点导航；**≤8KB、单行 ≤400 字的预算不许破**）
- Modify: `docs/architecture.md`（「能力 → 落点对照」把「平台适配层框架」那行从「待实现」改成真实落点：`platform/tpl`、`platform/spec`、`platform/ctf2adapt`、`db/platform_adapter.go`、`server/platform_adapter_*.go`、`web/src/components/ctf/platform/adapter-*`；「包职责速览」的 `platform/` 行补一句适配器框架）
- Modify: `.context/PROJECT_STATE.md`（当前阶段、已交付、阻塞项；只写「现在是什么」）
- Modify: `docs/index.md`（登记本实现计划与两份 checkpoint）
- Modify: 本计划的任务卡 `docs/plans/2026-11-16-platform-adapter-framework.md` 的状态字段（`done` 等待用户验收；`accepted` 只能由用户反馈触发）
- Create: `feedback/2026-11-16-platform-adapter-framework.md` + 同名 `.html`（决策反馈问卷，含 R1–R3 门禁块；按项目 `feedback/` 既有格式）

- [ ] **Step 1: 更新四份文档**（按上面的落点写；同一事实只写一处，`AGENTS.md` 只放导航与硬规则）
- [ ] **Step 2: 跑 lint 与状态检查**

Run: `node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root . && bash "$HOME/.agents/skills/doc-keeper/scripts/check_stale.sh" --git docs && wc -c AGENTS.md && git status --short`
Expected: lint 0 error；`AGENTS.md` ≤ 8192 字节；`git status` 里没有意外的未跟踪大文件、没有 `.env`/`jwt.key`/`config.json`

- [ ] **Step 3: 全量回归**

复验以 [architecture 逐包 JSON 验证步骤](../architecture.md#验证命令) 为准：先私下配置独立 test/e2e 库，禁连开发库；用 `go list ./...` 枚举包后串行逐包 `go test -json -count=1 <单个包>`，每包保存真实退出码并统计测试级 PASS/FAIL/SKIP。禁止 `go test ... | tail` 掩盖退出码，不发布原始日志或连接串。

前端从仓库根执行 `npm --prefix web run check`（仅 biome），再单独执行 `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`。依赖未安装记 blocked，不自动安装。

Expected: 每个必需门记录 passed/failed/skipped/not_run/blocked；PASS=0、全 SKIP 或缺证据均不算通过。已知失败保留 commit/平台/复现条件，flaky 不改写为 passed；替代验证写明理由。

- [ ] **Step 4: Commit**

```bash
git add AGENTS.md docs/architecture.md docs/index.md .context/PROJECT_STATE.md \
        docs/plans/2026-11-16-platform-adapter-framework.md docs/checkpoints/ feedback/
git commit -m "docs(platform): 适配层框架落地后的文档与状态收尾"
```

## Milestone P3 验收门

① 本机 CTFd 跑通「体检 → 拉题 → 建题 → 交 flag 正负例 → 附件」全链路并有 checkpoint 记录；② NSSCTF/GZCTF 的每个 supported capability 都有**实测**证据，验不通的已进 `unsupported`；③ 文档 lint 0 error、`AGENTS.md` 不超预算；④ `go test ./...` 与 `npm run check` 全绿且非静默 skip；⑤ 任务卡状态为 `done`，等待用户验收。

---

## Self-Review 记录

写完后按 writing-plans 的三项自查，已就地修掉的问题：

1. **Spec 覆盖**：设计稿 §4（spec 规范）→ Task 7/8/9/10；§5（预设库）→ Task 12；§6（对齐与账本）→ Task 4/5/12；§7（生成式接入）→ Task 15；§8（凭据与加密）→ Task 13/17；§9（合规与安全）→ Task 18 + Global Constraints；§10（阶段与验收门）→ 三个 Milestone 门；§11（前端）→ Task 16/17；§14（待实测项）→ Task 20。未覆盖项：**无**。设计稿里的「靶机生命周期」「榜单」按用户决策显式 `unsupported`，不排任务。
2. **占位符扫描**：删掉了 Task 11 里 `_ = json.Encoder(nil)` 的写作残留；把「Task 14 实现；P1 早期可先返回 501」这类前向依赖消掉（Task 11 改为纯函数层，HTTP 路由移到 Task 14，Task 13/14 顺序按依赖重排）；所有「参照既有辅助」的地方都写明了断言重点与定位命令，不留 TBD。
3. **类型一致性**：`clientForAdapterKey` 的临时签名 `(key string, c any)`（Task 6）在 Task 13 Step 5 明确换成 `(key string, ad *db.PlatformAdapter, creds map[string]string)`，并要求同步改 Task 6 的测试；`adapterKeyFor` 依赖的 `db.PlatformAccount.Platform` 字段**当前不存在**（表里有 `platform` 列但结构体没读，见 [db/platform.go:17-27](../../db/platform.go#L17) 与 [:76](../../db/platform.go#L76)），已在 Task 6 Step 3 就地补上「先加字段与 Scan」的前置改动；`Op` 结构在 Task 7 补 `item_map`，Task 12 的 ctfd 预设用它，`Validate` 的第 6 条规则同步覆盖（值必须是 §4.5 的目标键）。

**留给执行期的三处运行时核对**（都在对应 Task 内写明了核对命令，不是 TBD）：

| 位置 | 待核对 | 核对方式 |
|---|---|---|
| Task 13 Step 5 | `ctf2Client(creds)` 的真实构造名与参数 | `grep -n "ctf2.New\|func (s \*Server) platformClientFor" server/` |
| Task 14 Step 3 | 账号 `base_url` 的存量存放位置 | `grep -n "base_url" db/schema.sql db/platform.go` |
| Task 13 Step 4 | `*gateway.Gateway` 的既有构造点 | `grep -rn "gateway.New" server/` |

## Execution Handoff

计划已保存到 `docs/plans/2026-11-16-platform-adapter-framework-impl.md`（设计稿：`docs/plans/2026-11-16-platform-adapter-framework.md`）。两种执行方式：

1. **Subagent-Driven（推荐）**——用 `superpowers:subagent-driven-development`：每个 Task 派一个全新 subagent，Task 间做两段式审查（实现者自验 + 独立 reviewer）。适合本计划：21 个 Task 边界清楚、每个都有自己的测试循环，且 P0 的「零行为变化」需要一个不看实现过程的独立视角来验收。
2. **Inline Execution**——用 `superpowers:executing-plans`：在本会话按批次执行，每批结束设检查点。上下文连续，但 P0 的中立化重构与 P1 的新增能力混在一个会话里，回归判断容易被自己的改动带偏。

**执行前必读**：Global Constraints 的 13 条对每个 Task 都生效，尤其「P0 零行为变化的验收门是既有测试真绿」「测试必须指向独立库（`db.TestDSN()`）」「凭据明文字段 `json:"-"`」「`platform_runs` 不得新增 URL 明文列」「模板变量白名单封闭 16 个」。Task 21 开工前先确认 de-upstream 那一轮是否已落地。
