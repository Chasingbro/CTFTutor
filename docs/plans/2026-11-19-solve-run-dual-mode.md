---
title: 解题运行统一化与双模式执行 - Plan
type: feat
date: 2026-11-19
artifact_contract: ce-unified-plan/v1
product_contract_source: decision-feedback-and-confirmed-scope
origin: feedback/2026-11-16-agent-orchestration.md
execution: code
---

# 解题运行统一化与双模式执行 - Plan

## Goal Capsule

- **Objective**：用户清楚知道建题时必须提供什么，能从题目找到对应智能体的真实执行记录，并可选择人工派题或无人值守运行固定评测集。
- **Means**：两种入口共用本地 CLI 的运行记录、启动闸门与确定性裁决，按客户端协议分别适配（KTD1–KTD4）。
- **Authority**：根 [AGENTS.md](../../AGENTS.md) 的合规硬规则优先；产品行为以本计划 R-ID 为准，技术机制以 KTD-ID 为准；旧编排计划仅作为既有实现依据。
- **Execution profile**：一个功能交付范围，U1–U8 按依赖推进；不要求拆多个 PR。实施前另建隔离工作树、独立测试库，遵守现有并行会话约定，不在编写本计划时执行迁移或改功能。
- **Stop conditions**：目标授权不明、裁决依赖不可用、执行隔离未验证、凭据准备未获确认或运行预算不完整时，不启动受影响的真实运行；保留可定位的阻塞原因。
- **Ownership**：实现者完成单元及证据，验证者做独立回归，单一收尾者更新任务卡与当前架构；只有用户反馈可将实现任务置 accepted。

---

## Product Contract

### Summary

统一建题输入、运行记录与结果裁决，使人工派题和固定评测集调用同一套本地智能体执行能力。
首版覆盖 Claude 与 pi 的独立 headless 会话，不接管已有桌面会话，不默认提供运行中持续人工干预。

### Problem Frame

用户无法从表单判断哪些字段必填，也不清楚助手对话中的内容怎样成为题目字段或执行记录。
已有后端校验和外部会话存储，但“启动成功、收到回复、题目解出”仍容易混淆。
现有 CLI 生命周期、输出解析与任务完成逻辑也不足以直接承担可复核的批量评测。

来源为 [11-16 编排问卷的本次原文更正](../../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)。
2026-11-19 用户确认按上述范围成稿；该确认不是启动评测、消耗订阅、重启服务或发布代码的授权。

### Key Decisions

- **两种入口共用运行机制**，而不是分别建设两套解题系统。Governs R5, R8, R10。（session-settled: user-approved — chosen over 两套独立执行系统：减少状态与裁决分叉）
- **人机协同首版指人工选题和指派**，不默认包含持续对话干预，也不等同 coach。Governs R5。（session-settled: user-approved — chosen over 首版加入运行中持续人工干预：先明确派题与浏览闭环）
- **无人值守针对固定、已授权评测集**，不自行扩展题源和目标。Governs R8, R9。（session-settled: user-approved — chosen over 通用自主拉题平台：范围及消耗可控）

### Requirements

**输入与映射**

- R1. 建题表单在填写前标明必填、选填与条件必填，助手生成和手工输入使用同一后端校验结果；当前必填为 name、description，缺省值与合法性约束不擅自加严。
- R2. 错误按字段路径展示并能定位输入框；本地尚未解析成功的编辑内容也必须阻止预览/提交，不得悄悄提交上一次合法值。
- R3. 助手提取内容先形成可审阅草稿，保留字段来源和版本；用户确认后提交，执行中的智能体发言不自动改题卡、不自动生成探索图事实。
- R4. 用户能由题目精确进入某次外部运行，查看其连接、客户端种类、状态、脱敏回合和裁决；刷新、切换运行、超过 500 条回合时不得丢失或串入其他会话内容。

**人工派题与客户端能力**

- R5. 人工选题、选择受支持客户端、检查范围与裁决准备后派发一次独立 headless 运行；提供浏览、取消和显式重新运行，不默认提供继续向运行中 CLI 发消息。
- R6. Claude 和 pi 各自解析官方事件格式；格式不支持、坏流和读取错误应可见，不能以“终端有字”或进程退出码判定接入成功。
- R7. 页面区分进程存活、最近输出、工具通道可用性与裁决终态；浏览器关闭不取消后台运行，后端重启不伪装成原生会话已恢复。

