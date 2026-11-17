# 智能体编排与拉题主流程化 实现计划（AgentOrchestration）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 agenthub 升级为 CLI/API 混合智能体枢纽（本机 claude 形态智能体经内建 MCP 解题，flag 仍唯一走探针裁决），并把「从 CTF 平台拉题」迁到题库页主按钮旁（人工选定 / LLM 一句话找题 → 指派）。

**Architecture:** 不新增大类 `kind` 列，`agent_connections.adapter_kind` 直接扩五值（+`claude-cli`/`custom-cli`）；MCP 端点 `/mcp` 复用 [server/mcp_server.go](../../server/mcp_server.go) 的手写 JSON-RPC 子集模式，会话级令牌绑定 session→task；CLI 派发 = spawn 子进程（argv 直构）+ stream-json 解析进既有 `agent_session_turns`；API 型 dispatch 维持现状会话式（fallback 已裁定）。拉题弹窗四步内嵌账号选择，复用既有对齐预览与 `DispatchPicker`。

**Tech Stack:** Go 1.26（`os/exec`、`crypto/rand`，零新依赖）、Next.js 16 + React 19 静态导出、Postgres 重启即迁移、headless Edge + CDP 做 UI 实点验收。

**Spec:** [2026-11-16-agent-orchestration.md](2026-11-16-agent-orchestration.md)（设计稿已含计划期四项收敛：adapter_kind 五值、手写 JSON-RPC、globalProvider 找题、API 型 fallback）。

## Global Constraints

1. **flag 裁决**：唯一通道 `submit_flag` → `runCheckpoint`（`flag_match`）→ `SetAgentSessionFlagMatch`；候选明文不进结构化响应、不进日志（照抄 `server/agenthub_dispatch.go` 的 `dispatchFlagResult.public()` 纪律）。
2. **令牌纪律**：MCP 会话令牌只存在于内存 map、spawn 的 `--mcp-config` 临时文件（0600、会话结束删除）与进程内；**不落 turns、不落 audit detail、不落任何日志**。`credential_*`/`env_json`/`mcp_token_enc` 一律 `json:"-"`。
3. **越权**：令牌→session→task 单向绑定，拿不到就 404；session 终态（done/error/cancelled/interrupted）后令牌即废。
4. **CLI argv 直构**：`exec.Command(argv[0], argv[1:]...)`，不经 shell；`command` 模板不支持带引号参数（空格分词），校验期 `exec.LookPath`。
5. **schema 幂等**：`ADD COLUMN IF NOT EXISTS` / `DO $$` 条件重建 CHECK（模式照抄 [upstream/artex/db/schema.sql:204](../../upstream/artex/db/schema.sql) 与仓库既有 platform CHECK 段）。
6. **测试库纪律**：`ARTEX_PG_DSN` 指向独立库（库名含 `test`/`e2e`），不可达时整体 skip 是预期；**一次只跑一个包**（并行跑互相污染，见 architecture.md「假绿陷阱」）。
7. **API 型零回归**：P1/P2 每个 Task 收尾跑既有 agenthub 测试，行为不变。
8. `upstream/artex/` 只读；**不新增 go.mod 依赖**。
9. **前端验证**：`cd web && npx tsc --noEmit` + `npx biome check <改动文件>`（0 错误）+ headless Edge 实点（复用 `.superpowers/sdd/ui_verify*.mjs` 的 CDP 模式：登录 owner → 打开页面 → 快照/点击断言）。
10. **每 Task 一 commit**（`feat(agenthub)/feat(platform)/feat(web)` 前缀 + 中文摘要），**不 push 不 merge**（合并 master 待用户拍板）。
11. **dev 环境**：`./dev.sh`（后端 9787 / 前端 5174）；所需开关 `ARTEX_AGENT_HUB_ENABLED=1 ARTEX_PLATFORM_ENABLED=1 ARTEX_PLATFORM_ADAPTERS_ENABLED=1 ARTEX_PLATFORM_PULL_ENABLED=1`。
12. 收尾跑 `node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root .`，0 新增错误。

---

## P1 智能体统一模型与管理页

### Task 1: `agent_connections` 扩列与 db 层

**Files:**
- Modify: `db/schema.sql`（`agent_connections` 建表段 + 迁移段）
- Modify: `db/agenthub.go`
- Test: `db/agenthub_test.go`

**Interfaces:**
- Produces:
  - `db.AgentConnUpsert` 结构（全字段）
  - `CreateAgentConnection(u AgentConnUpsert) (int64, error)`（替换现 10 参签名，调用点同步改）
  - `UpdateAgentConnection(id int64, u AgentConnUpsert) error`（空字段保留旧值的合并语义不变，CLI 字段同规则）
  - `AgentConnection` 增 `Command/Workdir/EnvJSON/TimeoutMs/BypassPerms/MCPTokenEnc`（后三者 `json:"-"`）
  - `AgentConnectionRow` 增 `Command/Workdir/TimeoutMs/BypassPerms`（回传编辑表单；`EnvJSON` 不回传）
  - `agenthub/cli.IsCLIKind(kind string) bool` 在 Task 3 交付；本 Task 的 db 测试用本地辅助判定即可

- [ ] **Step 1: 写失败测试**

`db/agenthub_test.go` 追加（沿用文件内既有 `openTestDB`/`t.Cleanup(d.Close)` 模式）：

```go
func TestAgentConnectionCLIRoundtrip(t *testing.T) {
	d := openTestDB(t)
	u := AgentConnUpsert{Label: "cli-t1", AdapterKind: "claude-cli",
		Command: "claude -p --output-format stream-json", BypassPerms: true, TimeoutMs: 600000}
	id, err := d.CreateAgentConnection(u)
	if err != nil {
		t.Fatalf("CLI 型无凭据必须可创建: %v", err)
	}
	c, err := d.AgentConnectionByID(id)
	if err != nil || c.Command != u.Command || !c.BypassPerms || c.TimeoutMs != u.TimeoutMs {
		t.Fatalf("读回不符: %+v err=%v", c, err)
	}
	rows, _ := d.ListAgentConnections()
	if len(rows) == 0 || rows[len(rows)-1].Command == "" {
		t.Fatal("列表 Row 应回传 command")
	}
}

func TestAgentConnectionCredentialCheckExemptsCLI(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: "api-nocred-t1", AdapterKind: "openai-chat", BaseURL: "https://x.example"}); err == nil {
		t.Fatal("API 型无凭据仍应被 CHECK 拒绝")
	}
}

func TestAgentConnectionSeedIdempotent(t *testing.T) {
	d := openTestDB(t)
	// schema seed 两跑：直接再 Exec 一次 seed 语句不报错即可（或跑 d.ensureSchema 两次）
	if _, err := d.Exec(`INSERT INTO agent_connections(label, adapter_kind, command) VALUES ('claude-cli','claude-cli','claude -p --output-format stream-json --verbose') ON CONFLICT (label) DO NOTHING`); err != nil {
		t.Fatalf("seed 幂等失败: %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./db/ -run 'TestAgentConnectionCLI|TestAgentConnectionCredentialCheck|TestAgentConnectionSeed' -v`
