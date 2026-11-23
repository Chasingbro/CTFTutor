---
title: 任务级容器与临时 Linux VM 隔离执行后端 - Plan
type: feat
date: 2026-11-20
artifact_contract: ce-unified-plan/v1
product_contract_source: ce-plan-bootstrap
execution: code
---

# 任务级容器与临时 Linux VM 隔离执行后端 - Plan

本轮实机验收顺序与 U9–U13 见[Hyper-V 与真实 CLI 配套计划](2026-11-22-hyperv-real-cli-acceptance.md)；本文件继续拥有产品合同。

## Goal Capsule

- **Objective**：平台能够在不扩大宿主 CLI 信任边界的前提下，为一次人工派题或固定评测运行选择可验证的隔离执行环境，并在结束后证明运行资源已停止、制品已回收且没有跨任务残留。
- **Means**：新增统一执行器合同，分别接入每次运行一个 Docker 容器和每次运行一个临时 Linux VM；复用现有 Task/Session/Lease/MCP/Probe 控制与裁决链路。
- **Authority**：根 `AGENTS.md` 的合规硬规则优先；`docs/plans/2026-11-19-solve-run-dual-mode.md` 拥有解题运行语义；`docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md` 拥有现有受控 runner 发布合同；本计划只拥有任务级隔离执行器合同。
- **Execution profile**：一个交付范围，U1–U8 按依赖实施；先交付无模型、回环 fixture 和假 CLI 证明，再由用户分别授权真实客户端与固定评测；默认并发 1，不自动回退到更弱执行位置。
- **Ownership**：实现者交付执行器适配、控制协议、网络/文件门禁和测试；独立验证者在 Docker 与 Hyper-V 主机分别收证；单一收尾者更新任务卡、架构和操作手册；只有用户确认才能置 `accepted`。
- **Stop conditions**：宿主没有可用的 Docker/Hyper-V 前置、执行器无法证明实例停止、VM/容器能够读取裁决答案或宿主业务数据、网络越界测试失败、清理失败、测试整体 skip、真实模型未获当次授权，均不得开放对应执行器。

---

## Product Contract

### Summary

本计划把“统一调度”和“统一沙箱”分开：平台继续统一运行身份、租约、事件、MCP 和确定性裁决，执行器负责为每次运行创建独立容器或临时 Linux VM。Windows 原生 Claude/pi 连接器保留为可信宿主模式，不纳入本计划的强隔离结论。

### Problem Frame

当前 CTFTutor 已有本地 CLI、Windows 连接器、运行租约和任务级 MCP，但核心执行仍可能处于与平台或宿主同一信任域。Job Object、临时目录、MCP 中继和 ScopeGuard 能约束生命周期与平台工具调用，却不能阻止 CLI 自带 Bash/PowerShell 读取宿主文件或自行联网。

现有 runner 编排是可复用的发布与网络隔离样板，但代码中尚无由任务运行动态创建、登记、停止和销毁容器/VM 的执行器管理接口。因此，继续扩展现有连接器不能解决不可信题面、附件或工具输出进入 CLI 后的宿主访问风险。

### Key Decisions

- **每次运行一个临时 Linux VM**：同一 session/attempt 不复用旧 VM 或运行盘；重试创建全新实例。Governs R3, R7, R10。
- **容器与 VM 并行设计、首期分别验收**：共享运行合同和裁决合同，但不以容器证据替代 VM 证据，也不在失败时静默降级。Governs R4, R8, R10。
- **Linux VM 首个后端采用 Hyper-V 第二代 VM**：复用本机已启用的 Hyper-V 能力，不同时引入 QEMU/WHPX 或 Firecracker。Governs R5, R9。
- **共享基础版本，不共享可写运行实例**：工具镜像/基础 VHDX、只读 skills 和版本化知识资源可复用；工作区、浏览器 profile、临时凭据、网络授权和制品必须按运行隔离。Governs R3, R6, R7。

### Requirements

**执行位置与调度**

- R1. 运行创建前必须明确执行位置为 `server_local`、`windows_connector`、`container` 或 `linux_vm`，未显式选择时不得从隔离模式回退到宿主模式。
- R2. 容器和 VM 运行均复用现有 admission、session、execution owner、lease epoch、事件 seq 去重、取消和终态 fencing；不新增第二套结果账本。
- R3. 每个隔离运行必须拥有独立工作区、独立临时配置、独立浏览器 profile 和独立制品命名空间；重试不得读取上次运行的可写状态。

