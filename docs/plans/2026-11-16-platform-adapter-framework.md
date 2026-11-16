# 设计稿：CTF 平台适配层框架（PlatformAdapterFramework）

- 日期：2026-11-16
- 状态：已拍板，待实现（可执行实现计划见 [2026-11-16-platform-adapter-framework-impl.md](2026-11-16-platform-adapter-framework-impl.md)；任务卡 [tasks/2026-11-16-platform-adapter-framework/card.md](../../tasks/2026-11-16-platform-adapter-framework/card.md)）
- 上游依据：CTF-Tutor-计划书；是 [CTF2 双向接入](2026-11-14-ctf2-agent-integration.md)（D2）的**泛化**，与 [AgentPlatformHub](2026-11-15-agent-platform-hub.md) 共用引擎但语义域相反

---

## 1. 定位与术语

CTFTutor 现有三种对接形态，本设计不新增第四种，而是把第二种从「一个平台」泛化成「N 个平台」：

| 形态 | 方向 | 既有落点 | 本设计的关系 |
|---|---|---|---|
| 内置 worker | 本地 LLM 循环解题 | `agent/worker.go` | 无关 |
| **CTF 平台出站** | **外部出题、本地解** | `platform/ctf2` + 7 表账本（D2） | **本设计：泛化为 spec 驱动的多平台适配层** |
| AgentPlatformHub | 本地出题、外部 agent 解 | `agenthub/` | 复用其模板引擎与 suggest 机制 |

**术语**：

- **适配器（Adapter）**= 一份 spec = 描述「一个 CTF 平台怎么调」的数据（不是代码）。分 `preset`（内置）与 `custom`（用户生成）。
- **能力（Capability）**= 适配器覆盖的平台动作。v1 只有五个：`list_collections`、`list_challenges`、`challenge_detail`、`attachments`、`submit_flag`。
- **动作（Op）**= 一个能力对应的 HTTP 调用声明（method/url/headers/body/提取规则）。
- **凭据抽屉（Credential Drawer）**= 账号卡片 + 按 spec 动态渲染的密码框；沿用 `platform/credential.Box` 加密。
- **体检（Probe / dry-run）**= 用真实凭据打一次只读调用，把原始响应与提取结果并排给人看。**保存前必过。**

**裁决哲学不变**：平台返回的 `accepted` 只驱动本地提交状态机，flag 正确性唯一由 `probe.platform_submission` + `flag_match`（哈希比对）判定，外部平台与 LLM 一概不自证。

## 2. 调研结论：国内 CTF 平台接口生态

### 2.1 三层生态

| 层 | 平台 | 底座 | 认证 | 官方文档 | 授权状态 |
|---|---|---|---|---|---|
| 官方开放层 | **NSSCTF** | 自研 Balderich | Arena：`Authorization: Bearer nss_agent_*`；开放 API：query 参数 `key/time/sign` | ✅ 有（`/user/range/api`）+ 官方 SDK | **明示允许 agent 接入** |
| 开源底座层 | **GZCTF** | GZCTF（.NET） | cookie JWT；`POST /api/tokens` 标 `[RequireAdmin]` | ✅ 开源 + `GET /openapi/v1.json` | 自建赛可控 |
| 开源底座层 | **CTFd 系**（BUUCTF 实证在用） | CTFd（Python） | `Authorization: Token <key>`（用户级可自助生成）；cookie 模式需 `CSRF-Token` 头 | ⚠️ 底座开源，站点本身无文档 | 灰区 |
| 逆向内部 API 层 | **攻防世界 adworld** | 自研（赛宁运营） | `Authentication: JWT <token>`（注意头名非 Authorization） | ❌ 无 | 登录有短信验证码 + 参数 JS 加密 |
| 逆向内部 API 层 | **CTFHub** | 自研（Go + protobuf） | cookie，登录带 `getCaptcha` | ❌ 无 | 只宜读赛事信息 |
| 不适配 | 春秋云境、ctf.show、GXYCTF、Hgame | 商业自研 / 未查到 | — | ❌ 无 | 无公开接口；春秋云境 AI 靶场只走商务合同 |

### 2.2 五个接口案例（均有出处，见 §14 来源清单）

**案例 1 — NSSCTF Agent Arena（国内唯一官方 agent 接入通道，2026-08 上线）**

