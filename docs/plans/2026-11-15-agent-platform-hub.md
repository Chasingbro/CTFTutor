# 设计稿：线上 Agent 平台接入枢纽（AgentPlatformHub）

- 日期：2026-11-15
- 状态：待拍板（对应任务卡 [tasks/2026-11-15-agent-platform-hub/card.md](../../tasks/2026-11-15-agent-platform-hub/card.md)）
- 上游依据：CTF-Tutor-计划书；与 [CTF2 双向接入](2026-11-14-ctf2-agent-integration.md)（D2）构成**对偶能力**

---

## 1. 定位与术语

CTFTutor 已有两种执行/对接形态，本设计补上第三种：

| 形态 | 方向 | 既有落点 |
|---|---|---|
| 内置 worker | 本地 LLM 循环解题 | `agent/worker.go` + `llm_profiles` |
| CTF2 出站 | 外部出题、本地解 | `platform/`（D2） |
| **AgentPlatformHub（本设计）** | **本地出题、外部线上 agent 解** | 新增 `agenthub/` + `server/agenthub_api.go` |

**术语**：

- **连接（Connection）**= 一张卡片 = 一个已配置的外部 agent 平台端点（adapter 类型 + base_url + model + 加密凭据）。
- **会话（Session）**= 与某个连接的一次对话上下文；两类：自由会话（不绑题）与**解题会话**（绑定 `tasks.id`）。
- **派题（Dispatch）**= 把题库中的题组装成 prompt 发给连接的会话，回收轨迹与 flag 候选。
- **回合（Turn）**= 会话内一条消息/事件镜像（user / assistant / tool / error）。

**裁决哲学不变**：外部 agent 只是「执行后端」，flag 正确性唯一由本地 `flag_match` 探针判定（哈希比对），LLM/外部平台一概不自证。

## 2. 架构总览

```
抽屉 UI (Sheet) ── HTTP/SSE ── server/agenthub_api.go
                                   │
                    ┌──────────────┼────────────────┐
                    ▼              ▼                ▼
             agenthub.Adapter   Dispatcher      suggest.go
             (openai-chat /     (题→prompt→     (LLM 生成接入草稿)
              anthropic /        会话→轮询→
              http-template)     flag 提取→探针)
                    │              │
                    ▼              ▼
          platform/gateway.Do  probe/flag_match
          (熔断 + runs 流水)    (本地哈希裁决)
                    │
                    ▼
          platform/credential.Box
          (AES-256-GCM, master.key)
```

**复用三件套**（全部直接复用，不复制代码）：

1. `platform/credential`：`Box.Encrypt/Decrypt`（[platform/credential/credential.go](../../platform/credential/credential.go)）——连接凭据与 CTF2 账号共用同一 master.key 与派生密钥。
2. `platform/gateway`：`Gateway.Do(ctx, accountID, op, fn)`（[platform/gateway/gateway.go](../../platform/gateway/gateway.go)）——adapter 的每次出站调用过熔断并落流水。
3. `platform_accounts` 的账号管理 API 模式（CRUD + 探活 + `json:"-"` 脱敏 + owner-only，[server/platform_api.go](../../server/platform_api.go)）。

## 3. Adapter 标准

### 3.1 接口

新包 `agenthub/`（与 `platform/` 平级）：

```go
// agenthub/adapter.go
type Adapter interface {
    Kind() string // "openai-chat" | "anthropic" | "http-template"
    Test(ctx context.Context, c *Connection) error
    SendTurn(ctx context.Context, c *Connection, s *Session, msgs []TurnInput) (*TurnOutput, error)
}

type Connection struct { // DB 行的内存态，凭据解密后仅在进程内传递
    ID int64; Label, AdapterKind, BaseURL, Model string
    CredentialPlain string // 仅 adapter 执行期存在，不落日志
    IsLocalEndpoint bool
    Template *HTTPTemplate // 仅 http-template
}

type TurnOutput struct {
    Reply string            // assistant 文本
    ToolEvents []ToolEvent  // 工具调用镜像（若有）
    Done bool
    RawStatus int
}
```

