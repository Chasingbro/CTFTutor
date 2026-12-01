---
title: Worker 配额、多题准入与隔离边界 - Plan
type: feat
date: 2026-11-26
artifact_contract: ce-unified-plan/v1
product_contract_source: user-request-and-isolated-planner-worker
execution: code
---

# Worker 配额、多题准入与隔离边界 - Plan

## Goal Capsule

- **Objective**：多道题并行时不超卖受管机器资源，用户能理解每个 worker 获得的预算、共享范围和失败影响。
- **Means**：worker 调度预算 + 每运行 OS 上限 + 容量域原子预留；保留一运行一个容器/VM。
- **Authority**：AGENTS.md 的安全边界优先；[统一协作主计划](2026-11-23-1010-feat-isolated-planner-worker-plan.md)继续拥有 planner/MCP/模型中继及运行语义。本文只拥有资源配额、多题准入和 worker 隔离边界。
- **Execution profile**：仅规划；实施另建工作树，单一交付，U1–U6 依赖推进；不授权启动实例、改系统权限、调用模型、提交或发布。
- **Stop conditions**：未知存活资源、容量账不一致、无法撤销执行权或清理未确认时停止新准入，不能按租约到期猜测资源已消失。

---

## Product Contract

### Summary

每个 worker 有可执行的模型/工具预算与明确的 CPU、内存规划份额；OS 资源硬限制施加于整个运行环境。多个题目通过同一容量域竞争运行名额及资源，超限明确拒绝，不先授权再隐式等待。共享环境不承诺 worker 间抵抗恶意代码的安全隔离。

### Problem Frame

主计划定义了 N 个 worker 共享一个环境，却没有给出 N 与资源的准入关系。当前执行器串行处理运行，但平台没有相应的跨题总量预留，多个执行器进程也可能重复消费同一机器容量。同 UID、同进程的 slot 无法单独实施可靠的 CPU/RAM 硬上限，单个 worker 耗尽内存可能影响整轮。

前一轮解释中的两点需要纠正：worker 间不隔离已经是主计划的明确取舍，不是漏写一个开关；执行器串行也不代表系统已有完整排队机制，已授权请求可能在等待中消耗期限。

### Requirements

- R1. 保留一运行一个独立环境；同题不同运行不共享可写状态，同轮 worker 属同一信任域。
- R2. UI/API 分开显示 worker 调度预算、运行 OS 上限、容量域总量；禁止把内存估算或上下文取消称作进程硬隔离。
- R3. worker 数在 admission 时校验并冻结，不得由 manifest 静默截小；不满足资源时拒绝，不能偷偷降级。
- R4. 每个 slot 强制模型调用/token、活动工具数、工具时限及接收输出上限；CPU/RAM 为调度规划份额，不保证 worker 独占或不超过该份额。
- R5. 同一容量域的 Docker/VM/多个执行器共用总资源账；同时校验后端容量、单用户活跃运行数和执行器运行数。
- R6. 预留必须与运行登记幂等绑定；preparing、starting、running、stopping、cleanup_failed 及失联未核实的运行均占容量。
- R7. 容量不足返回稳定原因，不创建活跃 session、启动授权或计费预算；已接受运行不靠无界队列等执行器。
- R8. 容量仅在未发生 spawn 的可证明撤销，或实例/工作区清理确认后释放；重复通知只释放一次。
- R9. Docker 支持有界多运行，默认仍为 1；显式配置并验收后可设 2。当前固定 IP/MAC 的 VM 后端仍最多 1，不伪装支持多 VM。
- R10. slot 的工作目录和会话按意图区分，共享成果走显式目录；这是防误操作约定，不是同 UID 下的文件访问控制。
- R11. OOM、协议损坏、slot 无法停止或共享环境疑似污染时，失败域为整运行；撤销全部能力、停止环境、通知 planner，不承诺其他 slot 不受影响。
- R12. 资源变更、孤儿资源和重启恢复可对账；已有运行固定策略快照，缩容到已占用以下只阻止新准入，不自动杀任务。

### Assumptions And Scope

推荐方案以延续主计划的一运行一环境为前提，不新增 root supervisor、可写 cgroup 挂载、特权容器或 Docker-in-Docker。