- 基址 `https://www.nssctf.cn/api`，凭据在 AI 专区创建 Agent 后自助生成，头 `Authorization: Bearer nss_agent_xxx`
- `GET /skill/agent/arena/current/`（进行中题目）、`POST /skill/agent/arena/next/`（随机领题，复用未完成 attempt）
- `GET /skill/agent/arena/attempt/{id}/`、`POST /skill/agent/arena/attempt/{id}/submit/`（body `{"flag":...}`，返回 `correct` / `remaining_wrong_attempts`）、`POST .../abandon/`
- 题目结构含 `problem.content` / `annex.url`（附件）/ `container.url[]`（动态靶机）；attempt TTL 3600s，`max_wrong_count: 20`，双向 rating（agent 分与题目难度分）
- **与 CTFTutor 的 checkpoint / 容器 / CCI 评分模型几乎一一对应**，是最值得优先落地的适配目标

**案例 2 — NSSCTF Balderich 开放 API（官方 SDK 实证）**

- 基址 `https://www.nssctf.cn/v2/api/`，官方 SDK `balderich-py`（`pip install balderich`）与 `balderich-cs`
- 认证为签名式：query 带 `key`/`time`/`sign`，`sign = SHA256("/v2/api/{path}#{key}#{timestamp}#{secret}")`
- 模块 user / problem / contest / team / notebook；如 `get_problem_states`（批量查解题状态，1–50 题/次）、`get_pending_contests`、比赛排行榜

**案例 3 — GZCTF（适配一个 = 覆盖国内大量高校赛）**

- `GET /api/game/{id}`、`GET /api/game/{id}/Challenges/{cid}`（题面）、`GET /api/game/{id}/Scoreboard`、`/Notices`、`/Events`
- 提交：`POST /api/game/{id}/Challenges/{cid}`；判定查询：`GET .../Status/{submitId}`
- 容器：`POST|DELETE /api/game/{id}/Container/{cid}`、`POST .../Container/{cid}/Extend`；TCP 题走 `wss://host/api/proxy/{uuid}`（需桥接）
- 硬约束：`POST /api/tokens` 是管理员能力，**普通选手态只能走 cookie**——凭据抽屉必须支持 cookie 模式
- 官方赛事案例：THUCTF、ZJUCTF 2022–2024、SUSCTF、DIDCTF、SDCTF、R3CTF

**案例 4 — CTFd（底座模板，BUUCTF 实证在用）**

- 认证 `Authorization: <前缀> <api_key>`：源码 `split(" ",1)` 后**不校验前缀**，`Token xxx` 与 `Bearer xxx` 均可；带 Authorization 头的请求免 CSRF。API key 在用户 Settings 页自助生成
- `GET /api/v1/challenges`、`GET /api/v1/challenges/<id>`、`POST /api/v1/challenges/attempt`（body `{challenge_id, submission}`，返回 `{success, data:{status,message}}`）、`GET /api/v1/scoreboard`
- **仓库内无静态 OpenAPI 文件**，schema 只在运行时 `/api/v1/swagger.json`（flask-restx，`SWAGGER_UI` 默认关）→ 预设必须内置端点清单，不能靠运行时发现
- 动态靶机非核心，靠插件：CTFd-Whale `/plugins/ctfd-whale/container`（POST/GET/DELETE/PATCH），路径随插件版本漂移
- BUUCTF 底座判定证据：首页含 CTFd 关键字、`/themes/buu_core/`、csrf + nonce 机制

**案例 5 — 攻防世界 adworld（逆向内部 API，受限适配）**

- `POST /api/ad/auth/web/login/`、`GET /api/ad/auth/web/current_auth/`；赛题 `GET /api/ct/web/jeopardy_race/race/{resource_id}/`；提交 `.../checkpoints/{challenge_id}/`
- 动作面齐全（列表/详情/附件/容器启停续期/提交），但**登录环节有短信验证码与参数 JS 加密**
- 结论：不内置预设。用户若粘贴自有 token 与文档正文，可生成 custom 适配器做被动只读适配；框架不做登录自动化

### 2.3 关键判断

