---
title: 平台 Planner 与隔离 Worker 统一解题 - Plan
type: feat
date: 2026-11-23
artifact_contract: ce-unified-plan/v1
product_contract_source: session-approved-split-planner-worker
execution: code
---

# 平台 Planner 与隔离 Worker 统一解题 - Plan

## Goal Capsule

- **Objective**：用户统一派题、查看平台规划与隔离 worker 的协作过程，分别选择两种厂商模型，并能取消运行、确认资源已回收。
- **Means**：平台 planner + 运行专属容器/VM 内的完整 LLM worker；复用现有运行与裁决链（KTD1–KTD3）。
- **Authority**：根 AGENTS.md 优先；[隔离后端计划](2026-11-20-1312-feat-isolated-execution-backends-plan.md)拥有隔离硬边界；本文拥有分离式协作、MCP 和模型中继合同。
- **Execution profile**：一份交付，U1–U8 按波次实施（见 Execution Waves）；从 master 另开工作树。本文不是实施、实例启动、付费调用、重启、提交、合并或发布授权。
- **Ownership**：实现、独立验证、单一收尾；accepted 仅用户确认。
- **Stop conditions**：出现宿主执行、跨题访问、答案/key 泄漏、旧租约调用或假清理，停止后端及付费验证。

---

## Baseline And Execution Context（2026-11-23 只读核实）

- **实现基线 = master `6837b83`**。当前主树分支 `test/hyperv-real-cli-acceptance`（`5cb16ec`）相对 master 0 领先 / 11 落后：U9–U13 真实客户端验收已合入 master，master 另含 009 鉴权加固与 UI 精修。**不从当前 test 分支切实现树**。开工时若 master 已前进，以最新 master 复核本表证据行号。
- **本计划文件未提交**（untracked）。执行启动时按并行树约定用 `shutil.copyfile`+sha256 比对复制到新树，随功能分支首个提交入库；不用 stash/checkout 搬改动。
- **主树未提交改动属其他会话，禁止触碰**：`.context/PROJECT_STATE.md`、`.gitignore`（`/.eval/`）、`docs/index.md`（登记两份新计划）、`platform/spec/presets/ctfd.json`（Content-Type）；untracked `.zcode/`、`web/pnpm-lock.yaml`、另一份平台账号 UI 计划（1110）。
- **已有工作树**：`CTFTutor-009`（advisor/009）、`CTFTutor-009-merge`（**占用 master checkout**）、`CTFTutor-pgt-split`。`git worktree add <dir> -b feat/isolated-planner-worker master` 仍可行（新分支不要求 master 空闲）；收尾合并须借 009-merge 树或临时树，不在主树当前 checkout 上 merge。
- **潜在冲突面**：`db/schema.sql`、`server/task_llm.go`、`executor/run_protocol.go`、web CTF 页面与平台账号 UI 计划（1110，仅规划）及 VPN 网关会话（`platform_vpn*`）可能重叠。规则：本计划文件 owner 表内的文件只由对应 U 实现者写；其他会话活跃文件禁触；发现重叠先停手报告主控。
- **能力三分**：下表「已验证事实」是现有能力；Implementation Units 所列新增文件/字段均为拟新增（已 grep 确认无半成品）；真实容器/VM/双厂商/浏览器结论一律需实跑，本文不预支。
- 热状态「U11/U13 待续」已过期：checkpoint 记录 2026-11-23 四格真实客户端与 U13 live 浏览器均 PASS（IPv6 spoof not_run）。由 U8 文档单元刷新，本轮不改他人文件。

---

## Product Contract

### Summary

CTF solve 的两个派题入口进入同一运行服务。协作策略由平台 planner 规划，隔离环境内的 worker 完整运行 LLM—工具循环；直接 CLI 策略保留，但共享 admission、环境与生命周期，不强迫 Claude/pi 模拟内置 planner。

### Problem Frame

内置派题在平台进程运行 planner/worker；外部派题可隔离 CLI，却没有意图、资产和 finding 协作接口，两入口的执行位置及角色语义不一致。

### Key Decisions

- KD1. **平台 planner、隔离 worker**（session-settled: user-directed — chosen over 两者都进容器：规划和数据权威留平台，guest 仅持受限能力）。Governs R1, R4, R6。
- KD2. **worker 保留完整 LLM 循环**（session-settled: user-directed — chosen over 只执行 planner 逐条工具命令：worker 独立完成意图）。Governs R3, R8。
- KD3. **角色可选不同厂商，key 留平台**（session-settled: user-approved — chosen over向 guest 复制 provider key：运行中继能力可限权并撤销）。Governs R7–R9。

### Requirements

**运行与角色**

- R1. solve 两按钮及固定评测共用 admission；协作模式仅启动平台 planner，不能同时启动旧宿主 worker 池。
- R2. 一题的一次运行对应一个新容器或 VM；同轮 N 个 worker 共享环境，重试/恢复建立新运行和环境，不复用旧可写盘。
- R3. worker 完整进行 LLM 循环；先验收并发 1，再验收同环境并发 2，worker 数不等于环境数。
- R4. 平台现有库是意图、资产、fact、finding 和证据的权威；worker 仅经 MCP 领取、读取和回写，不持 DB 凭据及裁决答案。
- R5. 能力绑定用户、任务、session、epoch、owner、期限和用途；意图另有领取代次，停止或换代后拒绝旧调用。
- R6. 隔离模式的 planner 仅规划、查询本题数据及控制 worker；禁宿主 Bash、任意文件/URL 和扩展工具绕行。

**模型与生命周期**

- R7. planner/worker 分别选择现有 LLM profile，可跨厂商、模型和 key；本轮解析结果可追溯且 guest 不可改写。
- R8. guest 只持 worker 模型能力；支持 Stream/Complete、工具调用及压缩，中继不执行模型返回的工具。
- R9. 预先声明调用、token、输出、并发及时限；两角色共享总预算并分别记账，不依赖 guest 自报；无可靠价格不称硬金额上限。
- R10. 仅外部确定性探针能支持 solve done；完成意图、exit=0、planner 宣称成功均不构成通过。
- R11. 保留 steer/kill、用户取消/暂停；停止期拒绝新领取、写入和模型调用，closed 必须有物理清理证据。
- R12. 同一运行展示 planner 轮次、worker/意图、模型、回合、探针、执行环境和清理状态；历史记录不冒充新协作运行。
- R13. ScopeGuard、owner 404、答案脱敏、题目/工具环境分离及不按 worker 提供 URL fetch 等边界不变。

### Acceptance Examples

- AE1. 双 worker 领两个意图，只出现一个环境；同意图竞争只有一个赢家，完成一个意图不销毁全环境。Covers R2–R5。
- AE2. planner 调厂商 A、worker 调 B，调用独立可查；guest 文件、环境和事件无两侧原始 key。Covers R7–R9。
- AE3. finding 落库唤醒 planner；steer 到达下一工具边界，kill 只停止对应意图，其他 worker 继续。Covers R4, R11。
- AE4. 取消后迟到的 finding/complete/模型调用/submit_flag 不改终态，最终实例、网络、配置和目录消失。Covers R5, R10–R11。
- AE5. 正确候选经 probe 才 done；错误候选且 exit=0 仍未解出；队列暂空但 planner 尚在规划时不退出。Covers R3, R10。
- AE6. 旧两按钮进入同一生命周期，协作模式宿主 worker 为零，重复请求不多建环境。Covers R1, R12。

### Scope Boundaries