**固定评测集**

- R8. 批次启动前冻结选题及裁决配置，逐题执行并汇总通过数、未通过数、错误/中断数、耗时和已知消耗；每次尝试有独立任务、会话及证据，不借用模板或其他尝试的成功结果。
- R9. 批次必须具备人工确认的范围、有限并发、每次尝试时限、批次时限、尝试次数上限与取消能力；到达限制后停止派发并收尾，不自动获取新权限或改为无限重试。
- R10. 人工派题与批量调度经过同一内部启动服务，重复请求和并发争抢不产生重复有效运行；权限、范围与确定性裁决不得因调用入口不同而变化。
- R11. 解出只认本次任务适用的确定性 checkpoint 证据；格式合法、模型自报完成、原生客户端完成事件和退出码 0 均不能单独记为解出。
- R12. 未验证执行环境的隔离约束不得启动无人值守真实执行；task_scope 和提示词不能宣称约束了 CLI 自带 shell 的全部出站与文件访问。

### Key Flows

- F1. 管理用户审阅草稿、校验并确认建题；Covers R1–R3。
- F2. 管理用户派题 → CTFTutor启动CLI → 记录及裁决；Covers R4–R7, R10–R11。
- F3. 用户确认固定题集与预算 → 调度隔离尝试 → 逐题收尾及汇总；Covers R8–R12。

### Acceptance Examples

- AE1. Covers R1–R3：题面为空时明确标出题面必填；助手草稿缺题面同样受阻。checkpoint JSON 编辑为非法文本后，预览不能带旧合法对象通过。
- AE2. Covers R4, R6：同题有 Claude、pi 两次运行时，点任一运行都打开其唯一 session；600 条回合可连续浏览，切换时迟到响应不污染新会话。
- AE3. Covers R7, R11：客户端报 settled/正常退出但无通过证据，显示未解出原因；后端重启后历史仍可读，但失效运行显示 interrupted，不能显示为已恢复。
- AE4. Covers R8–R11：评测模板已有正确证据，新的尝试未提交答案时仍不通过；同一启动请求重复提交只产生一个批次或一次有效尝试。
- AE5. Covers R9, R12：取消批次或到达批次时限后不再启动新进程，在途运行受限收尾；未提供隔离验收证明时，批次显示 blocked，不调用模型。

### Scope Boundaries

**In scope**：上述两种入口、Claude/pi 单次运行、输入校验可见性、外部运行历史、固定题集的隔离评测与结果汇总。
存量 API 会话与内置引擎保留，不把 API 聊天连接解释为具备本地工具执行能力；本计划不重写其执行路径。

**首版评测题范围**：离线附件题和本地隔离靶场，且裁决可由现有受支持确定性探针完成。
包含本地网络靶机时必须通过 KTD8 的执行环境验收；不是给所有 loopback 服务或 Docker 网段授予整段访问权。
无可判定 checkpoint 的模板不可入批，不能以“可保存题目”代替“可评测”。

#### Deferred to Follow-Up Work

- 平台在线题、容器动态开关与平台提交的批量评测：现有 platform_challenges 单题→task 映射及环境归属不支持直接复制，需独立 attempt 关联设计后再纳入。
- 已声明远程目标的无人值守评测：待隔离 runner 的目标限制、模型出口和平台环境授权链共同验收后扩展；当前人工派题既有授权流程不被删除。
- 原生会话自动 resume、跨机器 runner、RPC 持续干预及教学 coach 重设计。
- 成本金额/token 硬上限：当前客户端不统一提供可强制的实时计量；首版以墙钟、尝试次数和并发作为硬限制，已知 token/成本只作统计，缺失显示未知。

**Considered and not built**：不引入通用工作流引擎或外部消息队列，现有 Go/PG 足以支撑有限批次；不因闲置无输出自动判死，长工具调用可能无文本；不把问卷回答当作安装依赖或复制登录凭据授权。

---

## Planning Contract

### Existing Evidence