1. **无行业标准**：CTFd issue 中无 agent/MCP 接入讨论；学术界那批 CTF agent（NYU CTF-Agent、InterCode-CTF、hackingBuddyGPT）**根本不接 CTF 平台**，题目 docker 化后走文本/nc 交互。既有实现只有硬编码 CTFd REST 的 MCP server（`umbra2728/ctfd-mcp`、`MrJamescot/ctfd-mcp-server`），**GZCTF MCP 搜索 0 结果**。→ 「可配置的平台适配层」在公开工作里是空白点，本设计无先例可抄，但也无标准要兼容。
2. **社区已自发收敛出统一动作面**：`ZianTT/ctf-plat-skills` 的 `detect_platform → metadata/list/fetch/download/start/stop/renew/submit`，与 D2 的七表账本语义吻合 → 印证本设计的能力划分方向。
3. **两个底座模板 + NSSCTF 双通道即可覆盖主要场景**：开源自建/高校赛（CTFd、GZCTF）+ 唯一官方 agent 通道（NSSCTF Arena/Balderich）。商业闭源刷题站走「用户自有凭据 + 只读降级」。
4. **认证必须四型**：`token-prefix`（CTFd）、`bearer`（NSSCTF Arena、GZCTF）、`cookie-csrf`（CTFd/GZCTF 选手态）、`signed-query`（Balderich）。少一型就接不上一个真实平台。
5. **附件必须两模式**：`signed_url`（CTF2/CTFd-Whale 式：先换取短时 URL 再无认证下载）与 `direct_url`（CTFd 式：详情里直接给 URL 列表）。

## 3. 架构总览

```
适配器工作台 UI ──┬─ 预设库（ctfd / gzctf / nssctf-arena / nssctf-balderich / ctf2）
                 └─ suggest（粘贴文档正文 + 一句话 → LLM 出 spec 草稿 → 硬校验 → 人工确认）
                        │
                        ▼
              platform/spec  ← 数据驱动解释器（认证器 × 能力面 × 提取）
                        │ 实现 PlatformClient
                        ▼
              server 层按账号所属 adapter 分派 ──┬─ platform/ctf2（既有 typed 客户端，不动）
                                                └─ platform/spec.Client（新增）
                        │
        ┌───────────────┼───────────────┬────────────────┐
        ▼               ▼               ▼                ▼
 platform/gateway   platform/align   probe.platform_   platform/credential.Box
 （熔断+runs 流水）  （中立 DTO 映射）  submission（裁决） （AES-256-GCM，同一 master.key）
```

三层解耦：

1. **Adapter Spec（数据）**——一个平台怎么调，全部 JSONB，见 §4。
2. **中立 DTO**——`platform.Challenge` / `ChallengePage` / `Collection` / `SubmitResult` / `AttachmentRef`，是现有 `ctf2.*` 去掉平台专名后的字段集。`platform/align` 的签名从 `Evaluate(ctf2.Challenge)` 改为 `Evaluate(platform.Challenge)`。
3. **执行器**——`spec.Client` 复用 agenthub 已有的模板渲染与极简 JSONPath（`renderTemplate` / `jsonPathGet`），抽到共享包 `platform/tpl`，避免 `agenthub` ↔ `platform` 互相 import。

**v1 能力面收敛为「拉题 + 交 flag」**：靶机生命周期与榜单在 spec 里显式列入 `unsupported`，UI 显示灰态而不是假装可用。理由：这两类各家差异最大（容器路径随插件版本漂移、TCP 题要 ws 代理），且用户已确认第一版不需要。

## 4. Adapter Spec 规范（核心产物）

### 4.1 顶层结构

```jsonc
{
  "spec_version": 1,
  "key": "ctfd",                       // 唯一，也是 remote_key 前缀
  "label": "CTFd（含 BUUCTF 等衍生站）",
  "provenance": "opensource",          // official | opensource | reverse-engineered | custom
  "base_url": "https://ctf.example.com",
  "auth": { /* §4.2 */ },
  "capabilities": {                    // 缺项或 null = 不支持
    "list_collections": null,          // CTFd 无「练习场」这一层
    "list_challenges":  { /* Op */ },
    "challenge_detail": { /* Op */ },
    "attachments": { "mode": "direct_url", "auth": "inherit", "op": null },
    "submit_flag":      { /* Op */ }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": { "mode": "none" },    // none | page | offset | cursor
  "limits": { "min_interval_ms": 500, "max_page_size": 100 },
  "terms_note": "仅使用用户自有账号凭据，遵守平台频率限制",
  "evidence": { "list_challenges": "文档原文摘录…", "submit_flag": "…" }
}
```

### 4.2 认证器（四型 + none）