**执行边界**

- R4. Worker 不持有 Docker socket、Hyper-V 管理权限、数据库凭据或裁决答案；执行器管理权限只能由受信任的本机管理器使用。
- R5. Docker 容器和 Hyper-V VM 的网络默认拒绝，并分别声明模型出口、会话 MCP 和题目目标；题目目标授权不等于模型出口授权。
- R6. 运行输入只能通过受限任务通道进入，禁止宿主工作目录和个人客户端目录挂载为可写路径；输出只能以受限制品引用回传。
- R7. expected flag、probe spec 原文、answer 角色附件和平台业务数据库不得进入 Worker、容器或 VM；继续沿用现有 MCP brief 的脱敏和裁决边界。

**生命周期与失败可见性**

- R8. 执行器必须报告 `preparing/starting/running/stopping/closed/cleanup_failed` 等可对账状态；数据库终态不能单独证明实例已停止或运行盘已清理。
- R9. 取消、超时、丢租、平台重启和执行器崩溃均必须停止本次实例，确认进程/网络端点/写入副作用消失后才允许关闭执行记录。
- R10. 创建失败、网络策略失败、输入传输失败、启动失败或清理失败均不得产生“已运行完成”的假结果；清理失败的执行器暂停领取新运行，等待人工处理。

**验证与授权**

- R11. 首批只支持现有探针能确定性裁决的离线附件题和本地隔离靶场；未通过隔离预检的运行返回 `blocked` 且零 spawn。
- R12. 默认 Docker 与 Linux VM 并发均为 1，VM 建议初始资源为 2 vCPU、4 GiB RAM，运行盘和制品大小有硬上限；资源不足时阻止启动，不自动删除用户文件。
- R13. 真实 Claude/pi、真实 provider、外部目标和费用消耗必须分别取得当次授权；默认只使用假 CLI、本机 fixture 和独立 test/e2e 数据库。

### Actors

- A1. 平台控制面：创建运行、持有租约、派发一次性启动授权、接收事件并保存终态。
- A2. 受信执行器管理器：创建/启动/停止/销毁容器或临时 VM，不读取裁决答案。
- A3. 隔离 Worker：在一次运行环境内启动 Claude/pi，访问受限 MCP、模型出口和任务工作区。
- A4. 确定性裁决面：在 Worker 外运行探针并决定 flag/ checkpoint 结果。
- A5. 维护者：准备基础镜像、Linux VM 基础 VHDX、网络策略和授权配置，并审阅验收证据。

### Key Flows

- F1. 选择执行位置 → admission 创建 session/epoch → 执行器预检 → 创建独立容器或 VM → 注入一次性输入与能力 → 启动 CLI → 回传脱敏事件 → 探针裁决 → 停止并销毁实例。
- F2. 取消/超时/丢租 → 平台拒绝迟到写入 → 管理器停止实例 → 执行器确认进程、端口、写入和网络资源消失 → 清理运行盘与临时制品 → 终态对账。
- F3. 预检失败 → 不创建或不启动 CLI → 返回可定位的 blocked 原因；不得尝试宿主执行或另一种更弱后端。

### Acceptance Examples

- AE1. 同一题连续两次运行时，第二次容器/VM 看不到第一次的工作区、浏览器 profile、临时配置和制品；平台仍能分别打开两次 session。
- AE2. Worker 尝试读取平台数据库、宿主客户端配置、任务外目录或裁决答案时被拒；正常题面、允许附件、MCP 和模型回环仍可用。
- AE3. Worker 尝试通过原生 shell 绕过 MCP 访问未授权目标时，Docker 与 VM 两条路线分别失败，并保留脱敏拒绝证据。
- AE4. 假 CLI 派生后代、持续写文件并监听端口；取消、超时、租约失效和管理器退出后，两个执行器都停止后代、端口和持续写入。
- AE5. VM 基础镜像缺失、Hyper-V 不可用、磁盘/内存不足、网络策略无法应用或清理超时，运行均为 blocked/cleanup_failed，不消耗模型调用且不显示 passed。
- AE6. 容器路线通过不代表 VM 路线通过；两条路线的验证记录分别列出 PASS/FAIL/SKIP/blocked，任何一条未验收都不得写成“双后端完成”。

### Scope Boundaries

**In scope**：统一执行器接口、容器每运行实例、Hyper-V 每运行临时 Linux VM、任务级工作区/制品、网络和文件门禁、实例生命周期、资源预检、隔离负向测试、文档和受控假 CLI 验收。