- **In scope**：solve 统一入口；planner/guest worker；MCP 协作；角色中继；worker 二进制；Docker/Hyper-V 分别接线验收；必要 UI 和部署记录。
- **Deferred to Follow-Up Work**：全题型工具全集、靶机出口/traffic MCP/VPN 联调、远程在线评测、每 worker 不同厂商和跨机扩容、运行期免重启后端重注册。首批真实题仅离线附件与授权本地 fixture。
- **Considered and not built**：不建消息队列、第二套意图 DB 或 solve_runs；不做任意 URL/headers 模型代理；清理失败不自动重派；不把远程 HTTP agent 称本地隔离；不做跨 worker 事实内容哈希去重/节点复用（operation_id 幂等已挡重试重复，重复事实对 planner 可见无害，日后可局部补）。
- pentest、coach、可信 Windows 路径不在本轮重写范围；保留历史查看，不作为 solve 隔离失败后的降级。

---

## Planning Contract

### Existing Evidence（2026-11-23 源码核实，行号对 master 6837b83）

| 落点 | 已验证事实与缺口 |
|---|---|
| `server/engine.go:748-777` | planner+N worker 同启（默认 3），无 planner-only 入口；先例 `runFinalPlannerRound`（engine_timeout.go:232）；恢复 `restoreTaskRuntimes`（server.go:362-391）逐任务 ResetRunningIntents |
| `agent/worker.go` | DB 耦合集中在 :395/:432/:444/:454/:580（assets/graph/constraint/Writes）；纯循环 :469-510 Options、:543-579 Session 可抽；工具经 `AugmentTools`（assembly.go:39）注入 skills/MCP，guest 必须绕开 |
| `server/evaluation.go:482-570` | **确认绕过三条 dispatch**：AdmitCLIRun:513→AttachAttemptTask:524→startCLIProcess:548；取消:321/超时:436/批次截止:371；evaluable 白名单:157-165 需纳 builtin_worker |
| 三条 dispatch | 仅共享 `AdmitCLIRun`（db/agent_lease.go:33-89，task 行锁+client_request_id 幂等）等原语，无统一服务；ErrTaskBusy 互锁同源 |
| `server/task_llm.go:105-147` | 绑定→任务链→全局三级；绑定失效**静默降级**:495-505；`llm_pool_bind_fallback` 可跨 profile 轮询；无快照/版本摘要 |
| `server/mcp_agent.go:143-164` | 7 工具手写 switch；`consumeAgentToken`:88 绑 session/owner/epoch/deadline，**无 audience/scope**；schema 四处手写（含 mcp_server.go:107、executor 两份白名单） |
| `db/exploration.go:1173` | ClaimIntent 裸 UPDATE CAS，**无代次、领取路径不锁意图行**；全仓无 operation_id；NotifyDone/NotifyFinding 为内存去抖（manager.go:1798/1809） |
| `evidence/store.go:177` | 全局 advisory→task 锁→**每次新建节点，无复用/去重**；flag finding 不强制 probe（仅提示词纪律）；多数写路径 `Exec` 非 `ExecContext` |
| `agent/provider.go:85-100` | 三层重试：SDK `MaxRetries`(0→3)/`EmptyResponseRetries`(0→2) 负数关闭；本仓 StreamAttempts 提交前重放默认 2（task_llm.go:403）；compaction summarizer 另有 maxPTLRetries=3/maxStreamingRetries=2（Provider 之上，可见） |
| `agent/compaction.go:85-100` | cold compactor `WithoutCancel`+5min；foldBlock:256-282 写图无 fencing；SDK Session compaction 独立（summarizer 走同一 Provider） |
| `db/llm_usage.go` | 一行=一次调用，无逐 attempt、无预算预留/结算；llmretry 是设置层重试策略非金额 |
| `executor/run_protocol.go:146-150` | kind 仅 claude\|pi；serve.go:37 fixture-only 守卫；真实 client runtime 显式构造；**无 builtin_worker**；MaxRunPromptBytes=256KiB:33 |
| `executor/vm_ssh.go:213-240` | SSH 长驻 session stdio 已被 U12 真实 CLI 证明；bundle 上限只限上传；host pin=Ed25519 公钥比对（vm_seed.go:175-179）；model-forward ACL 3425 属 direct_cli 路径 |
| `server/isolated_run_config.go:15` | 隔离配置仅 env 注入，无 DB 登记/管理入口 |
| Provider 格式 | norma 仅 anthropic/openai/openai-responses 三种 adapter；跨厂商=不同 profile/兼容端点，无 gemini/ollama 专用适配 |

### Key Technical Decisions

- KTD1. **同一运行服务、两种策略**：复用 agent_sessions、execution_environments 和 executor 协议；增加 `execution_strategy=planner_worker/direct_cli`，内置类型为 `builtin_worker`。同步请求校验、连接类型、查询及 UI；旧连接不自动获得协作权限。实现 R1–R3。
- KTD2. **独立规划租约**：executor 继续持 session.execution_owner；运行扩展行保存 planning_owner/epoch/expiry，选唯一 planner。规划写入在同一 DB 事务校验此租约，不只在 Plan 前检查；不接管未清理运行。租约 TTL 30 秒，由独立心跳 goroutine 每 5 秒续租（不依赖规划轮次，长 LLM 轮次不会自我围栏）；过期经 admission 唯一重选；轮次中途过期则本轮中止、以新租约重跑一次，不丢弃已接受意图。实现 R1, R5, R11。
- KTD3. **复用 planner，不启动宿主 worker 池**：保留去抖、触发及完成守卫，新增 planner-only 入口；guest 意图使用远程 kill/steer，普通模式不变。实现 R1, R6, R10–R11。
- KTD4. **SDK 核心与 Store 分离**：抽 worker 的 prompt、Session、压缩、收尾及本地工具装配；宿主适配保持原行为，guest 适配仅 MCP DTO，不构造假空 Store。实现 R3–R4。
- KTD5. **私有版本化模型协议**：显式 messages/system/tools/生成参数 DTO，平台复用现有厂商 adapters（仅 anthropic/openai/openai-responses 三格式，跨厂商经兼容端点）；Stream 用 SSE，Complete 完整返回，不做通用厂商透传代理。实现 R7–R9。
- KTD6. **MCP/model 共用受信管道**：guest stdio 帧经 executor 转固定平台端点；VM 沿严格 host pin SSH。无需开放 guest 到宿主业务端口/厂商，模型与 MCP 分 audience，设备 token 不入 guest。实现 R5, R8, R13。
- KTD7. **profile admission 快照**：显式选择→合法角色绑定→既有任务链/全局解析；快照字段=`profile_id + updated_at + 规范化配置(剔除 key)的 sha256 + format + model`，写入运行扩展行（现仓无任何快照机制，属全新）。显式配置不可用即 blocked；协作模式禁用绑定失效静默降级与 `llm_pool_bind_fallback`，不隐式跨角色或厂商 failover。实现 R7, R9。
- KTD8. **planner 正向工具清单**：仅本题图查询、意图/目标管理、资产/finding 查询和 work-control；禁 Bash、宿主文件、WebFetch/Search、自定义 shell 和任意 MCP 扩展，最终装配后复核。实现 R6, R13。
- KTD9. **先确定性后真实**：fake provider+真 Docker 1 worker→同容器 2 worker→授权双厂商→VM 分别复验；失败不切弱后端。实现 R2–R3, R9–R13。
- KTD10. **schema 单一 owner**：全部新表（collaborative_runs、worker_assignments、run_model_calls、collab_operations 去重）由 U1 一次幂等迁移落定并冻结列名/约束；U2/U4 只写 Go 服务，禁改 `db/schema.sql`。协议 DTO 同理：U1 冻结 run_protocol 枚举与帧类型，下游只增实现不改已冻结字段。实现 R1–R5 的合同先行。

### MCP Contract

协作工具只对 `planner_worker` 能力可见，direct_cli 不自动获得写权限。共享注册表生成 schema、guest 声明与 executor 白名单，平台仍独立鉴权。

**身份与事务规则**