“每 worker 配额”在本方案中是应用层硬预算与 OS 资源规划份额的组合。如果用户要求每 worker CPU/RAM 不可突破且相互防攻击，必须另行批准每 worker 同级容器/VM；不能在当前共享架构下假装满足。

本轮不做持久等待队列、公平调度算法、自动扩容、worker 独立 cgroup、VM 地址池、每目录文件系统硬配额或全题型资源画像。容量不足即拒绝是明确产品行为，不是后台静默丢请求。

本文将旧计划“所有后端默认并发 1”细化为“默认 1，Docker 可显式放行有界并发，VM 保持 1”；不修改 ScopeGuard、模型授权或环境生命周期。

---

## Planning Contract

### Evidence And Limits

基线为本次只读观察的 `bc8efa4`；主树有其他会话的平台/VPN/UI 修改，实施前重查，不将主树未提交内容当成本计划改动。

| 代码 | 实际边界 |
|---|---|
| `worker/runtime.go:76` | slot 是同进程 goroutine，无单 slot 内核内存限制 |
| `executor/builtin_worker_runtime.go:121` | effectiveBuiltinSlots 取 manifest 与声明较小值，不是资源准入 |
| `executor/loop.go:102,141` | Serve 同步 RunOne；RunOne 全程持全局锁 |
| `db/execution_environments.go:96` | 校验身份、同后端 cleanup_failed 和幂等；没有总容量求和 |
| `db/executor_runs.go:113` | 按 connector 领取 authorized 行；无容量预留合同 |
| `executor/policy.go:99,120` | Concurrency 默认 1，合法范围 1..8，不代表 runtime 已支持 8 |
| `executor/vm_runtime.go` | 固定 GuestIPv4/MAC，要求 Concurrency=1 |
| `executor/container_worker.go` | memory/cpus/pids 为整个容器；workspace tmpfs 是整体上限 |
| `executor/docker_backend.go` | bind 工作区没有因 DiskBytes 声明而获得磁盘硬配额 |