设计取舍：

- **回合制而非流式**：第一版用 `SendTurn`（发消息→等待完成→收完整回复），轮询节奏由服务端控制。流式/SSE 透传留 P4（对 openai-chat 是 `stream:true` 的增量，对通用 HTTP 模板多数平台没有流式）。
- **会话状态自管**：openai-chat 无服务端会话，adapter 把历史 messages 在服务端拼装（从 `agent_session_turns` 重建）；anthropic 同理；http-template 按 `session_expr` 决定是否无状态。
- **不做 A2A/ACP**：留作未来 adapter（见 §3.3），第一版协议面收敛在 HTTP 请求/响应模板。

### 3.2 首批三个 adapter

| Kind | 协议 | 会话语义 | 凭据 |
|---|---|---|---|
| `openai-chat` | `POST {base}/chat/completions`（messages 数组） | 服务端重建历史 | `Authorization: Bearer <key>` |
| `anthropic` | `POST {base}/v1/messages` | 服务端重建历史 | `x-api-key` + `anthropic-version` |
| `http-template` | 任意 method+URL+body 模板 | 由模板声明 | 模板变量注入 |

`http-template` 规则适配（JSON 存于连接行）：

```json
{
  "method": "POST",
  "url": "{{base_url}}/v1/agent/run",
  "headers": {"Authorization": "Bearer {{credential}}"},
  "body": "{\"prompt\": {{message | json}}, \"sessionId\": {{session_key | json}}}",
  "reply_extract": {"text": "$.output.text", "done": "$.status == 'completed'"},
  "poll": {"url": "{{base_url}}/v1/agent/run/{{id}}", "interval_ms": 3000, "id_extract": "$.id"}
}
```

提取用 `gjson` 风格 JSONPath（引入一个纯 Go 依赖，或先用极简 `$.a.b` 求值器）；模板变量白名单：`base_url`、`credential`、`message`、`session_key`、`model`，**禁止任意环境变量注入**。

### 3.3 未来 adapter（不在本期）

- `a2a`：Agent Card 发现（`/.well-known/agent-card.json`）+ tasks/send，天然契合「派题」语义。
- `acp`：本地 stdio CLI agent（Claude Code / ZCode 等），需要进程管理，与线上 HTTP 网关分离。
- `openai-responses`：threads/runs 服务端会话，若用户点名需要再补。

## 4. 数据模型（4 张新表，全部 `IF NOT EXISTS`）

不改任何现有表（不动 `platform_accounts` 的 `CHECK (platform IN ('ctf2'))`，走独立表避免语义污染）。