- 用户/task/session/epoch/owner 从 capability 推导，ID 查询限定本题可见图，不能以“同公司”放行；slot 身份在 supervisor 启动时固定，不由 LLM 自报。
- **audience 显式化**：现有 token 无 audience 概念（consumeAgentToken 仅绑 session）。新 worker capability 独立签发，携 `aud=mcp_worker`；model token `aud=worker_model`；设备 token 不入 guest。三类互调拒绝，旧 agent token 不自动获得协作工具。
- 领取键为 `intent_id + assignment_generation + worker_slot`。**现 ClaimIntent 是裸 UPDATE、不锁意图行**；新服务须在单事务内按 task 行→session 行→意图行 `FOR UPDATE` 加锁，校验 run active、未停止、有效代次后 CAS 并写 worker_assignments。该锁序与证据路径（task→finding）、环境路径（session→backend advisory）兼容，与取消/submit_flag 同一守卫原则。
- 写工具带 `operation_id`；U1 建 `collab_operations` 去重表，键 `(session_id, epoch, tool, operation_id)`，存请求 sha256 与接受结果；同 ID 同正文返回原结果，异正文 conflict；断线不能重复领取、落 finding 或完成。
- 事务内写路径一律 `ExecContext`/`QueryContext`（现多为 `Exec` 忽略 ctx）；只改本轮触碰路径，不整仓转换。
- 返回 allowlist DTO，不序列化 DB 对象；排除 expected flag/probe spec/answer 附件/凭据/他题数据；题面及 worker 事实标为不可信内容。
- **共享 registry 单一事实源**：新协作工具的 schema、guest 声明、executor 白名单由同一 registry 生成（现四处手写易漂移）；旧 7 工具保持现状，本轮不重构。

| 新工具 | 最小输入 | 输出及副作用 |
|---|---|---|
| `claim_intent` | operation_id，slot 由能力推导 | 原子领取本题 open 意图，返回脱敏 mandate/generation/expiry；无工作返回 wait，不表示运行结束 |
| `get_work_context` | intent_id、generation、cursor | 意图锚定资产、本题 fact/finding、约束及版本，分页返回 |
| `renew_work` | intent_id、generation、已见 control_seq | 续领取租约，返回 steer/stop/结束指令，失效拒绝 |
| `list_assets` | cursor、limit、批准过滤项 | 本题授权资产分页，不扩 scope、不查全公司 |
| `get_finding` | finding_id | 本题摘要及证据引用，不返回任意文件、流量密文或凭据 |
| `record_fact` | operation_id、intent_id、generation、fact、证据引用 | operation_id 幂等写入（同 ID 同正文返回原结果），绑定当前意图；跨 worker 内容去重/节点复用本轮不建（见 Considered and not built） |
| `record_assets` | operation_id、intent_id、generation、assets | 写本题观测资产，不自动转为出站授权 |
| `record_finding` | operation_id、intent_id、generation、finding、证据引用 | 复用 evidence 事务；flag finding 服务端同步走既有 probe 裁决（submit_flag/runCheckpoint 路径），未过拒绝——现 report_finding 仅提示词纪律，不可沿用；通过后唤醒 planner |
| `complete_intent` | operation_id、intent_id、generation、reason/summary/证据引用 | 服务端映射 done/blocked/exhausted/stopped，CAS 并 NotifyDone，不接受 task=done |

领取租约默认 30 秒，supervisor 每 5 秒续租，期限夹逼到运行 lease/硬截止。过期领取先停止；仅在 slot 停止确认或整环境清理后才可提高 generation 重派，不能把过期当作 Bash 已停止。

`renew_work` 是 supervisor 固定轮询，不占 LLM 轮次。**续租/stop 控制帧走独立优先车道，不受模型流背压约束**（KTD6 共用管道内分车道配额）——否则数 MB 模型帧积压会把 5 秒续租饿死、30 秒租约误过期，一次下游变慢即毁掉整环境。续租连续失败先挂起该 slot 并延长租约宽限，确认 worker 无响应后才进入停止/环境终止。steer 在下一工具边界注入；stop 取消该 slot 模型请求、Session 和子进程。停止未确认不得启动替代 slot；无法证明单 worker 停止时终止整环境，不伪称 worker 间有安全隔离。

页默认 20、最大 100 条；上下文响应≤256 KiB，fact/finding 正文≤64 KiB；附件/制品经受限引用与分块传输。错误码固定：`forbidden`/`not_found`（合并越权与不存在）/`stale_assignment`/`stopped`/`conflict`（operation_id 异正文）/`retryable`，不回 SQL/路径/key。

### Model Relay Contract

**路由及用途**

- 新端点登记为 `worker_model`，地址由 executor 固定配置；guest 不可提供 URL、provider key、headers、profile/model 覆盖或 redirect。
- model bearer 与 MCP bearer 用途隔离；验证 audience、session/epoch、owner、环境 active、未停止及有效意图领取，禁止互调用和访问管理 API。
- planner 调自身快照 profile；guest RelayProvider 发私有 completion DTO，平台使用 worker 快照 profile 调既有 adapters，按 Stream 事件回传文本/thinking/tool-call，**不执行**模型返回的工具，由 guest SDK 执行。
- base_url/proxy 只来自预配置、已授权 profile；不新增“worker URL→后端 fetch”能力，不借中继开放任意 HTTP 出口。

**传输及故障**

- Stream 事件：文本/thinking/tool-call 增量、usage、finish、error，携带 call_id/seq；Complete 返回 message/finish_reason/usage。显式 DTO 适配 SDK，不直接承诺 SDK Go 类型为稳定 wire format。
- stdout 仅协议帧，stderr 脱敏诊断；按调用 ID 分发多 slot、单调 seq、支持 cancel 与有界背压。每帧≤256 KiB，每调用请求/响应累计各≤8 MiB，超限先取消上游。
- call_id 由 guest SDK 逐 attempt 生成；去重键 `(session_id, epoch, slot, call_id)`，中继拒绝跨 slot 的 call_id；断线重连仅对 outcome_unknown 恢复复用同 call_id。重复不再次消费额度，响应遗失且无法重放返回 outcome_unknown。首个语义输出已提交后不透明重试/切模型。**三层重试分别处置**：①SDK 内部建连/空响应重试对宿主不可见——协作 provider 将 `llm.Config.MaxRetries`、`EmptyResponseRetries` 设负数关闭；②本仓提交前重放 `RetryConfig.StreamAttempts`（默认 2，task_llm.go:403）协作模式置负数（-1）关闭——0 表示沿用内置默认 2 次，不能用来关闭；③compaction summarizer 的 maxPTLRetries/maxStreamingRetries 在 Provider 接口之上、每次尝试可见——保留但经预算 decorator 逐次记账。仅受管层可逐 attempt 预留、重试及审计，普通模式不变。
- guest 不再外包一层整意图模型错误自动重跑；断流保存已见输出，标 partial/model_error，交 planner 决策。
- 断开、取消、丢租、kill 或硬截止取消 provider context，拒绝新调用；已发起调用可能仍被供应商计费，不宣称撤销费用。

**预算与 key**

