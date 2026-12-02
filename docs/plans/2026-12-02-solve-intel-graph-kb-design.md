---
title: AI 自动解题情报图谱、可复用知识库与人类节点级精准干预设计
type: design
date: 2026-12-02
status: reviewed-v2
---

# AI 自动解题情报图谱、可复用知识库与人类节点级精准干预

> 本文件是设计稿（v2，已吸收 Qoder CLI / `GPT-6.2 Astra` 独立代码级评审意见），聚焦 **AI 自动解题（`tasks.mode = 'solve'`）**。**指导模式（`coach`）当前挂起、不做任何改动**。本稿评审修订完成后，再视确认结果拆分实施计划；不自动 commit、push 或重启。

## 1. 目标与范围边界

### 1.1 核心目标

围绕 AI 自动解题构建一套**人机共享、跨运行/跨模型可交接、跨题目可复用**的情报与知识闭环：

1. **题内实时情报链图（Live Intel Graph）**：基于现有 `exploration_nodes` / `exploration_edges` 演进为面向 CTF 解题的因果情报链黑板，清晰展示 `origin/fact/hypothesis → intent → finding` 与 `origin='probe'` 探针事实。
2. **跨题可复用知识库（Reusable KB）**：把现有 `kb_nodes` / `kb_edges` / `kb_packs` / `kb_steps` 中**已发布且允许跨题共享的投影**接入 AI 解题期检索，赛后优先沿有效情报链主干回流沉淀。
3. **AI 图谱与知识库操作能力 + 专用 Skill**：按通道安全等级分别开放读写/只读工具，并新增专用操作规范 `skills/ctf-intel-graph/SKILL.md`，约束 AI 何时查、何时写、如何建边与防噪音。
4. **人类节点级精准干预（Node-Anchored Intervention）**：把「人类加提示」从泛泛的全局聊天升级为**挂载到具体图节点上的精准批注**——人类可在 CTF 题目页实时查看情报链图，对具体节点挂载人工批注、手工注入已验证线索、对 `fact`/`finding` 标记证伪并记录原因、置顶焦点。

### 1.2 明确的非目标与硬性红线

- **零改动挂起中的 `coach` 模式**：不改 `server/hint_gate.go`、`server/hint_generate.go`、`server/challenge_api.go`、`server/progress_api.go`、`coach/` 与 `score/`。为此，本设计的 `solve` 人工批注**物理隔离于旧 `kind='hint'` 查询域**（见 §4.2），绝不进入既有提示预算、CCI 与用户进度统计。
- **不引入独立图数据库（如 Neo4j）**：继续以 PostgreSQL 现有 `exploration_*` 与 `kb_*` 表为唯一事实源。
- **裁决与安全底线不动**：
  - 图中的 `finding`、`proves`、人工确认和置顶均**非通关判据**；flag 与 checkpoint 通关只读 `probe_results` 确定性裁决记录；人类和模型写入均不得冒充 `origin='probe'` 或修改裁决记录；
  - `ScopeGuard`（`probe.AllowedTarget`）不动；
  - 任务可见性不授予写权限（见 §6.1 权限矩阵）；
  - 凡不能在写事务内证明“停止、换代或重派后，迟到请求不会提交”的 MCP 通道，一律限于只读（见 §5.1）。

## 2. 已核实现状与缺口