2026-11-19 静态核对：草稿已校验，但非法probe编辑留本地；执行区已有3秒轮询，未带游标；CLI统一用Claude解析；孤儿清扫用12小时阈值；CLI未共用 ensureChallengeScope；任务可借兄弟会话证据；平台题只有单task绑定。路径见各单元，均未在本轮真机验证。

### Key Technical Decisions

- KTD1. **复用 agent_sessions 作为一次外部运行**：其 id 即 UI 所称 run_id，不另建同义 solve_runs 表；task_id、connection_id、可空 native_session_id 与 runtime_kind 各有职责。现有 kind=cli 保留，新增 runtime_kind 区分 claude/pi/未声明的 custom；不重命名存量表。实现 R4–R8。
- KTD2. **统一启动服务而非串 HTTP 请求**：从 startTask、ahDispatch、草稿指派抽取共用 admission、最终地址检查与登记派发逻辑；内置引擎和 CLI 仍各自启动。同一任务新启动须通过数据库原子占用，前端禁用按钮或进程内锁不足以覆盖多实例。实现 R5, R10。
- KTD3. **客户端驱动只负责启动和事件归一化**：Claude stream-json 与 pi JSONL 分别解析，统一生成可存储的消息、工具事件、诊断及原生终止信号；不让 parser 做裁决。stdout 严格解析，stderr 单独限量脱敏；允许已知可忽略事件，坏 JSON、超长行、scanner 错误和仅未知事件不能静默成功。实现 R6, R11。
- KTD4. **pi 首版选 JSON 单次模式，不用长期 RPC**：随包 1.5.2 文档已提供 session header、message_end、tool_execution_* 和 agent_settled；以 message_end 为最终文本，delta 只作临时展示，避免双写。MCP 使用原生 streamable HTTP；文档支持不等于接入实测已通过。实现 R5–R7。
- KTD5. **进程租约必须 fencing 写入**：session 增 execution_owner、lease_epoch、lease_expires_at、started_at、ended_at、last_output_at、terminal_reason；owner 是服务启动实例标识，不是用户 ID。续租反映 supervisor 进程存在，不依赖模型出字；MCP令牌绑定 session+epoch，turn/证据/终态写入按有效租约原子校验。丢租先停树，旧回调不能覆盖新状态。实现 R7, R10–R11。
- KTD6. **重启可浏览，不自动复活执行**：过期租约原子终结为 interrupted，批次停止自动派发；用户显式继续只领取未开始项，已开始而中断的尝试不静默重跑。显式重试创建新 attempt 和新 task/session，并受批次剩余预算约束；不以持久化 native_session_id 承诺 resume。实现 R7–R9。
- KTD7. **PG 持久批次和尝试，不复制历史结果**：新增 evaluation_batches、evaluation_items、evaluation_attempts。items 保存题面、checkpoint定义、材料摘要和精确授权来源的版本快照；attempts 保存独立 task/session 关联及裁决引用。材料只引用白名单内不可变内容或校验摘要，答案留裁决侧，运行工作区不含答案及探针原文。批次默认并发 1，允许 1–3；每项最大尝试默认 1，显式可设 2；每题及批次墙钟必须为正值。实现 R8–R11。
- KTD8. **隔离是无人值守的启动条件，不是 MCP 的附赠能力**：批次只在用户准备的隔离执行环境中启动，runner 能访问的目标、模型出口和本任务 MCP 必须有 OS/容器级限制及验收证据；必须证明越界目标不可达、裁决答案不可读。不能满足时返回 blocked，不退回宿主机裸跑。首版复用本地服务部署在隔离 runner 的能力，不新建远程执行平台；容器内回连地址与发布端口须在 smoke 中验证。实现 R9, R12。
- KTD9. **配置与凭据分开**：运行工作目录及临时 MCP 配置由驱动创建并退出清理，不改用户全局 Claude/pi 配置。pi 使用运行专属 PI_CODING_AGENT_DIR 和干净 cwd，保留显式内置 MCP 扩展；不加载未知项目扩展。provider 凭据只能通过用户明确授权的 runner 环境提供，缺失则 blocked，禁止复制个人 auth 文件。原生事件/诊断/assistant正文同样经过凭据脱敏。实现 R6, R12。
- KTD10. **评测按 attempt 结算**：passed 需当前 attempt 的 task/session 与确定性结果引用全部对齐；未通过、运行故障、超时、取消、中断分别统计。批次总分母为冻结题数，解出题数按 item 去重；重试次数另报，未开始项不得算失败解题。适用 R8, R11。