```jsonc
"auth": {
  "mode": "token-prefix",              // bearer | token-prefix | cookie-csrf | signed-query | custom-header | none
  "credential_fields": [
    { "name": "api_token", "label": "API Token", "secret": true },
    { "name": "csrf_token", "label": "CSRF Token", "secret": true, "required_when": "cookie-csrf" },
    { "name": "key",    "label": "API Key",    "secret": false, "required_when": "signed-query" },
    { "name": "secret", "label": "API Secret", "secret": true,  "required_when": "signed-query" }
  ],
  "header": "Authorization",           // custom-header / token-prefix 用
  "prefix": "Token",                   // token-prefix 用
  "sign": {                            // 仅 signed-query；secret 只在此处参与计算
    "algo": "sha256",
    "expr": "/v2/api/{path}#{key}#{timestamp}#{secret}",
    "params": { "key": "key", "timestamp": "time", "sign": "sign" }
  }
}
```

`credential_fields` 直接驱动前端密码框的渲染（凭据抽屉泛化的关键）：账号不再硬编码「一个 token 字段」，而是按适配器声明动态生成表单；`secret: true` 的字段加密存 `credential_enc`（多字段时存 JSON 对象整体加密），`secret: false` 的存 `credential_ref` 旁的明文列。上面是**四型各自的字段样例合集**，单个适配器只声明自己 `mode` 需要的那几个（由 `required_when` 标注）。

**签名由认证器在服务端计算**：`sign.expr` 用的是**单花括号 token**（`{path}`/`{key}`/`{timestamp}`/`{secret}`），由签名器自己求值，**不走 §4.4 的模板渲染器**；`{secret}` 只存在于签名器内部上下文，不出现在模板变量表里，因此不可能被 URL 模板泄漏到 runs 流水。

### 4.3 Op（单个能力的调用声明）

```jsonc
{
  "method": "POST",
  "url": "{{base_url}}/api/v1/challenges/attempt",
  "headers": { "Content-Type": "application/json" },
  "query": { "page": "{{page}}" },
  "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
  "envelope": { "ok_path": "$.success", "data_path": "$.data" },
  "extract": { "accepted": "$.data.status == 'correct'", "message": "$.data.message" },
  "error_map": { "401": "credential_invalid", "429": "rate_limited" }
}
```

- `envelope` 可选：CTF2 是 `{data, success}`、CTFd 是 `{success, data}`、GZCTF 直接返回实体 → 缺省时按裸响应处理。
- `extract` 的值是极简 JSONPath（`$.a.b[0].c`）或字面量比较式（`$.x == 'v'`），复用 `agenthub/http_template.go` 的求值器。
- `error_map` 把平台状态码归一到框架错误码，供 `platformErrCode` 与状态机使用。

### 4.4 模板变量白名单

`base_url`、`credential:<name>`、`collection_id`、`challenge_id`、`challenge_id_json`、`file_id`、`flag`、`flag_json`、`page`、`limit`、`search`、`category`、`difficulty`、`timestamp`、`nonce`、`sign`。

NSSCTF Arena 的 attempt id 就是它的集合 id（`/skill/agent/arena/attempt/{collection_id}/submit/`），因此**不另设 `attempt_id` 变量**，避免一个概念两个名字。

**超出白名单的变量一律校验期报错**（沿用 agenthub 的 `checkTemplateVars` 纪律）；`secret`、环境变量、文件路径不在白名单内，无法注入。

### 4.5 中立 DTO 与 extract 目标键

| DTO | 字段（即 `extract` 允许的目标键） |
|---|---|
| `Collection` | `id`、`name` |
| `Challenge` | `id`、`name`、`description`、`category`、`difficulty`、`points`、`solved`、`max_attempts`、`collection_id`、`requires_target`、`sub_flags[].id`、`attachments[].{id,name,url}` |
| `ChallengePage` | `items[]`、`total`、`page`、`page_size` |
| `SubmitResult` | `accepted`、`submission_id`、`attempt`、`is_solved`、`message` |
| `AttachmentRef` | `id`、`name`、`mime`、`size`、`url` |

未知 `category` / `difficulty` 仍走 `platform/align` 的既有纪律：**进 pending 等人工 override，绝不静默归 misc**。

### 4.6 Go 接口

```go
// platform/client.go
type PlatformClient interface {
    AdapterKey() string
    Capabilities() []string
    ListCollections(ctx context.Context, limit int, search string) ([]Collection, error)
    ListChallenges(ctx context.Context, collectionID string, q ChallengeQuery) (ChallengePage, error)
    ChallengeDetail(ctx context.Context, collectionID, challengeID string) (Challenge, error)
    OpenAttachment(ctx context.Context, ref AttachmentRef) (io.ReadCloser, AttachmentMeta, error)
    SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (SubmitResult, error)
    DryRun(ctx context.Context) (ProbeReport, error)   // 只读体检：打 list_challenges，回原始响应 + 提取结果
}
```