**Deferred to Follow-Up Work**：Firecracker/microVM、Linux KVM 专用宿主、远程多主机执行器、VM 集群调度、Windows VM、无人值守平台在线题、自动资源弹性扩容、跨运行共享缓存、任务内多 agent 协作工作区。

**Considered and not built**：不引入第二套消息队列或工作流引擎，因为现有 PG 账本和连接器运行协议已覆盖有限批次；不把 Docker 容器称为 VM 等级隔离；不把 Hyper-V 已安装称为网络强制隔离已验证；不在容器失败时回退到 Windows 宿主或 `server_local`。

---

## Planning Contract

### Existing Evidence

| 位置 | 当前事实 | 对计划的影响 |
|---|---|---|
| `db/agent_lease.go` | `AdmitCLIRun`、owner+epoch 续租和终态 fencing 已存在 | 执行器只需接入统一运行 owner，不新建结果账本 |
| `connector/protocol_runs.go`、`connector/client_runs.go` | claim、一次性启动载荷、事件、lease、stop ack 已有合同 | 容器/VM 可复用同型生命周期协议，但执行 owner 改为管理器/worker |
| `connector/serve_loop.go` | 本地账本、5 秒租约检查、失联本地 TTL 和停止回报已存在 | 可抽取为通用 supervisor seam；不把 Windows 的 Job Object 当容器/VM边界 |
| `server/mcp_agent.go` | MCP token 绑定 session，brief 不回传 expected flag/probe 原文 | 隔离执行器继续只传会话能力，不把答案下发给 Worker |
| `deploy/runner/docker-compose.runner.yml` | 已有 internal/egress runner 拓扑和固定模型 forwarder 样板 | 复用网络/发布约束，但新增每运行实例管理，不直接复用整套业务容器 |
| 宿主前置 | 规划期已发现 Docker 与 Hyper-V 能力，非发布证据 | 执行前重新预检版本、权限、内存与磁盘；CI 不继承该结论 |

### Key Technical Decisions

- KTD1. **统一 `ExecutionBackend` 合同，后端只负责环境生命周期**：控制面继续拥有 Task/Session/Lease/MCP/Probe；后端提供 prepare/start/attach/stop/collect/destroy/status 能力，不能在后端内裁决 flag 或改变 task_scope。
- KTD2. **独立管理器、控制面与 Worker 分权**：`cmd/ctftutor-executor/` 是唯一接触 Docker/Hyper-V 控制接口的受信宿主进程，主动连接平台；网页后端不承载该权限。管理器设备凭据不进入 Worker，Worker 只获得单运行能力，不获得管理 socket、数据库 DSN 或宿主路径。
- KTD3. **Docker 后端每运行一个容器**：容器从版本固定的 Worker 镜像启动，使用专属只读基础资源和专属可写工作区；Compose 仅作为基础服务/发布样板，不能通过挂载 Docker socket 实现动态管理。
- KTD4. **Hyper-V 后端每运行一个第二代 Linux VM**（session-settled: user-approved — chosen over Linux VM per task or shared VM pool: one VM per attempt gives the clearest cleanup and cross-run boundary）：使用只读基础 VHDX 的独立差分盘，VM 名称、VHDX、网络端点和制品目录均绑定 session/epoch，销毁后不复用运行盘。
- KTD5. **网络策略在执行环境外强制实施**：容器通过 internal 网络和精确出口服务；VM 通过专用虚拟交换/网关或等价外部策略限制模型、MCP 与题目目标，不能仅在 guest 内写 iptables 或仅依赖 prompt。
- KTD6. **输入输出采用能力引用而非宿主挂载**：题面和白名单附件通过一次性运行输入传输；输出只回传事件、脱敏摘要和受限制品引用；expected flag、probe spec、answer 附件和业务数据永不进入运行环境。
- KTD7. **严格后端选择与清理状态**：隔离后端不可用、预检失败或清理失败时阻断该后端；不自动选择更弱后端。`cleanup_failed` 是执行器健康门，不得只写成 session 的 `failed`。
- KTD8. **首期 Hyper-V 是 Windows 主机适配，不是跨平台承诺**：Windows 主机上做真实 VM 门禁；Linux/CI 环境可执行合同和纯逻辑测试，但 Hyper-V 专属门禁只能标为 not_run/blocked，不能计为通过。

### High-Level Technical Design