KTD1–KTD2 是已确认“共用运行机制”的技术落点；不扩展到重构全部内置 activity 会话。
没有新增 SDK、消息队列或第三方调度库；pi 原生 MCP 已存在，不自研 MCP 插件。

### High-Level Technical Design

```mermaid
flowchart TB
  Draft[助手或手填草稿] --> Check[后端字段校验与预览]
  Check --> Task[题目与材料]
  Task --> Human[人工选择客户端]
  Task --> Snapshot[固定评测项快照]
  Snapshot --> Queue[PG 批次调度]
  Human --> Admit[统一授权与启动闸门]
  Queue --> Admit
  Admit --> Run[session 运行与租约]
  Run --> Driver[Claude 或 pi 驱动]
  Driver --> Turns[脱敏事件与 turns]
  Driver --> MCP[会话级 MCP 工具]
  MCP --> Judge[确定性裁决]
  Turns --> UI[题目执行区与评测详情]
  Judge --> UI
```

```mermaid
sequenceDiagram
  participant S as 启动服务
  participant D as PG
  participant C as CLI
  S->>D: 检查后原子占用session及epoch
  S->>C: 配置和stdin
  C-->>S: JSONL及MCP调用
  S->>D: 验租约 写脱敏回合与裁决
  C-->>S: 退出
  S->>D: 守卫结算
```

```mermaid
stateDiagram-v2
  [*] --> preparing
  preparing --> blocked: 前置检查失败
  preparing --> running: 占用并成功spawn
  running --> passed: 证据齐全且终态提交成功
  running --> failed: 未解出或执行错误
  running --> timed_out: 达到时限
  running --> canceled: 用户取消
  running --> interrupted: 丢租或服务中断
  blocked --> [*]
  passed --> [*]
  failed --> [*]
  timed_out --> [*]
  canceled --> [*]
  interrupted --> [*]
```

图中的 preparing/blocked/passed/timed_out 是运行结果投影；不直接替换 agent_sessions 既有状态枚举。
底层 open/awaiting_reply 对应活跃；done 只有通过证据后投影 passed；failed 加 terminal_reason 区分未解出、启动/协议错误和超时。
批次由 pending → running → completed/canceled/interrupted 转移，重启只能显式继续 interrupted 批次。

### Risks And Prerequisites

**真实无人值守验收前置仍开放**：尚未取得符合 KTD8 的 runner 隔离证据、provider 准备与额度授权；U1–U7 可实施，U8 的真实评测不得越过此前置。恢复路径是在用户确认的本地隔离环境完成网络/文件拒绝与模型/MCP连通 smoke，而非降低边界。

- **凭据与配额**：pi 隔离目录不自动继承个人登录态；provider/runner 准备是用户动作。不能读取密钥正文“确认”，也不能静默回退到用户全局目录。
- **平台题单一映射**：首版拒绝把平台在线题作为评测模板，不移动平台账号、环境所有权或历史提交；人工路径维持现有能力。
- **跨实例及迟到回调**：启动互斥与 KTD5 必须一起生效，不允许先开放批量接口、后补租约保护。
- **存量会话**：迁移只增列/表，保留历史显示；无租约的旧活跃运行启动新调度前显式核对，不批量认领或误杀。存量人工会话证据池语义不追溯改写，评测通过新 task 隔离。

### Sources And Research

- 实现及测试位置见 U1–U8，关键行为依据见 Existing Evidence。
- pi 1.5.2 随包官方 `docs/json.md`、`docs/cli.md`、`docs/mcp.md`、`docs/sessions.md`；包来源字段为 `earendil-works/pi`。已静态确认 JSONL、原生 MCP 和配置目录机制，未执行模型；实施时将脱敏协议 fixture 纳入测试，不能依赖某台机器的文档路径。
- 相关既有设计：[智能体编排](2026-11-16-agent-orchestration.md)、[统一建题工作区](2026-11-16-unified-challenge-workspace.md)。与本计划冲突的未来意图按本计划对应 R-ID 收敛；历史验收记录保留。