现有 `ctf2.Client` **保持不动**，另加一层薄包装 `platform/ctf2adapt` 让它满足该接口。耦合点只有 16 处，集中在 [server/platform_api.go](../../server/platform_api.go)、`server/platform_commit.go`、`server/platform_review.go`、`server/platform_submit.go`、`server/server.go:57`。

## 5. 数据模型

遵循项目约定：**表名与列名不改，只在语义层重映射**；改 CHECK 约束照抄 `DO $$` 条件重建模式。

### 5.1 新表 `platform_adapters`

```sql
CREATE TABLE IF NOT EXISTS platform_adapters (
    id            BIGSERIAL PRIMARY KEY,
    key           TEXT NOT NULL UNIQUE,
    label         TEXT NOT NULL,
    kind          TEXT NOT NULL CHECK (kind IN ('preset','custom')),
    provenance    TEXT NOT NULL DEFAULT 'custom'
                  CHECK (provenance IN ('official','opensource','reverse-engineered','custom')),
    spec          JSONB NOT NULL,
    capabilities  TEXT[] NOT NULL DEFAULT '{}',
    unsupported   TEXT[] NOT NULL DEFAULT '{}',
    status        TEXT NOT NULL DEFAULT 'unverified'
                  CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code TEXT NOT NULL DEFAULT '',
    last_probe_at TIMESTAMPTZ,
    created_by    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

预设以 `go:embed` 内置（`platform/spec/presets/*.json`），**启动时幂等 upsert 进本表**（沿用「重启即迁移」）：UI 只读一张表，预设也可被用户停用或复制成 custom 后改。

### 5.2 既有表的放宽

| 表 | 改动 | 方式 |
|---|---|---|
| `platform_accounts` | `platform` 的 CHECK 从 `IN ('ctf2')` 放宽为 `<> ''`（**CHECK 不能跨表引用 adapter 表**，key 的有效性由新增外键 `adapter_id` + 应用层校验保证）；`identity_kind` 增加 `'api_token'`、`'cookie'`、`'signed_key'`；新增 nullable `adapter_id BIGINT REFERENCES platform_adapters(id)`（ctf2 存量行为 NULL） | `DO $$` 条件重建 CHECK + `ADD COLUMN IF NOT EXISTS` |
| `platform_challenges` | `source_kind` CHECK 放宽到 `('practice','collection','arena_attempt','exercise')`；`practice_ground_id` **保留列名**，语义泛化为「集合 id」（Arena 存 attempt id，GZCTF 存 game id，CTFd 留空） | `DO $$` 条件重建 |
| `platform_runs` / `platform_audit` / `platform_submissions` / `mcp_grants` | 原样复用，只扩 `operation` 与 `event` 枚举 | `DO $$` 条件重建 |

`remote_key` 前缀从硬编码 `ctf2:` 改为 `<adapter_key>:`（[db/platform_challenge.go:46](../../db/platform_challenge.go#L46)），存量数据不动。

## 6. API 面

全部 `requirePlatform` + `requireOwner`；新增开关 `platform.adapters_enabled`（settings/env 同 `platform.enabled` 模式，默认关，关闭时整组路由 404）。

```
GET    /api/platform/adapters                  列表（含 capabilities / status / provenance）
POST   /api/platform/adapters                  新建 custom（body = 完整 spec）
GET    /api/platform/adapters/{id}             详情（spec 全文，owner-only）
PUT    /api/platform/adapters/{id}             更新 spec（改后 status 回落 unverified）
DELETE /api/platform/adapters/{id}             仅 custom 且无账号引用时可删
POST   /api/platform/adapters/validate         纯校验，不发任何请求（spec → 错误清单）
POST   /api/platform/adapters/suggest          粘贴文档正文 + 一句话 → spec 草稿（不落库）
POST   /api/platform/adapters/{id}/probe       dry-run 体检（需凭据；只读 list_challenges）
```

既有账号与拉题/提交路由**路径全部不变**，内部按账号所属 adapter 分派到 `ctf2adapt` 或 `spec.Client`。账号创建请求体新增 `adapter_key` 与 `credentials: {<name>: <value>}`（取代单个 `token` 字段，旧字段保留兼容）。

## 7. 生成式接入与防幻觉三闸门

LLM 生成接口的最大风险是**编造端点**。三重闸门：

1. **预设优先**——五个内置预设覆盖官方层与底座层；选预设只需填 base_url + 凭据，全程不需要 LLM。这是主推路径。
2. **证据字段**——`suggest` 输出的每个 capability 必须带 `evidence`（用户粘贴文档里的原文摘录）。服务端校验：**无证据的 capability 强制降级进 `unsupported`，不允许「看起来合理就填上」**。
3. **dry-run probe**——保存前必须用真实凭据打一次只读调用，把「原始响应片段 vs 提取结果」并排给人看；提取不出就是不通。对齐项目哲学：LLM 提议，确定性探针裁决。

`suggest` 流程沿用 [server/agenthub_suggest.go](../../server/agenthub_suggest.go) 的既有纪律：

- 输入 `{text: 一句话, docs: 粘贴正文}`；`docs` 上限 32KB，`text` 上限 2000 字
- 系统 prompt 只放常量知识（spec 字段规范 + 五个预设的形状示例 + 变量白名单 + 四型认证器说明），用户输入只进 user 消息
- 输出强制 JSON，`parseSuggestDraft` 式截取 + `spec.Validate` 硬校验（capability 齐全度、URL 模板可解析、JSONPath 语法、变量白名单、auth.mode 合法、provenance 与证据一致性）
- **草稿只回前端，不落库、不写日志**；LLM 输出里任何 key 形态字段一律丢弃，凭据永远手输
- 未配置 LLM 回 503，不硬编码降级

**不做后端 fetch 文档 URL**（用户已确认）：国内平台文档多在语雀/飞书/公众号，后端抓取常拿不到正文，且引入 SSRF 面。文档正文由用户粘贴。

## 8. 前端设计

- **`/ctf/platform` 页新增「适配器」区**：预设卡（带 provenance 徽标：official 绿 / opensource 蓝 / reverse-engineered 黄警示）+ custom 卡 + 「粘贴文档让 AI 生成」入口，交互复刻 [connection-form-dialog.tsx](../../web/src/components/ctf/agent-hub/connection-form-dialog.tsx) 的 suggest 模式。
- **适配器工作台**：spec 分节表单（auth / capabilities / 每个 Op 的 method+url+body+extract）+ 校验错误清单 + probe 结果对照（左原始响应、右提取值），逐 capability 显示 `aligned` / `unsupported`。
- **账号表单动态化**：按适配器 `credential_fields` 渲染密码框（`secret: true` 用 password input，非 secret 用普通 input），不再硬编码单 token 字段；保存后只显示尾 4 位 hint。
- **拉题弹窗**：[import-platform-dialog.tsx](../../web/src/app/(main)/ctf/challenges/import-platform-dialog.tsx) 增加「集合」层的条件渲染（`list_collections` 为 unsupported 时跳过该步，直接进题目列表）。

## 9. 安全边界与合规（硬规则）

1. **凭据隔离**：解密只发生在适配器执行路径；Go 结构体凭据字段 `json:"-"`；worker 工具集不新增任何凭据访问工具；transcript 脱敏管道（D2 已有）覆盖适配器调用。
2. **出站全过网关**：`platform/gateway.Do` 熔断（连续 3 次 5xx 开路 60s）+ `platform_runs` 流水；`operation` 枚举固定。该表**没有 URL 列**，只有 `request_sha256`（现由 `db.InsertPlatformRun` 留空默认 `''`）——适配层落地时要么由调用方填入请求指纹，要么保持空值，**不得新增 URL/查询串明文列**（签名式认证的 query 含 sign，入库即泄漏）。
3. **模板变量白名单**：见 §4.4；`secret` 不在表内，签名只在认证器内部求值。
4. **SSRF**：base_url 必须解析出 scheme+host；`http` 明文或回环/私网 host 需显式勾选「本地端点」——把 agenthub 的 `validateAgentHubBaseURL` 抽成公共函数共用。
5. **限频**：每账号每 Op 遵守 spec 的 `min_interval_ms`（默认 500ms），避免打爆他人平台。
6. **flag 裁决不变**：平台 `accepted` 只驱动 `platform_submissions` 状态机；本地 checkpoint 仍由 `probe.platform_submission` 纯函数判定。
7. **合规分级**：`provenance: reverse-engineered` 的适配器 UI 显示黄色警示；框架**不做登录自动化、不绕验证码、不批量注册**；春秋云境与 ctfshow 不内置预设。NSSCTF Arena / GZCTF token / CTFd API key 属平台明示允许的自动化通道。
8. **开关默认关**：`platform.adapters_enabled` 关闭时整组路由 404，与 D2 一致。

## 10. 阶段与 Task

| 阶段 | 内容 | 验收门 |
|---|---|---|
| **P0 中立化重构**（零行为变化） | `platform/client.go` 接口 + 中立 DTO；`platform/tpl` 共享包（从 agenthub 抽 `renderTemplate`/`jsonPathGet`/`checkTemplateVars`）；`platform/ctf2adapt` 包装；`align` 解耦 ctf2；schema CHECK 放宽 + `adapter_id`；16 处耦合点改走接口 | 现有 D2 全套测试真绿（注意 `ARTEX_PG_DSN` 密码坑，密码错会**静默 SKIP** 造成假绿）；`go vet` 通过 |
| **P1 spec 引擎 + 预设库** | `spec.Validate` / `spec.Client`（四型认证器 + envelope + extract + 分页 + 限频）；五个预设 JSON + 启动 upsert；`DryRun`；适配器 CRUD API + 开关；账号动态凭据字段 | 单测：四型认证器签名/头注入、白名单越界拒绝、extract 对照表；本机 docker 起 CTFd，用预设跑通「探活→拉题→建题→交 flag」正负例 |
| **P2 生成式接入** | `suggest`（文档粘贴 + 一句话）+ 证据字段与 unsupported 降级；适配器工作台 UI；probe 对照视图；拉题弹窗集合层条件渲染 | 喂 GZCTF `/openapi/v1.json` 正文 → 生成 spec → probe 通过；**负例**：喂一段无端点的平台宣传文案 → 全部 unsupported 而非编造；泄漏扫描（响应与流水无明文/无签名参数） |
| **P3 收尾** | NSSCTF Arena 真实接入实测（需用户 agent token）；审计与限额；`AGENTS.md` 文档地图 + 实现进度表、`.context/PROJECT_STATE.md` 落点更新；视觉验收 | 真实平台拉题 + 提交闭环（用户持 token 陪跑）；headless Edge 截图；lint_docs 无新增错误 |

预估净新增 2500–3500 行（P0 是重构，行数大致守恒）。

## 11. 风险与对策

| 风险 | 等级 | 对策 |
|---|---|---|
| LLM 幻觉端点 | 高 | §7 三闸门：预设优先 + 无证据即 unsupported + dry-run probe |
| P0 重构回归 D2 | 中 | 零行为变化约束 + 现有测试全绿作为唯一验收门；`ctf2` 包本体不改，只加包装层 |
| 平台接口漂移（逆向层） | 中 | spec 版本化（`spec_version`）+ probe 可重复体检 + 账本既有 `alignment_status=conflict` 机制 |
| GZCTF 选手态无 token | 中 | `cookie-csrf` 认证器 + 预设里写明「需从浏览器复制 cookie 与 CSRF」；cookie 过期 → 账号 `status=error` 提示重填 |
| 附件下载形态分歧 | 中 | `attachments.mode` 二值 + `auth: inherit|none`，两模式各有单测 |
| 合规越界 | 中 | §9 硬规则 7；provenance 分级 + 黄色警示 + 不做登录自动化 |
| SSRF / 凭据泄漏 | 中 | §9 硬规则 2/3/4；泄漏扫描进 P2 验收门 |

## 12. 复用对照表

| 需求 | 复用 | 新增 |
|---|---|---|
| 凭据加密 | `platform/credential.Box`（同一 master.key） | 多字段凭据的 JSON 整体加密封装 |
| 熔断 + 流水 | `platform/gateway`（`StatusError` 已支持非 ctf2 错误） | operation 枚举扩展 |
| 模板渲染 + JSONPath | `agenthub/http_template.go` 的 `renderTemplate`/`jsonPathGet`/`checkTemplateVars` | 抽到 `platform/tpl` 共享包 |
| LLM 草稿生成 | `server/agenthub_suggest.go` 的解析/校验/不落库纪律 | CTF 平台版系统 prompt + spec 校验器 |
| 字段对齐 | `platform/align`（pending/override 纪律） | 签名改吃中立 DTO |
| 提交状态机 + 幂等 | `db/platform_submission.go`、`server/platform_review.go` | 无（平台无关，直接复用） |
| checkpoint 裁决 | `probe/platform_submission.go` | 无（纯函数，平台无关） |
| 账号 CRUD / 探活 / 脱敏 | `server/platform_api.go` 模式 | 动态凭据字段渲染 |
| 附件落地 | `server/platform_commit.go:127` `downloadPlatformAttachments` | `direct_url` 模式分支 |
| 前端 | `/ctf/platform` 页、`import-platform-dialog.tsx`、`connection-form-dialog.tsx` 的 suggest 交互 | 适配器工作台 + probe 对照视图 |

## 13. 配置

```jsonc
// config.json / settings
{
  "platform": {
    "enabled": false,            // 既有：D2 总开关
    "pull_enabled": false,       // 既有
    "submit_enabled": false,     // 既有
    "adapters_enabled": false    // 新增：适配层开关，默认关
  }
}
```

对应环境变量 `ARTEX_PLATFORM_ADAPTERS_ENABLED`，读取方式沿用 `platformSwitch`。

## 14. 已确认的设计前提与来源

**用户拍板（2026-11-16）**：① 产物形态 = 全数据驱动 spec（接新平台不重编译）；② v1 能力面 = 拉题 + 交 flag；③ 文档入口 = 粘贴正文 + 一句话，且预设库优先（后端不 fetch URL）；④ 凭据 = 手输/粘贴 + AES-GCM 加密存库（不做浏览器自动抓取）。⑤ 确认 P0 先做中立化重构、确认「无证据即 unsupported」的防幻觉闸门、确认不内置 adworld/CTFHub 逆向预设（CTFd/BUUCTF 因底座开源而内置）。

**调研来源**（检索日期 2026-11-16）：

- NSSCTF：[Skill Hub](https://www.nssctf.cn/ai/skills)、[开放 API 文档](https://www.nssctf.cn/user/range/api)、[balderich-py](https://github.com/NSSCTF/balderich-py)、[balderich-cs](https://github.com/ZackMount/balderich-cs)、[Arena SKILL 镜像](https://github.com/gitciu8080/Lingshu)
- GZCTF：[仓库](https://github.com/GZTimeWalker/GZCTF)、[GameController.cs](https://github.com/GZTimeWalker/GZCTF/blob/main/src/GZCTF/Controllers/GameController.cs)、[ApiTokenController.cs](https://github.com/GZTimeWalker/GZCTF/blob/main/src/GZCTF/Controllers/ApiTokenController.cs)、[官方文档](https://gzctf.gzti.me/)、[README.zh 赛事案例](https://github.com/GZTimeWalker/GZCTF/blob/develop/README.zh.md)
- CTFd：[仓库](https://github.com/CTFd/CTFd)、[CTFd-Whale](https://github.com/glzjin/CTFd-Whale)、[umbra2728/ctfd-mcp](https://github.com/umbra2728/ctfd-mcp)、[MrJamescot/ctfd-mcp-server](https://github.com/MrJamescot/ctfd-mcp-server)
- BUUCTF：[站点](https://buuoj.cn/)、[BUUOJ_info_geter](https://github.com/coperlm/BUUOJ_info_geter)
- adworld / CTFHub：[ctf-plat-skills](https://github.com/ZianTT/ctf-plat-skills)、[CoinCollector](https://github.com/YZBRH/CTFOnlinePlatform-CoinCollector)、[RSSHub CTFHub 路由](https://github.com/DIYgod/RSSHub)、[buf.build ctfhub-team](https://buf.build/ctfhub-team/meta)、[adworld 登录页](https://adworld.xctf.org.cn/login)
- 不适配佐证：[春秋云境](https://yunjing.ichunqiu.com/)、[永信至诚招股书（AI 靶场商务渠道）](https://vip.stock.finance.sina.com.cn/corp/view/vCB_AllBulletinDetail.php?stockid=688244&id=8554188)
- agent 框架无平台层佐证：[NYU_CTF_Bench](https://github.com/NYU-LLM-CTF/NYU_CTF_Bench)、[intercode](https://github.com/princeton-nlp/intercode)、[hackingBuddyGPT](https://github.com/ipa-lab/hackingBuddyGPT)

**未验证项**（落地前需实测）：NSSCTF key 自助生成入口（文档页需登录）；BUUCTF 登录验证码形态；GZCTF `POST /api/tokens` 的 RequireAdmin 对选手态自动化的实际影响（建议本机 docker 起一个 GZCTF 实例验证）；ctfshow.com（本机网络不可达）。