```mermaid
flowchart TB
  UI[平台 UI/API] --> ADMIT[统一 admission 与 lease]
  ADMIT --> MGR[受信执行器管理器]
  MGR --> SELECT{显式 backend}
  SELECT -->|container| CT[一次运行一个 Docker 容器]
  SELECT -->|linux_vm| VM[一次运行一个临时 Hyper-V Linux VM]
  CT --> WORKER[隔离 Worker]
  VM --> WORKER
  WORKER -->|受限能力| MCP[会话 MCP]
  WORKER -->|精确出口| MODEL[模型出口]
  WORKER -->|授权目标| TARGET[题目目标]
  WORKER -->|事件/制品引用| ADMIT
  ADMIT --> JUDGE[外部确定性探针裁决]
  JUDGE --> ADMIT
  MGR --> CLEAN[停止/清理/销毁证明]
```

```mermaid
sequenceDiagram
  participant P as 控制面
  participant M as 执行器管理器
  participant E as 容器或临时VM
  participant W as 隔离Worker
  participant J as 外部裁决面
  P->>P: Admit session + epoch
  P->>M: prepare backend + capability grant
  M->>E: create isolated instance
  M->>E: apply network/file policy
  M->>W: start CLI with run input
  W->>P: lease + sanitized events
  W->>P: session MCP calls
  P->>J: run deterministic probe
  J-->>P: checkpoint result
  P->>M: stop on terminal/cancel/lease loss
  M->>E: verify process/network/write quiescence
  M->>E: destroy instance and run disk
  M-->>P: cleanup evidence
```

```mermaid
stateDiagram-v2
  [*] --> Preparing
  Preparing --> Blocked: prerequisite/policy/resource failure
  Preparing --> Starting: instance created
  Starting --> Running: worker admitted and lease active
  Starting --> CleanupFailed: partial creation cannot be cleaned
  Running --> Stopping: cancel/timeout/lease loss/exit
  Stopping --> Closed: process, network and writes stopped
  Stopping --> CleanupFailed: destroy or evidence failure
  CleanupFailed --> Paused: backend stops receiving new runs
  Closed --> [*]
  Blocked --> [*]
```

### System-Wide Impact

- **Control plane**：新增执行位置和环境引用，保留 owner/epoch/MCP token/seq 去重；所有路由必须继续按 task owner 返回 404 隐藏越权资源。
- **Persistence**：新增运行环境与清理证据账本，不能把 Docker/Hyper-V 名称或宿主路径作为可重放凭据；schema 迁移必须幂等。
- **Security**：管理器权限、网络出口、输入附件、制品和裁决数据形成四条独立边界；MCP 成功不再被解释为原生 shell 已受限。
- **Operations**：基础 Docker 镜像、Linux VM 基础 VHDX、虚拟交换/网关和清理残留都需要版本与磁盘预算；Hyper-V 门禁只能在 Windows 主机执行。
- **Agent parity**：Claude/pi 仍由各自事件驱动解析；执行器不改变客户端协议，不允许用退出码替代确定性裁决。

### Risks & Dependencies

- Hyper-V 创建/启动/销毁、差分盘和虚拟网络策略尚未在本仓库实现或实跑；实施前必须确认非管理员用户的最小授权、虚拟交换机方案和 Linux guest 启动方式。
- VM 基础盘、差分盘与制品增长必须纳入宿主剩余空间预检；资源上限与并发 1 是启动门禁，不是性能优化项。
- Docker 容器边界依赖宿主内核、镜像和挂载策略，不能达到 VM 的同等级结论；验收报告必须分后端写。
- VM 外部网络强制策略是主要实现风险；若只能在 guest 内配置网络，R5/R10 不满足，VM 后端保持 blocked。
- 清理失败可能留下 VHDX、虚拟网卡、容器和端口；必须有独立残留扫描和后端熔断，不能依赖定时清扫掩盖失败。
- Windows/Hyper-V 专属代码无法在 Linux CI 运行；非 Windows 结果只能证明协议与纯逻辑，不证明 VM 生命周期。

### Alternatives Considered

- **只扩展现有 Windows 连接器**：保留为可信模式，但不能阻止宿主 CLI 自带 shell 和网络访问，不满足本计划的隔离目标。
- **只使用 Docker runner**：实现成本最低，但无法提供本计划要求的 VM 级隔离对照，且不能用容器证据覆盖 VM 路线。
- **QEMU + WHPX**：技术上可在 Windows 上硬件加速 Linux guest，但会引入新的 VM 进程、磁盘、网络和生命周期适配；当前 Hyper-V 管理模块已可用，首期不增加该分支。
- **Firecracker/microVM**：更适合 Linux/KVM 宿主；本机当前只确认 Windows Hyper-V 条件，未确认可用的 Linux KVM 宿主，因此延期。