---

## Implementation Units

### U1. Make Draft Validation Visible

- **Goal / Requirements**：建题时看得见必填及具体错误，Covers R1–R3 / F1 / AE1。
- **Dependencies**：无。
- **Files**：修改 `server/challenge_drafts.go`、`server/challenge_draft_assistant.go`、`web/src/components/ctf/challenge-form-fields.tsx`、`challenge-create-state.ts`、`challenge-create-wizard.tsx`；测试 `server/challenge_drafts_test.go`、`server/challenge_draft_assistant_test.go`、`web/src/components/ctf/challenge-create-state.test.ts`，新增 `web/src/components/ctf/challenge-validation.test.ts`。
- **Approach**：沿用 DraftIssue，集中表达字段约束及展示元信息；合法草稿值与编辑中非法值分开，但整体提交资格必须同时检查。保留 draft revision、来源标签与后端最终裁决，不为离线题新增地址必填。
- **Test scenarios**：
  1. 空名称或题面由手填、文本助手、图片助手进入时，均定位到相同字段。
  2. 地址留空合法；填写非法地址、未知分类和 checkpoint 错误时不允许提交。
  3. 已有合法 probe 后编辑成坏 JSON，点击下一步不得提交旧对象；纠正后可恢复。
  4. 助手回包未带必填内容保留可编辑草稿，不变成已完成；过期 revision 不覆盖新输入。
- **Verification**：状态测试覆盖输入资格；真实浏览器证明字段提示、定位与预览阻塞，单元测试不能替代 DOM 验收。

### U2. Unify Admission And Run Ownership

- **Goal / Requirements**：启动前守卫一致，运行有可核对的归属，Covers R5, R7, R10–R12 / F2。
- **Dependencies**：无；U1 可独立完成。
- **Files**：修改 `db/schema.sql`、`db/agenthub.go`、`server/challenge_dispatch.go`、`server/agenthub_dispatch.go`、`server/server.go`；新增 `server/solve_admission.go`；测试 `db/agenthub_test.go`、`server/challenge_dispatch_test.go`、`server/agenthub_dispatch_test.go`、新增 `server/solve_admission_test.go`。
- **Approach**：按 KTD1–KTD2、KTD5 建模；将最终环境地址和 task_scope 检查放在 spawn 前。连接被禁用、题目终态、无裁决能力或任务已有活动执行时拒绝新启动；现有内置启动也参与任务占用，不为检查范围而调用 launchTask。
- **Execution note**：先为两个入口的越界与并发争抢补失败集成测试，再抽取服务。
- **Test scenarios**：
  1. 两个实例同时启动同任务只得到一个有效占用；相同幂等键重放返回原运行，不创建第二个进程。
  2. 未授权远程地址经人工 CLI 和批次入口均在 spawn 前拒绝，且不改 task_scope。
  3. 平台环境更新地址后重新检查最终目标，不能沿用旧授权。
  4. 内置引擎已执行时 CLI 新启动受阻，反向同理；自由聊天不误占题目。
  5. 跨用户读取或操作运行不暴露题目存在性；存量无租约历史仍可浏览。
- **Verification**：独立 PG 的事务与路由测试证明原子性；假进程计数证明拒绝后零 spawn，不能只断言 HTTP 状态。

### U3. Normalize Claude And Pi Events

- **Goal / Requirements**：两客户端真实输出各自解析并可靠落库，Covers R4, R6, R11 / AE2–AE3。
- **Dependencies**：U2。
- **Files**：修改 `agenthub/cli/cli.go`、`claude_stream.go`、`server/agenthub_dispatch.go`、`server/agenthub_spawn.go`、`web/src/components/ctf/agent-hub/connection-form-dialog.tsx`；新增 `agenthub/cli/pi_stream.go`、`agenthub/cli/events.go`；测试 `agenthub/cli/claude_stream_test.go`、新增 `agenthub/cli/pi_stream_test.go`、`agenthub/cli/events_test.go`，扩展 `server/agenthub_spawn_test.go`。
- **Approach**：按 KTD3–KTD4、KTD9 引入 runtime 声明与驱动分流；旧 custom 命令可保留，但未声明协议的不允许加入无人值守。新增驱动使用结构化 argv 表达路径，处理 Windows 含空格可执行路径，不经 shell。pi 不持有长期 RPC stdin，配置及模型凭据按 KTD9 分离。
- **Test scenarios**：
  1. Claude 整块 assistant 与部分事件均可采集；pi session header、message_end、工具事件归属正确。
  2. pi text_delta 后再到 message_end 不重复正文；toolCallId 可关联事件。
  3. CRLF、分块行、Unicode 分隔符、坏 JSON、超长行、stderr 诊断不会串成 assistant 成功消息。
  4. 原生 result/agent_settled 但没有裁决证据时不进入 passed。
  5. 临时配置只含本会话 MCP；缺 runner provider 配置阻塞，不读取或复制个人 auth 文件。
  6. assistant 正文、工具输入和诊断中的测试令牌都被脱敏；不持久化模型隐式推理内容。