| 能力模块 | 现有落点 | 现状（经源码核实） | 本设计要补齐的缺口 |
|---|---|---|---|
| 题内探索图存储 | [db/schema.sql](../../db/schema.sql)、[db/exploration.go](../../db/exploration.go) | 已有 7 种节点、5 种边（`spawns/derived_from/yields/proves/covers`）；现代图根为 `fact(state='origin')`（兼容旧 `begin`）；`AddNode`/`Link`/`Anchor` 为独立调用且外键不校验同图 | 补独立 `kind='guidance'` 与 `guides` 边、`fact='hypothesis'` 状态；补**单事务同图校验原子写入**方法与乐观版本冲突检测 |
| `planner_worker` 协作 MCP | [server/mcp_worker.go](../../server/mcp_worker.go)、[db/worker_records.go](../../db/worker_records.go) | 写操作在 DB 事务内锁 `worker_assignments`（session+epoch+intent+slot+generation）并做幂等账本；worker 读上下文带投影、预算与 `Untrusted` 标记，但 fact 投影未透出 `state` | `record_fact` 扩展父边与状态（幂等哈希覆盖全部新参数）；读上下文透出 `state`、锚定 `guidance` 与 `dismissed` 死路；新增 `kb_search`/`kb_node_neighbors` |
| `direct_cli` 入站 MCP | [server/mcp_agent.go](../../server/mcp_agent.go) | 仅在请求入口校验 `consumeAgentToken`，本机普通 CLI 缺少事务内租约 fencing | **MVP 阶段仅向 `direct_cli` 开放只读图谱与 KB 工具**；待补齐事务内 session/epoch fencing 后再开放写图 |
| 冷图与概览投影 | [agent/coldgraph.go](../../agent/coldgraph.go)、[agent/compaction.go](../../agent/compaction.go)、[agent/tools.go](../../agent/tools.go) | `coldgraph` 仅排除 `covers`，不识别 `pinned`/待核实批注；`graphOverviewData` 仅取最近 50 条 hint，近期 finding 投影不含 `state` | 显式定义新状态与 `guides`/`guidance`/`pinned` 在画布、摘要、冷图、导出四处的语义一致性 |
| 跨题知识库 | `kb_nodes`/`kb_edges`/`kb_packs`/`kb_steps`、[db/kb.go](../../db/kb.go)、[server/kb_api.go](../../server/kb_api.go)、[server/kb_extract.go](../../server/kb_extract.go) | `ListPublishedKBNodes` 仅按 `status='published'` 放行；`kb_steps` 无独立状态列且含敏感列；`kb_redact` 依赖来源题卡 | 新增严格发布门槛 + 白名单字段投影的只读检索接口；赛后提取优先消费情报链主干 |
| CTF 前端视图 | [detail/page.tsx](../../web/src/app/(main)/ctf/challenges/detail/page.tsx)、[exploration-graph.tsx](../../web/src/components/exploration-graph.tsx) | CTF 详情页仅挂赛后 `kb-graph`；`explorationGraph` 上限 2000 节点 / 5000 边并拼接继承图 | CTF 详情页接入实时「情报链」Tab（标注截断与继承只读）与节点精准干预侧栏 |

## 3. 总体架构

```
                    ┌──────────────────────────────────────────┐
                    │       跨题可复用知识库 (kb_* 表)          │
                    │  仅已发布节点/边/包 + 白名单共享步骤投影   │
                    └──────────▲────────────────────┬──────────┘
                               │ 赛后主干回流        │ 战前/卡点只读检索
                               │ (kb_extract)       │ (kb_search / kb_node)
                               │                    ▼
┌──────────────────────────────┴──────────────────────────────────────────────┐
│                  题内实时情报链图 (exploration_nodes / edges)                │
│  fact(origin) ─► fact/hypothesis ─(derived_from)─► intent ─(yields)─► finding│
│                                  ▲                                          │
│                  guidance ─(guides)┘     [通关唯一裁决: probe_results +     │
│           [人工精准批注 / 置顶 / 标死路]     origin='probe' 的只读 fact]     │
└───────────▲────────────────────────▲────────────────────────▲───────────────┘
            │                        │                        │
   人类操作员（Web UI）     内置 planner + guest worker    外部 direct_cli
  - 认证且满足归属授权     - planner: 读全图+同事务采纳    - MVP 严格只读：
  - 单事务原子写节点+边       guidance(adopted+边)           读图摘要/查KB
  - 节点锚定加 guidance    - worker: mcp_worker 事务内     - 补齐事务 fencing
  - 手录 fact / 标死路       fencing 写带父边 fact/dead_end   后再开放写图
```

## 4. 数据模型与契约增量

遵循 `AGENTS.md` 迁移规范：表名不改；所有变更幂等写入 `db/schema.sql`，**同时更新 `CREATE TABLE` 初始约束与存量 `DO $$` 条件重建的检测条件和重建体**（确保空库、存量旧库、旧库连续启动两次三者最终约束一致）。

### 4.1 边关系扩展（`exploration_edges`）

现有 `ck_edge_rel`：`('spawns','derived_from','yields','proves','covers')`。
新增一种关系：
- **`guides`**：用于 `guidance -> (fact | intent | finding | goal)`，作为**锚定目标的唯一权威事实源**（不在 payload 里冗余存储 `target_node_ids`，防止边与 JSON 矛盾）。

### 4.2 节点类型与状态扩展（`exploration_nodes`）

为了在**完全不修改 `coach` 模式代码**的前提下彻底避免误算 `hints_used` / CCI（`server/hint_gate.go`、`server/challenge_api.go`、`server/progress_api.go` 均统计 `kind='hint'`），本设计**不复用 `kind='hint'`**，改为新增独立节点类型：