### Documentation / Operational Notes

- 更新 `docs/architecture.md`：把 Windows 连接器标为可信宿主，把 container/linux_vm 标为隔离后端，并明确两者的证据不可互换。
- 更新 `docs/deploy.md` 与新增执行器手册：记录基础镜像/VHDX、资源预算、预检、启动、取消、清理失败和残留处理；不写入凭据或本机秘密路径。
- 新增脱敏 checkpoint，记录源码 SHA、Worker 镜像、基础 VHDX 指纹、Hyper-V/Docker 版本、策略摘要和每个门禁结果。
- `.context/PROJECT_STATE.md` 只保留当前阶段、阻塞和验收链接；详细证据归 checkpoint，运行过程不复制到热状态。

---

## Implementation Units

### U1. Define Execution Backend And Environment Ledger

- **Goal**：建立 container/linux_vm 两种后端共用的运行环境合同、状态和 owner/epoch 关联。
- **Requirements**：R1–R4, R8, R10；**Dependencies**：无。
- **Files**：修改 `db/schema.sql`、`db/agent_lease.go`、`server/agenthub_dispatch.go`；新增 `db/execution_environments.go`、`db/execution_environments_test.go`、`server/execution_backend.go`、`server/execution_backend_test.go`。
- **Approach**：环境记录绑定 session、epoch、backend、实例标识、资源预算、策略摘要、cleanup 状态和证据引用；创建、关闭和清理均以 owner+epoch fencing；保留已有 server_local/windows_connector 行为。
- **Test scenarios**：
  1. 同一 session/epoch 重放创建请求返回同一环境，不产生第二实例。
  2. 旧 epoch 的事件、停止或清理回报不能修改新环境或关闭记录。
  3. 未知 backend、缺少资源预算和跨 owner 查询分别拒绝并隐藏资源存在性。
  4. cleanup_failed 环境使同一后端暂停领取新运行，但不影响历史运行浏览。
- **Verification**：独立 PG 测试证明幂等、归属、fencing 和状态转移；现有 server_local/windows_connector 回归不改变。

### U2. Build The Trusted Executor Manager Boundary

- **Goal**：把 Docker/Hyper-V 控制权限限制在受信管理器内，Worker 不接触管理 socket 或数据库。
- **Requirements**：R4, R8–R10；**Dependencies**：U1。
- **Files**：新增 `cmd/ctftutor-executor/main.go`、相邻入口测试、`executor/manager.go`、`executor/manager_test.go`、`executor/policy.go`、`executor/policy_test.go`；仅必要时修改 `.gitignore` 与部署配置。平台端协议接线归 U6。
- **Approach**：定义 prepare/start/stop/collect/destroy/status 接口和能力令牌；管理器只接受结构化 backend 请求，不接受自由 shell；所有宿主路径、镜像、VHDX、交换机和资源参数来自版本化策略，不能由网页任意下发。
- **Test scenarios**：
  1. 管理器拒绝未登记镜像、VHDX、路径、网络策略和资源值。
  2. Worker 配置不含 Docker socket、Hyper-V 管理凭据、数据库 DSN 或裁决数据。
  3. 管理器崩溃或请求超时后环境进入可恢复的 stopping/cleanup_failed，而非假装 closed。
  4. 重复 stop/destroy 幂等，未知实例标识不能操作其他运行。
- **Verification**：结构化参数、权限边界和管理器状态测试通过；不以“进程能启动”替代权限证明。

### U3. Implement Per-Run Docker Backend

- **Goal**：为每次运行创建独立 Docker Worker 容器，并执行文件、网络、资源和清理合同。
- **Requirements**：R2–R7, R8–R12；**Dependencies**：U1, U2。
- **Files**：新增 `executor/docker_backend.go`、`executor/docker_backend_test.go`、`deploy/executor/docker-worker.Dockerfile`、`deploy/executor/docker-policy.yml`、`scripts/verify-container-isolation.mjs`、`scripts/verify-container-isolation.test.mjs`。
- **Approach**：从固定 Worker 镜像创建单运行容器；只读挂载允许的基础资源，运行工作区独立；网络接入 internal/精确出口，不挂 Docker socket、业务 data、skills 可写目录或宿主客户端配置；退出后先取受限制品再停止、删除容器和工作区。
- **Test scenarios**：
  1. 两次运行拥有不同容器、工作区、profile 和制品命名空间。
  2. 容器内原生 shell 读取业务数据库、宿主配置、答案角色附件和任务外路径均失败。
  3. 未授权目标、未授权端口和模型出口分别失败，合法 MCP 与回环 fixture 仍成功。
  4. 假 CLI 派生后代、监听端口和持续写入，取消/超时后均消失。
  5. 容器创建、启动、网络应用或清理任一步失败时零模型调用且状态可定位。