- **Verification**：脱敏官方事件 fixture 和假 CLI 证明协议；经单独授权后各跑一题证明原生 MCP 回连。fixture 测试不代表客户端真机通过。

### U4. Fence Lifecycle And Terminal Writes

- **Goal / Requirements**：丢租、取消、退出和重启不会写出假运行态，Covers R7, R10–R11 / AE3。
- **Dependencies**：U2–U3。
- **Files**：修改 `db/agenthub.go`、`db/db.go`、`server/agenthub_spawn.go`、`server/agenthub_dispatch.go`、`server/mcp_agent.go`、`server/agenthub_sessions.go`；新增 `server/solve_lifecycle.go`；测试 `db/agenthub_test.go`、`server/agenthub_spawn_test.go`、`server/mcp_agent_test.go`、新增 `server/solve_lifecycle_test.go`。
- **Approach**：按 KTD5–KTD6 对续租、MCP鉴权、证据和终态写入设置 epoch 守卫；失效令牌立即拒绝。取消先写受守卫终态再停进程；Windows 停树，Unix 用进程组收尾，不仅 kill 父进程。清理临时配置、管道及租约，历史回合保留。
- **Test scenarios**：
  1. 旧 epoch 的 submit_flag、turn 插入及 OnExit 都不能覆盖已取消或新 epoch 运行。
  2. 无文本但进程仍存活时只显示最近输出较早，不自动判定死亡；到硬时限才结束。
  3. 重启实例只回收过期租约，不误杀另一实例；旧进程回连被拒绝。
  4. 父进程退出但孙进程占管道时可有界收尾，取消后无残留占用。
  5. 正确证据与超时/取消同时到达时只有一个终态胜出，结果保留裁决及原因。
- **Verification**：受控假进程、可控时钟与独立 PG 交错测试覆盖竞态；真实 Windows 和目标部署环境分别验停树，不以跨平台编译冒充通过。

### U5. Make Task History Addressable

- **Goal / Requirements**：用户选中哪次运行就查看哪次历史，Covers R4, R7 / AE2–AE3。
- **Dependencies**：U2–U4。
- **Files**：修改 `server/agenthub_sessions.go`、`db/agenthub.go`、`web/src/components/ctf/task-execution-panel.tsx`、`web/src/app/(main)/ctf/challenges/detail/agent-hub-dispatch-card.tsx`、`web/src/app/(main)/ctf/challenges/detail/page.tsx`、`web/src/lib/types.ts`；新增 `web/src/components/ctf/solve-run-state.ts` 及 `solve-run-state.test.ts`，扩展 `server/agenthub_api_test.go`。
- **Approach**：扩展现有执行区，URL 携带 session 标识且服务端核对 task 归属；以游标分页加增量轮询去重，不重建 SSE 系统。会话切换带请求代次或取消旧请求，终态先补齐末尾回合再停轮询。状态显示区分 R7 四类信号。
- **Test scenarios**：
  1. 600+ 回合分页完整，无重复且顺序一致；终态后最后回合仍出现。
  2. A会话请求延迟、切换B后A回包不能覆盖B；task变化同理。
  3. session 不属于 URL task 或用户不可见时返回404，不回落到其他人的记录。
  4. 刷新保留选中运行，浏览器断网重连从游标补齐，关闭页面不取消后台。
  5. failed/interrupted 不显示为进行中，历史耗时不持续增长。
