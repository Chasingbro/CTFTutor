# 核心概念

读懂这篇，你就能理解 CTFTutor 与普通扫描器的差别，以及它为什么能走完多步利用链。
约 20 分钟。

## 一句话概括

你给目标，planner 决定往哪测，worker 领一条意图去执行，结果写回两张图，图一变又唤醒 planner
——直到目标被证明或没有新方向。

## 双图架构

系统把"目标是什么"和"测到什么程度"拆成两张相互独立的图。

```mermaid
flowchart LR
  subgraph EG["探索图（每任务独立）"]
    G["goal 目标"] --> I["intent 意图"]
    I --> F["fact 事实"]
    F --> FD["finding 漏洞"]
  end
  subgraph AG["资产图（全局共享）"]
    RD["root_domain"] --> SD["subdomain"] --> SV["service"] --> EP["endpoint"]
  end
  I -. anchor .-> SD
  F -. anchor .-> SV
  FD -. anchor .-> EP
```

**资产图（Asset Graph）**：跨任务共享的真值库。节点为 `root_domain`、`subdomain`、`ip`、
`service`、`app`、`endpoint`，归属公司。域名到端点的父子关系与去重 key 全由程序计算，
agent 只提交原始信息。它的价值是"同一资产只记一次"，下次任务不用重新收集。

**探索图（Exploration Graph）**：每任务独立的推进链。节点为 `goal`（目标）、`intent`（意图）、
`fact`（事实）、`finding`（漏洞）、`hint`（提示），靠 `spawns`、`derived_from`、`yields`、
`proves` 连成血缘。它回答"哪个方向派生自哪些事实、产出了什么"。

**锚点（anchor）**：`exploration_anchors(node_id, asset_id)` 把意图、事实、漏洞锚到具体资产。
由此两个方向都能查：从某个探索方向看它打了哪些资产；从某个资产反查它被哪些意图测过。
这也是「资产覆盖图」的数据基础。

## 四种 agent 的分工

| Agent | 职责 | 关键约束 |
|---|---|---|
| goals | 把用户输入分解为目标，提取测试范围 | 只做一次，产出 goal 节点 |
| planner | 读探索图态势，判断方向，派意图 | **唯一**的意图生成者 |
| worker | 领一条意图，用真实工具执行，写回结果 | 每次只做一条意图 |
| mainagent | 人在环路对话 | 你直接与它交互 |

设计上刻意让 planner 独占意图生成权：如果多个角色都能派活，方向会互相冲突。
worker 做完一条就停，不自己找下一个方向——这样每条推进都能在图上溯源。

## 事件驱动的执行闭环

```mermaid
sequenceDiagram
  participant EV as 图变更 debounce
  participant P as planner
  participant FR as frontier 意图队列
  participant W as worker
  participant PX as 记录代理
  participant DB as 双图 + activity

  EV-->>P: 唤醒
  P->>DB: 读态势（graph_overview + coverage/scope）
  P->>FR: 派 0..N 个意图
  Note over P,FR: 大多数唤醒派 0 个——无新方向即收敛
  W->>FR: claimNext 领一条意图
  W->>DB: 取意图 asset_ids 的原始资产
  W->>PX: 真实工具执行
  PX-->>W: 响应（全程留痕）
  W->>DB: 写回 fact / asset / finding
  DB-->>EV: 图变更
  EV-->>P: 再次唤醒
```

关键点是**大多数唤醒派 0 个意图**。这正是系统的收敛机制：没有新方向就自然停下，
不需要你手动停任务。看到任务"不再动"通常意味着它认为测完了，而不是卡死。

## 为什么能走完多步利用链

真实攻击链有前后依赖（注入点 → 取凭据 → 横向 → 提权）。两个机制解决这个问题。

### planner 的共享 todolist

planner 每次唤醒是**全新会话**，没有上次的记忆。靠一份按任务保留的待办清单，
它把串行链记录一次，之后按依赖逐轮推进：

```mermaid
flowchart TB
  T1["1 注入点<br/>已完成"] -.前置满足.-> T2["2 取凭据<br/>进行中"]
  T2 -.-> T3["3 横向<br/>待前置"]
  T3 -.-> T4["4 提权<br/>待前置"]
```

每轮只对"前置步骤已完成、依赖的 fact 已存在"的那一步派意图，并把已满足的步骤标完成。
效果是攻击链在"无状态会话"下依然稳定推进、不重复、不错序。

### worker 间的过程级信息交换

有价值的观察常常出现在某个 worker 的**执行过程**里（一个报错、一段响应、一个隐藏参数），
却未必被写成正式 fact。为避免重复劳动，worker 可以跨 work 检索：

| 工具 | 作用 |
|---|---|
| `search_all_worker_traces(q)` | 在本任务其他 work 的执行过程里按关键字检索，自动排除自己那条意图 |
| `list_worker_traces` | 看有哪些 work 跑过 |
| `get_worker_trace(intent_id, step_ids)` | 取某个 work 具体几步的完整内容 |