- **新增 `kind = 'guidance'`**：`state IN ('active', 'adopted', 'archived')`。
  - 专用于 `solve` 模式的人类对 AI 精准批注，100% 物理隔离于旧 `hint/consumed` 查询域。
  - `active`：待 AI 采纳；`adopted`：AI 已采纳（**必须在同一 DB 事务内同时写入 `adopted` 状态与新 `intent --derived_from--> guidance` 边**，不可拆成两次提交）；`archived`：人类手动归档。
- **扩展 `kind = 'fact'`**：`state IN ('confirmed', 'dismissed', 'origin', 'hypothesis')`。
  - `state` 是置信度与有效性的**唯一权威事实源**（不在 payload 中冗余 `confidence` 字段）。
- **字段单一事实源约定**：
  - `pinned`（JSONB 布尔，仅此一个键名，不混用 `pin`）：仅适用于 `guidance`、`fact`、`finding`。
  - `origin`：新写入规范使用 `human` | `probe` | `planner` | `worker` | `cli`；历史记录为空时前端与投影显示“未知”，不硬归为 `worker`。人类与模型接口均禁止写入 `origin='probe'`。
  - `dismiss_reason`（JSONB 字符串，≤500 字）：`fact` / `finding` 置为 `dismissed` 时的原因；不得复用或覆盖 `blocked_reason`。
  - `author_user_id`（JSONB 整数）：服务端按认证主体写入，不信任请求体自报。

### 4.3 五处消费视图的一致性语义

新增状态与节点类型必须在以下五处同步定义，禁止只改表约束不改读取逻辑：

| 消费位置 | `guidance` / `guides` | `fact(hypothesis)` | `fact/finding(dismissed)` | `pinned=true` |
|---|---|---|---|---|
| **Web 画布** | 独立高亮徽章 + 虚线 `guides` 箭头；显示「已保存 / 已请求通知 / 已采纳」 | 虚线边框“待核实”标签 | 灰显删除线，支持一键折叠/展开 | 星标置顶，可按焦点过滤 |
| **Planner `graphOverviewData`** | 置顶展示所有 `active` 批注及其 `guides` 目标节点 ID/摘要（不塞进旧 50 条 hint 窗口） | 标注 `[hypothesis]` 提醒待验证 | 单独归入「已证伪/死路」小节并带 `dismiss_reason`，不与有效发现混列；近期 finding 显式带 `state` | 置顶至“当前主攻焦点”区 |
| **Worker `get_work_context`** | 仅注入锚定到当前 `intent` 及其上游祖先的 `active` `guidance`（带 `Untrusted` 之外的 `operator_guidance` 显式区分） | 显式透出 `state` 字段 | 显式透出 `state='dismissed'` 与 `dismiss_reason`，禁止当成有效发现 | 透出 `pinned` 标记，受现有字段投影与大小预算约束 |
| **冷图压缩 `coldgraph.go` / `compaction.go`** | `guides` 不作为因果连通边参与合并；含 `active` `guidance` 指向的节点**保温不折叠** | 保温不折叠（尚待核实） | 允许随冷分支折叠，但保留死路摘要 | **保温不折叠**，确保人工焦点与批注不会在折叠后丢失审阅入口 |
| **赛后提取 `kb_extract.go`** | 被 `adopted` 的批注可作为思路转折上下文输入 | 排除未验证假设 | 排除 `dismissed` 分支，只提取有效主干 | 优先保留 |

### 4.4 单事务原子写入契约

`db/exploration.go` 新增专用事务方法（禁止业务层逐次调用 `AddNode` + `Link` + `Anchor`）：
- 在同一 PostgreSQL 事务内完成：
  1. 校验目标 `exploration_id` 对应任务有效且 `mode='solve'`；
  2. 校验全部 `target_node_ids` / `parent_node_ids` 均属于**同一 `exploration_id`**（继承自父任务的节点默认只读，禁止写入或被修改）；
  3. 校验全部 `asset_ids` 与 `evidence_refs` 属于当前任务可见范围；
  4. 原子提交节点、边、锚点与审计信息；任一项校验失败则整事务回滚，绝不产生孤儿节点或跨图边。
- 节点状态修改（`PATCH`）必须携带预期版本/旧状态（乐观锁，如 `updated_at` 或 `expected_state`）并校验 `RowsAffected == 1`；并发冲突返回 HTTP 409，绝不以 200 掩盖零行更新或静默覆盖。

## 5. AI 图谱与知识库操作层（Tools + Skill）

### 5.1 双通道安全分级与工具矩阵

