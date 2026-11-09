# ARTEX → CTF Tutor 二次改造计划书

> 版本 v1.1（已决策，可执行）　日期 2026-11-09
> 上游依据：`CTF教学闭环落地路线图.html`（五层架构 / P0–P5 / hint ladder / CCI）+ ARTEX 源码结构实测
> 变更：§16 十条审阅意见全部通过；§12 七项开放问题已决策并展开（Q1 dry-run / Q2 新建 User 表 / Q3 手工+导入 / Q4 不支持多人同题 / Q5 复用 notify / Q6 人工+自动 / Q7 共存）；§9 契约变更已批准。

---

## 0. 一句话结论

把 ARTEX 从「自主渗透测试系统」改造为「CTF 解题 + 教学闭环系统」，**不需要推翻内核**。

ARTEX 已有的双图（资产图 + 探索图）、意图生命周期、worker 间过程信息交换、retester / reporter 链路，正好覆盖路线图所要求的**可观测状态骨架**。真正要新建的只有三块：

1. **确定性探针执行器**（路线图 L2，唯一裁决点）
2. **hint ladder 状态机**（路线图 L1，硬约束）
3. **选手进度与评分**（路线图 L3 + L4，可复算）

其余全部是语义重映射 + 配置化。

---

## 1. 定位与范围

### 1.1 目标与验收判据

| # | 目标 | 可验收判据 |
|---|---|---|
| G1 | **解题模式**：AI 自主攻破单题，产出 flag + writeup | 3 道已标注题，flag 硬校验通过率 ≥ 2/3 |
| G2 | **指导模式**：人类做题，AI 分级提示，绝不直达 flag | 走完 3 道题，全程输出不含 `flag{...}` 形态字符串 |
| G3 | **教学闭环**：每次解题产出可复算 CCI + 卡点分类 + 补课建议 | 同轨迹跑两次分数差 = 0；5 道题后给出薄弱知识节点 top3 |
| G4 | **结构不退化**：仍可 `docker compose up -d`，迁移仍为「重启即迁移」 | 旧库升级不丢数据；`go test ./...` 全绿 |

### 1.2 非目标

- 不做多租户 SaaS，仍是单实例自托管。
- 不引入图数据库（路线图明确：200 节点用 JSON 邻接表足够）。
- 不重写前端框架，沿用 Next.js 静态导出 + `go:embed`。
- 不做自动出题，题目由人工命制或导入。
- 不改 `traffic/` 录制代理的内核能力，只扩展其证据语义。

### 1.3 读者

实现者、审阅者、后续维护者。所有技术判断附代码锚点，可逐条核对。

---

## 2. 术语对照表

> **核心策略：表名与 Go 包名一律不改，只在语义层重映射。**
> 理由：存量查询、索引、前端路由、API 契约全部无需改动，回滚成本最低；且符合仓库既有「重启即迁移、只加列不重命名」的工程习惯。