- 持久模型记录 `run_model_calls`（U1 建表）关联 run/role/slot/intent/profile，键 `call_id+attempt_no`，记录状态、预留、usage、停止原因及脱敏错误，不保存 key/提示正文。现 llm_usage 一行=一次调用、无 attempt 粒度，属全新账本。
- admission 声明总请求、总 token、每请求 max output、并发与时限；planner 的 goals/压缩/critic 等辅助调用也纳入同一预算。**已核实三者均走 taskLLMRuntime 入口**，但预算 decorator 作用域必须限定本轮运行的角色 runtime（planner/goals/critic/压缩摘要与中继路径）——同任务的 coach/kb-extract/mainagent 也用该入口（hint_generate.go:292、kb_extract.go:893），其调用不计入本轮预算、也不被本轮限额阻断；suggest/草稿助手等 globalProvider 旁路不属 solve 运行，本轮不动。
- 调用前事务预留上下文估算上界+max output（预留与 attempt 行同事务落库）；不能可靠估算时用配置 context 上界保守预留，余额不足不发请求。可信 usage 到达后结算。**仍在途**的尝试断流无 usage 时保留预留，不按零用量释放；尝试已终态且无 usage 的，经有界宽限（2×调用超时）按 `unsettled_released` 释放并留审计；平台启动时扫描 epoch 已无活跃运行的孤儿预留同样释放——否则一次断流即永久吃掉数个上下文窗口的额度，运行虚假 exhausted。
- token 限额是平台准入上限，厂商分词/隐藏 token 仍可能不同；金额硬上限仅在可信价格及厂商侧限制可证明时成立，否则明示“仅次数/token/时长”。
- guest 只有本轮模型能力和上限，key 仅在平台 provider 使用；中继每次调用前比对当前 profile 配置摘要与 admission 快照，不一致即停止旧运行（key 轮换/profile 版本变化），不静默换供应商。重启使内存能力失效，但预算账在 DB 不丢。

### Guest Worker Runtime

- 新增固定 Linux 程序 `cmd/ctftutor-worker/`，二进制、工具目录和版本写构建 manifest；题面不能指定自由启动命令。
- supervisor 仅做握手、固定 slots、claim/续租、调用 SDK、回写及清理，不是另一个 planner；slot 独立 Session/cancel/意图目录，同一 Session 不并发 Prompt。
- 复用 norma agentcore 循环/compaction/settlement，RelayProvider 实现同一 Provider 接口（`Stream(ctx, CompletionRequest) iter.Seq2[StreamEvent, error]` / `Complete(ctx, req) (Message, string, Usage, error)`，third_party/norma/llm/provider.go:160-163）。抽出的核心不依赖 db；guest 只装本地文件/shell 与批准 MCP，**不经 `AugmentTools`**（该函数注入宿主 skills/MCP），不加载个人目录或任意扩展。
- **解耦点已定位**（agent/worker.go）：:395 CoverageEnabled、:432 graphOverviewData、:444 GetByIDs、:454 AddAutoScope、:580 Writes 五处 DB 依赖改为 resolver 接口（U5 定义 AssetResolver/GraphReader/WriteSink 等），宿主 adapter 保持原行为，guest adapter 走 MCP DTO；纯循环（Options :469-510、Session :543-579、prompt :318-368）直接抽出。
- 本轮 `/workspace` 下分 slot/intent，协作成果写 shared/artifacts；worker 间同信任域。附件路径清理并限制在本轮根内，不接受宿主绝对路径。
- 预构建镜像含 worker、shell、Python/Node 及首批 fixture 工具，不带认证；Node fixture 保留回归，不能据此称真实 worker/全工具集通过。
- Docker 非 root、只读根、只写本轮 workspace/tmpfs、无 socket、默认拒绝网络；离线题的模型/MCP 经 KTD6，无需厂商网络。现硬化参数（container_worker.go:214：cap-drop ALL/read-only/user 10001/pids-limit 64/tmpfs noexec）沿用；**pids-limit 64 对 supervisor+2 worker+shell 子进程可能偏紧**，U6 实测后在策略内调参并记录，不放松其余硬化。worker 二进制在镜像只读根内（可执行），tmpfs noexec 不影响。
- VM 装同一二进制，复用差分盘、seed 与 **Ed25519 host pin**（vm_seed.go:175-179，非 CPU 亲和）；传输复用已被 U12 真实 CLI 证明的 SSH 长驻 session stdio（vm_ssh.go:213-240），bundle 上限只限上传介质。**builtin VM 网络配置必须移除 3425 model-forward 规则**（不复用 configureNetworkWithModelForward 的转发段，默认拒绝）——模型/MCP 帧经 executor SSH 管道回平台；该 ACL 仅留给 direct_cli，否则 guest 可绕过中继直连宿主 Magpie 使用宿主 key。U6/U8 负向断言 builtin 模式 guest→宿主 3425 拒绝。两后端分别验收。
- 二进制/协议/运行身份/tool manifest/slots 握手后才 ready；VM heartbeat/CLI 启动成功不算。
- slot 完成继续 claim；**工具一律在意图专属进程组内启动，complete_intent 先回收该意图进程组（killpg+确认）再允许该 slot 领取下一意图**——否则下一意图继承上一意图的监听端口/后台 shell，结果归属不可证。队列空闲等待 planner 指令，不提前退出。只有运行终结/取消/截止才停止 supervisor；无 probe 的意图耗尽记未解出。

### State And Storage

1. 运行扩展行与 agent_sessions 一对一，保存 strategy、角色快照、worker 上限及 planning lease，不再造解题结果表。
2. 领取关联 exploration_nodes、session/epoch、slot/generation/expiry/control_seq/ack；只在 open→running CAS 获胜时创建，结果与完成受同一事务守卫。
3. 协作 operation 去重、模型 call 及 budget 记录持久保存，运行结束不删消费/证据。
4. schema 幂等迁移沿用 `IF NOT EXISTS` 和条件 CHECK 重建；runtime/strategy 默认值及查询过滤由 U1 一并处理。
5. planner 也只取 LLM 可见投影，不把 expected flag/probe spec 写 prompt；底层 DB/probe 权限属于确定性服务，不属于 planner 自由工具。

### High-Level Technical Design

```mermaid
flowchart TB
  UI[统一派题] --> ADMIT[admission 与预算]
  ADMIT --> PLAN[平台 planner 规划租约]
  ADMIT --> EX[受信 executor]
  PLAN --> DB[现有意图 资产 finding]
  EX --> ENV[单运行容器或 VM]
  ENV --> SUP[supervisor 与 N 个完整 worker]
  SUP -->|MCP 帧| EX
  SUP -->|model 帧| EX
  EX --> MCP[受限 MCP]
  EX --> RELAY[固定模型中继]
  MCP --> DB
  MCP --> JUDGE[外部 probe]
  RELAY --> WP[worker profile]
  PLAN --> PP[planner profile]
```

```mermaid
sequenceDiagram
  participant P as 平台
  participant E as 执行器
  participant W as Guest
  participant L as Planner
  P->>P: 锁任务 建session 预留环境及预算
  E->>P: claim 一次性授权
  E->>W: 创建新环境 固定worker
  W->>E: 身份及工具握手
  E->>P: ready及lease
  P->>L: 启动planner-only
  L->>P: 写意图
  W->>P: 经E claim/context/model/MCP
  W->>P: finding/complete
  P->>L: NotifyFinding / NotifyDone
  L->>P: steer / kill / 请求结束
  P->>P: probe约束下终态 撤销能力
  E->>W: 停止全部子进程
  E->>P: cleanup证据
  P->>P: 环境closed
```

```mermaid
stateDiagram-v2
  [*] --> open
  open --> running: 有效run及slot原子领取
  running --> done: 本代complete
  running --> blocked: 执行错误
  running --> exhausted: 轮次或意图时限
  running --> stopping: kill或租约失效
  stopping --> stopped: slot停止确认
  stopped --> open: planner重派 generation提高
```

stopping 属领取关联状态，不擅自扩 exploration_nodes 枚举；环境沿用 preparing/starting/running/stopping/closed/cleanup_failed。

### Migration And Lifecycle