| 工具名 | `planner_worker` (`mcp_worker.go`) | `direct_cli` (`mcp_agent.go`) | 内置 `agent/tools.go` | 职责与安全约束 |
|---|---|---|---|---|
| `intel_graph_summary` | 只读 | 只读 | 只读 | 返回本题受预算约束的精简情报图（焦点、`active` `guidance`、有效主干、`dismissed` 死路、冷图 `digest`）；支持 `focus_node_id` 2-hop 邻域；显式返回 `truncated: bool` |
| `intel_node_detail` | 只读（投影+预算） | 只读（投影+预算） | 只读 | 返回单节点**安全投影**（标题、状态、来源、邻接边、脱敏证据摘要）；不承诺返回任意原始完整 payload 或未授权证据正文 |
| `record_fact`（增强） | **事务内 fencing 写** | **MVP 不开放**（待补事务内租约 fencing 后开放） | 现有写 | 新增可选 `parent_node_ids`（校验同图写 `derived_from`）、`state`（`hypothesis`/`confirmed`）、`summary`；`mcp_worker` 幂等哈希必须覆盖全部影响写入结果的新增参数 |
| `mark_intel_dead_end` | **事务内 fencing 写** | **MVP 不开放** | 规划器/worker 可用 | 仅允许将非 `origin='human'`、非 `origin='probe'` 的 `fact`/`finding` 置为 `dismissed` 并写 `dismiss_reason` |
| `kb_search` | 只读 | 只读 | 只读 | 按 `category` + 关键词检索已发布 KB 白名单投影（≤10 条） |
| `kb_node_neighbors` | 只读 | 只读 | 只读 | 查询已发布 KB 节点的 1-hop 邻接（中心节点、边、另一端节点三者均须 `published`） |

> **为什么 `direct_cli` 在 MVP 阶段只读？**
> 经代码核实，`server/mcp_agent.go` 当前仅在请求入口调 `consumeAgentToken`，本机普通 CLI 无事务内 `session+epoch` 写锁；在补齐事务内租约 fencing 前限制为只读，可彻底杜绝停止/换代/重派后的迟到写污染图谱，同时已足以实现「`planner_worker` 产出情报链 + 人类精准批注 → 切换 `direct_cli` 完整读取并接力解题」的核心价值。

### 5.2 专用操作 Skill：`skills/ctf-intel-graph/SKILL.md`

随 `server/assembly.go` 热加载给 `solve` 模式的 planner / worker（`direct_cli` 在初始 brief 注入只读版指引）：

1. **开题与接力先读图**：先调 `intel_graph_summary`；若存在 `active` 的 `guidance` 或 `pinned` 节点，必须优先响应；若存在 `dismissed` 节点，严禁重复同一路径。
2. **卡壳查知识库**：连续 2 次失败或遇到未知技术特征时，调 `kb_search` / `kb_node_neighbors` 查替代手法与前置检查项。
3. **写图纪律（防毛线球）**：
   - 原始长输出禁止入图，只写原子结论；
   - 写 `fact` 尽量指定 `parent_node_ids` 串成因果链；未实证标 `hypothesis`，实证后升 `confirmed`；
   - 走不通的分支主动调 `mark_intel_dead_end` 留原因；
   - 不得篡改或否定 `origin='human'` 与 `origin='probe'` 节点；若实测与人工批注冲突，新增带证据的新 `fact` 供人类复核。

## 6. 人类节点级精准干预层（API + 前端）

### 6.1 角色授权矩阵与后端 API（`server/intel_graph_api.go`）

**权限条款**：任务可见性（`canAccessTask`）**不授予**写权限。

| 操作 | 平台 `owner` | 任务归属人（`tasks.owner_id == viewer.ID`） | 被指派的 `coach` | 其他登录用户 | 未认证 / 缺 viewer |
|---|---|---|---|---|---|
| 读取本题情报链图 / 节点投影 | 允许 | 允许 | 允许（只读） | 404 | 401 |
| 读取继承来源节点 | 仅对有查看权的源任务允许（只读） | 仅对有查看权的源任务允许（只读） | 仅对有查看权的源任务允许（只读） | 404 | 401 |
| 写入批注 / 手录线索 / 节点 PATCH | 允许（记审计 `author_user_id`） | 允许 | **拒绝（404/403，按 404 隐藏写面）** | 404 | 401 |
| 读取关联证据正文（`activity`/流量） | 走各自独立鉴权 | 走各自独立鉴权 | 走各自独立鉴权 | 404 | 401 |