```sql
-- 1) 连接（卡片）
CREATE TABLE IF NOT EXISTS agent_connections (
    id               BIGSERIAL PRIMARY KEY,
    label            TEXT NOT NULL,
    adapter_kind     TEXT NOT NULL CHECK (adapter_kind IN ('openai-chat','anthropic','http-template')),
    base_url         TEXT NOT NULL,
    model            TEXT NOT NULL DEFAULT '',
    credential_enc   TEXT,          -- Box.Encrypt 输出；与 credential_ref 二选一
    credential_ref   TEXT,          -- env:NAME / file:/abs，同 CTF2 语义
    credential_hint  TEXT,          -- 尾 4 位，脱敏展示
    is_local_endpoint BOOLEAN NOT NULL DEFAULT false,
    template         JSONB,         -- 仅 http-template
    status           TEXT NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code  TEXT,
    last_checked_at  TIMESTAMPTZ,
    created_by       BIGINT NOT NULL REFERENCES users(id),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (label)
);

-- 2) 会话
CREATE TABLE IF NOT EXISTS agent_sessions (
    id               BIGSERIAL PRIMARY KEY,
    connection_id    BIGINT NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
    task_id          BIGINT REFERENCES tasks(id) ON DELETE SET NULL,  -- 解题会话绑定题；自由会话为 NULL
    kind             TEXT NOT NULL DEFAULT 'chat' CHECK (kind IN ('chat','dispatch')),
    title            TEXT NOT NULL DEFAULT '',
    external_key     TEXT,          -- 外部平台会话 id（若有）
    status           TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','awaiting_reply','done','failed','canceled')),
    flag_candidate   TEXT,          -- 最后一轮提取的 flag 候选（待探针裁决）
    flag_probe_id    BIGINT,        -- 裁决所用 probe_results.id
    created_by       BIGINT NOT NULL REFERENCES users(id),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 3) 回合镜像
CREATE TABLE IF NOT EXISTS agent_session_turns (
    id           BIGSERIAL PRIMARY KEY,
    session_id   BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    role         TEXT NOT NULL CHECK (role IN ('user','assistant','tool','error','system')),
    content      TEXT NOT NULL DEFAULT '',
    tool_events  JSONB,
    elapsed_ms   INTEGER,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 4) 出站调用流水（gateway Recorder 落点，与 platform_runs 同构但独立）
CREATE TABLE IF NOT EXISTS agent_connection_runs (
    id            BIGSERIAL PRIMARY KEY,
    connection_id BIGINT NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
    operation     TEXT NOT NULL,      -- test | send_turn | poll
    http_status   INTEGER,
    error_code    TEXT,
    retryable     BOOLEAN NOT NULL DEFAULT false,
    elapsed_ms    INTEGER,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

派题不复用 `platform_submissions` 状态机：那是「向 CTF2 平台提交 flag」的审批流；派题的 flag 裁决走既有探针 + checkpoint 通道，只需在 `agent_sessions` 上记录候选与探针结果。

## 5. API 面（`server/agenthub_api.go`，全部 owner-only）

```
# 连接（卡片）
GET    /api/agenthub/connections                     列表（脱敏：label/kind/model/hint/status）
POST   /api/agenthub/connections                     创建（credential 走 Box 加密）
PUT    /api/agenthub/connections/{id}                更新（凭据只写不读）
POST   /api/agenthub/connections/{id}/test           探活（adapter.Test，回写 status）
POST   /api/agenthub/connections/{id}/disable        停用

# 会话
GET    /api/agenthub/connections/{id}/sessions       会话列表
POST   /api/agenthub/sessions                        开会话 {connection_id, title?}
POST   /api/agenthub/sessions/{id}/messages          发一轮消息（chat 与 dispatch 共用）
GET    /api/agenthub/sessions/{id}/turns?since=      回合拉取（轮询）
POST   /api/agenthub/sessions/{id}/cancel            取消进行中的轮询

# 派题
POST   /api/agenthub/dispatch                        {connection_id, task_id} → 创建 dispatch 会话并发首条
GET    /api/tasks/{id}/agenthub                      任务视角的派题会话列表（详情页入口）