Docker 官方说明：[Resource constraints](https://docs.docker.com/engine/containers/resource_constraints/)。CPU quota 与 memory 限制属于容器 cgroup；memory-swap 等于 memory 可禁 swap，CPU shares 不是独占资源保证。

VM 差分盘受父盘虚拟容量、存储容量和文件系统约束，不是“无限增长”，但也不能把请求里的 DiskBytes 直接称为已实施硬上限；当前脚本未将每运行请求转换为独立盘配额。

### Alternatives

| 方案 | 能实现什么 | 代价与选择 |
|---|---|---|
| 应用预算 + 环境硬上限 | 防受管容量超卖、约束正常 worker、明确共享失败域 | **推荐**，保持主计划与当前执行器，无新增特权 |
| 同环境内子 cgroup/独立 UID | 可对进程组限 CPU/RAM，隔离仍不等于 VM | 需可信管理权限和真实 cgroup 委派；当前 goroutine slot 必须拆进程，不作为本轮捷径 |
| 每 worker 同级容器或 VM | 独立 OS 配额，容器/VM 等级的 worker 隔离 | 改变一运行一环境和共享工作区，需新授权；不是实现细节替换 |

### KTD1. Worker Resource Profile

策略添加版本化 `worker_profile` 与 `runtime_overhead`；这是拟新增字段，实施由 U1 定义。

- worker_profile：cpu_millis、memory_planning_bytes、scratch_planning_bytes、max_model_calls、max_model_tokens、max_active_tools、tool_timeout、max_output_bytes。
- runtime_overhead：supervisor、控制中继和 tmpfs 占用预算；不同后端独立配置。
- 模型额度由现有模型中继服务端按 slot 与整运行同时扣减，不能只在 guest 判断；工具数/时限/输出由本地 runtime 执行，服务端中继同时限制接收输出。
- 不以进程 RSS 除以 slot 数进行“单 worker 用量”展示；同进程无法可靠归因。显示规划份额与整环境观测量即可。

准入公式：

- `run_cpu_millis >= overhead_cpu_millis + N × worker_cpu_millis`。
- `run_memory_bytes >= overhead_memory_bytes + N × worker_memory_planning_bytes + tmpfs_reserved_bytes`。
- `run_scratch_bytes >= overhead_scratch_bytes + N × worker_scratch_planning_bytes`。
- `1 <= N <= min(policy.max_workers, manifest.max_slots)`，并满足运行模型总预算。

scratch 若由 tmpfs 提供，必须同时计入内存规划，不能将 20 GiB tmpfs 当成 4 GiB 内存环境中的独立 20 GiB 磁盘。workspace、/tmp、/run 的 tmpfs 均须显式 size 并计入总量，不能遗漏默认大小挂载。

公式给出部署容量预算，不声称同一 worker 内存一定低于 planning_bytes。具体画像值由目标工具链实测后登记；首次部署未校准时只允许 N=1，N=2 须完成 U6 资源验收，不在文档编造通用 CTF 内存需求。

### KTD2. Capacity Domains And Atomic Reservations

容量域是管理员登记的物理共享资源边界，不由 worker/请求自行指定。一个 Windows 主机上的 Hyper-V 与 Docker Desktop 若共享机器资源，应登记到同一 host domain；Docker daemon 自身内存上限是该域下额外 backend cap。

- 新增容量域及执行器绑定数据，字段含稳定 domain_id、CPU/RAM 限额、存储池限额、max_running、各后端并发上限、每用户上限、配置 revision。
- 受信管理员绑定 connector→domain/backend/storage_pool，不根据 hostname 自动合并；未登记不允许多题并行。
- 租户可见 API 只返回自己请求的容量结果，不能借错误枚举其他用户运行或机器配置。
- 采用一个平台级容量事务 advisory 锁作为首版串行点。所有准入/释放/域变更先取此锁，再按既定 task→session 锁序，不在持 task 锁后反向申请容量锁。
- `execution_environments` 继续作为运行预留事实源，新增 domain_id、storage_pool、reservation revision、held/released 标记；不另造重复资源计数真相。总量由 held 行求和。
- 锁内同时检查域、backend、connector、user 的名额和 CPU/RAM/存储额度；插入环境、运行及启动授权必须同一事务提交。封装 tx-aware helper，禁止当前自开事务的函数嵌套造成半提交。

保持现有广义 cleanup_failed 熔断，不在本轮悄悄缩小；即使容量域不同，也不借此绕过既有熔断。未来若要按域隔离熔断另议。

硬件余量不是数据库能完全控制的：用户启动其他应用会占用内存。平台限制只保证受管承诺不超卖；执行器 spawn 前再检查后端可用量和宿主安全余量，不能通过停止用户进程腾资源。

### KTD3. No Hidden Queue

首版不新增排队表。

1. 用户提交前看到有效 worker 数、环境资源、容量不足原因。
2. admission 原子预留成功才返回 accepted 与 session；不足返回 409/resource_capacity_exceeded，响应含可重试标记与本请求缺口，不提供虚假等待时间。
3. 页面保留用户选择，用户主动重试；固定评测使用现有 pending attempt，不提前创建已授权运行，重试须有有界退避和批次截止。
4. 重复 request_id 返回同一结果，不能多占容量。
5. accepted 的启动等待设独立期限；超时只能在启动授权原子撤销且未被领取时释放。已 claimed/状态未知需按 KTD5 核实，不依赖时间自行释放。

运行执行时限从 ready/实际执行阶段计算，启动等待和硬总截止分别明确；不得让后台等待悄悄吃掉用户全部解题时限。

### KTD4. Bounded Executor Concurrency

Docker runtime 支持并发运行的上限来源于平台签发预算与本地策略两者较小值，默认 1；验收目标先设 2。不要把本地 policy 值误当成整台机器总额度。

- Loop 的全局锁只保护 ledger 的短读写，不覆盖整个 RunOne；每个 run 有独立 context、事件 seq、lease ticker、能力、错误和清理结果。
- 启动 claim 前先取得本地空闲槽位；收到并发运行不以无界 goroutine 排队。
- 同 connector 仅一个活跃 daemon，通过平台 daemon epoch 与宿主进程锁防止双实例；网络失联后的旧 daemon 不能以新 epoch 继续领取。
- 一个 run 正常失败只结束本 run；cleanup_failed 触发现有后端熔断，停止新 claim，其他活跃 run 继续受控收尾，不直接丢弃 context。
- VM 本轮在整个 host domain（不是每个 connector）最多一个活跃 guest；所有共用该主机的 VM connector 必须绑定同一域，IP/MAC 登记不可重复分配。固定 IP/MAC、地址池及 ACL 并发重设计不在范围。Docker 两题并行、VM 请求正确拒绝第二题都属于完成标准。

### KTD5. Release And Recovery

资源占用持续至物理清理，不以业务终态释放。`blocked` 不等于容量已释放：单独维护 reservation held/released，不为释放额度绕过现有 closed 证据要求。历史 blocked 行按启动授权和实例证据对账，证据不足继续 held，不批量自动清零。

| 状态 | 是否占容量 |
|---|---|
| preparing/starting/running | 是 |
| stopping | 是 |
| cleanup_failed / claimed 后失联 | 是 |
| blocked，已证明从未 spawn 且授权已撤销 | 否，保留业务 blocked，reservation 标 released |
| blocked，但曾 claimed 或存在性不明 | 是，核实物理清理后才 released |
| 未领取且原子撤销启动授权，确认无实例 | 否，仅释放一次 |
| closed 且清理证明完整 | 否，仅释放一次 |

执行器重启先核对 ledger、平台预留与自己标签下的实例，之后才报告健康及开放 claim。发现未知标签实例不随意删除，标为容量未知并阻断该域新准入；已知实例按原安全清理协议操作。label 是筛选线索，不是仅凭名字就删除的授权。

处理取消与 claim 竞态：取授权记录锁判断能否撤销；若 claim 已赢，进入 stopping 并等待执行器证明。不得“超时释放→新运行占槽→旧运行又启动”。

### KTD6. Worker Sharing Boundary

同环境内的 slot 是协作单元，不是互不信任租户。

- slot 会话、意图目录、输出配额与操作 ID 独立；共享成果存放显式 shared 目录，发布通过 rename 避免半写内容被正常同伴读取。
- 限制 SDK 的正常文件路径范围只防误写。同 UID Bash 仍能访问同环境文件、进程；不得承诺 secret-per-slot 或防恶意越 slot。
- 把每意图工具进程及后代纳入可回收范围；仅发 context cancel、kill 单 PID 或看父进程退出不算证明全部后代停止。
- 无法可靠收集后代、发生逃离进程组、OOM 或疑似共享污染时，撤销本轮能力并停止整个环境。不要引入宿主特权换取表面的单 slot 存活。
- capability 的 slot 绑定用于归因与服务端限制，不是同进程恶意代码无法冒用其他 slot 的安全保证；整个 guest 一旦被控制，最坏影响为本运行预算与本题授权范围。

需要相互防攻击的 worker 只能选独立环境架构；本方案 UI 明示“不提供同题 worker 间安全隔离”。

### KTD7. Storage Honesty

worker scratch_planning_bytes 是规划量；普通 bind 子目录没有硬配额，不实施轮询 du 后宣称硬限制。

本轮 Docker 并发路径只开放已核实 workspace 为有界 tmpfs 的 runtime；拒绝无配额 bind workspace 的多题并发配置。tmpfs 内存计入 KTD1，宿主日志/中继输出/制品接收须流式限制写入字节。

VM 容量准入以父盘虚拟容量可产生的最大差分占用、seed 和制品上界保守预留，不使用当前文件大小代表最大增长。无法取得可信上界则该 VM 配置不可准入；不改父盘、不主动缩盘。宿主剩余空间检查仍保留，但不是硬配额证明。

### High-Level Technical Design

```mermaid
flowchart TB
  UI[用户选择 N 和资源] --> CHECK[worker画像与manifest校验]
  CHECK --> CAP[容量域事务锁]
  CAP --> LIMIT{域 后端 执行器 用户容量足够}
  LIMIT -->|否| REJECT[明确拒绝 保留输入]
  LIMIT -->|是| HELD[原子预留和启动授权]
  HELD --> LOCAL[执行器有界运行槽]
  LOCAL --> ENV[一运行一环境 内含 N worker]
  ENV --> STOP[停止与清理证明]
  STOP --> RELEASE[幂等释放]
  ENV --> UNKNOWN[失联或清理失败]
  UNKNOWN --> HOLD[保留占用 阻断新准入]
```

### Relation To Main Plan

本计划不重写主计划的 MCP/模型协议；扩展 worker budget、资源快照及 admission 合同。主计划中的 worker_limit 由静默 min 改为显式验证，单环境模型预算仍生效，额外增加 slot 子额度。

只有本文 U1–U6 经验证后，才把 Docker 的实际并发能力标记为大于 1。配置字段允许 8、测试创建两实例或两 worker 成功，都不能代替两道题的完整并行证据。

---

## Implementation Units

### U1. Resource Contract And Capacity Identity

- **Goal / Dependencies**：冻结字段、校验与能力语义；无前置，覆盖 R1–R5、R9–R10。
- **Files**：修改 `executor/policy.go`、`executor/run_protocol.go`、`executor/builtin_worker_runtime.go`；新增 `executor/resource_profile.go`、`executor/resource_profile_test.go`；修改 `db/schema.sql`，新增 `db/capacity_domains.go` 及测试。
- **Approach**：定义 KTD1/KTD2 字段和 revision；CPU 使用整数 millicores，避免浮点额度比较；旧 VCPUs 仅在边界显式转换。冻结存储池、域及 executor 绑定，不从 guest 提取身份。
- **Tests**：画像算式、tmpfs 双重归属避免遗漏、整数溢出/负值、N 超 manifest/策略显式拒绝、相同资源域双 connector 不重复登记容量、旧单运行策略兼容或明确迁移错误。
- **Verification**：纯校验及独立库迁移测试通过；字段显示“规划”与“硬上限”不混用。

### U2. Atomic Multi-Task Admission And Release

- **Goal / Dependencies**：跨题总量不超卖，释放可证明；U1，覆盖 R5–R8、R12。
- **Files**：修改 `db/execution_environments.go`、`db/executor_runs.go`、`server/solve_run_admission.go`、`server/isolated_run_endpoints.go`、`server/evaluation.go`；新增 `db/capacity_reservations_test.go`、`server/capacity_admission_test.go`。
- **Approach**：tx-aware helpers 合并运行/环境/授权；容量锁与旧任务锁顺序全调用点核对。fixed evaluation 满容量留 pending，不提前起 session。既有 direct_cli 也经过资源预留，否则可绕过总量。
- **Tests**：两个题争最后名额只有一个获准；同域 Docker/VM 混合不超 RAM；双进程/双 connector 不超卖；stopping/cleanup_failed 仍占用；重复 release 无负账；claim 与取消竞争无旧实例迟到启动；配额不足无模型调用。
- **Verification**：真独立库并发事务验收；不能只用内存 mock。

### U3. Bounded Multi-Run Executor

- **Goal / Dependencies**：Docker 同时两道题，VM 明确单实例；U2，覆盖 R6、R8–R9、R12。
- **Files**：修改 `executor/loop.go`、`cmd/ctftutor-executor/serve.go`、`executor/container_worker.go`、`executor/vm_runtime.go`、`executor/client.go`；新增 `executor/run_scheduler.go`、`executor/run_scheduler_test.go`、`executor/loop_concurrency_test.go`；补现有 loop 测试。
- **Approach**：短锁 ledger + per-run 状态；本地信号量先占槽再 claim；daemon 单实例与 epoch；关闭时等待各 run 有界清理。旧 ledger 迁移只增身份，不擦除不确定记录。
- **Tests**：两个 run 的 seq/lease/cancel 独立；取消 A 不停止 B；并发 ledger 写不丢记录；重启已 claimed 资源保持 held；第三题明确拒绝；VM 第二题不创建实例；清理失败停止新准入。
- **Verification**：race 与真 Docker 双运行；相同 daemon 身份双启动拒绝。VM 专项按授权环境验证。

### U4. Worker Budgets And Failure Domain

- **Goal / Dependencies**：兑现应用配额，避免虚假 OS 隔离承诺；U1/U2，覆盖 R2–R4、R10–R11。
- **Files**：修改 `worker/runtime.go`、`worker/core.go`、`worker/mcp_tools.go`、`executor/worker_transport.go`、`server/worker_model_relay.go`、`db/run_model_calls.go`；新增 `worker/resource_budget_test.go`、`server/worker_budget_test.go`。
- **Approach**：模型账同时校验 slot 和 run；工具调度限制、超时及输出上限在实际执行边界；工作目录与共享成果路径显式化。OOM/不可确认停止升级整轮，不实现伪 RSS 分摊。
- **Tests**：slot A 预算耗尽不借 B 额度；总预算仍封顶；并行工具超限不启动；输出达到边界即截断/取消且总接收仍有限；两意图目录不误覆盖；孤儿后代触发全环境停止而非错误成功。
- **Verification**：假 provider 确定性额度测试与安全的小进程树测试；不得通过无限 fork/OOM 压垮宿主。

### U5. Storage Preflight And Capacity UI

- **Goal / Dependencies**：用户看清拒绝原因和共享边界；U2–U4，覆盖 R2、R7、R10–R12。
- **Files**：修改 `executor/hyperv_backend.go`、`executor/container_worker.go`、`server/isolated_run_config.go`、`web/src/components/ctf/task-execution-panel.tsx` 及实际统一派题表单；新增 `executor/storage_budget_test.go`、`server/capacity_view_test.go`，前端状态模块补测试。
- **Approach**：KTD7 的后端能力预检；页面展示 N、规划份额、整环境硬限额及容量拒绝；未知用量不填 0。补“共享失败域”提示，不展示他人任务。前端精确表单文件在开工按调用点定位，不另造平行面板。
- **Tests**：bind 无配额拒绝多题；tmpfs 占 RAM 算式正确；VM 盘上界未知拒绝；容量不足保留表单；取消中不显示容量已释放；不同 owner 无容量侧信道。
- **Verification**：真实浏览器检查选择、拒绝、重试、取消清理；存储上界计算不靠文件当前大小。

### U6. Independent Acceptance And Documentation

- **Goal / Dependencies**：证明多题而非仅多 slot；U3–U5，覆盖全部 R。
- **Files**：新增 `server/capacity_loop_e2e_test.go`；更新 `docs/architecture.md`、`docs/deploy.md`、现有协作 checkpoint 和热状态。
- **Scenarios**：
  1. 两题各一环境，每题两个 slot；域容量恰好允许两题，第三题无 session/授权，释放后可重试。
  2. A 取消但清理延迟，容量仍 held，B 持续运行；A closed 后只释放一次。
  3. executor 强制退出后平台保持占用，恢复核对实例后才开放新请求。
  4. 一个 worker 超预算、进程停不干净或模拟 OOM 事件触发既定失败域，不发生跨运行污染。
  5. VM 单运行与 Docker/VM 共域 RAM 总量验证；不以 Docker 结果替代 VM 证据。
- **Verification**：固定假 provider，独立库，受控限时子进程；只在用户授权资源范围内启动真实实例，不调用付费模型。

### Execution Order And Ownership

U1→U2；随后 U3 与 U4 可在独立工作树并行，须先冻结协议且不共享文件写入；U5→U6 串行。schema/协议由 U1 单一 owner，数据库准入由 U2 单一 owner；后续发现字段不足先回主控，不自行各加一套。

---

## Verification Contract

以下供实施期执行，本轮不运行代码测试。

- `go test ./db/ ./server/ ./executor/ ./worker/ ./cmd/ctftutor-executor/ -count=1`：独立 test/e2e 库，分别报告 PASS/FAIL/SKIP。
- `go test -race ./executor/ ./worker/`：检查并行 ledger/context/seq，不把无 race 当作跨进程一致性证明。
- `server/capacity_loop_e2e_test.go`：真 Docker 双题、第三题拒绝、延迟释放、恢复；VM 独立授权专项。
- 页面：使用当前前端 check/typecheck/build 入口，再实际浏览器操作；读 web/AGENTS.md，不假设包管理器。
- 文档：`node scripts/check-docs.mjs`、doc-keeper lint、`git diff --check`。

证据包含源码/未提交范围、域/策略 revision、运行及 slot、资源请求/held 总量、实际实例、启动/停止/释放时序和清理证明。不得写凭据正文；外部进程造成的剩余资源变化单列，不算账本超卖。

## Definition of Done

- 三层额度可区分并兑现，CPU/RAM 规划份额不标为 slot 硬上限。
- 真正两题并行、资源总量原子预留、第三题拒绝、取消清理后释放、失联保留额度全部有证据。
- 同域多执行器不能双花容量；VM 限制真实显示；无未声明排队。
- 同轮 worker 共享风险、工作目录和升级整轮失败策略有 UI 与测试覆盖。
- 不新增特权/cgroup 写权限，不改变一运行一环境及目标授权边界。
- 旧主计划新增条款以本文为唯一 owner，通过导航链接关联；未验收不修改已交付结论为“容量隔离已完成”。