Expected: 编译失败（`AgentConnUpsert` undefined）或 CHECK 拒绝 CLI 行。

- [ ] **Step 3: 改 schema 与 db 层**

`db/schema.sql`：
1. `CREATE TABLE IF NOT EXISTS agent_connections` 段：`adapter_kind` CHECK 改五值 `'openai-chat','anthropic','http-template','claude-cli','custom-cli'`；末尾凭据 CHECK 改 `CHECK (adapter_kind IN ('claude-cli','custom-cli') OR credential_enc <> '' OR credential_ref <> '')`；加列 `command TEXT NOT NULL DEFAULT ''`、`workdir TEXT NOT NULL DEFAULT ''`、`env_json JSONB NOT NULL DEFAULT '{}'::jsonb`、`timeout_ms INTEGER NOT NULL DEFAULT 0`、`bypass_perms BOOLEAN NOT NULL DEFAULT true`、`mcp_token_enc TEXT NOT NULL DEFAULT ''`。
2. 建表段之后追加**幂等迁移**（既有库靠这段生效）：

```sql
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS command TEXT NOT NULL DEFAULT '';
-- （workdir/env_json/timeout_ms/bypass_perms/mcp_token_enc 同款逐列）
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'agent_connections_adapter_kind_check') OR
     (SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'agent_connections_adapter_kind_check') NOT LIKE '%custom-cli%' THEN
    EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_adapter_kind_check';
    EXECUTE 'ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_adapter_kind_check CHECK (adapter_kind IN (''openai-chat'',''anthropic'',''http-template'',''claude-cli'',''custom-cli''))';
  END IF;
END $$;
-- 凭据 CHECK 同法条件重建（新约束名 agent_connections_credential_any_check，含 CLI 豁免）
INSERT INTO agent_connections(label, adapter_kind, command) VALUES ('claude-cli','claude-cli','claude -p --output-format stream-json --verbose')
  ON CONFLICT (label) DO NOTHING;
```

注意：CHECK 实际约束名以旧库为准（可能带编号后缀），条件重建前先 `SELECT conname FROM pg_constraint WHERE conrelid='agent_connections'::regclass AND contype='c'` 打印确认——照抄仓库既有 platform CHECK 重建段的写法（Grep `DO \$\$` db/schema.sql）。

`db/agenthub.go`：按 Interfaces 定义 `AgentConnUpsert`；`CreateAgentConnection`/`UpdateAgentConnection` 换签名并写新列；两个 SELECT 的列清单补新列；`ListAgentConnections` Row 补 `command,workdir,timeout_ms,bypass_perms`。**同步修好 `server/agenthub_api.go` 的两个调用点**（机械转换，行为不变——语义分支留给 Task 2）。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./db/ -run 'TestAgentConnection' -v && go vet ./db/ ./server/`
Expected: 新用例 PASS，`db` 包全量无新增失败（既有 `TestAgentConnection*` 若因签名改动被引用需一并修正）。

- [ ] **Step 5: Commit**

```bash
git add db/schema.sql db/agenthub.go db/agenthub_test.go server/agenthub_api.go
git commit -m "feat(agenthub): agent_connections 扩 CLI 五值与命令字段（幂等迁移+seed）"
```

### Task 2: 连接 API 适配 CLI 型

**Files:**
- Modify: `server/agenthub_api.go`（`agentHubConnReq`、`ahCreateConnection`、`ahUpdateConnection`、`ahListConnections`）
- Test: `server/agenthub_api_test.go`

**Interfaces:**
- Consumes: Task 1 的 `AgentConnUpsert`
- Produces: `agentHubConnReq` 增 `Command/Workdir/EnvJSON string`、`TimeoutMs int`、`BypassPerms *bool`（json: `command/workdir/env_json/timeout_ms/bypass_perms`）；合法 kind 集 = `agenthub.KnownKind(k) || cli.KnownKind(k)`（cli 包 Task 3 才建——本 Task 先在 server 内用临时辅助 `isCLIKind(k)`，Task 3 落地后删除并换引用，避免跨 Task 编译断）

- [ ] **Step 1: 写失败测试**

```go
func TestAHConnectionCLICreateValidation(t *testing.T) {
	f := newAHTest(t) // 沿用文件内既有 agenthub 测试夹具（owner JWT + 开关 env）
	// CLI 型：command 必填、无需凭据/base_url
	post(t, f, "/api/agenthub/connections", `{"label":"c1","adapter_kind":"claude-cli","command":"claude -p --output-format stream-json"}`, 200)
	post(t, f, "/api/agenthub/connections", `{"label":"c2","adapter_kind":"claude-cli"}`, 400)                 // 缺 command
	post(t, f, "/api/agenthub/connections", `{"label":"c3","adapter_kind":"custom-cli","command":"echo \"a b\""}`, 400) // 引号参数拒绝
	post(t, f, "/api/agenthub/connections", `{"label":"c4","adapter_kind":"pi-cli"}`, 400)                    // 未知 kind
	// API 型现状回归：无凭据仍 400
	post(t, f, "/api/agenthub/connections", `{"label":"c5","adapter_kind":"openai-chat","base_url":"https://x.example"}`, 400)
}
```

（`post` 用夹具既有 helper；若命名不同按文件现状对齐。）

- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./server/ -run TestAHConnectionCLICreate -v`，Expected: FAIL（创建走了凭据校验）。
- [ ] **Step 3: 实现** — `ahCreateConnection`/`ahUpdateConnection` 开头分流：CLI kind → `command` TrimSpace 非空、`strings.ContainsAny(cmd, "\"'")` 拒绝、`exec.LookPath(strings.Fields(cmd)[0])` 失败拒绝（报「命令不可执行」）；跳过 token/credential_ref/base_url 校验；`env_json` 必须是合法 JSON 对象（键值均字符串，值≤512 字符）；`timeout_ms ∈ [0, 86400000]`。API kind → 现有校验原样。列表 Row 已含新字段（Task 1）。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./server/ -run 'TestAHConnection|TestAgentHub' -v`，Expected: 全 PASS（含既有 API 型用例）。
- [ ] **Step 5: Commit** — `git add server/agenthub_api.go server/agenthub_api_test.go && git commit -m "feat(agenthub): 连接 API 支持 CLI 型注册校验（argv 直构/LookPath）"`

### Task 3: `agenthub/cli` 包与 CLI 探活

**Files:**
- Create: `agenthub/cli/cli.go`
- Test: `agenthub/cli/cli_test.go`
- Modify: `server/agenthub_api.go`（`ahTestConnection` CLI 分支；删除 Task 2 的临时 `isCLIKind`）

**Interfaces:**
- Produces:
  - `cli.KnownKind(kind string) bool`、`cli.IsCLIKind(kind string) bool`（`claude-cli`/`custom-cli`）
  - `cli.ParseCommand(cmd string) ([]string, error)`（空格分词、非空、拒引号）
  - `cli.BuildClaudeArgs(prompt string, mcpConfigPath string, bypass bool) []string`
  - `cli.RunSelfTest(ctx context.Context, argv []string, timeout time.Duration) error`（spawn + stdin 喂 `reply with exactly: ok` + 退出码 0）

- [ ] **Step 1: 写失败测试**

```go
func TestParseCommand(t *testing.T) {
	if a, err := ParseCommand("claude -p --output-format stream-json"); err != nil || len(a) != 3 || a[0] != "claude" {
		t.Fatalf("got %v err=%v", a, err)
	}
	if _, err := ParseCommand(""); err == nil {
		t.Fatal("空命令必须报错")
	}
	if _, err := ParseCommand(`echo "a b"`); err == nil {
		t.Fatal("引号参数必须报错")
	}
}