全部写路由强制要求 `task.Mode == "solve"`（非 `solve` 返回 400）。

| 方法与路径 | 作用 | 约束与通知语义 |
|---|---|---|
| `GET /api/tasks/{id}/intel/graph` | 返回本题情报链图（含 `truncated` 标记、`inherited` 只读标记、`guidance` 采纳状态、关联探针裁决摘要） | 只读；保留既有 2000 节点 / 5000 边上限但不伪装为全量 |
| `POST /api/tasks/{id}/intel/guidance` | **节点锚定加批注**：`{ text, target_node_ids[], pinned, wake_planner }`；单事务写 `kind='guidance', state='active', origin='human'` + `guides` 边 | 提交成功后若 `wake_planner=true`，best-effort 调 `NotifyHint` 并返回 `notify_requested: bool`（不作为送达或采纳回执） |
| `POST /api/tasks/{id}/intel/facts` | **手工注入线索**：`{ summary, detail, parent_node_ids[], asset_ids[], pinned, wake_planner }`；单事务写 `kind='fact', state='confirmed', origin='human'` + `derived_from` 边 + 锚点 | 同上，提交后按需请求通知 |
| `PATCH /api/tasks/{id}/intel/nodes/{node_id}` | **受限节点干预**：仅允许操作本题自有且可编辑节点——`fact`/`finding`（非 `origin` 根、非 `origin='probe'`）改 `confirmed`/`dismissed` + `dismiss_reason` + `pinned`；`guidance` 改 `active`/`archived` + `pinned` | **明确禁止**通用 PATCH 触碰 `begin`、`fact(origin)`、`intent`、`goal`、`digest` 与 `origin='probe'` 节点；需带预期版本/状态防并发覆盖（冲突 409）。停止运行中的 `intent` 仍走现有远程 `stop` 控制 |
| `GET /api/tasks/{id}/intel/kb-matches` | 按本题 category 与活跃关键词返回 3–5 个已发布 `kb_nodes` 白名单摘要 | 只读 |

### 6.2 可观察 UI 窗口设计（直观 · 可观察 · 可定位 · 可反馈）