- **Verification**：状态单元测试证明合并规则；浏览器实点证明深链接、换选、长历史及错误态。内置引擎会话页做冒烟，确认没有混用数据源。

### U6. Freeze Evaluation Inputs And Isolate Attempts

- **Goal / Requirements**：评测输入固定，每次尝试不借用历史结果，Covers R8, R10–R11 / AE4。
- **Dependencies**：U2–U4。
- **Files**：修改 `db/schema.sql`、`server/server.go`；新增 `db/evaluation.go`、`server/evaluation_api.go`、`server/evaluation_attempt.go`；新增测试 `db/evaluation_test.go`、`server/evaluation_api_test.go`、`server/evaluation_attempt_test.go`。
- **Approach**：按 KTD7、KTD10 实现批次、项与尝试的事务关系；启动只支持本计划 Scope Boundaries 的模板类型。每次尝试通过内部建题事务生成新 task，设置明确 owner/mode、重建 checkpoints、精确范围引用和材料记录，不复制探索图、probe results、flags、平台提交或旧会话。生成的任务可在批次详情打开但不混入原题集合。
- **Test scenarios**：
  1. 冻结后修改模板题面或 checkpoint 不影响该批次；材料内容变更或被删除则明确阻塞，不偷偷换版本。
  2. 模板先前已解出，新 attempt 不自动 passed；两次尝试的task/session及证据不同。
  3. 不支持的 checkpoint、平台在线绑定或缺少可判定检查点在预检失败，不产生运行。
  4. 任一事务步骤失败无半成品attempt，重放不重复生成任务。
  5. 越权选择模板、下载材料、查看批次或结果均拒绝，未向客户端下发答案材料。
- **Verification**：独立 PG 测试证明快照、隔离与回滚；材料目录测试覆盖白名单与摘要，不用真实答案作截图或日志。

### U7. Schedule Bounded Evaluation Batches

- **Goal / Requirements**：无需逐题点击也能有限、可取消地完成批次，Covers R8–R12 / F3 / AE4–AE5。
- **Dependencies**：U4、U6。
- **Files**：新增 `server/evaluation_scheduler.go`、`server/evaluation_summary.go`；修改 `server/evaluation_api.go`、`db/evaluation.go`；新增测试 `server/evaluation_scheduler_test.go`、`server/evaluation_summary_test.go`，扩展 `db/evaluation_test.go`。
- **Approach**：PG 原子 claim 到 attempt 后调用 U2 启动服务；按 KTD7 预算取最早截止时间，排队也计入批次墙钟。批次状态与 claim 在事务内一致，取消后不再 claim；已 claim 尚未spawn也需复查取消。实例崩溃按 KTD6 停止自动续跑。隔离、凭据、连接能力与裁决缺一均 blocked，等待条件不能占用无界运行名额。
- **Test scenarios**：
  1. 两调度实例抢同item只启动一次；运行数不超过批次和连接上限。
  2. 超时、取消与刚claim并发时不启动新进程；在途按最早硬截止结束。
  3. 默认一次不重试；设两次时仅用户已允许的运行错误触发有限重试，错误答案不无限重试。
  4. 服务重启后批次 interrupted，只有显式继续才取未开始项；已中断项不被偷偷再跑。
  5. 全部成功、部分失败、全blocked、取消前零执行时，分母/已解题数/尝试数/未知成本均正确。
  6. 环境隔离证明缺失或配置失效时零 spawn；模型额度或平台授权错误不得自动换凭据。
- **Verification**：假进程与可控时间证明边界，PG并发测试证明不重入；假CLI通过不等于无人值守真机已验收。

### U8. Deliver Evaluation UI And Real Acceptance