- **Verification**：在独立 compose 项目实际运行正负向 smoke；报告容器 ID、镜像摘要、挂载和网络摘要，不上传秘密。

### U4. Prepare Hyper-V Linux VM Image And Resource Policy

- **Goal**：建立可版本化、只读、可启动的 Linux 基础 VHDX 和临时运行盘策略。
- **Requirements**：R5, R6, R8, R12；**Dependencies**：U2。
- **Files**：新增 `deploy/executor/vm/README.md`、`deploy/executor/vm/policy.yml`、`deploy/executor/vm/cloud-init/` 或等价 guest 初始化目录、`scripts/check-linux-vm-prerequisites.ps1`、`scripts/check-linux-vm-image.mjs`、`scripts/check-linux-vm-image.test.mjs`。
- **Approach**：基础 VHDX 只读保存 Worker、工具版本和 guest 初始化能力；每次运行创建差分盘和唯一 VM 标识；预检 Hyper-V、管理员/Hyper-V Administrators 权限、内存、磁盘、基础镜像指纹、Linux guest 启动方式和可用网络策略；不在本单元开放真实 CLI。
- **Test scenarios**：
  1. 缺少 Hyper-V、基础 VHDX、资源空间或 guest 启动配置时预检明确 blocked。
  2. 基础 VHDX 指纹变化、差分盘路径越界和已存在同名实例均拒绝。
  3. 两个 session 创建不同差分盘和 VM 标识，任何一个实例不能读取另一个运行盘。
  4. Linux/CI 环境只运行纯逻辑检查，Hyper-V 专属用例明确 not_run，不计为 passed。
- **Verification**：Windows 主机上完成一次无模型、无真实目标的 VM 启动与 guest readiness smoke；保存版本、指纹和资源摘要。

### U5. Implement Per-Run Hyper-V Linux VM Backend

- **Goal**：将一次 session/attempt 映射到一台临时 Linux VM，并实现外部停止、销毁和清理证明。
- **Requirements**：R2–R12；**Dependencies**：U1, U2, U4。
- **Files**：新增 `executor/hyperv_backend.go`、`executor/hyperv_backend_windows.go`、`executor/hyperv_backend_test.go`、`scripts/verify-linux-vm-isolation.ps1`、`scripts/verify-linux-vm-isolation.test.mjs`；修改 `cmd/ctftutor/main.go` 与部署配置。
- **Approach**：使用受信管理器调用固定 Hyper-V 操作封装；实例使用独立差分盘和专用网络策略；输入通过 guest 受限通道写入，输出经受限回传通道导出；停止时先撤销能力，再停止 VM、确认 guest/端口/写入静默，最后删除 VM、差分盘和临时网络资源。
- **Test scenarios**：
  1. Covers AE1：重复运行不复用旧 VM、差分盘、profile 或制品。
  2. Covers AE2/AE3：guest 原生 shell 不能读取平台 DB、宿主配置、答案附件或绕过网络策略访问未授权目标。
  3. Covers AE4：假 CLI 的后代、监听端口和持续写入在取消、超时、丢租和管理器退出后消失。
  4. VM 启动后 guest readiness 超时、网络策略失败、输入回传失败和销毁失败分别产生 blocked/cleanup_failed，不能记 passed。
  5. VM 后端不可用时不会自动改用 container、server_local 或 Windows connector。
- **Verification**：Windows Hyper-V 实机分别收集启动、网络拒绝、文件拒绝、取消和销毁证据；任何无法证明外部网络强制或彻底清理的门禁保持 blocked。

### U6. Connect Isolated Workers To Existing Run And MCP Contracts