# LLM 辅助
POST   /api/agenthub/suggest                         {text} → 连接配置草稿 JSON（不落库）
```

SSE 复用 `sseUrl` 模式：`GET /api/agenthub/sessions/{id}/turns/stream`（P1 可先轮询，P4 补 SSE）。

## 6. 前端设计

### 6.1 全局抽屉（Q1 通过后）

- 入口：侧栏「CTF 教学」组新增 `agent-hub` 项（[sidebar-items.ts](../../web/src/navigation/sidebar/sidebar-items.ts)），点击打开右侧 `Sheet`（`side=right`，宽 `sm:max-w-2xl`，参考 [coverage-graph-tab.tsx](../../web/src/app/(main)/function/tasks/detail/_tabs/coverage-graph-tab.tsx) 的用法）。
- 抽屉内：**卡片网格**（`grid grid-cols-1 md:grid-cols-2`，每张 `Card`）+ 顶部「添加连接」按钮。
- 卡片内容：label / adapter 图标 / model / status Badge（复用 `STATUS_LABELS` 模式）/ 凭据 hint；操作：**开会话**、**指派解题**、测试、编辑、停用。
- 卡片点开 → 会话面板（会话列表 + 当前会话回合时间线 + 输入框），回合渲染复用 sessions-tab 的消息样式模式。

### 6.2 指派解题（自选题）

- 抽屉内「指派解题」→ 题库选择弹窗：**直接复刻** [import-platform-dialog.tsx](../../web/src/app/(main)/ctf/challenges/import-platform-dialog.tsx) 的分步模式，去掉「对齐」步，改为「选 solve 模式的题（单选）→ 确认派发」。
- 题目详情页概览 tab 增「派给 Agent 平台」按钮（仅 owner）：弹窗选连接 → `POST /api/agenthub/dispatch`。

### 6.3 LLM 一句话接入

- 添加连接弹窗顶部：「一句话描述」输入框 + 「让 AI 帮我填」按钮 → `POST /api/agenthub/suggest` → 草稿回填表单各字段（凭据字段除外，凭据永远手输或粘贴到密码框）→ 用户确认后保存。

## 7. LLM 辅助构建（suggest）

流程（`server/agenthub_suggest.go`）：

1. 取执行 LLM：`agents` 表 role=`assistant` 绑定的 `llm_profile_id` → 全局 default（复用 [server/task_llm.go](../../server/task_llm.go) 的选择逻辑，抽公共函数）；都不可用回 503，不硬编码降级。
2. Prompt：系统侧给「三个 adapter 的形状说明 + http-template 字段规范」（常量知识，不放用户输入）；用户侧只放一句话描述。
3. 输出强制 JSON（`adapter_kind` / `base_url` / `model` / `credential_field_name` / `template?` / `notes`），服务端校验：URL 可解析、kind 合法、模板变量在白名单内。
4. **草稿仅回传前端，不落库不写日志**；用户确认后走正常创建流程。

边界：suggest 的输入文本不落库；若用户把 key 粘进描述，输出里的 key 不自动入库——草稿回填时凭据框留空（Q6 附带确认）。

## 8. 安全边界（硬规则）

1. **凭据隔离**：`credential_enc` 解密只发生在 adapter 执行路径；`agent_connections` 的 Go 结构体 `CredentialEnc json:"-"`；worker 工具集不新增任何凭据访问工具；transcript 脱敏管道（D2 已有）覆盖 agenthub 回合。
2. **flag 裁决**：Dispatcher 从回复中提取 `FLAG[:：]\s*(\S+)`（可在连接级配置正则）；候选只送 `flag_match` 探针（哈希），通过才写 checkpoint 通过与 session.flag_probe_id；失败会话保持 open 可继续追问。
3. **suggest 是草稿**：必须人工点「保存」才建卡。
4. **出站全过网关**：熔断（连续 3 次 5xx 开路 60s）+ `agent_connection_runs` 流水；operation 枚举固定。
5. **权限**：全部路由 `requireAgentHub`（开关）+ `requireOwner`；trainee 不可见（Q2）。
6. **URL 校验**：base_url 必须解析出 scheme+host；`http` 明文或回环/私网 host 需 `is_local_endpoint=true` 显式标记（Q3）。
7. **开关**：`agent_platforms.enabled`（settings/env 同 `platform.enabled` 模式），默认关；关闭时路由整体 404。

## 9. 阶段与 Task

### P0 数据层 + adapter + 连接管理
- T1 `db/agenthub.go` + schema：4 张表 + CRUD（凭据加密往返、hint 生成）。
- T2 `agenthub/adapter.go` 接口 + `agenthub/openai_chat.go` + `agenthub/anthropic.go`（httptest mock server 单测）。
- T3 `server/agenthub_api.go` 连接 CRUD/探活/停用 + 开关 + owner-only + 脱敏。
- 验收：`go test ./agenthub/ ./db/ ./server/` 定向用例全绿；凭据泄漏扫描（API 响应无明文）。

### P1 会话 + 抽屉 UI
- T4 会话 API（开会话/发消息/拉回合/取消）+ openai-chat 历史重建。
- T5 抽屉 + 卡片网格 + 添加/编辑连接表单 + 会话面板（回合时间线 + 输入框）。
- 验收：连一个真实 OpenAI 兼容端点（如 DeepSeek）完成 3 轮对话；headless Edge 截图。

### P2 派题闭环
- T6 Dispatcher：题面→prompt 组装（题面/赛道/靶机地址/flag 格式/附件提示 + 「最后输出 FLAG: xxx」约定）→ 会话轮询 → flag 提取 → 探针裁决 → 写回。
- T7 抽屉内指派选择弹窗 + 题目详情「派给 Agent 平台」入口 + 任务详情派题会话视图。
- 验收：e2e（本地 mock agent server 返回正确 flag）走通 dispatch→turns→flag_match 通过→task checkpoint 推进；错误 flag 的负例。

### P3 规则适配 + LLM 辅助
- T8 `agenthub/http_template.go`（模板渲染 + JSONPath 提取 + 轮询）+ 模板校验。
- T9 suggest API + 前端「让 AI 帮我填」。
- 验收：用 http-template 接入 mock 通用 agent 服务跑通派题；suggest 草稿校验用例（坏 URL/坏 kind 拒绝）。

### P4 收尾
- T10 回合 SSE、审计（复用 platform_audit 模式）、限额（每连接并发会话上限）、coach 可见性（若 Q2 放开）、视觉验收。
- 验收：泄漏扫描、`go vet`、`tsc --noEmit`、biome 改动文件 0 错误。

## 10. 可行性结论与风险

**结论：可行，复用率约 60%（加密/网关/账号 API 模式/UI 组件/探针裁决全现成），净新增约 2500–3500 行。**

| 风险 | 等级 | 对策 |
|---|---|---|
| 外部平台协议多样性 | 高 | 三个 adapter 收敛协议面；http-template 兜底；LLM suggest 降门槛；A2A/ACP 留扩展位 |
| 长任务轮询占用 | 中 | 回合制 + 服务端控制轮询间隔；会话级 cancel；gateway 熔断防打爆 |
| 轨迹语义不齐（有的平台只回文本） | 中 | Turn 抽象宽容（tool_events 可空）；教学价值主要在「解题会话时间线」，文本足够 |
| SSRF / 凭据泄漏 | 中 | §8 硬规则 1/6；suggest 不落库；e2e 泄漏扫描进验收门 |
| 与内置 worker 的定位混淆 | 低 | 文档明示：连接是「执行后端」，评分/诊断仍走本平台轨迹（dispatch 会话作为 task 的补充轨迹源） |

## 11. 复用对照表

| 需求 | 复用 | 新增 |
|---|---|---|
| 凭据加密 | `platform/credential.Box` | 无 |
| 熔断+流水 | `platform/gateway`（Recorder 换新表） | `agent_connection_runs` |
| 账号 CRUD/探活/脱敏 | `server/platform_api.go` 模式 | `server/agenthub_api.go` |
| 抽屉 UI | `ui/sheet` | 卡片网格 + 会话面板 |
| 指派选题 | `import-platform-dialog` 分步模式 | 简化版选择弹窗 |
| flag 裁决 | `probe/flag_match` + checkpoint 通道 | Dispatcher 提取正则 |
| 实时轨迹 | `sseUrl` + EventSource 模式 | turns 轮询/SSE |
| LLM 选择 | `server/task_llm.go` 优先级 | suggest 端点 |

## 12. 配置

```jsonc
// config.json / settings
{
  "agent_platforms": {
    "enabled": false,          // 默认关；开启后路由生效
    "max_sessions_per_connection": 3,
    "poll_interval_ms": 3000,
    "flag_extract_pattern": "FLAG[:：]\\s*(\\S+)"   // 连接级可覆盖
  }
}
```