- admission 在任务锁内同时检查旧引擎、活跃 session 和资源预算，原子推进 task 状态，解决旧 `ErrTaskBusy` 互锁；不先启动引擎后登记。
- 环境 ready 后才启动唯一 planner；goals 受同一快照/预算/工具清单约束。首版协作模式禁用 `agent/compaction.go` 的后台 cold compactor（WithoutCancel 及无 fencing 写图），保留 SDK Session compaction。
- 评测后端启动/取消/超时也委托统一服务。**已核实其独立路径**：startEvaluationAttempt（evaluation.go:482-570）直连 AdmitCLIRun→AttachAttemptTask→startCLIProcess，取消:321/超时:436/批次截止:371 均走宿主 cliSup；U1 把启动委托统一 admission，U7 把取消/超时接 executor stop 并等 cleanup。保留 AttachAttemptTask 成功后才发布启动授权的屏障（db/evaluation.go:228-241）；批次创建期 evaluable 白名单（:157-165）纳入 builtin_worker，loopback 范围收敛（:75-79）不变——首批协作评测仅离线附件题，靶机网络出口仍属 Deferred。批次保存 strategy、角色及预算，不能只改评测前端。
- 自动恢复 `restoreTaskRuntimes`（server.go:362-391）和 `ResetRunningIntents` 跳过已绑定隔离运行任务；平台/执行器重启先撤销能力并清理旧资源，再允许新 session，不挂未知旧 workspace。**跨运行回收**：为新运行做 admission 时，恢复服务关闭死 epoch 遗留的 worker_assignments 并把其 running 意图置回 open（不走 ResetRunningIntents、不放宽 CAS 条件），新 slot 正常领取并记新 generation——否则旧意图永久卡 running，新运行空转到截止。内存 Notify 去抖重启即失，恢复后由 planner 首轮重建触发，不依赖旧通知。
- 整轮暂停撤销调用能力、停止 worker、保存已接受脱敏对话/制品并清理；恢复新 admission，仅导入白名单制品，不复制旧配置/tmpfs。单意图暂停用 remote control，不停其他 slot。
- planner 完成/失败、超时、取消、丢租汇入同一 stop 通道；task/session/env 分层记账，worker complete 不关闭 session。
- direct_cli 保留 claude/pi 驱动；HTTP/API 外部连接不能选为 planner_worker；两旧 API 委托同一服务，不留 solve 宿主 worker 绕行入口。
- UI 合并派题面板；显示独立“执行环境”，与平台靶机环境区分。内置执行目标注册沿用策略文件（`ConfigureIsolatedExecutionFromEnv`，isolated_run_config.go:15）+既有隔离连接配对流程（U13 实证），不新建管理入口、不依赖手工 SQL；运行期免重启重注册属 Deferred。

### Alternatives And Execution Gates

