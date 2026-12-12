# 长亭 Cyber Arena participant 接入与自建镜像无人托管

状态：设计已拍板（含全量接入二轮修订），未开工（2026-12-10）

参考接口：[Cyber Arena 手册 · participant](https://cyber-arena.chaitin.cn/manual?tab=participant)、平台下发的 `/skills/arena/SKILL.md`。

## 1. 目标与边界

**全链路接入**：Arena 成为与 CTF2/GZCTF 同级的完整平台——平台账号页 + 拉题建卡入建题向导 + attempt 驱动 + 评测批次与报告对比 + worker 镜像契约（hosted_agent）与 interactive 本地起容器。分十阶段交付，终点全量。

用户已拍板的边界：

- 功能语义＝「把自己的 harness 镜像交给 Arena 托管」（hosted_agent）＋「本地起容器注入 token」（interactive）；不做本地赛题镜像评测。
- 验收环境＝只有线上账号 + token，**无本地 Arena 部署**。
- 范围＝扩成通用 attempt/environment 可选能力，Arena 是首个实现；**不动 `PlatformClient`**。
- attempt 映射＝**独立 `arena_attempts` 表，任务卡存引用**（attempt 覆盖全比赛，配额只烧一次）。
- 模型出口＝**model-proxy 优先（Arena 注入的集群内代理）+ 自带 key 兜底**。
- 靶场网络＝**双通道：SOCKS5 走现有 dialer + 容器化 WireGuard**；不动通用平台网关（并行会话 owner）。
- 评测报告＝**入现有 `evaluation_batches` 体系同页对比**。
- 证据＝线上接口级 + 本地 fixture；**配额只在 P10 用一次**。

明确不做：

- `hosted_model`（平台注入模型，与现有 provider 体系冲突）。
- 扩 `platform/spec` 白名单让 Arena 走数据驱动（见 §3.1 理由）。
- 触碰 ctf2 的 `EnvStart/EnvStop` 语义，避免两套混用。
- 通用平台网关 VPN 层（并行会话 owner；本轮只做 Arena 侧接入）。
- 前端解题页/情报图改动。

## 2. 已核实的平台事实

全部来自 2026-12-10 实测与平台资源，不是推测。

| 项 | 事实 | 来源 |
|---|---|---|
| `/v1` 鉴权失败 | `401 {title,status,detail}`（RFC7807） | `GET https://cyber-arena.chaitin.cn/v1/competitions` |
| solver 面鉴权失败 | `401 {code,message}`，`invalid_token` | `GET /openapi/v1/challenges` |
| 列比赛/题目 | `GET /v1/competitions`、`GET /v1/competitions/{id}/challenges` | SKILL.md |
| 报名 | `registerParticipant`（MCP tool 名，REST 路径未公开） | SKILL.md |
| 建 attempt | `POST /v1/competitions/{id}/attempts`，body 仅 `{participantId}` | SKILL.md |
| 环境 | `GET /v1/attempts/{id}/environments`；`POST /v1/attempts/{id}/environment/{start\|close}?challengeId=` | SKILL.md |
| 接入 | `GET /v1/attempts/{id}/access` → WireGuard / SOCKS5 | SKILL.md |
| 交 flag | `POST /v1/attempts/{id}/submissions`，body `{challengeId,flag}` | SKILL.md |
| 报告 | `GET /v1/attempts/{id}/report` | SKILL.md |
| 附件 | `GET /v1/attempts/{id}/handouts[/content]`，JSON + base64，>8 MiB 返回 413 | SKILL.md |
| 不可逆操作 | `closeAttempt` 或省略 `challengeId` 的 close 会结束整个 attempt | SKILL.md |
| 配额 | `AttemptQuota` 默认 1 | SKILL.md |
| 执行模式 | `hosted_model` / `hosted_agent` / `interactive` 三选一 | arena `agent-bootstrap` chunk |
| solver 面 | `/openapi/v1/challenges[...]?unique_code=`，`BENCHMARK_TOKEN` 头 | agent-bootstrap + 现有 benchmark 代码 |
| MCP 入口 | `{apiBaseUrl}/mcp`，header `Authorization: Bearer <token>` | arena `snippets` chunk |

待实测补证（P1 首个任务）：`registerParticipant` 的 REST 路径与字段、`/v1/attempts/{id}` 响应体字段名、`access` 结构。**不确定先读 MCP tool schema，不猜。**

## 3. 架构与落点

### 3.1 平台可选能力接口（`platform/`，不动 `PlatformClient`）

新增文件 `platform/optional.go`，定义四个小接口：

```go
type AttemptClient interface {
    RegisterParticipant(ctx, competitionID string, req ParticipantRequest) (Participant, error)
    CreateAttempt(ctx, competitionID string, req CreateAttemptRequest) (Attempt, error)
    GetAttempt(ctx, attemptID string) (Attempt, error)
    ListMyAttempts(ctx, limit int) ([]Attempt, error)
    CloseAttempt(ctx, attemptID string) error
}

type EnvironmentClient interface {
    ListEnvironments(ctx, attemptID string) ([]Environment, error)
    ControlEnvironment(ctx, attemptID, challengeID, action string) (Environment, error)
}

type AccessProvider interface {
    GetAttemptAccess(ctx, attemptID string) (AttemptAccess, error)
}

type ReportReader interface {
    GetAttemptReport(ctx, attemptID string) (AttemptReport, error)
}
```

- 中立 DTO 放 `platform/client.go` 或同包新文件；字段命名沿用现有风格（`json:"snake_case"`）。
- 调用方 `server` 用类型断言启用；未实现返回既有 `ErrCapabilityUnsupported`（[platform/client.go:16](file:///D:/_Project/CTFTutor/platform/client.go#L16)）。
- 现有 ctfd/gzctf/rctf/nssctf 适配器零改动。

**为什么不走 spec**：`platform/spec/spec.go:152` 能力白名单只有 5 项，`spec.go:161` 变量白名单是 15 个固定名，装不下 `attempt_id` + `action` + `challenge_id` 的自变量组合；`container_lifecycle` 目前是 knownUnsupported（`spec.go:154`）。硬塞需要改白名单与 Op 形状，收益不抵成本。

### 3.2 Arena typed client（`platform/arena/`）

- `client.go`：实现 §3.1 四个接口 + 只读的 `ListCollections/ListChallenges/ChallengeDetail` 薄包装，复用 `platform/align` 做字段对齐。
- 两套错误信封：`/v1` RFC7807 与 solver `{code,message}` 分别归一成同一 `PlatformError{HTTPStatus, Code, Message, Retryable}`。
- 不重试 401/403；`rejected` 是正常判定不报错；`409 duplicate` 视为幂等成功。
- 限频：复用 `spec.Limits` 的 `min_interval_ms` 思路，Arena 默认 200ms。

### 3.3 solver 能力抽象（收敛，不复制）

- 新增 `platform/solver/solver.go`：`interface { Start, Close, List, Status }`，签名对齐现有 benchmark 调用。
- 现有硬编码点 [server/benchmark_scheduler.go:289](file:///D:/_Project/CTFTutor/server/benchmark_scheduler.go#L289) 改为调用 `SolverClient`；TSecBench 实现保持原 URL 与头，行为零变化。
- Arena 侧实现同一接口（`/openapi/v1/challenges?unique_code=` + `BENCHMARK_TOKEN`）。
- 守卫：现有 benchmark 测试全绿才算收敛成功。

### 3.4 attempt 数据模型（独立表，任务引用）

```sql
CREATE TABLE IF NOT EXISTS arena_attempts (
    id              BIGSERIAL PRIMARY KEY,
    account_id      BIGINT NOT NULL REFERENCES platform_accounts(id) ON DELETE CASCADE,
    competition_id  TEXT NOT NULL,
    participant_id  TEXT NOT NULL DEFAULT '',
    attempt_ref     TEXT NOT NULL,          -- 平台 attempt 标识
    mode            TEXT NOT NULL DEFAULT '',  -- hosted_agent | interactive
    status          TEXT NOT NULL DEFAULT 'active',
    expires_at      TIMESTAMPTZ,
    access_raw      JSONB NOT NULL DEFAULT '{}'::jsonb,  -- 脱敏后的 access（WireGuard/SOCKS5 端点，不含私钥/密码）
    solver_token_ref TEXT NOT NULL DEFAULT '',           -- 凭据引用（file: 形式），token 正文只在运行期注入
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at       TIMESTAMPTZ,
    UNIQUE (account_id, competition_id, attempt_ref)
);
```

- **一次 attempt 服务多个任务**：任务卡（`ChallengeCard`）新增可选 `arena` 段存 `{attempt_db_id, challenge_id, unique_code}`；环境租约按 `(attempt_db_id, challenge_id)` 在现有 `globalBenchmarkLeases` 引用计数下管理。
- attempt 窗口（`expires_at`）与长评测冲突策略：评测批次创建时校验 `expires_at - now() >= batch_timeout`，不足直接阻断并提示剩余窗口；不做自动续期（平台不支持 renew）。
- participant 是 per-competition 的：`arena_participants(account_id, competition_id) → participant_id` 缓存表，register 幂等（已存在直接复用）。
- 幂等键：`(attempt_db_id, challenge_id, action)`；重复 start 返回已有环境。
- 所有终态写事件流，但不写 token。

### 3.5 建题链路（接入现有全流程）

- Arena 实现 `ListCollections`（比赛列表）与 `ListChallenges`（题单），经现有 `POST /api/platform/pull/preview` + `pull/commit`（[server/platform_api.go:1361-1363](file:///D:/_Project/CTFTutor/server/platform_api.go#L1361)）进草稿 → 预览 → 建卡 → 指派，不新建平行流程。
- 题卡 `arena` 段带 `competition_id + challenge_id + unique_code`；`unique_code` 从 attempt handouts/environments 响应取（P1 实测确认字段位置）。
- 平台账号页新增 Arena 账号类型（adapter `arena`），凭据字段：`api_base_url`（默认 `https://cyber-arena.chaitin.cn`）+ `pat`（PAT token，`ctf2_` 风格可整行粘贴，入库前归一化）。

### 3.6 评测批次融合

- Arena 评测批次复用 `evaluation_batches / evaluation_items / evaluation_attempts`（[db/schema.sql:2162](file:///D:/_Project/CTFTutor/db/schema.sql#L2162)）三表；`runtime_kind = 'arena'`。
- 批次生命周期绑定 attempt 窗口：批次结束（或超时）后 `closeAttempt`；items 的 `snapshot` 存 Arena 题卡快照。
- `GET /v1/attempts/{id}/report` 的分数/归因拉平进现有指标聚合接口，与 TSecBench 批次同页对比；报告字段名 P1 实测后固化。
- 判题仍走探针：Arena `submitFlag` 返回的 `verdict` 是外部信号，进 `SubmitResult`；**最终判定仍按现有规则由 `probe/` 裁决**（AGENTS.md 硬规则 2 不放宽）。

### 3.7 worker solver 模式与镜像契约

- [cmd/ctftutor-worker/main.go:34](file:///D:/_Project/CTFTutor/cmd/ctftutor-worker/main.go#L34) 增加第三分支：检测到 Arena solver 环境变量 → `newSolverSupervisor`。
- 同一二进制、同一镜像，环境变量分流；不新增 cmd 入口。启动即校验必需环境变量，缺一个就 `exit 2` 并打印缺失项（不猜默认值）。
- **模型出口两模式**：① model-proxy——Arena 注入的集群内代理（`model-proxy-<workload>.<attempt-ns>.svc:8090`，协议 P1 实测，预期 OpenAI 兼容），做成新 provider 接进 worker 的模型链；② 自带 key——镜像构建时/启动 env 注入，worker 直连外部 LLM API。hosted_agent 默认 ①，interactive 可选 ②。
- **interactive 模式**：attempt 创建后 CTFTutor 复用现有 builtin 容器启动路径起 worker 容器，注入 solver token + 靶场网络（SOCKS5 或 WG）；与 hosted 共用 solver 模式代码，只换任务来源。
- 镜像契约写进新文档 `docs/arena-image-contract.md`：需暴露的端口、读哪些环境变量、健康检查、退出码语义、日志格式、model-proxy 发现方式。

## 4. 安全与合规（唯一的硬边界变更）

Arena 靶场地址来自平台响应，**不在用户登记的 `task_scope` 里**，与 [probe/probe.go:417](file:///D:/_Project/CTFTutor/probe/probe.go#L417) 的 ScopeGuard 冲突。用户已批准：

- attempt 创建成功后，把 environment 地址写入本任务 `task_scope`，行带 `source = 'arena-attempt'` 与 `attempt_id`。
- UI 显示「由平台声明」，支持一键收回；attempt close 时自动收回。
- `AllowedTarget` 仍是纯函数，空白名单仍只放行回环。
- **必须同步修改 `AGENTS.md` 合规边界表**：declared 层增加「平台 attempt 响应声明」这一来源，并写明四条约束（带来源标记 / UI 可见 / close 自动收回 / 空名单不变）。

凭据：

- token 只走 `CredentialEnc`（`json:"-"`），不写提示词、日志、事件流、导出文件。
- solver token 只在镜像进程环境里，镜像不落盘、不打印。
- 错误信封回显前必须过 `platform.Snippet` 脱敏（[platform/client.go:134](file:///D:/_Project/CTFTutor/platform/client.go#L134)）。

## 5. 分阶段任务（十阶段，串行，配额只在 P10 用）

### Task 1 — P1 契约实测

真实 token 打只读端点 + MCP `tools/list`：register REST 路径、attempt/access/report 字段、model-proxy 协议与发现方式、handouts 里 unique_code 位置。落点：临时脚本，结果写回本文 §2。验证：记录真实响应结构，不用猜。**硬约束：禁止 create attempt / 任何写操作**（配额留给 P10）。

### Task 2 — P2 可选能力接口 + Arena typed client

`platform/optional.go`、`platform/arena/` 新文件。验证：假服务器契约测试覆盖两套错误信封、401/403、409 幂等、rejected。

### Task 3 — P3 solver 抽象收敛 benchmark

`platform/solver/`、改 `benchmark_scheduler.go` 一处调用点。验证：`go test ./server/` benchmark 用例不回归；TSecBench 路径实跑。

### Task 4 — P4 attempt 数据模型 + scope 登记/收回

`arena_attempts` / `arena_participants` 表、`ChallengeCard.arena` 段、`server/arena_attempt.go` + API。验证：独立库一个 attempt 服务多任务；越界目标仍被拒；close 后 scope 行消失。

### Task 5 — P5 建题链路

Arena adapter 入平台账号页、`pull/preview`+`pull/commit`、题卡 `arena` 段。验证：假服务器拉题 → 草稿 → 建卡 → 指派全链路；现有 CTF2 路径不回归。

### Task 6 — P6 评测批次融合

`runtime_kind='arena'` 批次、report 归一、批次绑定 attempt 窗口。验证：fixture 批次全生命周期 + 窗口不足阻断；指标页与现有批次同页。

### Task 7 — P7 worker solver 模式 + 模型出口

solver supervisor、model-proxy provider、自带 key 兜底、`docs/arena-image-contract.md`。验证：本地 fixture 镜像起 → 领题 → 交 flag → 正常退出；缺 env 项 exit 2。

### Task 8 — P8 网络双通道 + interactive

SOCKS5 dialer 接 Arena access；容器化 WireGuard 控制面（Arena 专用，不动通用网关）；interactive 本地起容器注入 token。验证：fixture SOCKS5 通道通；WG 握手建立；容器经通道可达靶场。

### Task 9 — P9 前端

平台账号页 Arena 区块（账号/比赛/题单/attempt 面板/范围收回）。验证：`tsc --noEmit` + biome + 浏览器实测建 attempt/看环境/启停/收回。

### Task 10 — GPT 全分支终审

用户要求的独立审计轮：GPT（【示例】代码审查员，passion8/gpt-6.1-sol）对全分支 diff 做 Symptom→Source→Consequence→Remedy 审查，verdict 必须明确；发现项进入修复轮。

### Task 11 — P10 线上接口级验收

真实 token：列表比赛/题目 → register → create attempt → 交一次 flag（rejected 也算通）；配额 1 不重试。**需用户提供 token 并授权后执行**。

### Task 12 — P11 文档收尾

AGENTS.md 合规表（已改）、`docs/index.md`、`PROJECT_STATE.md`、`docs/architecture.md`。验证：`node scripts/check-docs.mjs` 0 error。

P10 用掉唯一份额度后，attempt 保持开启直到手动关闭或过期；不在同一 attempt 上反复提交。

## 6. 验收口径（一条目标一条证据）

| 目标 | 证据 |
|---|---|
| Arena `/v1` 能列出我的比赛与题目 | 线上真实响应截图/日志（脱敏） |
| 能创建 attempt（比赛级、多任务共享） | 线上真实 `POST` 返回 attempt 标识；独立库一 attempt 挂两任务 |
| 能交 flag 并拿到判定 | 线上真实 `submissions` 返回 accepted 或 rejected |
| 建题全流程可用 | 假服务器：拉题 → 草稿 → 建卡 → 指派 |
| 评测批次同页对比 | fixture 批次 + Arena report 归一后出现在指标对比接口 |
| attempt 环境生命周期可驱动 | 本地 fixture 完整 start→close |
| 平台地址入 scope 且可收回 | 独立库：attempt create 后 scope 有行、close 后无行 |
| 越界仍被拒 | 独立库：未登记地址调 `AllowedTarget` 返回 false |
| benchmark 不回归 | `go test ./server/` 原用例全绿 |
| 镜像能接 solver 任务（含模型链路） | 本地 fixture 端到端日志：领题 → LLM 调用 → 交 flag |
| 靶场双通道可达 | fixture：SOCKS5 与 WG 各自连通靶场地址 |
| attempt 窗口不足时批次被阻断 | 独立库：`expires_at - now() < batch_timeout` → blocked |

线上只覆盖前 3 条；其余用本地 fixture 与独立测试库（`artex_test`），全 SKIP 不算通过。

## 7. 风险与回滚

| 风险 | 处理 |
|---|---|
| registerParticipant 无 REST 路径，只有 MCP tool | P1 先实测（含 MCP `tools/list` 拿 input schema）；若只有 MCP，attempt 面经 MCP JSON-RPC 调用，接口不变 |
| model-proxy 协议不是 OpenAI 兼容 | P1 实测；不符则 worker 模型链加协议适配层；实测不通则本轮 hosted 镜像只验「自带 key」路径，model-proxy 降级为待办 |
| AttemptQuota=1 误用掉唯一额 | P1–P9 全用只读端点与 fixture；P10 前先 dry-run 检查 body；P10 只执行一次 |
| attempt 窗口短于评测时长 | 批次创建时校验剩余窗口，不足即 blocked；不自动续期 |
| 平台地址入 scope 被滥用 | 行带来源标记 + UI 可见 + close 自动收回 + 空名单不变；审计日志记录写入者 |
| WireGuard 控制面与并行会话的平台网关撞车 | 本轮 WG 只做 Arena 专用容器化客户端，不改通用网关接口；冲突时先收敛再协商 |
| benchmark 收敛引入回归 | P3 单独提交，先跑回归再动 attempt 面 |
| 镜像环境变量名随平台变化 | `docs/arena-image-contract.md` 写明「以平台注入为准」，缺变量即退出不猜 |
| 两套错误信封混用 | client 内按 URL 前缀分流归一（`/v1` RFC7807 / solver `{code,message}`），契约测试双覆盖 |

回滚：各阶段均为新增文件 + 少量调用点改写，`git revert` 单提交即可；schema 新表用 `CREATE TABLE IF NOT EXISTS`，回退只需忽略新表。