- **Goal**：让容器和 VM Worker 使用现有 Claude/pi 驱动、lease、事件、MCP 和确定性 probe，而不把裁决面移入隔离环境。
- **Requirements**：R2, R5–R9, R11, R13；**Dependencies**：U1–U5。
- **Files**：修改 `server/agenthub_dispatch.go`、`server/agenthub_connector_runs.go`、`server/mcp_agent.go`、`db/agent_lease.go`；新增 `server/isolated_run_dispatch.go`、`server/isolated_run_dispatch_test.go`、`executor/run_protocol.go`、`executor/run_protocol_test.go`。
- **Approach**：管理器主动领取运行，设备凭据留在宿主；Worker 仅获得会话能力。复用一次性载荷、session/epoch、事件 seq、MCP token 和终态 fencing；环境终态与裁决终态分开。控制面不得因此新增任意 URL fetch 或宿主命令执行接口。新增相邻前端类型/store/连接表单与派题状态组件测试，明确选择 backend 并显示 blocked、stopping、cleanup_failed；沿用 HTTP adapter/Windows 连接路径。
- **Test scenarios**：
  1. 容器和 VM 各自完成假 CLI → MCP → probe → 事件 → 终态闭环。
  2. 无 token、旧 epoch、终态 token、跨 session 和跨 owner 调用均返回既有隐藏/拒绝语义。
  3. 错误 flag、退出码 0、客户端 settled 事件没有当前 probe 证据时均不通过。
  4. 取消发生在环境创建后、CLI spawn 前和运行中时，不产生迟到有效写入或新 spawn。
  5. 进程结束但环境未清理时，UI/账本显示 cleanup_pending/cleanup_failed，而不是 completed。
- **Verification**：独立 PG 与假执行器测试证明两种 backend 共用运行语义；MCP、probe 和越权回归均有真实请求链证据。

### U7. Add Negative Isolation And Resource Acceptance Suite

- **Goal**：分别证明容器与 VM 的文件、网络、生命周期和资源边界，避免把静态检查或 MCP 成功当作隔离证明。
- **Requirements**：R4–R13；**Dependencies**：U3, U5, U6。
- **Files**：新增 `executor/isolation_e2e_test.go`、`server/isolated_run_e2e_test.go`、`scripts/verify-isolated-backends.mjs`、`scripts/verify-isolated-backends.test.mjs`；复用 `deploy/runner/e2e/fake-cli.mjs` 并按需新增 fixture。
- **Approach**：测试矩阵明确标注 backend、host platform、network fixture、input category、expected outcome；正向测试验证合法 MCP/model/fixture，负向测试验证宿主文件、DB、答案、未授权网络、跨任务工作区和取消后副作用；任何整组 skip 都阻断对应 backend。
- **Test scenarios**：
  1. Covers AE1–AE3：跨运行读写、原生 shell 绕过、裁决数据读取和未授权网络全部分别失败。
  2. Covers AE4：后代、端口、持续写入和残留工作区在各种终止原因后均不可见。
  3. Covers AE5：资源不足、预检失败和清理失败有准确状态且零模型调用。
  4. Covers AE6：报告分别列 container/linux_vm 结果，不允许汇总成单一绿灯。
- **Verification**：每个 backend 记录 PASS/FAIL/SKIP/blocked、实例身份、源码/镜像/VHDX 指纹和脱敏失败原因；独立数据库不可达或测试全 skip 时退出失败。

### U8. Package, Document And Gate Authorized Live Runs

- **Goal**：维护者能准备、验证、停止和清理两种隔离执行器，并能明确知道哪些真实运行仍未授权或未证明。
- **Requirements**：R1, R8–R13；**Dependencies**：U1–U7。
- **Files**：修改 `docs/architecture.md`、`docs/deploy.md`、`docs/index.md`、`deploy/runner/README.md`、`.context/PROJECT_STATE.md`；新增 `docs/checkpoints/isolated-execution-backends.md`、`docs/playbooks/isolated-execution.md`、`scripts/build-isolated-worker.sh`、`scripts/verify-isolated-release.mjs`。
- **Approach**：先交付无模型和回环 fixture；真实 Claude/pi、外部 provider、固定评测和任何远程目标都单独记录当次授权；文档写清宿主可信模式、容器隔离结论、VM 隔离结论和各自未证项，不把旧 runner 或 Windows 连接器证据借作新后端证据。
- **Test scenarios**：
  1. 无 provider/无真实凭据时健康检查可用，但两个隔离后端的真实模型运行明确 blocked。
  2. 新检出或打包产物能核对源码、Worker 镜像、基础 VHDX、策略和宿主能力身份。
  3. 停止、重启和清理失败手册步骤能定位残留容器、VM、VHDX、网络端点和临时制品。
  4. 文档门禁、架构落点和 checkpoint 互相链接，热状态只保留摘要。