func TestBuildClaudeArgs(t *testing.T) {
	a := BuildClaudeArgs("hi", "D:/tmp/cfg.json", true)
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions", "--mcp-config", "D:/tmp/cfg.json"}
	if !slices.Equal(a, want) {
		t.Fatalf("got %v", a)
	}
	if BuildClaudeArgs("hi", "c.json", false)[4] != "--mcp-config" {
		t.Fatal("关 bypass 后不应包含 skip-permissions")
	}
}
```

- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./agenthub/cli/ -v`，Expected: 编译失败。
- [ ] **Step 3: 实现** — `agenthub/cli/cli.go` 按 Interfaces；包注释写明纪律「本包不做 flag 裁决；凭据/令牌不进日志」。`server/agenthub_api.go` 的 `ahTestConnection`：`cli.IsCLIKind(conn.AdapterKind)` → `cli.RunSelfTest(r.Context(), argv, 90*time.Second)`，成功 `SetAgentConnectionCheck(id,"ok","")`，失败 `"error","cli_selftest"`；API 分支现状不动。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./agenthub/cli/ ./server/ -run 'TestParseCommand|TestBuildClaudeArgs|TestAH' -v`。`RunSelfTest` 不单测（真机 claude，Task 15 验收）。
- [ ] **Step 5: Commit** — `git add agenthub/cli server/agenthub_api.go && git commit -m "feat(agenthub): CLI 包（argv 构造/claude 参数）与连接探活分流"`

### Task 4: 智能体管理页 CLI 表单

**Files:**
- Modify: `web/src/components/ctf/agent-hub/connection-form-dialog.tsx`（KIND_OPTIONS + CLI 表单分支）
- Modify: `web/src/components/ctf/agent-hub/connection-card-grid.tsx`（型别徽标）
- Modify: `web/src/components/ctf/agent-hub/agent-hub-panel.tsx`（用户可见文案「Agent 平台」→「智能体」）

**Interfaces:**
- Consumes: Task 1/2 的连接 API（`adapter_kind` 五值 + CLI 字段）
- Produces: 表单状态含 `command/workdir/timeout_ms/bypass_perms`；`kind` 为 CLI 值时隐藏 base_url/model/token/credential_ref/template 区块

- [ ] **Step 1: 实现表单与徽标** — `KIND_OPTIONS` 追加 `{ value: "claude-cli", label: "本机 claude（CLI 智能体）" }`、`{ value: "custom-cli", label: "自定义命令（CLI 智能体）" }`；save body 对 CLI 型传 `command/workdir/timeout_ms/bypass_perms` 且不传 base_url/token；卡片徽标：CLI 值显示 `CLI` 灰徽 + command 摘要，API 值显示 `API`。suggest（一句话回填）入口仅 API 型显示。
- [ ] **Step 2: 类型与 lint** — Run: `cd web && npx tsc --noEmit && npx biome check src/components/ctf/agent-hub/`，Expected: 0 错误。
- [ ] **Step 3: headless Edge 实点** — 新建 `.superpowers/sdd/ui_verify_cli.mjs`（复制既有 ui_verify 脚本的登录/CDP 模式）：打开 `/ctf/agent-hub` → 点「添加连接」→ 切 `claude-cli` → 断言 base_url/token 区块隐藏、command 输入框出现 → 保存（dev 库）→ 列表出现 `CLI` 徽标。Expected: 全部断言通过。
- [ ] **Step 4: Commit** — `git add web/src/components/ctf/agent-hub .superpowers/sdd/ui_verify_cli.mjs && git commit -m "feat(web): 智能体管理页 CLI 型表单与型别徽标"`

---

## P2 MCP server（复用手写 JSON-RPC）

### Task 5: `/mcp` 端点骨架与会话令牌

**Files:**
- Create: `server/mcp_agent.go`
- Modify: `server/auth.go`（`requireAuth` 豁免清单加 `p == "/mcp"`，[auth.go:185](../../server/auth.go)）
- Modify: `server/server.go`（`Server` struct 加 `agentTokens map[string]agentTokenEntry` + `agentTokensMu sync.Mutex`，初始化处补 map）
- Test: `server/mcp_agent_test.go`

**Interfaces:**
- Produces:
  - `issueAgentToken(sessionID int64) string`（crypto/rand 32B hex，TTL 24h）
  - `revokeAgentToken(sessionID int64)`
  - `consumeAgentToken(tok string) (int64, bool)`（存在、未过期、session 状态 ∈ open/awaiting_reply）
  - `POST /mcp` handler `s.agentMCP`：`initialize` / `ping` / `notifications/initialized`(202) / `tools/list` / `tools/call`（骨架与 [mcp_server.go](../../server/mcp_server.go) 的 `rpcError`/请求结构同构，**不复制** grant 鉴权）
  - `agentMCPToolDefs()` 返回七工具 schema（get_task_brief / list_scope / probe / submit_flag / report_progress / extend_env / get_attachment）

- [ ] **Step 1: 写失败测试**

```go
func TestAgentMCPAuthAndHandshake(t *testing.T) {
	f := newAHTest(t)
	// 无令牌 401；坏令牌 404
	postRaw(t, f, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "", 401)
	postRaw(t, f, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "Bearer deadbeef", 404)
	// 真 session 令牌：initialize + tools/list
	sessID := createTestSession(t, f, "cli") // 夹具：建 connection + session(kind="cli")
	tok := f.srv.issueAgentToken(sessID)
	var resp map[string]any
	postJSON(t, f, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, tok, &resp)
	if resp["error"] != nil { t.Fatalf("initialize 失败: %v", resp) }
	postJSON(t, f, "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, tok, &resp)
	tools := resp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 7 { t.Fatalf("应有 7 个工具, got %d", len(tools)) }
	// done 会话令牌失效
	setSessionStatus(t, f, sessID, "done")
	postRaw(t, f, "/mcp", `{"jsonrpc":"2.0","id":3,"method":"ping"}`, tok, 404)
}
```

- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./server/ -run TestAgentMCP -v`，Expected: 编译失败。
- [ ] **Step 3: 实现** — 令牌 map + 三个函数；handler：Bearer 提取 → consume → 解析 JSON-RPC → `agentMCPDispatch(sessID, method, params)`；`tools/call` 本 Task 只回 `-32601 未知工具`（工具实现在 Task 6/7）；`notifications/initialized` 回 202。所有错误路径**不带令牌与 session 内容**。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./server/ -run 'TestAgentMCP|TestAH' -v`，Expected: 全 PASS。
- [ ] **Step 5: Commit** — `git add server/mcp_agent.go server/auth.go server/server.go server/mcp_agent_test.go && git commit -m "feat(agenthub): /mcp 端点骨架与会话级令牌"`

### Task 6: 读侧工具（brief / scope / attachment）

**Files:**
- Modify: `server/mcp_agent.go`（实现三工具）
- Test: `server/mcp_agent_test.go`

**Interfaces:**
- Consumes: Task 5 的 dispatch；`TaskChallengeMeta`/`ListCheckpoints`（db 现有）
- Produces: `agentMCPCallTool(sess db.AgentSession, name string, args json.RawMessage) (text string, isErr bool)`

- [ ] **Step 0: 落点确认（写码前）** — `Grep "task_scope" db/` 找 scope 读取函数（D2 只加了写入 `AddAgentScope`；若无读取函数则在 `db/` 新增 `ListTaskScopes(taskID int64) ([]TaskScopeRow, error)`）；`Grep "challenge_files" db/` 找按 task 列附件的函数（无则加 `ListChallengeFilesByTask`）。
- [ ] **Step 1: 写失败测试** — 造 solve 任务 + 题卡（夹具沿用 platform 测试）+ flag checkpoint + 附件行：`get_task_brief` 返回含 title/category/connection_info/attachments 与提交指引，**断言响应文本不含 expected flag 与 `FlagCandidate`**；`get_attachment` 白名单内返回 base64、名单外 `isErr=true`；`list_scope` 回显登记的 host。
- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./server/ -run TestAgentMCPRead -v`，Expected: FAIL（未知工具）。
- [ ] **Step 3: 实现** — brief 聚合：`GetTask` + `TaskChallengeMeta` + `ListCheckpoints`（只回 id/title/verify_mode，不回 probe spec 原文）+ `ListTaskScopes` 摘要 + 附件名列表 + 固定指引文案（「flag 必须经 submit_flag 工具提交；目标只限 brief 与 list_scope 列出的地址」）。`get_attachment` 读 `StoredPath`，`io.LimitReader` 64MB，base64 返回。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./server/ -run 'TestAgentMCP' -v`。
- [ ] **Step 5: Commit** — `git add server/mcp_agent.go server/mcp_agent_test.go db/ && git commit -m "feat(agenthub): MCP 读侧工具（题卡/scope/附件白名单）"`

### Task 7: 裁决与动作工具（probe / submit_flag / progress / extend_env）

**Files:**
- Modify: `server/agenthub_dispatch.go`（从 `ahDispatchValidate` 抽出 `judgeFlagCandidate`）
- Modify: `server/mcp_agent.go`（四工具接线）
- Modify: `server/platform_commit.go`（`pgPlatformEnvExtend` 核心抽 `extendPlatformEnv(pc) (ctf2.Environment, error)` 供复用）
- Test: `server/mcp_agent_test.go`

**Interfaces:**
- Produces: `judgeFlagCandidate(sess db.AgentSession, cand string) *dispatchFlagResult`（matched → `SetAgentSessionFlagMatch` + audit，同现有语义；`ahDispatchValidate` 改为逐候选调它，行为不变）

- [ ] **Step 1: 写失败测试**

```go
func TestAgentMCPSubmitFlag(t *testing.T) {
	f := newAHTest(t)
	taskID := createSolveTaskWithFlag(t, f, "flag{mcp-test}") // 夹具：题卡+flag_match checkpoint（verify_mode auto）
	sessID := createTestSession(t, f, "cli"); f.setSessionTask(sessID, taskID)
	tok := f.srv.issueAgentToken(sessID)
	// 错 flag → rejected，会话仍 open
	callTool(t, f, tok, "submit_flag", `{"flag":"flag{wrong}"}`, func(text string, isErr bool) {
		if !strings.Contains(text, "rejected") { t.Fatalf("应 rejected: %s", text) }
	})
	// 正 flag → matched + 会话 done
	callTool(t, f, tok, "submit_flag", `{"flag":"flag{mcp-test}"}`, func(text string, isErr bool) {
		if !strings.Contains(text, "matched") { t.Fatalf("应 matched: %s", text) }
	})
	if st := f.sessionStatus(sessID); st != "done" { t.Fatalf("会话应 done, got %s", st) }
}
```

- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./server/ -run 'TestAgentMCPSubmitFlag|TestAgentMCPProgress' -v`，Expected: FAIL。
- [ ] **Step 3: 实现** — `submit_flag`：参数非空 ≤512 字符 → `judgeFlagCandidate` → matched 时 `SetAgentSessionStatus(done)`；rejected 回 `{"verdict":"rejected"}`（**不回显候选**）。`report_progress(phase,note)`：`InsertAgentTurn(sessID,"system",note,[]*ToolEvent{{Name:"progress",Input:phase}},0)`。`probe`：先读 [server/run_probe.go](../../server/run_probe.go) 与 `runProbe` 的 scope 注入段（Grep `AllowedTarget` server/），把 MCP 侧探针走同一注入路径：`spec.scope` 用该 task 的 `task_scope` 覆写，结果只回 pass/observed 摘要。`extend_env`：`extendPlatformEnv` → 回新 expires。**MCP 工具错误文本不带 URL/令牌/候选明文**。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./server/ -run 'TestAgentMCP|TestApproveMatrix|TestPlatform' -v`（提交分流回归不破）。
- [ ] **Step 5: Commit** — `git add server/agenthub_dispatch.go server/mcp_agent.go server/platform_commit.go server/mcp_agent_test.go && git commit -m "feat(agenthub): MCP 裁决与动作工具（submit_flag 唯一通道/探针复用 scope 注入）"`

---

## P3 CLI 驱动链

### Task 8: spawn supervisor

**Files:**
- Create: `server/agenthub_spawn.go`
- Test: `server/agenthub_spawn_test.go`

**Interfaces:**
- Produces:
  - `type SpawnConfig struct { Argv []string; Stdin string; Workdir string; Env []string; Timeout time.Duration; OnExit func(error) }`
  - `type cliSupervisor struct{...}`；`(s *Server) cliSup() *cliSupervisor`（懒初始化，`Server` struct 加字段）
  - `(*cliSupervisor) Start(sessID int64, cfg SpawnConfig) (stdout io.Reader, err error)`（重复 sessID → 409 型错误）
  - `(*cliSupervisor) Cancel(sessID int64) bool`（Windows：`taskkill /T /F /PID`；其他：`Process.Kill`）
  - `(*cliSupervisor) Finish(sessID int64)`
  - `writeAgentMCPConfig(dataDir string, sessID int64, token string) (path string, cleanup func(), err error)`（`data/agent-mcp/sess-<id>.json`，内容 `{"mcpServers":{"ctftutor":{"type":"http","url":"http://127.0.0.1:9787/mcp","headers":{"Authorization":"Bearer <token>"}}}}`）

- [ ] **Step 1: 写失败测试**

```go
func TestCliSupervisorEchoAndCancel(t *testing.T) {
	sup := newCliSupervisor()
	echo := []string{"cmd", "/c", "echo hi"}
	if runtime.GOOS != "windows" { echo = []string{"sh", "-c", "echo hi"} }
	out, err := sup.Start(1, SpawnConfig{Argv: echo, Stdin: "", Timeout: 10 * time.Second})
	if err != nil { t.Fatal(err) }
	b, _ := io.ReadAll(out)
	if !strings.Contains(string(b), "hi") { t.Fatalf("输出不符: %q", b) }
	// 长进程 cancel
	sleep := []string{"cmd", "/c", "ping -n 30 127.0.0.1 > NUL"}
	if runtime.GOOS != "windows" { sleep = []string{"sh", "-c", "sleep 30"} }
	if _, err := sup.Start(2, SpawnConfig{Argv: sleep, Timeout: time.Minute, OnExit: func(e error) { close(done) }}); err != nil { t.Fatal(err) }
	if !sup.Cancel(2) { t.Fatal("cancel 应生效") }
	select { case <-done: case <-time.After(5 * time.Second): t.Fatal("进程未退出") }
}
```

- [ ] **Step 2: 跑测试确认失败** — Run: `go test ./server/ -run TestCliSupervisor -v`，Expected: 编译失败。
- [ ] **Step 3: 实现** — 进程表 `map[int64]*cliProc`；`exec.Command` 直构、`cmd.Env = append(os.Environ(), cfg.Env...)`、stdin pipe 写入后关闭；超时 watchdog goroutine 到点 Cancel；`OnExit` 在 `cmd.Wait()` 返回后调用。mcp-config 文件写入后 `os.Chmod(0o600)`（Windows 忽略报错）。
- [ ] **Step 4: 跑测试确认通过** — Run: `go test ./server/ -run TestCliSupervisor -v`。
- [ ] **Step 5: Commit** — `git add server/agenthub_spawn.go server/agenthub_spawn_test.go && git commit -m "feat(agenthub): CLI spawn supervisor（进程表/取消/超时/Windows 进程树终止）"`

### Task 9: claude stream-json 解析器

**Files:**
- Create: `agenthub/cli/claude_stream.go`
- Test: `agenthub/cli/claude_stream_test.go`

**Interfaces:**
- Produces:
  - `type ClaudeEvent struct { Type string; Text string; ToolName string; ToolInput string; Result string; IsError bool }`
  - `ParseClaudeLine(line []byte) (ClaudeEvent, bool, error)`（bool=是否值得聚合；未识别行 false+nil 不报错）
  - `type TurnAccumulator struct{...}`；`Feed(ev ClaudeEvent)`；`Flush() []TurnRecord`
  - `type TurnRecord struct { Role string; Content string; ToolEvents []agenthub.ToolEvent }`

- [ ] **Step 1: 写失败测试**（样例行声明「以公开文档格式起步，Task 15 真机校准后回写」）

```go
const sampleLines = `{"type":"system","subtype":"init","session_id":"s1"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"flag is "}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"near"}}}
{"type":"result","subtype":"success","result":"final answer"}`

func TestClaudeStreamAggregates(t *testing.T) {
	acc := &TurnAccumulator{}
	for _, l := range strings.Split(sampleLines, "\n") {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil { t.Fatal(err) }
		if ok { acc.Feed(ev) }
	}
	recs := acc.Flush()
	if len(recs) == 0 || recs[0].Role != "assistant" || recs[0].Content != "flag is near" {
		t.Fatalf("聚合不符: %+v", recs)
	}
}
```

- [ ] **Step 2: 确认失败** — `go test ./agenthub/cli/ -run TestClaude -v` → 编译失败。
- [ ] **Step 3: 实现** — `ParseClaudeLine` 解 `type` 字段分支：`system`（取 session_id 忽略）、`stream_event`（嵌套 `event.type`：`content_block_delta`→text_delta 拼 Text；`content_block_start`→tool_use 取 name/input）、`result`（Result/IsError）。`TurnAccumulator` 文本累计 + tool 事件挂当前轮。
- [ ] **Step 4: 确认通过** — `go test ./agenthub/cli/ -v`。
- [ ] **Step 5: Commit** — `git add agenthub/cli/claude_stream.go agenthub/cli/claude_stream_test.go && git commit -m "feat(agenthub): claude stream-json 事件解析与轮次聚合"`

### Task 10: dispatch CLI 分流与取消/孤儿处置

**Files:**
- Modify: `server/agenthub_dispatch.go`（`ahDispatch` 开头分流 + `ahDispatchCLI` + `buildCLIDispatchPrompt`）
- Modify: `server/agenthub_sessions.go`（`ahCancelSession` 杀进程 + 撤令牌）
- Modify: `db/agenthub.go`（`MarkCLISessionsInterrupted() error`：`UPDATE agent_sessions SET status='interrupted' WHERE kind='cli' AND status IN ('open','awaiting_reply')`）
- Test: `server/agenthub_dispatch_test.go`

**Interfaces:**
- Consumes: Task 5 令牌、Task 6/7 工具、Task 8 supervisor、Task 9 parser、`applyPlatformConnection`（platform_commit.go）
- Produces: `ahDispatchCLI` 全流程；会话 `kind='cli'`

- [ ] **Step 1: 写失败测试**（用 `custom-cli` 假命令走全链路，不依赖真 claude）

```go
func TestAHDispatchCLIFullFlow(t *testing.T) {
	f := newAHTest(t)
	// 注册 custom-cli 连接：命令输出两行合法 stream-json 后退出
	echoJSON := `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"done"}}}`+"\n"+`{"type":"result","subtype":"success","result":"done"}`
	connID := createCLIConnection(t, f, "cmd /c echo "+strings.ReplaceAll(echoJSON, "\n", " & echo ")) // Windows；非 windows 用 sh -c 两行 echo
	taskID := createSolveTaskWithFlag(t, f, "flag{cli-test}")
	// dispatch → 200 {session_id, status:running}；轮询会话到 done；turns 里有 assistant 文本 done
	// cancel 用例：命令 ping/sleep 长跑 → dispatch → POST cancel → 会话 cancelled 且进程退出（OnExit 收到）
}
```

（Windows `echo` 拼两行的具体写法执行时校准；核心断言：会话建立、turns 落库、终态正确、cancel 生效。）

- [ ] **Step 2: 确认失败** — `go test ./server/ -run TestAHDispatchCLI -v` → FAIL（当前 dispatch 走 ahTurn）。
- [ ] **Step 3: 实现** — `ahDispatch` 在 `conn.Status` 检查后插分流；`ahDispatchCLI`：限流 → 平台题 ensure 环境（`PlatformChallengeByTask` 命中且 `EnvironmentStatus != "running"` → `EnvStart` + `applyPlatformConnection`，失败 409）→ `CreateAgentSession(connID, taskID, "cli", title, "", v.ID)` → `issueAgentToken` → `writeAgentMCPConfig` → `ParseCommand`/`BuildClaudeArgs`（claude-cli）或直接 argv（custom-cli，**不注入 mcp-config**——假命令用）→ `conn.EnvJSON` 解析为 `[]string{"K=V"}` 注入 `SpawnConfig.Env` → `cliSup().Start` → goroutine：`bufio.Scanner` 逐行 → parser → Flush 时 `InsertAgentTurn`；`OnExit`：`SetAgentSessionStatus(done|error)` + `revokeAgentToken` + cleanup 文件 + `Finish`。**prompt（`buildCLIDispatchPrompt`）**：题卡摘要 + MCP 工具指引 + 「flag 必须经 submit_flag 提交；出站目标只限 brief/list_scope 列出的地址」；不给 expected flag。`ahCancelSession`：`kind='cli'` → `cliSup().Cancel` + `revokeAgentToken`。服务启动序列（Grep `func (s \*Server)` 的启动/`Run` 入口，找 Manager 就绪后的位置）调用 `MarkCLISessionsInterrupted()`。
- [ ] **Step 4: 确认通过** — `go test ./server/ -run 'TestAHDispatch|TestAgentMCP|TestCliSupervisor' -v`（API 型 dispatch 既有用例不破）。
- [ ] **Step 5: Commit** — `git add server/agenthub_dispatch.go server/agenthub_sessions.go db/agenthub.go server/agenthub_dispatch_test.go && git commit -m "feat(agenthub): CLI 智能体派发全链路（环境前置/令牌/spawn/流式 turns/取消/孤儿处置）"`

---

## P4 拉题主流程化

### Task 11: LLM 找题后端

**Files:**
- Create: `server/platform_suggest_challenge.go`
- Test: `server/platform_suggest_challenge_test.go`

**Interfaces:**
- Consumes: 平台题库拉取（`server/platform_api.go` 的 PullPreview 内部逻辑；`s.globalProvider()` 同 [agenthub_suggest.go](../../server/agenthub_suggest.go) 路径）
- Produces:
  - `FilterSuggestCandidates(llmOut []SuggestPick, realKeys map[string]bool) []SuggestPick`（纯函数：白名单过滤）
  - `POST /api/platform/challenges/suggest`：`{account_id, ground_id?, text}` → `{items:[{remote_key,title,category,reason}]}`

- [ ] **Step 1: 写失败测试**

```go
func TestFilterSuggestCandidates(t *testing.T) {
	real := map[string]bool{"ctfd:acct1:c:101": true, "ctfd:acct1:c:102": true}
	got := FilterSuggestCandidates([]SuggestPick{
		{RemoteKey: "ctfd:acct1:c:101", Reason: "匹配 web 简单题"},
		{RemoteKey: "幻觉键:999"},                 // 必须被滤掉
	}, real)
	if len(got) != 1 || got[0].RemoteKey != "ctfd:acct1:c:101" {
		t.Fatalf("白名单过滤不符: %+v", got)
	}
	if FilterSuggestCandidates(nil, real) != nil { t.Fatal("空结果必须原样合法返回") }
}

func TestSuggestChallengeEndpoint(t *testing.T) {
	// 夹具：平台账号 + 预览账本两行 + fake LLM（httptest 指向 llm_profile，参考 chat_llm_resolve_test 模式）
	// 断言：LLM 返回幻觉键时响应只剩白名单项；LLM 输出 [] 时 items 为空且 200
}
```

- [ ] **Step 2: 确认失败** — `go test ./server/ -run 'TestFilterSuggest|TestSuggestChallenge' -v` → 编译失败。
- [ ] **Step 3: 实现** — 端点流程：`pullEnabled`/平台开关校验（照 `pgPlatformPullCommit` 前置）→ 拉取该账号题库（Grep `platform_api.go` 的预览拉取函数并复用；ground 必填性按适配器能力，同导入弹窗逻辑）→ 压缩 `{remote_key,title,category,score}` 清单（>500 截断并在响应 `truncated:true` 提示）→ `globalProvider` 调用（system prompt：只在给定清单内选 ≤5 项，JSON 数组 `[{remote_key,reason}]`，没有合适就 `[]`）→ 解析后 `FilterSuggestCandidates` → 回带 title/category。text ≤2000 字。**LLM 失败 503、平台拉取失败 502，不吞错**。
- [ ] **Step 4: 确认通过** — `go test ./server/ -run 'TestFilterSuggest|TestSuggestChallenge|TestPull' -v`。
- [ ] **Step 5: Commit** — `git add server/platform_suggest_challenge.go server/platform_suggest_challenge_test.go && git commit -m "feat(platform): LLM 一句话找题端点（真实清单+白名单防幻觉）"`

### Task 12: 拆分按钮与拉题弹窗四步重构

**Files:**
- Modify: `web/src/app/(main)/ctf/challenges/page.tsx`（按钮区：Grep `新建题目`/`从 CTF2 拉题` 的按钮组；改为 split button）
- Create: `web/src/app/(main)/ctf/challenges/import-agent-dialog.tsx`（从 `import-platform-dialog.tsx` 重构迁移）
- Delete: `web/src/app/(main)/ctf/challenges/import-platform-dialog.tsx`

**Interfaces:**
- Consumes: `/api/platform/accounts`、集合/题库路由（现有）、`/api/platform/commit`（现有）、`/api/agenthub/dispatch`、`DispatchPicker` 组件（`web/src/components/ctf/agent-hub/dispatch-picker.tsx`）
- Produces: `ImportAgentDialog` 组件（props 与旧 dialog 对齐：`open/onOpenChange/onImported`）；split button 菜单项「从 CTF 平台拉题」

- [ ] **Step 1: 实现拆分按钮** — 「新建题目」主按钮保留原点击行为（打开 `new-challenge-dialog`）；旁侧 chevron 按钮 `onMouseEnter` + `onClick` 打开 `DropdownMenu`，唯一菜单项「从 CTF 平台拉题」→ 打开 `ImportAgentDialog`；删除旧「从 CTF2 拉题」按钮与旧 dialog 文件（对齐预览/override 的组件代码整体迁入新文件，逻辑不改）。
- [ ] **Step 2: 弹窗四步** — ① 账号下拉（启用的平台账号，含平台徽标）+ 练习场/集合选择（沿用旧 dialog 的 ground 步逻辑；无集合能力的适配器跳过）；② 选题 tabs：「人工选定」（分页列表 + 搜索 + 分类筛选 + 勾选，逻辑从旧 dialog 迁移）/「让 AI 帮我找」（本 Task 先留占位 tab 禁用态，Task 13 接线）；③ 对齐预览（pending/override，原样迁移）；④ 指派：复用 `DispatchPicker`（补「不指派（默认，稍后手动）」项，选中智能体时 commit 成功后自动 `POST /api/agenthub/dispatch`，CLI/API 徽标标注、API 型标「会话式解题」）。
- [ ] **Step 3: 验证** — `npx tsc --noEmit` + `npx biome check` 改动文件 0 错误；headless Edge 实点（`ui_verify_import.mjs`）：题库页 → 悬停 chevron → 菜单出现 → 打开弹窗 → 选真实 dev 库账号 → 人工列表出题 → 走到对齐预览 → 指派步显示智能体列表。
- [ ] **Step 4: Commit** — `git add web/src/app/(main)/ctf/challenges .superpowers/sdd/ui_verify_import.mjs && git commit -m "feat(web): 拉题主流程化（拆分按钮+四步弹窗+指派复用 DispatchPicker）"`

### Task 13: LLM 找题前端接线

**Files:**
- Modify: `web/src/app/(main)/ctf/challenges/import-agent-dialog.tsx`

**Interfaces:**
- Consumes: Task 11 端点

- [ ] **Step 1: 实现「让 AI 帮我找」tab** — textarea（一句话，≤2000 字）+ 提交按钮 → `POST /api/platform/challenges/suggest` → 候选卡列表（title/category/reason + 单选高亮）→ 「确认选中」把题写入选题步勾选态；空结果渲染「没找到匹配的题，换个说法或用人工选定」；`truncated` 时提示缩小范围。**候选只来自后端白名单后的 items，前端不做任何本地编造**。
- [ ] **Step 2: 验证** — tsc/biome 0 错误；headless Edge：dev 库真实账号 → 输入「来一道 web 题」→ 出候选卡（dev 库 LLM 未配置时断言 503 文案路径也可接受）→ 选中 → 进入预览步。
- [ ] **Step 3: Commit** — `git add web/src/app/(main)/ctf/challenges/import-agent-dialog.tsx .superpowers/sdd/ && git commit -m "feat(web): LLM 一句话找题接入拉题弹窗（候选白名单高亮确认）"`

---

## P5 收口

### Task 14: 会话视图增强与指派标注

**Files:**
- Modify: `web/src/components/ctf/agent-hub/session-view.tsx`（tool_events 徽标 + progress 折叠 + 取消按钮）
- Modify: `web/src/app/(main)/ctf/challenges/detail/agent-hub-dispatch-card.tsx`（会话入口 + 取消）
- Modify: `web/src/components/ctf/agent-hub/dispatch-picker.tsx`（CLI/API 徽标 + API 型「会话式解题」标注 + 「不指派」默认项若 Task 12 未覆盖）

- [ ] **Step 1: 实现** — turns 里 `role=system` 且 tool_events 含 `progress` 的行折叠为阶段条（phase 徽标）；MCP 工具事件渲染 `name + input 摘要`徽标；running 会话显示「取消」按钮（`POST /api/agenthub/sessions/{id}/cancel`）；详情页 dispatch 卡列出该任务的 cli 会话并链接抽屉 SessionView。
- [ ] **Step 2: 验证** — tsc/biome 0 错误；headless Edge：dispatch 一个假命令 CLI 会话（Task 10 测试同款）→ 会话视图看到阶段条与取消按钮 → 点取消 → 状态变 cancelled。
- [ ] **Step 3: Commit** — `git add web/src/components/ctf/agent-hub web/src/app/(main)/ctf/challenges/detail .superpowers/sdd/ && git commit -m "feat(web): 智能体会话视图增强（进度阶段/工具徽标/取消）与指派标注"`

### Task 15: 真机 e2e 与文档收尾

**Files:**
- Modify: `docs/plans/2026-11-16-agent-orchestration.md`（R1/R2 状态回写 + §7 执行确认）
- Modify: `docs/architecture.md`（能力→落点对照表补 agenthub cli / mcp_agent / spawn / suggest_challenge 行）
- Modify: `.context/PROJECT_STATE.md`、`CHANGELOG.md`、`tasks/2026-11-16-agent-orchestration/card.md`（建卡 status: done）、`feedback/2026-11-16-agent-orchestration.{md,html}`（问卷）

- [ ] **Step 1: 真机 e2e（claude）** — dev 环境 + 真实平台账号（dev 库 NSSCTF id=5 或本机 CTFd）：
  1. 管理页注册 `claude-cli` 连接 → 「测试」探活通过（校准 `RunSelfTest` 与 stream-json 实际格式，**偏差回写 `claude_stream.go` 样例与测试**）；
  2. 拉题弹窗 → LLM 找题或人工选定 → 指派 claude-cli → commit + dispatch；
  3. 观察：`data/agent-mcp/` 临时文件存在且 0600；claude 进程经 `/mcp` 调 `get_task_brief`/`list_scope`（server 日志只有工具名与 session id，**无令牌**）；解题后 `submit_flag` 裁决 matched → 会话 done、任务完成；
  4. 取消路径：再派一道 → 会话视图点取消 → claude 进程树退出、令牌失效（`POST /mcp` 404）。
  全程截图/日志摘录（脱敏）存 `.superpowers/sdd/e2e-agent-orchestration.md`。**若 claude `--mcp-config` 参数形态与预期不符，现场校准 `BuildClaudeArgs` 并回写设计稿 R2。**
- [ ] **Step 2: 回归与门禁** — 按 [architecture 逐包 JSON 验证步骤](../architecture.md#验证命令)，私下配置独立 test/e2e 库，禁连开发库；对 db、server 及 `go list ./agenthub/...` 枚举出的包串行逐包 `go test -json -count=1 <单个包>`，保留每包退出码与测试级 PASS/FAIL/SKIP，禁止通过 `tail` 管道截断掩盖失败。从仓库根执行 `npm --prefix web run check`（仅 biome）及 `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`（缺依赖记 blocked，不自动安装）；`lint_docs` 0 新增错误。门状态分 passed/failed/skipped/not_run/blocked；全 SKIP、PASS=0 或必需门缺证据仍未完成；已知失败保留 commit/平台/复现条件，替代验证须说明理由。令牌落盘人工审阅只报告位置，不输出值，也不以单个正则冒充完整泄漏检查。
- [ ] **Step 3: 文档收尾** — 按 Files 清单更新（能力落点、状态、changelog、任务卡 done、问卷生成）；设计稿 R1 补 pi 实测结论（可选：`pi` headless 一次干跑，记录参数形态）。
- [ ] **Step 4: Commit** — 逐个 stage 本计划涉及文件后提交：

```bash
git add docs/plans/2026-11-16-agent-orchestration.md docs/architecture.md .context/PROJECT_STATE.md CHANGELOG.md tasks/2026-11-16-agent-orchestration/ feedback/2026-11-16-agent-orchestration.md feedback/2026-11-16-agent-orchestration.html .superpowers/sdd/e2e-agent-orchestration.md server/ agenthub/cli/ db/
git commit -m "docs: 智能体编排 e2e 收尾与文档同步"
```

（**禁 `git add -A`**；`server/ agenthub/ db/` 目录内只含本计划改动，stage 前用 `git status` 核对。）

---

## 执行说明

- 任务间硬依赖：1→2→3→4（P1 链）、5→6→7（P2 链）、8/9 可并行、10 依赖 5-9、11 独立、12 依赖 11 存在（tab 禁用态可先行）、13 依赖 11+12、14 依赖 10、15 收尾。
- 每 Task 完成即 commit；P1/P2/P3/P4 阶段末跑一次全量回归（逐包 + 独立库）。
- **v1 范围裁剪**：`mcp_token_enc` 仅建列（Task 1），管理页手动调试令牌 UI 不做——会话级令牌已覆盖全部链路；`env_json` 只做注入不做管理页编辑器（需注入时直接改库或后续补 UI）。
- 真机环节（Task 4 的探活、Task 15）涉及 dev 库与本机 claude 进程：只在 `127.0.0.1` dev 环境执行；claude 进程是用户显式指派的本机信任进程（设计稿 §9 已知情确认）。