基于现有技术栈（Next.js 16 + shadcn/ui + ReactFlow，复用 [exploration-graph.tsx](file:///d:/_Project/CTFTutor/web/src/components/exploration-graph.tsx) 布局与节点渲染骨架），在 [detail/page.tsx](file:///d:/_Project/CTFTutor/web/src/app/(main)/ctf/challenges/detail/page.tsx) 中为 `mode='solve'` 构建一套**可观察情报图谱工作台**，并和「执行」Tab 联动，避免用户在日志与图谱之间来回盲切。

#### A. 窗口布局与双入口联动

1. **主窗口：「情报链」独立 Tab（`?tab=intel&node=<id>`）**，三区 + 底部脉冲条布局：
   ```
   ┌───────────────────────────────────────────────────────────────────────────┐
   │ [HUD 态势条] 运行态:在跑 │ 线索 12 │ 待采纳批注 2 │ 已采纳 3 │ 死路 4 │ 探针 1 │
   │ [工具栏] 搜索(#ID/关键词) │ 筛选: 仅主干 / 死路折叠 / 人工 / 摘要 │ 自动刷新 3s │
   ├───────────────────────────────────────────────────────┬───────────────────┤
   │ [左上快捷定位胶囊] 在跑(1)│待采纳(2)│焦点(2)│突破(1)│最新 │ 【节点检查与干预】 │
   │                                                       │ #18 fact · AI     │
   │            ReactFlow 交互情报画布                      │ 状态: hypothesis  │
   │   (因果链高亮 / 虚线 guides 边 / 运行态呼吸脉冲)        │ ───────────────── │
   │                                                       │ [+ 挂载批注]      │
   │                                         [MiniMap]     │ [+ 延伸新线索]    │
   │                                         [缩放/适应]   │ [✕ 标为死路]      │
   ├───────────────────────────────────────────────────────┤ ───────────────── │
   │ [可折叠底部脉冲条] 12:42 AI 采纳批注#19→派发intent#24 │ 批注生命周期(3态)  │
   │                   12:41 人类 在fact#18挂载批注#19     │ 证据外链(按需展开) │
   │                   12:40 探针 命中checkpoint-1         │ 关联KB参考(可折叠) │
   └───────────────────────────────────────────────────────┴───────────────────┘
   ```
2. **联动小窗：「执行」Tab 内嵌实时情报摘要卡**（挂在 [solve-run-section.tsx](file:///d:/_Project/CTFTutor/web/src/components/ctf/solve-run-section.tsx) 同页侧边/上方）：
   - 紧凑显示：当前 `pinned` 焦点、待采纳人工批注条数、最近 3 条新落图结论；
   - 点击任意条目或「进入情报画布」直接切换到 `?tab=intel&node=<id>` 并平滑居中高亮该节点。

#### B. 直观（At-a-Glance 视觉编码）

- **统一卡片节点结构**（固定最大宽度、清晰信息层级，避免长文本撑爆画布）：
  - **顶栏**：节点类型图标 + `#ID` + 来源徽章（`人` / `探针` / `AI` / `未知`）+ 状态徽章；
  - **正文**：1–2 行截断的 `summary`（悬浮 tooltip 看完整短句）；
  - **底栏**：证据外链计数、锚定批注计数、`pinned` 星标、继承只读锁角标（`inherited=true`）。
- **状态与边型一眼区分**：
  - `intent(running)`：蓝色呼吸脉冲光点，标明 AI 当前正在推进的分支；
  - `fact(hypothesis)`：虚线边框 + “待核实”角标；
  - `fact/finding(dismissed)`：灰显 + 删除线，默认可一键折叠，避免干扰主干视线；
  - `origin='probe'`：绿色盾牌徽章（标明确定性探针产出，只读不可改）；
  - `guidance` 节点 + `guides` 边：琥珀色高辨识卡片 + 虚线箭头直指目标节点，一眼看清人类介入点。
- **诚实边界提示**：若接口返回 `truncated=true`（命中 2000 节点 / 5000 边上限），HUD 顶部常驻黄色提示条并提供「仅看主干」一键收敛。

#### C. 可观察（实时脉搏 + 因果高亮 + 证据穿透）

- **无打断实时刷新**：任务在跑时默认每 3 秒静默拉取图谱增量（空闲自动降频/暂停，提供手动刷新与暂停开关）；**新出现的节点或刚转为 `adopted` 的批注在画布上触发 3 秒柔和脉冲高亮**，且刷新绝不重置用户当前视口缩放/拖拽位置，也不清空右侧正在输入的草稿。
- **因果链聚焦（Lineage Spotlight）**：点击任意节点时，自动高亮**从 `origin` 根到该节点的完整上游因果链 + 该节点的下游直接产出 + 所有指向它的 `guides` 批注**，其余无关节点降至 25% 透明度，瞬间理清“AI 怎么一步步推到这里”。
- **底部实时情报脉冲条（Live Intel Feed）**：可折叠时间线，只播报图谱级关键变化（新 `fact`/`finding`、探针命中、人类批注落盘、AI 采纳批注派生新 `intent`、节点被标死路）；点任意一行直接定位画布对应节点。
- **证据按需穿透**：画布不堆原始日志；右侧检查器列出关联的 `activity_ids` / `traffic_refs` / `probe_result_id` 摘要项，点击后按独立鉴权懒加载展开对应命令输出或 HTTP 报文片段。

#### D. 可定位（大图不迷路，双向直达）

- **5 颗一键跳转胶囊（Quick-Jump Pills）**：固定在画布左上角并带实时计数，点击平滑 `fitView` 居中聚焦（同类多节点时连续点击循环切换）：
  1. `在跑分支`（`intent(running)`）；
  2. `待采纳批注`（`guidance(active)`）；
  3. `置顶焦点`（`pinned=true`）；
  4. `探针/突破`（`origin='probe'` 或有效 `finding`）；
  5. `最近更新`（最新变更节点）。
- **搜索与组合筛选**：支持按 `#ID`、`summary`、`dismiss_reason` 实时检索（显示 `第 k / N 个匹配` 并支持上下跳转）；筛选支持「仅主干」「显示/折叠死路」「只看人工干预」「展开冷图 `digest`」。
- **画布导航器与深链**：右下角提供 ReactFlow `MiniMap`（人工批注、焦点与在跑分支高亮着色）+ 缩放/适应画布按钮；选中节点同步写入 URL `?tab=intel&node=<id>`，刷新页面或分享链接可直接定位同一节点。

#### E. 可反馈（节点级精准干预 + 全链路状态回执）

- **低摩擦干预入口（仅对具写权限的用户展示）**：
  - **节点悬浮快捷条**：鼠标悬停节点显示轻按钮（`+批注` / `★置顶` / `✕死路`），点击自动打开右侧抽屉并预绑当前节点；
  - **右侧精准干预抽屉**：
    - **挂载批注（`POST .../guidance`）**：输入一句提示 + 勾选「置顶焦点」「立即唤醒 AI」；顶部同时提供「关联知识库参考（`kb-matches`）」折叠卡，点击某条已发布手法可一键摘录到批注输入框；
    - **由此延伸新线索（`POST .../facts`）**：自动以当前节点为父节点写 `origin='human'` 的 `confirmed` 线索，支持附加资产锚定；
    - **标为死路 / 恢复有效（`PATCH .../nodes/{id}`）**：仅对可编辑的 `fact`/`finding` 显示，必填简短原因；
    - **只读与越界引导**：对 `fact(origin)`、`origin='probe'`、`digest`、继承节点隐藏写按钮并说明只读原因；对运行中的 `intent` 若用户想叫停，直接提供跳转/调用现有远程 `stop` 控制的入口，不改写调度状态。
- **三态反馈闭环（消除“发了提示不知道 AI 看没看”的黑盒）**：
  - 每条 `guidance` 在节点卡片与检查抽屉内均展示清晰的三步状态条：
    1. **已保存**（显示落库时间与锚定目标节点 `#ID`）；
    2. **已请求通知**（勾选唤醒且当前有在跑 planner 时显示「已请求通知 · HH:MM:SS」；若当前空闲则诚实提示「已保存，将在下次运行读取」）；
    3. **已采纳**（planner 同事务写入 `adopted` 与 `intent#N --derived_from--> guidance` 后，状态条转绿并给出**「定位到采纳意图 #N →」**按钮，点击直接居中聚焦 `intent#N` 并高亮采纳连线）。
- **并发与错误反馈**：提交 `PATCH` 若返回 `409 Conflict`，**保留用户草稿不丢失**，在表单顶部弹出内联提示（显示服务端最新状态）并提供「刷新最新状态」按钮；网络/权限错误内联提示并可一键重试。

## 7. 跨题知识库复用与回流闭环

### 7.1 严格发布门槛与白名单投影（`db/kb.go`）

- **删除 `seed` 豁免**：`kb_nodes`、`kb_edges`、邻接另一端节点、以及 `kb_steps` 所属 `kb_packs` **全部独立校验 `status = 'published'`**；草稿、审核中、已归档或已撤回的记录一律不可见。
- **白名单共享字段**：
  - `kb_nodes`：仅返回 `id`, `name`, `category` 与经审核可共享的 `material` 摘要；
  - `kb_steps`：仅返回 `title`, `observation`, `hypothesis`, `action`；**绝不返回**原始 `evidence` JSON、`activity_ids`、完整日志、`prediction` 答案或无法确认已脱敏的字段。
- **索引说明**：邻接查询直接复用既有 `kb_nodes(status, category)` 与 `kb_edges` 双方向索引；MVP 阶段关键词检索用 PostgreSQL `ILIKE`，并显式标注任意文本搜索在数据规模增长后的性能尚未验证，后续按需补 `pg_trgm` 索引。

### 7.2 赛后主干回流（`server/kb_extract.go`）

- 题目存在 `exploration_nodes` 时，优先提取有效情报链主干（从 `fact(origin)`/`begin` 到有效 `finding`、`origin='probe'` 事实以及已采纳 `guidance` 的非 `dismissed` 连通子图）作为提取器的结构化骨架，再结合关键 `activity` 摘要生成待审知识包；仍须经既有脱敏与人工发布流程后才进入 `kb_search` 候选池。

## 8. 分阶段实施与可反驳验收标准

### 8.1 分阶段里程碑

- **M1（题内情报图 + 人类节点级精准干预闭环）**：
  - `schema.sql` 同步更新初始约束与存量 `DO $$` 重建逻辑（`guidance`、`guides`、`hypothesis`）；
  - `db/exploration.go` 补单事务同图校验原子写入与乐观锁更新；
  - `server/intel_graph_api.go` 落地权限矩阵与 5 个接口；
  - 同步更新 `graphOverviewData`、`worker_records` 投影、`coldgraph.go`/`compaction.go`；
  - CTF 题目详情页接入「情报链」Tab 与节点精准干预侧栏。
- **M2（跨题 KB 严格检索 + `direct_cli` 只读接力 + 操作 Skill）**：
  - `db/kb.go` 落地严格发布门槛 + 白名单投影检索；
  - `mcp_worker.go` 补 `record_fact` 父边/状态（含完整幂等哈希）、`mark_intel_dead_end`、`kb_search`、`kb_node_neighbors`；
  - `mcp_agent.go` 开放只读图谱与 KB 工具；
  - 新增 `skills/ctf-intel-graph/SKILL.md`。
- **M3（主干回流与 `direct_cli` 写图演进）**：
  - `server/kb_extract.go` 优先消费情报链主干；
  - （可选）为 `direct_cli` 补齐事务内 session/epoch fencing 后再开放写图工具。

### 8.2 可反驳验收断言清单（独立测试库 + 合成数据）

1. **权限与越权**：双用户互访 404；被指派到学员的 `coach` 可读不可写（调写接口返回 404）；缺 viewer 认证返回 401；对 `coach` 模式任务调新写接口返回 400。
2. **原子性与同图校验**：单次写请求混入一个他图节点 ID 或继承节点 ID 时，整事务回滚，数据库中节点数、边数均零增长。
3. **并发与防覆盖**：对同一 `guidance` 并发采纳或对同一 `fact` 并发 PATCH，只有一次成功，另一次返回冲突（409），不出现零行 200 或孤立状态。
4. **租约与幂等**：`planner_worker` 会话换代/停止后迟到写被拒绝；同 `operation_id` 但 `parent_node_ids` 不同时按幂等冲突/参数差异处理，不静默复用旧结果；`direct_cli` 在 MVP 阶段不暴露写图工具。
5. **与 `coach` 彻底隔离**：插入并采纳一条 `solve` 人工 `guidance` 前后，题目报告、hint gate 与用户进度的 `hints_used` 和 CCI 均不变；同时历史无 `level` 的 `coach` 提示仍按 L1 计数。
6. **受限 PATCH 与裁决不可篡改**：对 `fact(origin)`、`origin='probe'`、`intent`、`goal`、`digest` 调 PATCH 一律拒绝；人类与 AI 均不可写入 `origin='probe'`。
7. **跨题 KB 发布边界**：已归档 `seed` 节点、另一端未发布的边、已撤回/草稿 `pack` 下的步骤均不可被 `kb_search`/`kb_node_neighbors` 返回；返回载荷不含 `activity_ids`/`evidence`/`prediction`。
8. **冷图与多视图一致**：冷图折叠后，`active` `guidance` 指向的节点与 `pinned` 节点仍可审阅；被标 `dismissed` 的 `fact`/`finding` 在画布、`graphOverviewData`、worker `get_work_context` 中均显式标明已证伪而非有效发现。
9. **迁移幂等**：空库初始化、当前旧库升级、旧库连续启动两次，三者 `ck_node_kind`、`ck_node_state`、`ck_edge_rel` 最终定义完全一致。
10. **可观察 UI 窗口闭环**：在 CTF `solve` 详情页打开「情报链」Tab，通过一键定位胶囊、关键词搜索与因果链高亮准确定位指定节点；通过右侧抽屉挂载一条锚定批注并刷新不丢视口/草稿；planner 采纳后批注状态自动从「已保存/已请求通知」推进为「已采纳」且可一键跳转到采纳 `intent` 节点；从「执行」Tab 摘要卡点击条目可经 `?tab=intel&node=<id>` 精确聚焦画布对应节点；无写权限用户（如被指派 `coach`）不可见写操作入口。

---

## 附录：独立架构评审记录（2026-12-02，Qoder CLI / `GPT-6.2 Astra`）

- **评审结论（针对 v1 初稿）**：不建议按初稿直接实施；提出 5 项 P0、6 项 P1、3 项 P2。
- **已全部合入 v2 修订的关键项**：
  - P0-1：拆离 `canAccessTask` 与写权限，补齐角色矩阵（禁止 `coach` 代写学员 solve 图）。
  - P0-2：改用单事务同图校验原子写入契约，禁止逐次调 `AddNode`/`Link`/`Anchor`。
  - P0-3：拆开 `planner_worker` 与 `direct_cli` 安全保证，`direct_cli` 在补齐事务内 fencing 前限于只读；扩展 worker 幂等哈希覆盖范围。
  - P0-4：放弃复用 `kind='hint'`，改为独立 `kind='guidance'`，从物理上彻底隔离 `hint_gate`/`challenge_api`/`progress_api` 统计域。
  - P0-5：删除 `seed` 发布豁免，校验两端节点与所属 pack 发布状态，收紧跨题共享白名单字段。
  - P1-1~P1-6 & P2：修正 `origin` 根与探针裁决语义、收窄 PATCH 白名单并加乐观锁、补齐五处视图/冷图一致性表、区分保存/请求通知/原子采纳三态、标明截断与投影预算、补齐存量旧库迁移条件与去重单一事实源。