- KD1/KD2 排除全进 guest 和仅 Bash 隔离；不用通用第三方 proxy，既有 adapters 配运行 fencing 即可。
- 实跑前需可用 Docker/Hyper-V、已登记 manifest、独立 test/e2e 库；真实双厂商、实例启动、网络变更和重启各按原隔离计划逐次授权。
- 精确 DTO 编码、安装步骤及清理耗时在实现期验证；首个付费批次的厂商/profile/次数/时限/费用范围须用户另授，不阻断 U1–U7 编码，不预填授权。
- MCP 依据：[官方安全建议](https://modelcontextprotocol.io/specification/2025-06-18/basic/security_best_practices) 的 audience、禁止 token passthrough 和最小 scope；该 URL 当前正文滚动更新，不据此称已实现完整 OAuth 规范。

---

## Implementation Units

新增文件均为拟新增；先补失败用例，不顺手整仓重构。

### U1. Unified Admission And Role Snapshots

- **Goal / Requirements**：统一登记及角色快照，R1–R2, R5, R7, R9；无前置。**波次 W1，合同 owner，独占实施**。
- **Files**：修改 `db/schema.sql`（**一次建齐四张新表并冻结**：collaborative_runs/worker_assignments/run_model_calls/collab_operations；**并给 evaluation_batches 增 strategy/角色快照摘要/预算列**）、`db/agent_lease.go`、`db/evaluation.go`、`server/evaluation.go`、`server/challenge_dispatch.go`、`server/agenthub_dispatch.go`、`server/isolated_run_dispatch.go`、`executor/run_protocol.go`、`server/server.go`（仅路由接线）；新增 `db/collaborative_runs.go` 及测试、`server/solve_run_admission.go` 及测试、`server/worker_capability.go` 及测试；补 `server/task_admission_test.go`、`executor/run_protocol_test.go`。
- **Approach**：唯一创建 KTD1/KTD2/KTD7/KTD10 的数据类型和守卫；两 handler 与评测启动委托服务，新增 builtin_worker 类型，原子登记 task/session/环境/授权。**放宽旧 ErrTaskBusy 互锁时不得削弱第四调用点**（agenthub_connector_runs.go:116，Windows 连接器路径，本轮不重写）的同题重复派发守卫。
- **Produces（下游冻结合同）**：`executor.StrategyPlannerWorker/StrategyDirectCLI`、`executor.KindBuiltinWorker` 常量；`db.CollaborativeRun`（strategy、planner/worker `RoleProfileSnapshot{ProfileID,UpdatedAt,ConfigDigest,Format,Model}`、worker 上限、planning_owner/epoch/expiry）；`server.AdmitSolveRun(ctx, AdmitSolveRunRequest) (AdmitSolveRunResult, error)`（request_id 幂等、任务锁内原子推进）；四表列名/约束/错误哨兵（ErrStaleAssignment/ErrRunStopped 等）；**`server.WorkerCapability{Aud,SessionID,Epoch,Owner,Slot,Deadline}` + `IssueWorkerCapability/ConsumeWorkerCapability`**（aud=mcp_worker/worker_model 统一签发校验，U3/U4 只消费不各自实现）；RunStartPayload 双 capability 槽与 server.go 路由接线预留。
- **禁触**：agent/、worker/、web/、evidence/、executor 运行时实现（只改协议类型）。
- **Tests**：
  1. Covers AE6：两入口同 request_id 并发只建一份，返回同运行或一致冲突。
  2. 旧 running/CLI 互锁不阻断合法协作，旧引擎活跃仍拒重复派发。
  3. 双厂商快照无 key；显式坏 profile、缺预算、越权或后端未登记均零 spawn/LLM。
- **Verification**：真独立库对账 task/session/env；不宣称 guest 可解题。

### U2. Fenced Intent And Evidence Service

- **Goal / Requirements / Dependencies**：安全领取/回写，R4–R5, R10–R11；U1。**波次 W2，独占实施**。
- **Files**：新增 `db/worker_assignments.go` 及测试、`server/worker_collaboration.go` 及测试；修改 `db/exploration.go`、`evidence/store.go`；补 `db/intent_control_test.go`。**禁改 `db/schema.sql`**（U1 已冻结，缺列即阻塞上报，不自行加）。
- **Approach**：落实 MCP Contract 的领取/控制/去重事务（task→session→意图行锁、ExecContext、collab_operations 幂等、flag finding 同步 probe）；复用探索图及 evidence 写入，增加事务内运行守卫，不能“先校验，再无锁写”。evidence/store.go 改动仅限事务守卫与 flag 探针裁决，不做跨 worker 节点复用。
- **Produces**：`server.CollabService`——`ClaimWork/RenewWork/CompleteIntent/RecordFact/RecordAssets/RecordFinding/GetWorkContext/ListAssets/GetFinding`，另含 `ValidateWork`（只读校验 session/epoch/slot/generation，U4 中继鉴权消费）、`SetWorkControl`（写 steer/stop 与 control_seq，U7 killWork/steerWork 消费）、`ConfirmSlotStop`（停止确认→stopped→可换代，U6/U7 消费）；入参含 capability 推导的 session/epoch/slot/generation，错误用 U1 哨兵；`db.WorkerAssignment`（generation/expiry/control_seq/ack/stopping）。U3/U4/U7 只消费此接口。跨运行回收（死 epoch assignments 关闭+意图置回 open）亦由本服务提供，admission 调用。
- **禁触**：server/mcp_agent.go、executor/、agent/、web/、schema.sql。
- **Tests**：
  1. Covers AE1：两 slot 多请求竞争同意图仅一个赢家。
  2. operation 重试只一条 fact/finding，异正文冲突。
  3. Covers AE4：取消与 complete/finding 竞态后无迟到接受写。
  4. 过期未停不重派，确认停止后换代，旧 generation 拒绝；死 epoch 遗留 assignment 关闭后意图回 open、新运行可领取。
  5. 跨题/同公司资产、任意 probe 引用及无 probe flag finding 拒绝。
- **Verification**：真库并发事务验证单赢家和锁序，mock CAS 不足。

### U3. Collaboration MCP

- **Goal / Requirements / Dependencies**：受限信息和结果交换，R4–R6, R10, R13；U2。**波次 W3，可与 U4 并行（文件不相交）**。
- **Files**：修改 `server/mcp_agent.go`、`server/isolated_run_endpoints.go`（**W3 归 U3**：协作 capability 装配）、`executor/mcp_client.go`、`executor/container_worker.go`（白名单改由 registry 生成）；新增 `server/mcp_worker.go` 及测试、`executor/capabilities.go` 及测试（共享 registry）；补 `server/mcp_agent_test.go`、`executor/container_worker_test.go`。
- **Approach**：落实九工具、分页及 allowlist 投影，handler 薄封装 U2 CollabService；capability 签发/校验消费 U1 统一服务（aud=mcp_worker），不自造 token 函数；旧 CLI 不自动升级，能力不混用。**协作模式不暴露靶机 probe/extend_env**（旧 7 工具仅 direct_cli 可见），靶机出口仍属 Deferred。
- **Consumes**：U2 CollabService 接口、U1 WorkerCapability 签发/校验与错误哨兵。**Produces**：九工具 wire schema（registry 单一源）、guest 工具声明（U5 消费）。
- **禁触**：schema.sql、db/exploration.go、evidence/、agent/provider.go、server/task_llm.go、server/worker_capability.go（U1 冻结）、run_protocol.go、server/worker_model_relay.go（U4）。
- **Tests**：
  1. 九工具 registry schema 平台/handler/guest 声明一致；旧 7 工具（含 probe/extend_env）对协作 capability 不可见且行为不变。
  2. 旧 token、跨 session/epoch/slot、model/设备 token 调 MCP 拒绝。
  3. 他题 finding/asset、answer、嵌套敏感字段不进入响应。
  4. 超限/cursor 错误有界，附件分块正确，宿主路径拒绝。
- **Verification**：真实 HTTP→服务→独立库事务；不证明宿主边界。

### U4. Model Relay And Budget

- **Goal / Requirements / Dependencies**：角色独立模型且预算可审计，R5, R7–R9, R11, R13；U1/U2。**波次 W3，可与 U3 并行（文件不相交）**。
- **Files**：新增 `server/worker_model_relay.go` 及测试（**model 路由注册也在本文件**，server.go 接线由 U1 预留）、`db/run_model_calls.go` 及测试、`executor/model_protocol.go` 及测试；修改 `server/task_llm.go`、`executor/run_protocol.go`（仅增 model capability DTO）；补 `server/task_llm_test.go`。**禁改 `db/schema.sql`、`agent/provider.go`**（协作 provider 经现有 RetryConfig 负值透传关闭 SDK 内部重试，不动宿主 provider 构造路径）。
- **Approach**：KTD5–KTD7；三层重试处置见 Model Relay Contract（三层均取负值关闭）；planner 预算 decorator 限定本轮角色 runtime（见预算与 key）；协作模式禁绑定静默降级与 pool fallback；协议留本仓，不改冻结 norma。
- **Consumes**：U1 快照/表/哨兵/WorkerCapability 签发校验、U2 CollabService.ValidateWork（校验有效意图领取）。**Produces**：`executor/model_protocol.go` 版本化 DTO（CompletionRequestDTO/StreamEventDTO/CompleteResponseDTO，call_id/seq/usage/finish）、`aud=worker_model` 端点（token 消费 U1 服务）、`db.BudgetLedger`（Reserve/Settle/Release/unsettled_released 语义）、协作 provider 构造器（U5 RelayProvider 对端、U7 planner 接线消费）。
- **禁触**：schema.sql、mcp_agent.go/mcp_worker.go、executor/mcp_client.go、container_worker.go、agent/worker.go、agent/provider.go、server/isolated_run_endpoints.go（W3 归 U3）、web/。
- **Tests**：
  1. Covers AE2：两种协议 fake provider 只收到对应角色请求，错误/载荷无 key。
  2. audience/角色/profile/URL 覆盖及越意图调用零上游请求。
  3. Stream/Complete 的文本/thinking/tool-call/usage 完整，中继不执行工具。
  4. 两 slot 抢最后预算不超准入，在途断流保留预留，终态无 usage 经宽限释放、死 epoch 孤儿预留启动回收，重启不丢账。
  5. 重复 call_id、跨 slot call_id、提交后断流、取消和 profile 轮换不重放/重复消费，并取消上游。
  6. goals/Session 压缩/critic 计入预算而 coach/kb-extract 不计入；空响应带 usage、连接错误重试的实际 HTTP 次数逐次记账，ConnectAttempts/EmptyAttempts/StreamAttempts 三层均负值、SDK 无隐形重试。
- **Verification**：fake HTTP provider 验路由/计数；真实互通留 U8。

### U5. Standalone Worker Runtime

- **Goal / Requirements / Dependencies**：无平台 DB 依赖的完整 LLM worker，R2–R4, R8, R11；U3/U4。**波次 W4，独占实施**。
- **Files**：新增 `cmd/ctftutor-worker/main.go` 及测试、`worker/core.go` 及测试（**抽出的纯循环核心放 db-free 的 worker 包**——package agent 已导入 db，核心留在 agent 内会使 guest 二进制链接 db、构建审计失效）、`worker/runtime.go` 及测试、`worker/relay_provider.go` 及测试、`worker/mcp_tools.go`；修改 `agent/worker.go`（仅保留宿主 adapter，import worker 核心）。
- **Approach**：抽 KTD4 的 SDK 核心（解耦点见 Guest Worker Runtime），定义 AssetResolver/GraphReader/WriteSink 等 resolver 接口；旧宿主 DB adapter 行为保持（既有 agent 测试不退化）；guest 使用 MCP DTO、独立 slots 及本地工具，不经 AugmentTools，落实 Guest Worker Runtime。
- **Consumes**：U3 九工具 wire schema/guest 声明、U4 model DTO 与 RelayProvider 对端合同。**Produces**：worker 二进制 + 构建 manifest（版本/工具目录/slots 握手协议，U6 消费）、`worker/core.go` db-free 纯循环核心。
- **禁触**：server/、db/、executor/、evidence/、web/、schema.sql。
- **Tests**：
  1. fake transport 跑 claim→context→LLM→文件工具→record→complete→再 claim。
  2. idle 不退出，双 slots 会话不串意图，可共享本轮制品。
  3. compaction 不丢 mandate；turns/timeout 有界收尾且不伪报 done。
  4. kill 停对应流和持续写入子进程，不影响另一 slot；无法证明则整轮停止；complete 后意图进程组回收，意图 A 的后台监听在意图 B 不存在。
  5. 构建/配置审计无 DB、原始 key、socket、宿主扩展入口（guest 二进制依赖图不含 db 包）。
- **Verification**：单测验证循环语义；shell/隔离/真实模型留 U6/U8。

### U6. Executor And Reproducible Environment

- **Goal / Requirements / Dependencies**：固定 worker 在临时 Docker/VM 内运行，R2–R3, R5, R8, R11, R13；U5。**波次 W5，独占实施**。
- **Files**：修改 `executor/run_protocol.go`（运行时接线，冻结字段不动）、`executor/container_worker.go`、`executor/vm_runtime.go`、`executor/loop.go`、`cmd/ctftutor-executor/serve.go`、`deploy/executor/docker-worker.Dockerfile` 和 VM 既有构建脚本；新增 `executor/builtin_worker_runtime.go` 及测试、`executor/worker_transport.go` 及测试；补 container_worker/vm_runtime/loop 测试。
- **Approach**：builtin_worker 独立 runtime；保留零模型 fixture 与 fixture-only 默认守卫（serve.go:37），**新增显式真实运行入口**（serve 的 builtin_worker 模式，须同时满足策略已登记、镜像/网络 manifest 就绪、运行前授权三门禁；默认路径仍无条件拒绝真实运行），U8 双进程验收固定走该入口；受信 argv、握手 ready、KTD6 管道（控制帧优先车道）及双后端相同 worker 版本。VM 复用 SSH 长驻 stdio（vm_ssh.go:213-240）与 host pin，**网络配置移除 3425 转发段**；Docker pids-limit 实测调参（上限 ≤128，超限即阻塞上报，不放松其余硬化）并记录。**执行器单独重启后按 label 对账孤儿容器/VM 并清理**，再允许新运行，防同题双可写环境。
- **Consumes**：U5 二进制/manifest/握手、U1 协议枚举、U3/U4 端点 capability。**Produces**：可经既有配对登记的 builtin_worker 执行目标（U7 派题面板消费）、双后端清理证据格式（沿 container=absent / vm_state=absent 先例）。
- **禁触**：server/、db/、agent/、worker/、web/、schema.sql；direct_cli 的 claude/pi 路径与 3425 ACL 不改语义。
- **Tests**：
  1. Covers AE1：两个 slot 仅一个真实容器，单意图完成不断环境，全轮结束清理。
  2. 坏 ready/版本、超限帧和慢消费者取消上游并回收。
  3. 取消/超时/执行器退出停止后代、端口及写入；未确认清理即熔断。
  4. 无默认出口下管道模型/MCP 成功；宿主端口、DB、诱饵文件拒绝；builtin VM guest→宿主 3425 拒绝；模型流积压下续租控制帧仍按期到达。
  5. VM 独验 host pin/seed/差分盘/基础盘不变及真实 worker。
- **Verification**：组件+真实隔离；证据固定源码、worker/image/VHDX manifest。

### U7. Planner Coordination And Unified UI

- **Goal / Requirements / Dependencies**：统一入口实际运行平台规划+隔离执行，R1, R6–R7, R10–R12；U1–U6。**波次 W6，独占实施**（task_llm.go 继 U4 之后单写者）。
- **Files**：修改 `server/engine.go`、`server/goals.go`、`agent/planner.go`、`server/task_llm.go`、`server/agenthub_dispatch.go`、`server/evaluation.go`（取消/超时接 executor stop）；新增 `server/remote_work_control.go` 及测试、`server/collaborative_engine_test.go`；修改 `web/src/app/(main)/ctf/challenges/detail/page.tsx`、同目录 `agent-hub-dispatch-card.tsx`、`web/src/components/ctf/task-execution-panel.tsx`、`web/src/app/(main)/ctf/evaluations/page.tsx`；新增 `web/src/components/ctf/solve-run-state.ts` 及测试。
- **Approach**：KTD2/KTD3/KTD8；planner-only 入口沿 runFinalPlannerRound 先例，killWork/steerWork（planner.go:121-125）远程化经 U2 SetWorkControl/ConfirmSlotStop；规划写入同事务校验 planning lease（心跳续租见 KTD2）；协作模式不启动 cold compactor。UI：**统一派题面板单一承载** strategy/backend/双角色 profile/worker 数/预算，题目页「派发」与 Agent 平台卡入口只打开面板并预选 strategy，不保留独立提交逻辑（AE6 以该面板验证）；**终态（done/failed/timeout 且环境 closed）后面板恢复可提交**，产生新 session/新环境、不复用旧 workspace（R2）；暂停/恢复控件落统一运行面板，暂停二次确认提示「环境将被清理，恢复重建运行、只保留白名单制品」，旧 function/tasks/detail 引擎控件对协作运行禁用/重定向；环境状态→用户文案映射（preparing/starting/running/stopping/closed/cleanup_failed），取消后显示「取消中/清理中」直到 closed 证据，cleanup_failed 阻断新派题并提示后端熔断需管理员处理；事件投影携 role/slot/intent/model/seq，单时间线按 seq 交错+角色/worker 徽标+按 worker/意图过滤，solve-run-state.ts 负责归一化。
- **Consumes**：U1–U6 全部冻结合同（含 U2 SetWorkControl/ConfirmSlotStop）。**Produces**：统一派题/查看/取消 API 与页面、评测取消/超时统一路径。内置执行目标注册沿用策略文件+既有隔离连接配对流程（U13 真实配对实证），不新建管理入口。
- **禁触**：schema.sql、db/exploration.go、evidence/、executor/ 运行时、worker/、cmd/ctftutor-worker/；平台账号 UI 计划（1110）与 VPN 会话活跃文件。
- **Tests**：
  1. Covers AE3/AE6：ready 后唯一 planner，零宿主 worker，finding/complete 正确唤醒。
  2. prompt/自定义工具/扩展不能恢复 planner 的宿主执行能力。
  3. 无 probe 的完成请求拒绝，旧 planning lease 写目标/意图拒绝；合法长规划轮次不被自身租约打断（心跳续租），中途过期重跑不丢已接受意图。
  4. steer/kill/恢复/重启无双池或旧写；协作模式不启动 cold compactor。评测启动前取消不发授权，启动后取消/超时走 executor stop 并等 cleanup。
  5. 真浏览器：派题/查看/取消（取消中→清理中→closed）/cleanup_failed 阻断；跑完一次→再次派题→出现第二个运行条目；双 worker 同环境回合归属正确；暂停确认文案与恢复后新环境；刷新深链对同 session，评测走同服务。
- **Verification**：真库集成+浏览器；tsc 不代替交互验收。

### U8. Independent Acceptance And Docs

- **Goal / Requirements / Dependencies**：证明协作、双厂商与双后端，R1–R13；U1–U7。**波次 W7，独占实施 + 独立只读 reviewer**。
- **Files**：新增 `server/collaborative_loop_e2e_test.go`、`scripts/verify-collaborative-worker.mjs` 及测试；更新 architecture/deploy/concepts、热状态（含过期行「U11/U13 待续」）和现有隔离任务卡/checkpoint。
- **Approach**：KTD9，先确定性正/负/取消及双 slot，再申请双厂商和 VM 授权，故障不用真实额度随机制造。文档刷新走 doc-keeper 单一 owner 与 lint 门禁。
- **Tests**：
  1. Covers AE1–AE6：fake provider+真容器+独立库+双进程完成单/双 slot，全程有身份/probe/cleanup 对账。
  2. 授权双厂商解固定离线题，版本/profile/调用和费用限制可核对，不把问候计解题。
  3. VM 同版本复验安全拒绝，未授权格 not_run。
  4. 独立浏览器统一派题/轮次/回合/取消与账本一致。
- **Verification**：独立 reviewer 核拒绝、无宿主调用及零残留；用户确认前不 accepted。

---

## Execution Waves And Ownership

### 依赖图与波次

```mermaid
flowchart LR
  U1[W1 U1 合同/schema/admission] --> U2[W2 U2 fencing 数据服务]
  U2 --> U3[W3 U3 MCP]
  U2 --> U4[W3 U4 中继/预算]
  U3 --> U5[W4 U5 worker 运行时]
  U4 --> U5
  U5 --> U6[W5 U6 executor/双后端]
  U6 --> U7[W6 U7 planner/UI/评测接线]
  U7 --> U8[W7 U8 验收/文档]
```

| 波次 | 单元 | 并行性 | 理由 |
|---|---|---|---|
| W1 | U1 | 独占 | 共享 schema/DTO/鉴权合同必须先由一个 owner 冻结 |
| W2 | U2 | 独占 | U3/U4 都消费其接口；先落定避免下游对假接口编码 |
| W3 | U3 ∥ U4 | **唯一并行对** | 文件集不相交（见各 U 禁触表），同消费 U2 冻结接口；各自独立测试库 |
| W4–W7 | U5→U6→U7→U8 | 串行 | 每步消费上一步产物且共享大文件（worker.go→executor→engine），不强行并行 |

### 共享文件单写者顺序

`db/schema.sql`：仅 U1。`executor/run_protocol.go`：U1（枚举/帧）→U4（model capability）→U6（接线）。`server/task_llm.go`：U4→U7。`executor/container_worker.go`：U3（白名单）→U6（runtime）。`server/agenthub_dispatch.go`：U1→U7。`server/evaluation.go`：U1（启动）→U7（取消/超时）。`server/isolated_run_endpoints.go`：U1（现状）→U3（W3 capability 装配）；`server/server.go` 仅 U1 路由接线；`server/worker_capability.go` 仅 U1。同一文件同一时刻只有一个实现者；后波次继承前波次已提交状态，不回改冻结字段。

### 执行期工作树与交接

- 启动：从最新 master 建 `D:/_Project/CTFTutor-planner-worker`（分支 `feat/isolated-planner-worker`），复制 gitignored `config.json`/`jwt.key`，本计划文件 copy+sha256 比对后随首提交入库；`web/` 独立 `cmd //c "npm ci"`；端口段与测试库按并行树约定另分（库名含 test/e2e，DSN 带口令），建树前 netstat 确认。
- W3 并行：U3/U4 各从 W2 完成提交切子工作树（或同树严格不相交文件+独立测试库，二选一由主控按当时盘面定）；完成后主控按 U3→U4 顺序合回功能分支，合并前后跑 `node scripts/check-docs.mjs`。
- 每包交接：实现者提交到功能分支（开分支即授权本地提交，不 push）→ 验证官跑该包验证入口 → 独立只读 reviewer 审阅 → 问题回原实现者修正 → 主控集成。**冲突由主控负责裁决**，实现者不擅自 merge/rebase 他人分支；发现他树活跃文件重叠先停手报告。
- 收尾：主控借 009-merge 树或临时树合回 master（主树当前 checkout 不动），ff-only 或先 rebase；用户确认前不 push。

### 实现者与 reviewer 分离及模型预检

- 实现者：general-purpose 子 agent（执行档）；验证：CTFTutor·验证官；审阅：只读 reviewer（审查档，与实现异源）。主控负责理解方案、冻结合同、集成与最终结论，不整体外包。
- **开工第一步先验证宿主实际可用的 agent/model 能力**（magpie healthcheck、子 agent 角色配置查询、派发窗口 usage 核对）；不编造模型 ID。按 2026-11-23 拍板：执行=DeepSeek-V4.1-Flash、审查=GPT-6.1-Sol、规划=Qwen4-Max（全走 Magpie BYOK）；审查/规划档运行时派发尚未实测，首包派发时核验，不可用则继承当前模型并如实报告。
- **区隔**：上述是 Qoder 子 agent 层配置；本项目模型中继（U4）用的是平台 `llm_profiles`，两者互不相干，不得混用凭据或模型名。

### 首个里程碑 M1（建议）

**M1 = W1+W2（U1+U2）**：合同冻结 + 统一 admission + fencing 数据层，纯平台侧、零容器零模型。验收标准：
1. 独立真库上两入口同 request_id 并发只建一份运行（AE6 前半）；旧引擎活跃仍拒重复派发。
2. 双 slot 竞争同意图单赢家；operation_id 重放单条记录、异正文 conflict；取消竞态无迟到接受写（AE1/AE4 数据层部分）。
3. 过期未停不重派、停止确认后换代、旧 generation 拒绝；跨题/无 probe flag finding 拒绝。
4. 坏 profile/缺预算/越权/后端未登记零 spawn 零 LLM；快照无 key。
5. `go test ./db/ ./server/ ./evidence/ -count=1` 真库分列 PASS/FAIL/SKIP，全 SKIP 不算过；独立 reviewer 通过。
M1 不证明 guest 可解题；后续 M2=W3（MCP+中继 fake provider）、M3=W4+W5（Docker 真容器）、M4=W6（UI/评测）、M5=W7（授权双厂商+VM）。

---

## Verification Contract

以下是实现期命令，不表示写计划时已跑。数据库必须用全新 test/e2e 库且禁绕过开关，整体 SKIP 不算通过。**每包每次验证新建独立库**（如 `ctftutor_collab_u<N>_test`，复用旧库会出假失败）；W3 并行对各自用库。

| 门禁 | 入口 | 通过判据 |
|---|---|---|
| 数据/服务 | `go test ./db/ ./server/ ./evidence/ -count=1` | admission/领取/写入/预算真库并发，分列 PASS/FAIL/SKIP |
| worker/协议 | `go test ./agent/ ./worker/ ./executor/ ./cmd/ctftutor-worker/ ./cmd/ctftutor-executor/ -count=1` | DTO/循环/中继/取消；后端专属 SKIP 单列 |
| race | `go test -race ./executor/ ./worker/ ./server/` | 支持工具链下关键并发通过，不支持说明 |
| 既有裁决 | `go test ./probe/ ./score/ ./coach/ ./report/ -count=1` | ScopeGuard、flag/目标不退化 |
| 既有隔离 | `TestContainerLoopRealPlatform` / `TestVMLoopRealPlatform` | 现有显式 opt-in 的 fixture 三场景不退化 |
| 既有真实客户端 | `TestContainerClientRealPlatform` 及 VM 四格 opt-in 入口 | direct_cli claude/pi 路径不退化（需当次授权，未授权记 not_run） |
| 协作闭环 | 新 collaborative_loop E2E/验证脚本 | 真容器/双进程/fake provider/1–2 worker，负向访问及清理 |
| 真实模型/VM | U8 单独授权批次 | planner A/worker B 独立对账；各后端分别举证 |
| 页面 | 现有 check、TypeScript、静态导出入口 | 检查加真实派题/查看/取消；按实施时有效包管理约定，不顺手改双锁文件 |
| 文档 | `node scripts/check-docs.mjs`、doc-keeper lint、`git diff --check` | 无新增错误，不将计划当现状 |

证据至少含源码 SHA/未提交范围、策略及 manifest、backend/session/epoch、意图/generation/slot、角色 profile、预期/实际、provider attempt/usage、清理盘点；敏感日志仅本机忽略目录。

---

## Definition of Done

- 实现基于 master `6837b83` 或用户认可的更新基线；计划与全部交付提交在功能分支，证据记源码 SHA。
- solve 协作无宿主 worker 旁路；planner 正向清单实证无宿主执行。
- MCP、模型中继和 guest 二进制有实现及真库/实机证据，不以 schema 或 fixture 代替。
- 同环境 1/2 worker、双厂商、领取 fencing、控制/恢复和预算分别通过；双后端独立举证。
- expected flag/probe spec/answer、原始 key、设备 token、DSN 不入 guest、prompt、事件或公开文档。
- 终态与 probe 一致；cleanup 充分，本轮实例/能力/目录回收，实验死代码移除。
- 未授权调用/网络/部署不执行；文档无新增错误，用户确认前不 accepted、不重启或发布。