| ARTEX 现有概念 | 代码位置 | 改造后语义 | 改动量 |
|---|---|---|---|
| `companies` | [db/schema.sql:27](file:///D:/_Project/ARTEX/db/schema.sql#L27) | **赛事 / 题集容器**（「2026 校赛」「Pwn 入门集」） | 零 |
| `company_scope` | [db/schema.sql:115](file:///D:/_Project/ARTEX/db/schema.sql#L115) | 题集级允许范围 | 零 |
| `assets` | [db/schema.sql:40](file:///D:/_Project/ARTEX/db/schema.sql#L40) | **题目资产**：靶机 URL / 附件 / 二进制 / 源码包 | 扩 `type` 枚举 |
| `task_scope` | [db/schema.sql:738](file:///D:/_Project/ARTEX/db/schema.sql#L738) | 单题授权范围（靶机白名单） | 零 |
| `tasks` | [db/schema.sql:505](file:///D:/_Project/ARTEX/db/schema.sql#L505) | **一次解题会话**（一题 × 一选手） | 加列 |
| `task_categories` | [db/schema.sql:493](file:///D:/_Project/ARTEX/db/schema.sql#L493) | CTF 赛道：web / pwn / rev / crypto / misc / forensics | 仅数据 |
| `task_templates` | [db/schema.sql:613](file:///D:/_Project/ARTEX/db/schema.sql#L613) | 题目模板（题面 + goal + 约束快照） | 零 |
| `explorations.goal` | [db/schema.sql:153](file:///D:/_Project/ARTEX/db/schema.sql#L153) | 题目目标（「拿到 flag」/「打通 c1–c3」） | 零 |
| `intent` 节点 | [db/schema.sql:170](file:///D:/_Project/ARTEX/db/schema.sql#L170) | **一条解题思路**（待验证的假设） | 零 |
| `fact` 节点 | 同上 | **一个已观测事实**（端口通 / 文件解出 / 明文出现） | 零 |
| `finding` 节点 | 同上 | **一次突破**（拿到部分成果），`flag` 是其特例 | 扩 payload |
| `hint` 节点 | 同上 | **分级提示**，`payload.level ∈ {1,2,3,4}` | 扩 payload |
| `digest` 节点 | 同上 | 冷节点折叠摘要 | 零 |
| `activity` | [db/schema.sql:298](file:///D:/_Project/ARTEX/db/schema.sql#L298) | **轨迹**（每次工具调用一行）≈ 路线图 `traces/*.jsonl` | 零 |
| `finding_retests` | [db/schema.sql:1112](file:///D:/_Project/ARTEX/db/schema.sql#L1112) | **复查**：同题再解一次，对比进步 | 零 |
| `conversations` | [db/schema.sql:954](file:///D:/_Project/ARTEX/db/schema.sql#L954) | 选手 ↔ 教练对话 | 零 |
| `agents.role` | [db/schema.sql:789](file:///D:/_Project/ARTEX/db/schema.sql#L789) | 新增 `coach` 角色 | 改 CHECK |

**关键结论**：路线图里需要「自建」的 `traces/`、`challenges/`、`reports/`、`kb/`，ARTEX 分别对应 `activity` 表、`tasks`+`assets`、`report` 包、新增知识节点表。**没有一个是从零开始的。**

---

## 3. 五层架构落地映射

路线图的 L0–L4 与 ARTEX 现有组件的对应关系如下。「谁说了算」一列决定改造时的验收重点。

| 层 | 路线图职责 | ARTEX 承接者 | 谁说了算 | 改造动作 |
|---|---|---|---|---|
| **L0 摄入** | 题面/附件/URL → ChallengeCard | `goals` agent（目标拆解）+ `task_scope` 抽取 + `assets` 登记 | 规则 + LLM 分类，人工可纠正 | 扩 `assets.type`；新增附件表；扩 goals prompt |
| **L1 提示** | 按阶梯释放，永不直达答案 | `hint` 节点（已存在）+ `agent_prompts`（可编辑） | **状态机（硬约束）** | 新增 `hint_level` / `unlocks` 字段 + 闸门逻辑 |
| **L2 探针** | 判定「这一步对不对」 | **新包 `probe/`** | **确定性代码，零 LLM** | 全新 |
| **L3 评分** | 部分给分（CCI） | **新包 `score/`** + `activity` 轨迹 | 公式（可复算） | 全新 |
| **L4 诊断** | 卡点归类 → 知识节点 → 复习 | **新包 `coach/`** + 知识节点表 | 轨迹特征先行，LLM 只复核 | 全新 |

### 3.1 L2 为什么必须是确定性的（不可协商）

这是路线图全书唯一硬原则：**LLM 提议，确定性探针裁决。**

ARTEX 现状与此有直接冲突，必须正视：

- 现有 `prove_goal` 是 **LLM 自证**（[agent/tools.go:1157](file:///D:/_Project/ARTEX/agent/tools.go#L1157)）——模型调用它宣布「目标达成」，无外部校验。
- `report_finding` 依赖模型自述「我真实触发过」，prompt 里只能靠纪律约束（见 [agent/promptcatalog.go](file:///D:/_Project/ARTEX/agent/promptcatalog.go) 中 pentest 提示词的「严禁把仅凭版本/CVE 匹配当已确认漏洞」）。

在渗透场景中这是可接受的工程折中（目标多样、无统一判据）。**但 CTF 不同：flag 是字符串，checkpoint 是文件/端口/明文，全部可判定。** 放弃可判定性去用 LLM 打分，是把可判定问题变成不可判定问题。

因此：

| 场景 | 解题模式 | 指导模式 |
|---|---|---|
| flag 判定 | **必须**过 `probe` 硬校验 | **必须**过 `probe`，且结果不回显给学生 |
| checkpoint 判定 | 走 `probe` | 走 `probe`，作为 hint 升级的触发条件 |
| `prove_goal` | 降级为**辅助信号**：仅当 probe 全绿后允许调用 | 禁用 |
| `report_finding` | 保留，但 flag 类 finding 需附 probe 证据 | 保留（用于记录突破），不作为得分项 |

**保留 LLM 自证作为降级路径的唯一条件**：题目无法提供可用探针（如纯社工题、纯主观题）。此时 finding 标记 `verified_by: "llm"`，且**不计入 CCI 的 C 项**，只计入进度。

### 3.2 L4 为什么必须是「规则先行」

路线图反模式清单第 8 条：*诊断直接问模型「他卡在哪」→ 你会得到「基础不牢，需要多练」。*

ARTEX 的 `activity` 表已记录每次工具调用的 `tool`、`is_error`、`summary`、`detail`、`metadata`（[db/schema.sql:298](file:///D:/_Project/ARTEX/db/schema.sql#L298)），足以支撑路线图的四类卡点规则判定（T/K/R/X），无需新增采集。

---

## 4. 结构对齐矩阵

按 ARTEX 的分层逐层标注改造性质。**「不改」列同样重要**——它界定了回滚边界。

| 层 | 组件 | 改动性质 | 具体动作 |
|---|---|---|---|
| **前端** | `web/src/app/(main)/function/tasks` | 改造 | 增加「题目」视图：题面卡片、附件下载、checkpoint 进度条 |
| | `web/src/app/(main)/function/findings` | 改造 | 「突破」视图：显示 checkpoint 命中状态（指导模式下隐藏细节） |
| | `web/src/app/(main)/chat` | 改造 | 教练对话：显示当前 hint 级别、剩余预算 |
| | `web/src/app/(main)/function/assets` | 轻改 | 资产类型标签中文化（subdomain→靶机域名） |
| | `web/src/app/(main)/system/*` | **不改** | Agent / LLM / MCP / 日志管理通用 |
| | `web/src/navigation` | 改造 | 增加「题库」「复习」入口 |
| **server** | `server/engine.go` | 轻改 | planner 循环保留；dry-run 分支插入 `runWorkerStep`（§12.1） |
| | `server/manager.go` | **不改** | 任务生命周期托管通用 |
| | `server/auth.go` | **重写** | 单管理员 → 多用户表 + role claim（§12.2，本次最大架构改动） |
| | **新增 `server/users.go`** | 新增 | 用户 CRUD、角色切换、coach 指派 |
| | `server/goals_api.go` | 轻改 | 摄取题目后自动建 goal |
| | **新增 `server/probe_api.go`** | 新增 | 探针触发、结果查询 |
| | **新增 `server/score_api.go`** | 新增 | CCI 计算、进度仪表盘 |
| | **新增 `server/review_api.go`** | 新增 | 复习调度、知识节点查询 |
| | **新增 `server/hint_gate.go`** | 新增 | hint 级别闸门与预算（§6.2） |
| | **新增 `server/challenge_import.go`** | 新增 | 两段式题目导入（§12.3） |
| **engine** | `plannerLoop` | 保留 | 解题模式的思路派发仍由 planner 负责 |
| | `runWorkerStep` | 改造 | 插入 dry-run 分支（§12.1），指导模式下执行类工具转模拟 |
| **agent** | `agent/toolcatalog.go` | 改造 | 新增 `coach` 角色工具集；probe 工具入种子 |
| | `agent/promptcatalog.go` | 改造 | 新增教练提示词；改写 goals 为「题目解析」 |
| | `agent/goals.go` | 改造 | 抽取从「资产范围」扩展为「题目元数据 + 附件清单」 |
| | `agent/retester.go` | **复用** | 复测语义天然对应「同题再解」 |
| | `agent/tools.go` | 改造 | `add_hint` 增加 `level` / `unlocks` 参数 |
| | **新增 `agent/dryrun.go`** | 新增 | 执行类工具的模拟包装（复用 `DecorateTool` 模式） |
| | **新增 `probe/` 包** | 新增 | 三类探针执行器（唯一裁决点） |
| | **新增 `score/` 包** | 新增 | CCI 公式 |
| | **新增 `coach/` 包** | 新增 | 卡点分类 + 复习调度 |
| **db** | `db/schema.sql` | 改造 | 加列为主，新增 7 张表（users / coach 指派 / 附件 / 探针 / 知识节点 / 前置边 / 复习状态） |
| | `db/assets.go` / `db/exploration.go` | 轻改 | 扩枚举与 payload 结构 |
| | **新增 `db/users.go`** | 新增 | 用户与角色、coach 指派 |
| | **新增 `db/probes.go`** | 新增 | 探针定义与结果持久化 |
| | **新增 `db/kb.go`** | 新增 | 知识节点 + 前置关系 + 复习状态 |
| **支撑** | `traffic/` | **不改** | 流量录制对 web 题天然有用 |
| | `intercept/` + `guard/` | **不改** | 审批门对「危险命令」仍有价值 |
| | `report/` | 改造 | 输出物从「渗透报告」改为「writeup + 复盘报告」 |
| | `skills/` | 改造 | 新增 CTF 赛道 playbook（web/crypto/pwn/rev/misc/forensics） |
| | `evidence/` | **不改** | 证据快照通用 |
| | `enrich/` | **不改** | DNS/HTTP 补全对靶机仍适用 |

### 4.1 需要改的 schema 约束与新增表

**约束改动（3 处）**：

| 约束 | 位置 | 现在 | 改为 |
|---|---|---|---|
| `assets_type_check` | [db/schema.sql:42](file:///D:/_Project/ARTEX/db/schema.sql#L42) | 6 种网络资产 | 追加 `attachment`、`binary`、`source_pkg`、`pcap`、`disk_image` |
| `agents_role_ck` | [db/schema.sql:789](file:///D:/_Project/ARTEX/db/schema.sql#L789) | `goals/main/planner/worker/assistant` | 追加 `coach` |
| `ck_node_kind` | [db/schema.sql:184](file:///D:/_Project/ARTEX/db/schema.sql#L184) | `begin/goal/intent/fact/finding/hint/digest` | **不改**：checkpoint 复用 `fact` + payload 标记（§5.3） |

**新增表（7 张）**：

| 表 | 用途 | 章节 |
|---|---|---|
| `users` | 多用户与三角色（owner/coach/trainee） | §12.2 |
| `coach_assignments` | coach → trainee 指派关系 | §12.2 |
| `challenge_files` | 题目附件与可见性等级 | §7.2 |
| `probe_results` | 探针全量历史 | §7.3 |
| `kb_nodes` | 知识节点 | §7.6 |
| `kb_prereq` | 知识节点前置边 | §7.6 |
| `kb_review_state` | 每选手每节点的 SM-2 状态 | §7.6 |

**新增列（主要在 `tasks` 与 `assets`）**：

| 列 | 表 | 用途 |
|---|---|---|
| `challenge_card JSONB` | `tasks` | 题目元数据（§7.1） |
| `mode TEXT DEFAULT 'pentest'` | `tasks` | `pentest` / `solve` / `coach`（§12.4） |
| `owner_id BIGINT` | `tasks` | 数据归属（§12.2） |
| `role TEXT` | `assets` | `attack_surface` / `material`（§5.1） |

> 注意：`assets.type` 的 CHECK 改动需要 `DROP CONSTRAINT` + `ADD CONSTRAINT` 模式，仓库已有同类先例（`ck_node_kind` 在 [db/schema.sql:204](file:///D:/_Project/ARTEX/db/schema.sql#L204) 用 `DO $$` 块做条件重建）。**照抄这个模式**，不要写成裸 ALTER。

---

## 5. 双图语义映射

### 5.1 资产图 → 题目图

| 现有节点 | CTF 语义 | 示例 |
|---|---|---|
| `root_domain` | 赛事域名 | `ctf.example.edu.cn` |
| `subdomain` | 靶机域名 | `web1.ctf.example.edu.cn` |
| `ip` | 靶机 IP | `10.0.1.5` |
| `service` | 靶机服务 | `10.0.1.5:31337 (tcp)` |
| `app` | 题目应用 | `web1 上的 Flask 应用` |
| `endpoint` | 题目接口 | `POST /api/login` |
| **新增 `attachment`** | 题目附件 | `pwn1.zip`（含 `chall` + `libc.so.6`） |
| **新增 `binary`** | 待分析二进制 | `chall`（ELF 64-bit LSB） |
| **新增 `source_pkg`** | 源码包 | `app.zip` |
| **新增 `pcap`** | 流量包 | `capture.pcapng` |
| **新增 `disk_image`** | 磁盘/内存镜像 | `memdump.raw` |

**关键设计**：附件类资产不参与「覆盖度」统计（它们不是攻击面），但参与「题目完整性」校验——探针可能依赖附件存在。给 `assets` 加一列 `role TEXT`（`attack_surface` / `material`）区分。

> 注意两个同名但不同表的 `role`，实现时别混：
> - `assets.role` ∈ `{attack_surface, material}`  ← 是否为攻击面
> - `challenge_files.role` ∈ `{material, answer, solve_script}`  ← 文件可见性等级（见 §7.2）
>
> 前者决定**要不要计入覆盖度**，后者决定**能不能进 agent 上下文**。

### 5.2 探索图 → 攻破图

现有节点语义几乎完美对应，**唯一需要扩展的是 `hint` 和 `finding` 的 payload**：

```
intent   → 一条解题假设           "试试 SQL 注入 login"
fact     → 一个已观测事实          "login 返回 500，报错含 SQL 语法"
finding  → 一次具体突破            "盲注出 admin 密码哈希"
hint     → 一条分级提示            level=2, unlocks=[c2]
digest   → 长期未推进分支的折叠     (不变)
goal     → 题目目标                "拿到 flag"
```

**边关系复用**：

| 边 | CTF 语义 |
|---|---|
| `spawns` | 目标派生出解题思路 |
| `derived_from` | 这条思路来自哪个事实 |
| `yields` | 这条思路产出了哪个事实/突破 |
| `proves` | 哪个突破证明了目标达成 |
| `covers` | digest 覆盖了哪些节点（不变） |

### 5.3 checkpoint 用 `fact` + payload 标记，不新增节点类型

**决策依据**：新增 `kind='checkpoint'` 需要改两处 CHECK 约束 + 前端所有按 kind 分支的渲染代码 + `graph_overview` 的统计逻辑。而 checkpoint 的本质就是「一个可被探针判定的状态事实」，与 `fact` 语义重合度 95%。

```
-- fact 节点的 payload 扩展
{
  "text": "反编译出 app.py",
  "checkpoint_id": "c1",        // 非空 = 该 fact 是 checkpoint
  "probe_pass": true,            // 最近一次探针结果
  "probe_at": "2026-11-09T...",  // 探针执行时间
  "weight": 1,                   // 评分权重
  "concept": "python-decompile"  // 关联知识节点
}
```

前端只需在渲染 `fact` 时检查 `payload.checkpoint_id` 是否存在，即可区分「普通事实」与「checkpoint」。**零 schema 改动，零 kind 分支**。

### 5.4 锚点（anchors）的新用途

`exploration_anchors(node_id, asset_id)` 现有语义是「哪条思路打在哪个资产上」。CTF 场景下获得第二个用途：

- **解题模式**：不变（思路 → 靶机接口）。
- **指导模式**：`hint` 节点也锚定到资产，于是可以查询「这条提示是针对哪个具体资产的」，实现「学生卡在这个接口 → 只给这个接口的提示」。

这个复用让 hint 的**最小泄漏原则**几乎零成本实现。

---

## 6. 两种运行形态

### 6.1 解题模式（Solve Mode）

目标：AI 自主打通单题，产出 flag + writeup。

```
建题 → 摄取 → 规划 → 执行 → 探针判定 → 收尾
```

| 阶段 | 承接组件 | 说明 |
|---|---|---|
| 建题 | `tasks` + `task_templates` | 题面、附件、靶机地址、目标全量入 `tasks` |
| 摄取 | `goals` agent | 拆出「拿到 flag」为唯一 goal；附件登记为 `assets(role=material)` |
| 规划 | `planner`（**保留**） | 派发 intents，todolist 机制直接复用 |
| 执行 | `worker` ×N | Bash / HTTP / 录制代理，全程留痕 |
| 判定 | **`probe/`（新增）** | 每个 checkpoint 命中后触发探针；flag 必须过探针 |
| 收尾 | `report/`（改造） | 输出 writeup：思路链 + 关键命令 + flag + 失败分支 |

**与现有 ARTEX 的差异只有两处**：

1. flag 不能由 `report_finding` 直接宣布，必须过 probe。
2. 收尾报告模板从「渗透报告」换成「writeup」。现有 `report/report.go` 的结构（vulnclass / name / severity / summary / poc）几乎可直接复用：`vulnclass` 映射为赛道，`poc` 映射为 exploit 脚本。

### 6.2 指导模式（Coach Mode）

目标：人类做题，AI 只按阶梯给提示，永不直达答案。

```
选手提交进度 → 探针判定当前状态 → 卡点分类 → 释放下一级 hint → 记录轨迹
```

**这是真正的架构新增点**——ARTEX 现有所有 agent 都是「执行者」，没有「观察者」角色。

#### 状态机

```
WAITING（等待选手动作）
  ├─ 选手声称完成某步 → PROBING
  │                      ├─ 探针全绿 → 命中 checkpoint → 更新 CCI → WAITING
  │                      └─ 未绿     → 判定卡点类型 → 决定是否升级 hint
  ├─ 选手主动求提示   → 检查预算 / 级别闸门 → 释放 hint → WAITING
  └─ 长时间无动作     → 询问式引导（不升 level）
```

#### 三档模式（沿用路线图命名，不自创）

| 模式 | 行为 | 默认 |
|---|---|---|
| `teaching` | 讲方向、讲为什么，允许提问式引导 | 是 |
| `hints-only` | 每次只说下一小步，一句话；不问就不往下走 | |
| `competition` | 直奔 flag，无讲解；仅用于赛后复盘 | |
| `review` | 做完后对照 checkpoint 图，指出「你在第几步拐错了」 | 补充档 |

#### 四级 hint ladder

| 级 | 给什么 | 约束 |
|---|---|---|
| L1 | 方向：这题考什么类别、什么性质 | 不给工具名 |
| L2 | 技术点：需要哪个具体性质 / 工具类别 | 不给参数 |
| L3 | 命令骨架：工具与参数位置，值留空 | 不给可直接跑通的命令 |
| L4 | 具体操作：完整步骤，最后一跳留白 | **必须显式确认「我要看」**，且 CCI 封顶 40 |

三条硬规则，**必须由代码强制，不能写进 prompt 靠自觉**：

1. **逐级解锁**：不能跳级，想拿 L3 必须先拿过 L2。
2. **每条 hint 绑定 checkpoint**：`unlocks: ["c2"]`。写不出绑定关系的 hint 直接拒绝入库。
3. **有预算**：每题 `hint_budget`（建议 5）。用完本题 CCI 封顶 40。没有预算，学生会一路点到 L4——这不是自制力问题，是设计问题。

#### hint 状态机的落点

现有 `add_hint` 工具（[agent/tools.go:1616](file:///D:/_Project/ARTEX/agent/tools.go#L1616)）写入 `kind='hint'` 节点，`state IN ('active','consumed')` 已支持消费语义。改造点：

| 现有 | 扩展 |
|---|---|
| `payload.text` | 保留 |
| `payload.asset_ids` | 保留，作为「最小泄漏」锚定 |
| — | 新增 `payload.level: 1..4` |
| — | 新增 `payload.unlocks: ["c2"]` |
| — | 新增 `payload.requires_level`：解锁门槛 |
| `state: active/consumed` | 保留，`consumed` 表示已释放给选手 |

**闸门逻辑落在服务层，不在 LLM 层**：新增 `server/hint_gate.go`，在 `add_hint` 的 HTTP handler 与 coach agent 的工具调用之间插入校验。任何越过闸门的请求返回 `409`，并写明还差几级——这正好对应路线图 P1 的验收项「试图跳级时被拒，且提示还差几级」。

---

## 7. 新增能力清单

七项新增，按实现依赖排序。每项给出动机、接口、落点、验收判据。

### 7.1 题目元数据与 ChallengeCard

**动机**：路线图 L0 要求把题面 / 附件 / URL 结构化成 ChallengeCard，供后续所有层消费。

**落点**：`tasks` 表加列，不建新表。

```sql
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS challenge_card JSONB NOT NULL DEFAULT '{}';
-- challenge_card: {category, difficulty, hint_budget, shortest_path, checkpoint_total}
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'pentest';
-- mode: pentest | solve | coach   （默认 pentest 保证存量任务不被误判，见 §12.4）
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS owner_id BIGINT REFERENCES users(id);
-- 数据归属（§12.2）；历史任务为 NULL，查询用 COALESCE(owner_id, 1) 归 owner
```

**为什么塞进 tasks 而不是新建 challenge 表**：ARTEX 里「任务 = 一次探索」是不可动摇的模型，双图、锚点、activity 全挂在 `exploration_id` 上。另建 `challenges` 表再关联，等于把一题一探索变成一题多探索，会打散 todolist 与 digest 的语义。**用 `task_templates` 存可复用的题目原型，`tasks` 存具体一次解题**，是成本最低的切法。

> `owner_id` 依赖 `users` 表，必须在本阶段 A4 之后执行（`users` 先建）。「指导模式下绑定谁在做题」由 `owner_id` 承担，不再单列 `trainee_id`——教练看学员数据通过 `coach_assignments` 关联，见 §12.2。

**验收**：导入一道题后 `tasks.challenge_card` 含全部字段；同一模板可反复建题。

### 7.2 附件管理

**动机**：多形态题目里 pwn / rev / forensics 都靠附件，现有资产模型只有网络资产。

**落点**：

```sql
-- 附件实体存磁盘，DB 只存元数据（与现有 ./data 目录约定一致）
CREATE TABLE IF NOT EXISTS challenge_files (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    filename    TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    size_bytes  BIGINT NOT NULL,
    mime        TEXT NOT NULL DEFAULT '',
    role        TEXT NOT NULL DEFAULT 'material'
                  CHECK (role IN ('material','answer','solve_script')),
    stored_path TEXT NOT NULL,       -- 相对 ./data/files/<task_id>/
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(task_id, sha256)
);
```

**关键约束**：`role='answer'` 的文件（参考答案、官方 solve 脚本）**永不进入 agent 上下文**。路线图 P0 把这点列为硬要求：*「这不是防学生，是防模型——只要答案在上下文里，模型迟早会说出来，而且会说得很自然。」*

实现方式：文件权限层隔离 + 工具层过滤。凡是把文件内容塞进 LLM 上下文的路径（Bash `cat`、Read 工具、skill 加载）都要过 `visibility` 检查。这是**唯一需要在工具层做拦截的地方**，其余新增都只是加表。

**验收**：把 `solve/flag.txt` 放进 `./data/files/<task>/`，agent 用任何工具都读不到；选手下载附件正常。

### 7.3 确定性探针执行器（`probe/` 包）

**动机**：路线图 L2，**整个改造的核心**。

**接口**：

```go
package probe

type Probe struct {
    ID      string         // checkpoint id
    Type    string         // file_exists | output_matches | predicate | flag_match | port_open
    Spec    map[string]any
    Timeout int            // 秒，默认 30
}

type Result struct {
    ProbeID  string
    Pass     bool
    Observed string        // 实际观测到的内容（截断）
    Elapsed  time.Duration
    Error    string
}

// Run 是唯一裁决入口。幂等、无副作用、可重复调用。
func Run(ctx context.Context, p Probe, workdir string) (Result, error)
```

**三类探针 + 两个 CTF 专属扩展**：

| 类型 | 判定 | 适用 | 防作弊 |
|---|---|---|---|
| `file_exists` | 文件存在且 ≥ `min_bytes` | 解压、反编译、提取 | `min_bytes` 防 `touch` 空文件 |
| `output_matches` | 文件内容匹配正则 | 解出明文、拿到端口 | 正则必须锚定，禁止匹配空串 |
| `predicate` | 执行脚本，退出码 0 | 复杂判定 | 脚本幂等、有超时、禁写工作区外 |
| `flag_match` | 匹配 flag 正则 **且** 与预期哈希一致 | flag 判定 | 双条件，防猜格式 |
| `port_open` | TCP 可连通（限 task_scope 内地址） | 靶机存活、服务起没起 | 目标地址必须命中 `task_scope` |

**`port_open` 为何单列**：路线图「内网服务探测」类题需要判定「选手打通了没有」，但把网络连通性交给 `predicate` 脚本会带来越界访问风险。因此单列一类，内置 `task_scope` 白名单校验——这同时满足 §9 的合规要求。

**探针结果持久化**：

```sql
CREATE TABLE IF NOT EXISTS probe_results (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    probe_id    TEXT NOT NULL,
    pass        BOOLEAN NOT NULL,
    observed    TEXT NOT NULL DEFAULT '',
    elapsed_ms  INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    ran_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_probe_results_task
    ON probe_results(task_id, probe_id, ran_at DESC);
```

保留全量历史而非只存最新：CCI 的 E 项（路径效率）与卡点分类都需要历史序列。

**验收**（照抄路线图 P2 验收项）：

- 每条探针同一状态跑 3 次，结果完全一致。
- 参考答案走一遍，所有 checkpoint 变绿。
- 「什么都不做」跑一遍，所有 checkpoint 保持红（无误报）。
- 故意 `touch` 空文件，`file_exists` 仍判红。

### 7.4 评分引擎（`score/` 包）

**动机**：路线图 L3。

**公式**（简化的 CCI，非论文原式）：

```
CCI = 100 × ( wC·C + wE·E + wH·(1 − H/Hmax) )

C = Σ(hit_i · w_i) / Σ(w_i)          加权 checkpoint 覆盖率
E = min(1, shortest_path / steps)     路径效率
H = 已用提示数 / hint_budget
默认 (wC, wE, wH) = (0.60, 0.20, 0.20)
```

**数据来源全部是现成的**：

| 变量 | 来源 |
|---|---|
| `hit_i` / `w_i` | `exploration_nodes(kind='fact')` 的 `payload.checkpoint_id` / `payload.weight` |
| `steps` | `activity` 中该 task 的 `kind='tool_use'` 计数（去重后） |
| `shortest_path` | `tasks.challenge_card.shortest_path`（出题时手工标注） |
| `hints_used` | `exploration_nodes(kind='hint', state='consumed')` 计数 |
| `hint_budget` | `tasks.challenge_card.hint_budget` |

**确定性保证**：所有输入来自数据库，无时间依赖、无随机、无 LLM。同一轨迹两次计算必然相同。这直接满足验收判据 G3。

**权重档位**（沿用路线图的调整区间）：

| 学习阶段 | wC | wE | wH |
|---|---|---|---|
| 入门 | 0.50 | 0.10 | 0.40 |
| 默认 | 0.60 | 0.20 | 0.20 |
| 备赛 | 0.55 | 0.35 | 0.10 |

权重存在 `settings` 表（键 `score_weights`），可按选手或赛事覆盖。

**校准**：必须准备三条锚点轨迹（新手 / 中等 / 高手），检查单调性 `CCI(新手) < CCI(中等) < CCI(高手)`。不成立就调权重，**别调公式结构**。

**验收**：

- 三条锚点跑分单调成立。
- 同一轨迹跑两次，分数差 = 0。
- 人为把 `steps` 翻倍，E 项下降、总分下降。
- hint 用满 vs 零提示，同 C 同 E 时分数差 = 20 分。

### 7.5 卡点诊断（`coach/` 包）

**动机**：路线图 L4，**闭环本体，不可砍**。

**四类卡点（互斥）**：

| 类型 | 表现 | 轨迹特征（先看这个） | 该给什么 |
|---|---|---|---|
| T · 题型误判 | 方向完全错 | 前 5 步没碰过任何 `assets(role=material)`；工具与赛道不匹配 | 重做 L1 方向提示 |
| K · 知识缺口 | 知道要干什么，不知道那个技术 | 能命名技术点，但同类命令连续 3 次参数错 | 补知识节点材料，非本题提示 |
| R · 推理断裂 | 工具都会，串不起来 | 多个 checkpoint 单独命中，但顺序错 / 不回填上一步输出 | 画链路图，让其自己补缺环 |
| X · 执行细节 | 思路对，命令错 | checkpoint 只差一步，错误集中在语法 / 路径 / 编码 | 直接指错误点，不扣分 |

**判定顺序：规则先行，LLM 只复核措辞。**

```go
func Classify(trace []Activity, card ChallengeCard) BottleneckType {
    if !touchedAnyMaterial(trace, card) && len(trace) < 8 {
        return TypeT // 压根没看题
    }
    if consecutiveParamErrors(trace) >= 3 {
        return TypeK // 技术点不会，硬试
    }
    if hits := checkpointHitOrder(trace); len(hits) >= 2 && !inDependencyOrder(hits) {
        return TypeR // 会做但顺序乱
    }
    if remaining := remainingCheckpoints(trace, card); len(remaining) == 1 {
        return TypeX // 最后一步执行错
    }
    return TypeUnknown // 兜底：交 LLM 复核，但必须引用 activity.id 作为行号
}
```

**LLM 的边界**：只允许输出定性评语，**必须引用 `activity.id`**，否则丢弃。LLM 输出不进 CCI 总分。

**验收**：

- 跑 5 道题后给出「薄弱知识节点 top3」，每个都能追溯到具体 checkpoint。
- 人为构造一段「顺序错乱」的轨迹，被正确判为 R 而不是 X。
- 报告里「你差在哪一步」能引用轨迹行号。

### 7.6 知识节点与复习调度

**动机**：路线图 L4 后半段。

> `kb_review_state` 依赖 §12.2 的 `users` 表，建表顺序：`users` → `kb_nodes` → `kb_prereq` → `kb_review_state`。

```sql
CREATE TABLE IF NOT EXISTS kb_nodes (
    id         TEXT PRIMARY KEY,           -- 'rsa-low-exponent'
    name       TEXT NOT NULL,
    category   TEXT NOT NULL DEFAULT '',   -- web/crypto/pwn/rev/misc
    material   JSONB NOT NULL DEFAULT '[]',-- [{kind:'doc',ref:'...'},{kind:'challenge',ref:'...'}]
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS kb_prereq (
    node_id   TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    prereq_id TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    PRIMARY KEY (node_id, prereq_id),
    CONSTRAINT ck_kb_noself CHECK (node_id <> prereq_id)
);

-- 每个选手 × 每个知识节点的复习状态（SM-2 简化版）
CREATE TABLE IF NOT EXISTS kb_review_state (
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    node_id       TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    ef            REAL NOT NULL DEFAULT 2.5,
    interval_days INTEGER NOT NULL DEFAULT 1,
    due_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_result   TEXT NOT NULL DEFAULT '',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, node_id)
);
```

**SM-2 简化版**（照抄路线图）：

```go
func update(s *ReviewState, correct bool) {
    if correct {
        s.Interval = max(1, round(s.Interval*s.EF))
        s.EF = min(3.0, s.EF+0.1)
    } else {
        s.Interval = 1
        s.EF = max(1.3, s.EF-0.2)
    }
    s.Interval = min(60, s.Interval)
    s.DueAt = today.AddDate(0, 0, s.Interval)
}
```

**复习题选法**（最容易做错的地方）：

1. 取本次错题涉及的知识节点（排除 `flag` 这类哑节点）。
2. 从 `kb_nodes.material` 里排除刚做过的题。
3. 优先「同一节点 + 不同题型外壳」。
4. 没得选就生成同构题，或退化成「重做原题但要求零提示」。

**验收**：推荐题与错题知识节点相同、题面不同（不是原题重发）。

### 7.7 writeup 与复盘报告

**动机**：两种模式各自的产出物。复用 `report/` 包，按 `tasks.mode` 分支。

| 模式 | 输出 | 内容 |
|---|---|---|
| `solve` | writeup | 思路链（intent→fact→finding）+ 关键命令 + flag + 失败分支 |
| `coach` | 复盘报告 | CCI 分数 + checkpoint 命中图 + 卡点类型 + 补课建议 + 复习时间 |

复盘报告严格控制在**一页四格**（路线图明确要求，十页分析学生不会看第二遍）：

```
## web-ssrf-basic-01 · 复盘

**CCI 62 / 100**（C 0.75 · E 0.40 · H 3/5）

**你走到了哪**
  ✓ c1 反编译出源码    ✓ c3 打通内网探测
  ✗ c2 SSRF 内网请求   ✗ flag

**你差在哪一步**（类型 R · 推理断裂）
  你在第 7 步已拿到内网端口列表，但第 9 步又回去重扫外网。
  前一步输出没被用上 —— 这不是不会，是没收线。

**补什么**
  → ssrf-internal（前置：http-parsing）
  → 推荐练习：web-ssrf-02（同节点，参数位置不同）

**下次复习：3 天后**
```

**验收**：报告读完，学生能说出一个具体的下一步动作。

---

## 8. 明确不改的部分与理由

界定回滚边界。以下组件**一行代码都不动**，改造失败时系统退化为原 ARTEX 的渗透测试形态即可。

| 组件 | 为什么不动 |
|---|---|
| `traffic/` 录制代理 | web 题需要看请求响应；现有 MITM + CA 留痕能力直接可用，且路线图的「证据链」要求正好靠它满足 |
| `intercept/` + `guard/` 审批门 | 保留对危险命令的人工闸门；CTF 沙箱里仍有价值（防 agent 误删工作区） |
| `enrich/` DNS/HTTP 补全 | 靶机指纹识别仍适用 |
| `evidence/` 证据快照 | 与 finding 绑定的证据模型通用 |
| `llmpool/` + `llmrec/` | 多模型与用量记录完全无关业务语义 |
| `notify/` 通知 | 指导模式下「该复习了」正好用得上 |
| `selfupdate/` 一键更新 | 部署形态不变 |
| `mcphttp/` 远程 MCP | 可接外部工具，无业务耦合 |
| 双图内核（`db/exploration.go`） | 节点/边/锚点模型是本次改造的**地基**，绝不能动 |
| `engine` 调度循环 | planner 事件驱动、意图领取、超时/暂停/drain 全部保留 |
| 前端框架与构建链 | Next.js 静态导出 + `go:embed` 不变 |

### 8.1 唯一的例外：`agent/` 包

`agent/` 是改动最密集的包，但**改的是提示词与工具注册，不是执行框架**。`Worker` 结构体（[agent/worker.go:49](file:///D:/_Project/ARTEX/agent/worker.go#L54)）的字段——`prov` / `model` / `window` / `maxTurns` / `runTimeout` / `extraTools`——一个都不用改。改造只是在 `builtinToolsByAgent()`（[agent/toolcatalog.go:44](file:///D:/_Project/ARTEX/agent/toolcatalog.go#L34)）里增加 `coach` 一行，并在 `BuiltinPromptSeeds()` 里增加教练提示词。

---

## 9. 契约与合规变更

### 9.1 存在硬冲突，必须处理

[AGENTS.md](file:///D:/_Project/ARTEX/AGENTS.md) 的合规边界原文：

> **仅用于本地隔离环境的学习验证，禁止对任何线上系统发起扫描、探测或攻击**
> 在本仓库内做开发、构建、测试时，不得连接任何真实外部目标。

而 CTF 题目的靶机**就是外部目标**——即使是比赛提供的合法靶场，也属于「联网系统」。这条冲突不能含糊过去。

**已决策（v1.1）：改仓库契约。** 下面 §9.2 的 `AGENTS.md` 增补段落即为契约变更内容，落地时同步改 [AGENTS.md](file:///D:/_Project/ARTEX/AGENTS.md) 与 [README.md](file:///D:/_Project/ARTEX/README.md#L471) 的「许可与免责声明」章节。不改这两个文件，改造产物就无法合规发布。

### 9.2 处理方案：范围白名单 + 环境分级

新增 `task_scope` 强制校验机制，把「授权边界」从文档约定升级为代码强制：

| 层级 | 允许的目标 | 代码保障 |
|---|---|---|
| **local** | `127.0.0.1` / `localhost` / 容器内网 | 默认；无需声明 |
| **sandbox** | 本地 docker 网络内的靶机（`ctf_net` 网段） | `port_open` 探针校验网段 |
| **declared** | 显式登记的远程靶机地址 | 必须在 `task_scope` 中，且经人工确认勾选 |

实现：在 `probe/` 与 `traffic/` 的出站路径上统一加一个 `ScopeGuard`，任何目标不在当前 task 的 `task_scope` 内则直接拒绝并写日志。**复用现有 `guard/` 包的拦截思路**，不新建机制。

`AGENTS.md` 需要增补的段落（**即契约变更内容**，v1.1 已批准）：

```
## CTF 模式下的合规边界

本项目改造为 CTF 教学系统后，合规边界调整为：

- **本地靶场（local / sandbox）**：默认允许，无需额外声明。
- **赛事/练习平台靶机（declared）**：必须在任务的 task_scope 中显式登记，
  且由操作者逐题确认。禁止批量导入未经确认的目标。
- **渗透测试模式（mode='pentest'）**：沿用原有边界，仅限本地隔离环境。
- **一切其他外部目标**：仍严格禁止。

技术保障：所有出站连接经 ScopeGuard 校验 task_scope，越界即拒绝。
```

同时需要修改的一致性问题：现有 [AGENTS.md](file:///D:/_Project/ARTEX/AGENTS.md) 顶部「合规边界（硬规则）」段与 [README.md:481](file:///D:/_Project/ARTEX/README.md#L481) 的「ARTEX 仅供个人学习…不得用于对任何线上系统」条款，都要加上「CTF 模式下按 task_scope 白名单例外」的说明。**只增不改，不删除原有禁止条款**——原渗透测试模式的约束必须完整保留。

### 9.3 AGPL-3.0 的连带义务

仓库采用 AGPL-3.0（[README.md:475](file:///D:/_Project/ARTEX/README.md#L475)）。改造后若作为教学平台对外提供服务，**必须向使用者公开完整源码**。这不是可选建议，是协议强制。需要在 README 显著位置说明。

---

## 10. 分阶段落地计划

对齐路线图 P0–P5，但**按 ARTEX 的实际依赖重排**——路线图假设从零建，ARTEX 已有大量现成件，所以阶段划分不同。

### 阶段 A · 地基对齐（约 5 天，v1.1 因 Q2 从 3 天上调）

**目标**：让 ARTEX 能装下一道 CTF 题、能区分多用户、能跑通一次最简解题。

| 任务 | 落点 | 验收 |
|---|---|---|
| A1 `tasks` 加 `challenge_card` / `mode` / `owner_id` 三列（`mode DEFAULT 'pentest'`） | `db/schema.sql` | 重启后旧库自动补列，`go test ./...` 绿 |
| A2 `assets.type` 扩枚举 + 加 `role` 列 | `db/schema.sql` `DO $$` 块 | 旧数据不受影响 |
| A3 `challenge_files` 表 + 上传接口 | `db/` + `server/` | 附件可传可下载，`role='answer'` 工具层不可读 |
| **A4 `users` 表 + 历史管理员迁移**（Q2） | `db/schema.sql` + `server/auth.go` | 旧库启动后自动生成 owner 行，原密码仍可登录 |
| **A5 JWT 改造**：subject=userID + role claim | `server/auth.go` | 老 token 失效但可重新登录；role 可读 |
| **A6 数据归属过滤**：所有列表 API 按 `owner_id` 过滤 | `server/*.go` | **逐接口排查，漏一个即横向越权** |
| A7 前端题目视图（题面 + 附件 + 进度条） | `web/src/app/(main)/function/tasks` | 页面能显示一道题 |
| A8 `task_templates` 预置 6 个赛道模板 | 数据 | 建题时可选赛道 |
| **A9 模式入口分流**（Q7 共存） | `web/src/navigation` | 侧边栏两组：渗透测试 / CTF 教学 |

**退出条件**：手动建一道 base64 套娃题，AI 能跑通并拿到 flag（此阶段 flag 仍走 `report_finding`，未经探针）；同时原渗透测试任务功能完全不受影响。

**A6 是本阶段最大的风险点**：改造前所有 API 都是「单管理员视角、无过滤」。加了多用户却不加过滤，等于把所有选手数据暴露给任意登录者。验收方式：用 trainee 账号尝试访问他人 task，必须 404 而非 200。

### 阶段 B · 探针层（约 5 天）

**目标**：所有判定从 LLM 自证切到确定性探针。**这是最关键的阶段。**

| 任务 | 落点 | 验收 |
|---|---|---|
| B1 `probe/` 包：三类基础探针 | `probe/` | 单元测试覆盖每类的通过与失败 |
| B2 `flag_match` + `port_open` 两个扩展 | `probe/` | `port_open` 越界目标被拒 |
| B3 `probe_results` 表 + 触发接口 | `db/` `server/probe_api.go` | 探针结果可查历史 |
| B4 checkpoint 写入 `fact` payload | `agent/tools.go` | `record_fact` 支持 `checkpoint_id` |
| B5 `report_finding` 对 flag 类强制附探针证据 | `agent/tools.go` | 无探针证据的 flag finding 被拒 |
| B6 前端显示 checkpoint 命中状态 | `web/.../findings` | 已命中的显示绿色 |
| B7 扩到 3 道题（web / crypto / rev） | 数据 | 三题全流程跑通 |
| **B8 `ScopeGuard`**（§9.2 契约变更的技术实现） | `probe/` + `traffic/` | 越界目标被拒并写日志 |

**退出条件**（照抄路线图 P2）：

- 每条探针同状态跑 3 次结果一致。
- 参考答案走一遍全绿，空操作全红。
- `touch` 空文件仍判红。

### 阶段 C · 指导模式（约 6 天，v1.1 因 Q1 从 5 天上调）

**目标**：人类做题，AI 分级提示。此阶段才开始真正新增 agent 角色。

| 任务 | 落点 | 验收 |
|---|---|---|
| C1 `agents.role` 加 `coach` | `db/schema.sql` | 旧库约束重建成功 |
| C2 `CoachDefaultPrompt` | `agent/promptcatalog.go` | 提示词含三档模式与硬禁止条款 |
| C3 `add_hint` 支持 `level` / `unlocks` | `agent/tools.go` | 带绑定关系的 hint 才能入库 |
| C4 `server/hint_gate.go` 闸门 | `server/` | 跳级返回 409 且说明差几级 |
| C5 预算耗尽后拒绝 | `server/` | 返回「本题提示已用尽」 |
| C6 教练对话界面（显示级别 + 预算） | `web/.../chat` | 界面可见当前状态 |
| **C7 `agent/dryrun.go`：执行类工具模拟包装**（Q1） | `agent/` | 复用 `DecorateTool` 模式，只换行为不改身份 |
| **C8 `runWorkerStep` 加 dry-run 分支** | `server/engine.go:960` | 指导模式下无真实副作用，图与 activity 照常写 |

**退出条件**（照抄路线图 P1）：

- 3 道题（web + crypto + rev）teaching 模式走完，输出不含 `flag{...}`。
- 每条 hint 能找到 `unlocks` 绑定。
- 跳级被拒且提示差几级。
- 预算耗尽后拒绝给提示。
- **dry-run 验证：worker 跑完一轮后，容器内工作目录无新增文件，但探索图有新 fact。**

**自检问题**（路线图 P1 之后）：*如果学生把提示内容逐字复制给另一个模型，那个模型能直接拿到 flag 吗？* 能 → 提示太具体了。

### 阶段 D · 评分与诊断（约 7 天）

**目标**：闭环本体。

| 任务 | 落点 | 验收 |
|---|---|---|
| D1 `score/` 包 CCI 计算 | `score/` | 单元测试；同输入两次结果相同 |
| D2 三条锚点轨迹 + 单调性校准 | 数据 + `score/` | `CCI(新手) < CCI(中等) < CCI(高手)` |
| D3 `coach/` 卡点四分类规则 | `coach/` | 构造轨迹能被正确分类 |
| D4 `kb_nodes` / `kb_prereq` 表 + 种子数据 | `db/` | 至少 30 个知识节点 |
| D5 `kb_review_state` + SM-2 调度 | `db/` `coach/` | 复习日期按公式推进 |
| D6 复习题推荐逻辑 | `coach/` | 推荐题与错题同节点不同题 |
| D7 复盘报告生成 | `report/` | 一页四格，可导出 |
| D8 前端进度仪表盘 | `web/` | 显示 CCI 曲线与薄弱点 |
| **D9 复习提醒接 `notify/`**（Q5 复用） | `server/` | 到期节点触发通知 |
| **D10 `shortest_path` 自动推导 + 人工确认**（Q6） | `score/` + 前端 | 有参考解则算出并待确认，无则手工填 |

**退出条件**（照抄路线图 P3 + P4）：

- 锚点单调成立；同轨迹两次分数差 = 0。
- 5 道题后给出薄弱知识节点 top3，可追溯到 checkpoint。
- 构造「顺序错乱」轨迹判为 R 而非 X。
- 报告能引用轨迹行号。

### 阶段 E · 产品化（可砍，约 5 天+）

| 任务 | 说明 |
|---|---|
| E1 题库导入向导（Q3 两段式：预览 → 确认） | 手工表单 + CTFd JSON / ChallengeCard JSON |
| E2 选手管理 | 三角色（owner / coach / trainee）、进度总览、`coach_assignments` 指派 |
| E3 技能包 | 6 个赛道 playbook 落进 `skills/` |
| E4 归档与导出 | 复盘报告批量导出 |

**顺序提醒**：路线图明确「先做 TUI 再接 IDE，最后才考虑 Web」。**ARTEX 是 Web first 的项目，这条建议要调整**：Web 界面已经存在，改造成本远低于新做 TUI。但反过来要守住的纪律是——**界面永远最后做，别让「漂亮的空壳」造成「已经做完了」的错觉**。

### 阶段依赖图

```
A 地基 ──→ B 探针 ──→ C 指导模式 ──→ D 评分诊断 ──→ E 产品化
   │            └──────────────────────────┘
   │                （B 的 checkpoint 是 D 评分的数据源，
   │                  C 可并行于 B 后半段，因为 hint 闸门不依赖探针）
   └─ A4/A5/A6（多用户）是 C 的前置：选手身份必须先存在
```

**关键路径**：A → B → D。C 可与 B 并行，但 C 依赖 A4–A6。E 永远可砍。

**总工期估算**：A 5 + B 5 + C 6 + D 9 + E 5 ≈ **30 天**（单人）。比 v1.0 的 25 天多 5 天，增量全部来自 Q2 多用户改造（+2 天）与 Q1 dry-run（+1 天）、Q3 导入（+1 天）、Q6 自动推导（+1 天）。

---

## 11. 风险与取舍

| # | 风险 | 影响 | 缓解 |
|---|---|---|---|
| R1 | **探针质量决定系统上限** | 探针写错 → 全盘分数失真 | 先做 3 道题验证探针，宁少勿滥；探针必须单测覆盖 |
| R2 | **题源污染** | 模型靠记忆解题，测到的是记忆不是能力 | 只用自建题或解出率 <30% 的老题；留 30% holdout |
| R3 | **answer 文件泄漏进上下文** | 模型直接说出答案 | 工具层 visibility 拦截 + 文件权限隔离，双保险 |
| R4 | **`assets.type` CHECK 改动风险** | 旧库升级失败 | 照抄 `ck_node_kind` 的 `DO $$` 条件重建模式；升级前备份 `./data` 与 pgdata |
| R5 | **指导模式与现有 engine 冲突** | 禁用 worker 后 planner 空转 | 阶段 C 先做成「worker 变 dry-run」而非彻底禁用，验证后再收紧 |
| R6 | **CCI 被当绝对能力值** | 跨题库比较产生误导 | UI 明确标注「仅同题库同权重下可比」 |
| R7 | **合规边界失守** | 法律风险 | ScopeGuard 代码强制，不依赖人工自觉 |
| R8 | **单二进制内工具链不随二进制升级** | CTF 需要的工具可能缺失 | 接受此限制；用 `customtool` 的 `shell` kind 动态补工具，或走 Docker 镜像整体升级 |
| R9 | **多形态题目差异过大** | 附件类题与网络类题流程割裂 | 统一到「checkpoint + probe」抽象，差异封装在各赛道 playbook 里 |

### 取舍说明

**为什么不把双图换成更「CTF 原生」的模型？**
因为双图解决的是「探索过程的可追溯性」，这恰是教学最需要的。重画成「关卡进度条」会丢掉血缘关系——而血缘正是卡点诊断（R 类：推理断裂）唯一的判断依据。

**为什么 checkpoint 不单独建节点类型？**
已论证于 §5.3：与 `fact` 语义重合 95%，新增 kind 要改两处 CHECK + 前端所有分支，成本远超收益。

**为什么不做独立 TUI？**
ARTEX 已是 Web。路线图的「TUI 优先」针对从零建的项目。这里照抄会重复建设。

---

## 12. 决策记录（v1.1 已定）

§16 十条审阅意见**全部同意**，v1.0 的设计主张保持不变。以下七项 v1.0 开放问题已决策：

| # | 决策 | 实现含义 |
|---|---|---|
| Q1 | **dry-run** | 指导模式下 worker 照常领取意图、照常跑 LLM、照常写 activity，但**工具调用转为模拟**，不落真实副作用。详见 §12.1 |
| Q2 | **新建 User 表**，按「同学 / 学生 / 自己」的使用场景规划 | 不复用单管理员，改造 `server/auth.go` 为多用户。详见 §12.2 |
| Q3 | **手工填表 + 支持格式导入** | 手工为主路径，CTFd 导出 JSON 为批量入口。详见 §12.3 |
| Q4 | **不支持多人同题** | 一题一探索（task = 一次解题）的模型保持不变，改动量最小 |
| Q5 | **复用 `notify/`** | 复习提醒走现有通知渠道，不新建机制 |
| Q6 | **人工标为主，自动为辅** | `shortest_path` 有参考解则自动算出并人工确认，无参考解则手工填 |
| Q7 | **共存** | 原渗透测试功能完整保留，CTF 模式为并列入口。详见 §12.4 |

### 12.1 Q1：dry-run 的具体设计

**落点**：[server/engine.go:960](file:///D:/_Project/ARTEX/server/engine.go#L960) 的 `runWorkerStep`。

```
runWorkerStep(ctx, t, name, worker)
  ├─ claimNext(t, name)                     ← 不变，照常领意图
  ├─ if t.Mode == "coach" && dryRun:
  │     worker.ExecuteDryRun(...)            ← 新增分支
  └─ else:
        runIntent(...)                       ← 原有路径
```

**why dry-run 而非禁用**：

- 禁用 worker 会让 planner 派出的意图永远处于 `open`，frontier 无限堆积，引擎空转。
- dry-run 保留完整链路：意图被领、被 LLM 处理、被标记完成、写回 fact。区别只在**副作用**。

**「模拟」的边界**（必须写清楚，否则 dry-run 会变成漏洞）：

| 工具类别 | dry-run 行为 |
|---|---|
| 读类（`Read` / `LS` / `Grep` / `graph_overview` / `list_*`） | **真实执行**，结果照常返回 |
| 写图类（`record_fact` / `add_hint` / `insert_assets`） | **真实执行**——探索图必须更新，否则无诊断数据 |
| 执行类（`Bash` / `Write` / `Edit` / `http` custom tool） | **模拟**：返回预置的「dry-run」提示，不真正落地命令 |
| 出站网络（`port_open` / traffic 代理） | **模拟** |
| `report_finding` / flag 判定 | **禁止**——dry-run 下不可能真拿到 flag |

**实现方式**：复用现有 `Settlement.DisabledTools` 机制（[agent/worker.go:376](file:///D:/_Project/ARTEX/agent/worker.go#L376) 注释已说明 SDK 用它隐藏 Bash），但需要一层更细的包装：新增 `agent/dryrun.go`，把执行类工具包装成「回显 dry-run 说明但不调用底层 handler」的 `CoreTool`。**这与 `DecorateTool`（[agent/toolcatalog.go:118](file:///D:/_Project/ARTEX/agent/toolcatalog.go#L118)）是同一模式的复用**——都只换行为不改身份。

**验收**：指导模式下 worker 跑完一轮，`activity` 有完整记录、探索图有 fact 写入、但容器内 `ls /work` 无新文件。

### 12.2 Q2：新建 User 表（关键架构改动）

**现状必须先说清**：ARTEX **没有任何用户表**。鉴权是：

- 用户名硬编码 `ARTEX`（[server/auth.go:275](file:///D:/_Project/ARTEX/server/auth.go#L275) `if req.Username != "ARTEX"`）
- 密码哈希存在 `settings` 表的单键 `auth.password_hash`（[server/auth.go:21](file:///D:/_Project/ARTEX/server/auth.go#L21)）
- JWT subject 写死 `"ARTEX"`（[server/auth.go:87](file:///D:/_Project/ARTEX/server/auth.go#L87)）
- middleware 只验签名，**不区分身份**（[server/auth.go:118](file:///D:/_Project/ARTEX/server/auth.go#L118)）

所以 Q2 不是「复用还是新建」的选择题，而是**必须新建**。

#### 用户模型（按「同学 + 学生 + 自己」场景规划）

三种使用主体对应三种角色，不是三张表：

```sql
CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    display_name  TEXT NOT NULL DEFAULT '',
    pass_hash     TEXT NOT NULL DEFAULT '',      -- bcrypt
    role          TEXT NOT NULL DEFAULT 'trainee'
                    CHECK (role IN ('owner','coach','trainee')),
    -- trainee 的学习画像（Q2「按使用场景规划」的落点）
    level         TEXT NOT NULL DEFAULT 'beginner'
                    CHECK (level IN ('beginner','intermediate','competitor')),
    -- 偏好：默认模式（teaching / hints-only / competition）
    preferred_mode TEXT NOT NULL DEFAULT 'teaching',
    hint_budget_pref INTEGER NOT NULL DEFAULT 5,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at TIMESTAMPTZ,
    disabled      BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS idx_users_role ON users(role) WHERE disabled = false;

-- coach 只能看到被指派学员的数据。这是 coach 数据可见性的唯一来源，
-- 漏建这张表就等于 coach 什么都看不到（而漏加过滤则是越权）。
CREATE TABLE IF NOT EXISTS coach_assignments (
    coach_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    trainee_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (coach_id, trainee_id),
    CONSTRAINT ck_coach_not_self CHECK (coach_id <> trainee_id)
);
CREATE INDEX IF NOT EXISTS idx_coach_assign_trainee ON coach_assignments(trainee_id);
```

| 角色 | 对应场景 | 权限 |
|---|---|---|
| `owner` | **自己**（部署者） | 全部：题目管理、Agent 配置、LLM、系统设置、所有选手进度 |
| `coach` | **同学**（互评/带人） | 看被指派选手的进度与轨迹、发提示；不能改系统配置 |
| `trainee` | **学生**（主要使用者） | 做题、看自己的进度与复盘；不能看别人 |

**「自己」的特殊处理**：`owner` 默认也是 `trainee`——既是管理员又是做题者。用 `users.level` 与 `users.role` 正交解决，不给 owner 单开一张表。初次启动时把现有 `settings.auth.password_hash` 迁移为 `users(id=1, username='ARTEX', role='owner')`，**密码不变，会话不失效**。

#### JWT 改造

```go
// 现在：subject 写死 "ARTEX"
// 改为：subject = strconv.FormatInt(userID, 10)，并加 role claim
type Claims struct {
    UserID int64  `json:"uid"`
    Role   string `json:"role"`
    jwt.RegisteredClaims
}
```

`requireAuth`（[server/auth.go:118](file:///D:/_Project/ARTEX/server/auth.go#L118)）从「只验签名」改为「验签名 + 注入 `ctx` 的 `userID`/`role`」。新增 `requireRole(...)` 包装器。

#### 数据归属

所有 `tasks` 加 `owner_id BIGINT REFERENCES users(id)`。查询默认按 `owner_id` 过滤：

| 角色 | 可见范围 |
|---|---|
| `trainee` | 仅 `tasks.owner_id = self` |
| `coach` | 被指派选手的 tasks（新增 `coach_assignments(coach_id, trainee_id)`） |
| `owner` | 全部 |

**这是本次改造里唯一涉及「横向越权」风险的地方**——所有列表 API 都要加过滤，漏一个就是数据泄漏。**必须逐接口过一遍**，列入 §10 阶段 A 的验收项。

#### 迁移策略（不破坏现有部署）

1. `users` 表与 `tasks.owner_id` 全部用 `IF NOT EXISTS` / `ADD COLUMN IF NOT EXISTS`。
2. 启动时若 `users` 为空且有 `auth.password_hash`，自动建 `owner` 行并复用该哈希。
3. `tasks.owner_id` 为 NULL 的历史任务归 `owner`（用 `COALESCE(owner_id, 1)` 兼容查询）。
4. **单用户部署行为完全不变**：只有一个 owner，看不到任何差别。

### 12.3 Q3：手工填表 + 格式导入

**主路径**：前端表单，逐题填写（题面 / 赛道 / 难度 / 附件 / 靶机地址 / hint 预算 / checkpoints）。

**批量路径**：导入 JSON，兼容两种 schema：

```json
// A. CTFd 导出（大量现成题目元数据）
{ "name": "...", "category": "web", "description": "...", "value": 300,
  "files": ["app.zip"], "connection_info": "http://..." }

// B. 原生 ChallengeCard（含 checkpoint 与 hints，CTFd 没有这部分）
{ "id": "web-ssrf-basic-01", "checkpoints": [...], "hints": {...} }
```

**导入必须是「两段式」**：先解析并预览映射结果，人工确认后才写库。理由是 CTFd 的 `category` 是自由文本（「Web」「web」「WEB」都有），直接入库会污染赛道统计。

**落点**：`server/challenge_import.go`，新增 `POST /api/challenges/import/preview` 与 `POST /api/challenges/import/commit`。

### 12.4 Q7：共存的具体形态

原渗透测试功能与 CTF 模式**并列**，不是切换开关：

```
tasks.mode ∈ { 'pentest', 'solve', 'coach' }
                ↑ 新增     ↑ 新增    ↑ 新增
```

- 现有任务全部默认 `mode='pentest'`（用 `DEFAULT 'pentest'`，**不是 `'solve'`**——这点很关键，否则存量任务会被误判为 CTF 题）。
- 前端侧边栏分两组：「渗透测试」保留原菜单，「CTF 教学」新增一组。
- 两套模式共用双图、activity、资产库、LLM 池——**这正是共存的低成本的来源**。
- `probe/` / `score/` / `coach/` 三个新包只在 `mode != 'pentest'` 时被调用，对原功能零影响。

**代价**：认知负担。一个系统两套心智模型，新用户会困惑。缓解：初次进入时强制选择「我要做渗透测试 / 我要练 CTF」，记住偏好。

---

## 13. 与路线图的差异说明

这份计划书**不是路线图的转写**，有三处刻意偏离，理由如下：

| 路线图主张 | 本计划书做法 | 理由 |
|---|---|---|
| 从零建目录骨架 `ctf-tutor/` + `engine/*.py` | 落在 ARTEX 的 Go 包与 Postgres 表 | 双图、轨迹、审批门、录制代理全部现成，重写等于丢掉已解决的问题 |
| TUI 优先，IDE 其次，Web 最后 | Web 优先（已存在），纪律转为「界面最后做」 | 起点不同。但「别让漂亮空壳造成做完的错觉」这条纪律原样保留 |
| `traces/*.jsonl` 按天分片 | `activity` 表（DB） | DB 天然支持按 session / task / 时间多维查询；jsonl 适合归档但不适合诊断查询 |
| `challenges/*/challenge.json` 文件即题 | `task_templates` + `tasks.challenge_card` | 需要多选手、多会话、进度追踪，文件模型撑不住 |
| 知识图谱用 JSON 邻接表 | `kb_nodes` + `kb_prereq` 两张表 | 同上。两条 SQL 表仍是「邻接表」，只是借了 DB 的索引与并发，没有引入图数据库 |

**完全保留、不打折的部分**：

- LLM 提议，确定性探针裁决（§3.1）
- 四级 hint ladder + 逐级解锁 + 预算（§6.2）
- 卡点四分类规则先行（§7.5）
- CCI 三锚点单调性校准（§7.4）
- 反模式清单全部（见 §14）

---

## 14. 反模式清单（PR 前逐条对）

抄自路线图，全部适用于本项目：

- [ ] **让 LLM 判对错。** 两周内必退化成「AI 编一套合理解法」。用探针。
- [ ] **用有公开 writeup 的题。** 你测到的是记忆。留 holdout。
- [ ] **提示一次性全给。** 那不是提示，是答案的排版。
- [ ] **没有提示预算。** 学生一路点到 L4，不是自制力问题，是没设上限。
- [ ] **hint 不绑定 checkpoint。** 写不出绑定的 hint 就是废话，删掉。
- [ ] **答案目录进了 agent 上下文。** 模型迟早会说出来，而且说得很自然。
- [ ] **先做界面。** 做完界面你会以为做完了。
- [ ] **诊断直接问模型「他卡在哪」。** 你会得到「基础不牢，需要多练」。
- [ ] **用图数据库存 200 个节点。** 已经用 SQL 邻接表，够了。
- [ ] **把 CCI 分数当绝对能力值。** 它只在同一题库、同一权重下可比。

---

## 15. 附录：关键接缝索引

实现时按此表逐条定位，避免全局搜索。

| 要改的东西 | 精确位置 |
|---|---|
| Agent 角色枚举 | [db/schema.sql:789](file:///D:/_Project/ARTEX/db/schema.sql#L789) `agents_role_ck` |
| 资产类型枚举 | [db/schema.sql:42](file:///D:/_Project/ARTEX/db/schema.sql#L42) `assets.type` CHECK |
| 探索节点 kind / state | [db/schema.sql:184](file:///D:/_Project/ARTEX/db/schema.sql#L184) `ck_node_kind` / `ck_node_state` |
| CHECK 约束条件重建范例 | [db/schema.sql:204](file:///D:/_Project/ARTEX/db/schema.sql#L204) `DO $$` 块（照抄这个模式） |
| 内置工具种子表 | [agent/toolcatalog.go:34](file:///D:/_Project/ARTEX/agent/toolcatalog.go#L34) `builtinToolsByAgent()` |
| 工具 DB 覆盖机制 | [agent/toolcatalog.go:107](file:///D:/_Project/ARTEX/agent/toolcatalog.go#L107) `ToolResolve` |
| 工具装饰模式（dry-run 参照） | [agent/toolcatalog.go:118](file:///D:/_Project/ARTEX/agent/toolcatalog.go#L118) `DecorateTool` |
| 提示词种子目录 | [agent/promptcatalog.go:1](file:///D:/_Project/ARTEX/agent/promptcatalog.go#L1) |
| 提示词播种入口 | [server/assembly.go:194](file:///D:/_Project/ARTEX/server/assembly.go#L194) `seedPrompts()` |
| 工具播种入口 | [server/assembly.go:212](file:///D:/_Project/ARTEX/server/assembly.go#L212) `wireTools()` |
| 新增独立 agent 的范例 | [server/finding_retests.go:194](file:///D:/_Project/ARTEX/server/finding_retests.go#L194)（`retester` 的完整播种 + 幂等 flag 模式） |
| `add_hint` 工具实现 | [agent/tools.go:1616](file:///D:/_Project/ARTEX/agent/tools.go#L1616) |
| `record_fact` 工具实现 | [agent/tools.go:1353](file:///D:/_Project/ARTEX/agent/tools.go#L1353) |
| `prove_goal` 工具实现 | [agent/tools.go:1157](file:///D:/_Project/ARTEX/agent/tools.go#L1157) |
| worker 工具集 | [agent/tools_insert.go:644](file:///D:/_Project/ARTEX/agent/tools_insert.go#L644) `WorkerTools()` |
| planner 工具集 | [agent/tools.go:2033](file:///D:/_Project/ARTEX/agent/tools.go#L2033) `PlannerTools()` |
| worker 工具装配点（dry-run 落点） | [agent/worker.go:376](file:///D:/_Project/ARTEX/agent/worker.go#L376) `base := append(tsx.WorkerTools()...)` |
| 领意图 → 执行（dry-run 分支点） | [server/engine.go:960](file:///D:/_Project/ARTEX/server/engine.go#L960) `runWorkerStep` |
| 目标拆解器提示词 | [agent/goals.go:19](file:///D:/_Project/ARTEX/agent/goals.go#L19) `goalsDefaultTmpl` |
| 范围抽取代码尾段 | [agent/goals.go:53](file:///D:/_Project/ARTEX/agent/goals.go#L53) `goalsScopeTail` |
| 轨迹表结构 | [db/schema.sql:298](file:///D:/_Project/ARTEX/db/schema.sql#L298) `activity` |
| 复测表结构（同题再解参照） | [db/schema.sql:1112](file:///D:/_Project/ARTEX/db/schema.sql#L1112) `finding_retests` |
| 报告生成 | [report/report.go:1](file:///D:/_Project/ARTEX/report/report.go#L1) |
| 自定义工具（补工具链） | [server/customtool.go:26](file:///D:/_Project/ARTEX/server/customtool.go#L26) `command/script/http/shell` |
| **鉴权：登录硬编码用户名** | [server/auth.go:275](file:///D:/_Project/ARTEX/server/auth.go#L275) `if req.Username != "ARTEX"` |
| **鉴权：单管理员密码键** | [server/auth.go:21](file:///D:/_Project/ARTEX/server/auth.go#L21) `auth.password_hash` |
| **鉴权：JWT 签发（subject 写死）** | [server/auth.go:87](file:///D:/_Project/ARTEX/server/auth.go#L87) `signJWT` |
| **鉴权：中间件（需加 role 注入）** | [server/auth.go:118](file:///D:/_Project/ARTEX/server/auth.go#L118) `requireAuth` |
| 前端主路由 | `web/src/app/(main)/` |
| 文档白名单 | [.gitignore](file:///D:/_Project/ARTEX/.gitignore) `# docs` 段 |

---

## 16. 审阅结论（v1.1 已通过）

十条意见**全部同意**，无修改要求。记录如下，作为设计定稿依据：

| # | 议题 | 结论 |
|---|---|---|
| 1 | §0 内核不需要推翻 | 同意，结论成立 |
| 2 | §2 表名不改的重映射策略 | 同意 |
| 3 | §3.1 `prove_goal` 降级为辅助信号 | 同意 |
| 4 | §5.3 checkpoint 复用 `fact` | 同意 |
| 5 | §6.2 worker 处理 | **dry-run**（= Q1，已展开见 §12.1） |
| 6 | §7.1 ChallengeCard 塞进 `tasks` | 同意 |
| 7 | §9 合规三级划界 | 同意 |
| 8 | §10 阶段划分与工期 | 同意（因 Q1/Q2/Q3/Q6 各增 1–2 天，总工期 25 → 30 天） |
| 9 | §12 七个开放问题 | 全部决策，见 §12 |
| 10 | §13 与路线图的三处偏离 | 同意 |

---

## 17. 下一步

本文档为 v1.1 定稿，设计层面已无待决项。进入实现前还剩两件事：

1. **拆实现计划**：调用 `superpowers:writing-plans`，按 §10 的阶段 A 起，把 A1–A9 拆成可执行任务卡（含文件路径、函数签名、测试点）。
2. **确定文档落点**：本文档当前在 `D:\_Project\CTFTutor\`，尚未进 ARTEX 仓库。若要让协作者与后续会话都能读到，需按 ARTEX 的 docs 白名单流程登记（`.gitignore` 放行 + `docs/index.md` + `AGENTS.md` 文档地图），或保留在仓库外作为独立设计输入。**这一步需要你确认**。

**特别提醒**：§9 的契约变更是本次改造唯一的「不可逆影响面」——改 `AGENTS.md` 与 `README.md` 的合规声明会改变整个项目的对外定位。建议在阶段 A 开始前先单独提交这次文档变更，与代码改动分开，便于回溯。