信息以"执行过程"为粒度在 worker 之间流动，但边界不变：每个 worker 仍只做自己领到的那条意图。

## 意图的生命周期

意图是系统的调度单元。状态流转如下：

```mermaid
stateDiagram-v2
  [*] --> open: planner 派发
  open --> running: worker 领取
  running --> exhausted: 执行完毕
  running --> paused: 任务暂停
  paused --> running: 恢复
  running --> stopped: 任务停止
  exhausted --> [*]
  stopped --> [*]
```

`exhausted` 表示这条意图已经跑完，不代表找到了漏洞。找不到漏洞是常态。

## 你需要知道的边界

- **不是被动扫描器**：它按 planner 的判断主动选择方向，不是遍历所有 URL。
- **收敛靠"没有新方向"**：任务停住不等于出错，先看探索链路上是否还有未覆盖分支。
- **每个任务独立探索图**：跨任务共享的只有资产图。
- **工具执行全程留痕**：流量录制代理在 `127.0.0.1:9788`，Bash 与 HTTP 都有记录。

## 智能体编排的四项实现裁定

「实现期裁定」是开发时对原设计做出的明确取舍，不是新功能名；四项已获[用户反馈确认](../../feedback/2026-11-16-agent-orchestration.md)。

| 说法 | 通俗解释 | 实际操作 |
|---|---|---|
| `probe` 拒绝 `flag_match` | 普通探针不能旁路提交 flag；`flag_match` 是核对 flag 的 checkpoint 类型，不是被禁用的能力 | 候选 flag 走 `submit_flag`，不走通用 `probe` |
| CLI 未裁决退出落 `failed` | CLI 是命令行智能体进程；退出码 0 只说明进程正常结束，不说明题解正确 | 看确定性裁决与会话终态，不凭智能体自报完成验收 |
| 第 4 步未复用 `DispatchPicker` | 拉题弹窗要「给已选题选智能体」；原组件是「给固定智能体选题」，方向相反 | 第 4 步用内联智能体下拉，也可选不指派 |
| `BuildClaudeArgs` 去掉 prompt 参数 | 只改内部函数签名，不是不再给 Claude 提示词；提示词改走标准输入 stdin，而非命令行 argv | 用户无需改提示词；排障区分启动参数与标准输入 |

取舍理由见[设计稿 §14](../plans/2026-11-16-agent-orchestration.md#14-实现回写2026-11-16)，收验步骤见[日常操作](operations.md#智能体回复的收验)。

## 本地智能体派发、MCP 与会话历史

这三件事由不同机制负责，MCP 不负责保活，也不会接管桌面上任意已打开的 Claude/pi 会话。

| 环节 | 当前实现 | 不代表什么 |
|---|---|---|
| 启动与运行 | 后端根据连接命令用 `exec.Command` 创建子进程，prompt 从 stdin 送入；进程表按 session_id 管理，缺省硬超时 30 分钟 | 不是向已有桌面会话派消息；进程有 PID 不证明模型仍在产出 |
| 工具回连 | 后端签发会话令牌，Claude 经临时 MCP 配置回连；工具请求按 session 绑定 task | 令牌有效期 24 小时不是进程保活承诺；后端重启丢失内存令牌，不保证自动恢复 |
| 输出与历史 | stdout/stderr 送入 Claude stream-json 解析器，识别到的回复/工具事件写入 `agent_session_turns`，由 `agent_sessions.task_id` 关联题目 | 历史保存在数据库不等于原生 CLI 上下文可续跑，也不等于内置引擎的 activity 会话 |
| 浏览 | 任务外部会话列表取 `/tasks/{id}/agenthub`；单会话回合取 `/agenthub/sessions/{id}/turns` 并按 since 增量读取 | MCP 不是前端聊天流；同一任务的内置会话与外部会话是两类记录 |

当前仅有 `claude-cli`、`custom-cli` 两种 CLI 型别；读取输出统一经过 `ParseClaudeLine`，
不能因为能启动 pi 命令就宣布 pi 协议已适配。未知格式或坏 JSON 会被忽略，需在后续计划中明确报错与验收。
当前未建立可靠的原生会话 resume 协议；浏览器刷新后读回历史与 CLI 中断后继续解题是两个不同能力。

实现依据：`server/agenthub_spawn.go`、`server/agenthub_dispatch.go`、`server/mcp_agent.go`、
`server/agenthub_sessions.go`、`agenthub/cli/claude_stream.go`。新需求原文见[编排反馈更正](../../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)。

新增能力（2026-11-19）：pi 用 `--mode json` 的 JSONL 解析器，与 Claude 分流；`adapter_kind=pi-cli`
即声明该协议。每次 CLI 执行持 owner+epoch 租约，重启只把过期运行标 `interrupted`，不自动续跑。
固定评测的每次尝试另建 task/session，模板先解出也不会让新尝试通过。

## 延伸阅读

- 双图与意图生命周期的架构图：[../../README.md](../../README.md)（「系统技术架构」一节）
- 实际怎么用：[quickstart.md](quickstart.md)、[operations.md](operations.md)