- **Verification**：完成 Docker 与 Windows Hyper-V 两套发布/验收清单；真实调用未授权时记 blocked，不影响无模型代码验收，但阻断整体 accepted。

---

## Verification Contract

| Gate | 入口 | 放行条件 |
|---|---|---|
| V1 合同与账本 | `db`/`server` 独立 PG 测试、执行器纯逻辑测试 | backend/环境状态、owner/epoch、幂等、清理失败门禁通过，非整体 skip |
| V2 Worker 构建 | Worker Dockerfile、基础 VHDX 检查脚本、版本清单 | 镜像/VHDX/策略身份可对账，无秘密和旧实例依赖 |
| V3 Docker 实机 | 独立 runner compose、容器隔离脚本与假 CLI | 正负向网络/文件/生命周期 smoke 通过，残留为零 |
| V4 Hyper-V 实机 | Windows Hyper-V 预检、VM 启动/停止/销毁脚本 | 每次运行独立 VM，网络/文件拒绝和清理有实证；Linux/CI SKIP 不计通过 |
| V5 运行闭环 | 假 CLI → session lease → MCP → probe → events → cleanup | container 和 linux_vm 各有独立闭环，错误 flag 不通过，迟到写入被拒 |
| V6 竞态与失败 | 创建/取消/租约/崩溃/资源不足/清理失败注入 | 零重复 spawn、无孤儿、无静默降级，cleanup_failed 熔断有效 |
| V7 页面与文档 | 前端类型/静态导出、真实浏览器、文档门禁 | 执行位置和 blocked/cleanup 状态可见，旧连接路径不回归 |
| V8 授权真机 | 当次授权后的 Claude/pi 与固定回环题 | 输入→session→事件→probe→清理可回溯；未授权或未证项保持 blocked |

执行沿用 `docs/architecture.md` 的独立测试库和 PASS/FAIL/SKIP 规则。不能用 Docker 路线的通过替代 Hyper-V 路线，也不能用 Windows 连接器或旧 runner 的历史证据替代本计划的执行器证据。

---

## Definition of Done

- R1–R13、F1–F3、AE1–AE6 均有对应实现单元和可判定验证证据。
- Docker 与 Hyper-V Linux VM 均支持每次运行独立实例、独立工作区、受限网络、取消/超时/丢租停止和清理状态；任一后端未证明时不写成双后端通过。
- 控制面仍使用既有 session/lease/MCP/probe 语义，expected flag、probe spec、answer 附件、数据库凭据和宿主个人配置不进入 Worker。
- 资源预检、管理器权限、清理失败熔断和禁止静默降级均已落地；失败不会消耗未经授权的模型额度。
- Windows 连接器继续明确标为可信宿主执行，不被本计划错误升级为隔离执行器。
- 发布清单、checkpoint、架构、部署手册和热状态 owner 清楚，文档通过 `node scripts/check-docs.mjs` 与 doc-keeper lint。
- 临时容器、VM、差分盘、虚拟网络端点、运行配置副本和测试夹具均已清理；不留下未登记的秘密或生成物。

---

## Sources And Research

- 本地实现：`db/agent_lease.go`、`connector/protocol_runs.go`、`connector/client_runs.go`、`connector/serve_loop.go`、`server/mcp_agent.go`、`server/agenthub_connector_runs.go`、`deploy/runner/docker-compose.runner.yml`。
- 既有计划：`docs/plans/2026-11-19-solve-run-dual-mode.md`、`docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md`、`docs/plans/2026-11-20-0002-feat-windows-agent-connector-plan.md`。
- [Microsoft Hyper-V：创建虚拟机的前置条件与 PowerShell 生命周期](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/create-a-virtual-machine-in-hyper-v)：确认 Hyper-V、管理员/Hyper-V Administrators、内存、磁盘、虚拟交换机和 Linux 安装介质是 VM 前置条件。
- [QEMU WHPX 官方文档](https://www.qemu.org/docs/master/system/whpx.html)：确认 WHPX 是 Windows 上第三方 VMM 的硬件加速后端；本计划将其作为可行但暂不采用的替代路线。
- [Firecracker Getting Started](https://github.com/firecracker-microvm/firecracker/blob/main/docs/getting-started.md)：确认 Firecracker 需要 Linux KVM 与 `/dev/kvm`；本机规划首期未采用该宿主路线。
- 宿主版本、权限、内存与磁盘必须在执行前重新预检，不能把规划期发现当作发布证据。