- **Goal / Requirements**：两种使用方式可用且证据可复核，Covers R1–R12 / F1–F3 / AE1–AE5。
- **Dependencies**：U1、U3–U7。
- **Files**：修改 `web/src/app/(main)/ctf/challenges/page.tsx`、`web/src/components/ctf/task-execution-panel.tsx`、`web/src/lib/api.ts`、`web/src/lib/types.ts`；新增 `web/src/components/ctf/evaluation-panel.tsx`、`evaluation-state.ts`、`evaluation-state.test.ts`；扩展 `server/evaluation_api_test.go`；更新 `docs/architecture.md`、`docs/playbooks/operations.md`、`docs/playbooks/concepts.md`，实施时在既有 tasks/ 下建立单一任务卡。
- **Approach**：题库提供人工派题与评测入口，不与 solve/coach 复用一个模式下拉；批次页展示预检、预算、逐项状态、汇总及回到 task/session 的链接。取消/继续/重试使用相同服务端权限与幂等规则。文档只记录当前实际落地能力，不把计划文字复制成实现事实。
- **Test scenarios**：
  1. 由输入错误到修正、人工派题、选择运行、裁决与历史浏览完成整条路径。
  2. 固定3道本地测试题分别通过、未解出、超时，汇总可逐项打开证据；另测中途取消。
  3. Claude与pi各自一条真实MCP闭环；pi不能用Claude证据代替，错误flag不得通过。
  4. 在隔离runner证明未授权测试地址不可达、答案不可读、模型与本任务MCP仍可用；禁止用真实第三方目标作拒绝测试。
  5. 手机与桌面布局能定位错误和运行；内置引擎、coach、存量API会话入口无回归。
- **Verification**：按下方 Verification Contract 收证；真实运行需先确认额度、隔离环境及当前目标。任何真机项未跑都保留未验证，不用单测替代。

---

## Verification Contract

本节列的是未来实施的验证要求；本轮仅成稿与文档检查，未执行以下功能测试。

| 层次 | 检查方式 | 通过信号 |
|---|---|---|
| Go纯逻辑 | `go test ./agenthub/cli/ ./probe/` | fixture、解析、裁决边界全部执行通过 |
| PG集成 | 用独立 test/e2e 库设置 CTF_PG_DSN，串行运行 `go test -p 1 ./db/ ./server/` | 库名/可达性核验通过且目标用例不是 skip |
| 周边回归 | `go test ./score/ ./coach/ ./report/` | 原有教学与报告行为无回归 |
| 前端状态 | `node web/src/components/ctf/challenge-create-state.test.ts` 及各新增纯状态测试文件；沿用显式 .ts 加载方式 | 新状态分支全部执行；不创建另一套测试工具链 |
| 类型与规范 | `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`；Biome仅检查改动文件 | 无新增类型或规范错误 |
| 静态导出 | `npm --prefix web run build:static`（Git Bash环境） | Next导出成功且路由可加载 |
| UI真实操作 | 启动开发服务，浏览器验证 AE1–AE5 及 U8 场景 | 字段定位、深链接、历史和批次操作实际可用 |
| 进程与隔离 | Windows及实际runner分别跑受控进程树与网络/文件边界 smoke | 无残留、无越界、模型/MCP回连可用 |
| 模型闭环 | 获授权后各客户端一题，再运行3题批次 | 可对账输入→session→turns→探针→结果，不泄露答案 |
| 文档门禁 | `node scripts/check-docs.mjs`、doc-keeper lint | 无新增错误，当前实现文档与真实证据一致 |

失败按字段输入、协议、进程/租约、MCP鉴权、范围/隔离、裁决六类归因；同一能力保留一条可判定证据，不反复追加耗额度脚本。
前端纯状态测试无法证明DOM行为，PG事务测试无法证明客户端协议，MCP成功不证明CLI自带shell受到网络隔离。

---

## Definition of Done

- R1–R12 均有实现单元和实际验证对应；U1–U8 每项场景有通过或明确未通过的记录。
- Claude和pi分别有真机闭环，输入错误与错误flag负向路径通过；无人值守有隔离runner证据及批次结果，不仅是mock调度。
- 新接口无越权与凭据泄漏，旧epoch无写入能力，取消/超时/重启不留下假运行态或后台进程树。
- 文档通过门禁且单一owner清晰；移除本轮废弃尝试与临时配置，保留正式fixture和测试，不删除既有测试套件。
- 任何缺少凭据、隔离环境或额度授权的真机项均标为待验证，整项不得宣称完成；用户验收前任务卡至多 done，不自行 accepted。
- 计划本身不持有执行进度；实施时唯一任务卡记录单元进展及证据，热状态仅留链接。Q3可用账号通知继续由原问卷持有，不新增后台监控承诺。
