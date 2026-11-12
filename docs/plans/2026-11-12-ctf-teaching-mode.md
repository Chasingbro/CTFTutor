---
type: plan
status: draft
owner: agent
created: 2026-11-12
updated: 2026-11-12
canonical: docs/plans/2026-11-12-ctf-teaching-mode.md
related:
  - AGENTS.md
  - CTF-Tutor-计划书.md
  - .context/PROJECT_STATE.md
---

# CTF 教学模式计划书

> 本计划只定设计与实施顺序，不改代码。所有本地靶场地址、账号、API key 一律不写入本文件；运行期地址见 `.context/PROJECT_STATE.md` 或本机配置。

## 1. 摘要

把当前「学生自己解题 + 教练按 hint ladder 提示」的主线，改为「**解题 agent 完整解题 → 从轨迹提取知识 → 学生阅读、预测、复述 → 知识落库与导出**」。

目标不是再做一个自动写 writeup 的工具，而是建立一条可复用的知识生产线：

1. **解题**：solver 在 `solve` 模式下完成一道 Web 题，checkpoint 全部由确定性探针判定。
2. **提取**：从 `activity` 轨迹中切出 6–12 个关键步骤，抽取 5–9 个元概念、概念间关系与工具用法；每条结论必须引用 `activity.id`。
3. **审阅**：LLM 只生成草稿，人工逐条通过/编辑/驳回后才发布；禁止自动进全局图。
4. **学习**：学生在题目详情页按步骤阅读「观察 → 假设 → 动作 → 结果」，在关键步骤做 2–3 次预测，末尾做 1 次三句复述；可打开概念图、概念页、工具卡。
5. **沉淀**：全局概念图是唯一真相源，每题一个已发布的子图/知识包；可单向导出 Obsidian Markdown 与离线 HTML 图到项目内 `obsidian-note/`。

本期范围：**单人、单机、Web 优先、本地靶场、只出计划**。不做间隔复习、复现、writeup UI、班级多租户、Pwn/Misc 首批。

## 2. 背景与现状

### 2.1 已有能力

| 能力 | 现状 | 对本计划的意义 |
|---|---|---|
| 解题轨迹 | `activity.detail` 保存工具完整入参与输出，完整对话在 `data/transcripts` | 提取管线有原始材料；需要新增全量读取与脱敏 |
| 知识库 | `kb_nodes` 40 个内置节点、`kb_prereq` 17 条前置边 | 复用既有节点词汇，不另起一套 ID |
| 题目关联 | 仅 `task_checkpoints.concept` 文本等于 `kb_nodes.id`，无题目侧关联表 | 需要新增知识包/步骤/题目-节点关联 |
| 图可视化 | 无知识图；只有任务探索图 ReactFlow | 复用 ReactFlow 组件，不引入新前端框架 |
| 教练 | `coach` 不是可执行 agent，只是一次 LLM completion；真正解题的是 worker/planner | 本计划使用 **solver 轨迹**，不把 coach 当解题者 |
| 提示 | hint ladder、预算、L4 确认、CCI 封顶 | 本期隐藏，不在演示动线中暴露 |
| 复习/复盘 | `coach/` SM-2、`server/review_api.go`、`report/ctf.go`；前端复习/选手页已从工作区移除 | 本期不投入，代码与数据保留 |
| 脱敏 | `server/challenge_redact.go` 隐藏 flag 哈希、探针 observed 等 | 复用到知识提取与导出，新增 flag/凭据动态掩码 |

### 2.2 真实缺口

1. 知识节点只有名称和分类，没有「识别信号、操作步骤、工具、常见坑、证据」。
2. 题目与知识节点只有 checkpoint 文本弱关联，无法回答「这道题涉及哪些概念、哪个步骤用到哪个工具」。
3. 没有从解题轨迹提取知识的管线；LLM 自动抽概念目前证据不足，必须人工审阅。
4. 没有学生端的概念图、步骤阅读、工具卡入口。
5. 现有 hint ladder 服务的是「学生自己解题」，与「看 agent 解题」是两条不同动线。

### 2.3 调研结论（用于设计，不作为学习效果承诺）

| 结论 | 证据强度 | 对设计的含义 |
|---|---|---|
| 范例学习 + 渐隐（worked example → faded guidance）对新手有效；对高手会反转 | 强 | 用完整解做主线；关键节点做预测，不要求重做整题 |
| ICAP：被动 < 主动 < 建构 < 互动；纯看视频/纯读解是低留存 | 强 | 每道题插 2–3 次预测 + 1 次三句复述，避免纯阅读 |
| 认知学徒制：建模 → 指导 → 脚手架 → 撤除 | 中 | 先展示专家轨迹，再逐步让学生补下一步；本期只做轻量版 |
| 概念图对学习有中等效果；学生自己建/改图优于读现成图 | 中 | 先提供可读的图；后续可选「补一条边」建议队列 |
| ITS/模型追踪有效，但要求解空间可枚举 | 强/中 | 不硬套逐步模型追踪；用确定性探针做即时判定 |
| 纯苏格拉底式「只问不答」缺少学习增益证据 | 弱 | 不做纯问答导师；先给可验证的完整解 |
| LLM 自动抽元概念证据不足 | 弱 | 人工 gold pack + 审阅闸门 + 质量指标 |
| CTF 平台可借鉴模块化、即时判定、提示分级；引导式易退化为点击通关 | 中/弱 | 用探针判定与步骤证据，不用「点下一步」式伪学习 |

## 3. 目标与非目标

### 3.1 目标

1. 一道本地 Web 题端到端跑通：solver 解题成功 → 知识包草稿 → 人工审阅 → 学生可读 → 导出可打开。
2. 建立可执行的知识整理标准：节点类型、必填字段、边类型、证据规则、粒度上限。
3. 建立「全局概念图 + 每题子图」的双层知识库。
4. 建立「LLM 提议、确定性校验、人工裁决」的提取管线，任何结论都能回到 `activity.id`。
5. 在不破坏现有 API/数据的前提下，新增学生端阅读与导出能力。

### 3.2 非目标（本期明确不做）

- 不做 SM-2、复习队列、掌握度评分、错题本。
- 不做题目环境复现、exp 复现、writeup/复盘 UI。
- 不做班级/多租户/教师策展；单人使用，现有 owner 过滤保留。
- 不做 Pwn/Misc 首批；Web 验证后再扩。
- 不做自动发布、自动合并、自动改全局节点。
- 不做节点历史版本、embedding 去重、学生直接编辑图。
- 不做通用工具百科；工具卡只写「本题真实用法 + 必要通用说明」。
- 不改 `tasks.mode` 默认值（仍为 `pentest`），不删除旧 review/writeup API。

## 4. 用户、角色与术语

### 4.1 用户

- **单人**：当前机器上的学习者，同时是知识库的唯一审阅者。
- 现有 owner/admin/trainee 角色保留，但本期不新增班级或教师工作台。
- 知识库全局共享（对当前用户只有一个视图）；旧的多用户过滤不删除，新接口仍走 `canAccessTask`。

### 4.2 术语

| 术语 | 定义 |
|---|---|
| solver | 真正执行解题的 agent/worker；本计划的轨迹来源 |
| coach | 现有提示生成器；本期隐藏，不当作解题者 |
| activity | 一次工具调用/结果的落库记录；`activity.id` 是证据主键 |
| step | 从轨迹切出的一个关键步骤，含观察、假设、动作、结果 |
| pack | 一道题的一次知识提取产物（草稿/审阅/已发布），带版本 |
| node | 全局概念节点，kind = concept/technique/tool/heuristic |
| edge | 节点间关系：prereq / part_of / alternative / uses |
| evidence | 指向 `activity.id`、step、challenge 的引用；不是自然语言「感觉」 |
| draft / review / published | 知识包与节点的三种可见状态；学生只看到 published |
| gold pack | 人工编写/校对的标准知识包，用于评测 LLM 输出 |
| 全局图 | 所有 published 节点与边组成的知识库 |
| 题目子图 | 某道题 published pack 的节点与边视图 |
| 思考过程 | 可观测的动作、观察、失败与事后归因的「为什么」；不伪造不可验证的内部 CoT |

## 5. 教学模式

### 5.1 主循环

```text
选一道已录入的 Web 题
  → solver 在 solve 模式解题（探针判定 checkpoint）
  → 点「生成知识包」
  → 提取器切步骤、抽概念/边/工具用法（全部带 activity 证据）
  → 进入「待审阅」
  → 人工通过/编辑/驳回
  → 发布：全局图 + 题目子图 + 学生端解题演示
  → 学生阅读步骤、做预测/复述、查概念与工具
  → 导出 Obsidian Markdown + 离线 HTML 图
```

### 5.2 学生看到什么

1. **解题演示**：按步骤阅读 agent 的观察、假设、动作、结果；失败分支折叠可展开。
2. **关键预测**：在 2–3 个决策点问「下一步做什么/为什么」，学生先选/先写，再展开答案；不计分。
3. **三句复述**：末尾用自己的话复述「这题的关键判断链」，展开模型答案；不计分。
4. **概念图**：从步骤里的概念 chip 跳到题目子图，再跳到全局概念页。
5. **工具卡**：查看本题实际用过的命令、参数、输出解读和常见坑。
6. **已读标记**：本地 localStorage 记录「看过」，可清除；不做掌握度。

### 5.3 明确不做的教学动作

- 不要求重做整题、不要求复现环境。
- 不按 hint ladder 逐步给提示；演示模式一次给完整解。
- 不把「看完了」当成「掌握了」；掌握度评估留到未来有真实练习数据时再做。

## 6. 知识组织标准

### 6.1 节点类型

| kind | 用途 | 例子 |
|---|---|---|
| `concept` | 可解释的知识点/漏洞类 | `sqli-basic`、`http-parsing` |
| `technique` | 可操作的手法/绕过/利用链 | `union-based-extraction`、`waf-bypass` |
| `tool` | 工具/命令/脚本 | `sqlmap`、`curl`、`ffuf` |
| `heuristic` | 判断信号/决策规则 | `order-by-column-count`、`error-vs-blind` |

工具不是概念的附属标签；它是有独立卡片的节点，但默认不在主图展开。

### 6.2 节点 ID 与命名

- ID：kebab-case，稳定、可读；优先复用 `db/kb_seed.go` 的 40 个 ID。
- 名称：中文优先，保留英文术语；例：`UNION 联合查询提取`。
- 别名：`aliases` 存常见同义词/缩写，用于去重和搜索。
- 新节点由 LLM 提议 slug，人工确认；同一 ID 不允许重复创建。

### 6.3 必填字段（发布前六项齐全）

| 字段 | 要求 | 存法 |
|---|---|---|
| 一句话定义 | ≤120 字，说清「是什么」 | `kb_nodes.teaching.definition` |
| 识别信号 | 1–3 条，看到什么能想到它 | `teaching.recognition[]` |
| 操作步骤 | 3–8 步，可照着做 | `teaching.procedure[]` |
| 工具/命令 | 0–3 个；`technique` 至少 1 个 | `teaching.tools[]` + `uses` 边 |
| 常见坑 | 1–3 条，含失败/误判 | `teaching.pitfalls[]` |
| 证据 | 至少 1 个 `activity.id` 或 step 引用 | `teaching.examples[]` / `kb_pack_nodes.evidence` |

可选：`examples`（本题例子）、`related`（人工补充）、`confidence`（0–1）、`source`（seed/agent/human）。

### 6.4 边类型

| kind | 语义 | 证据规则 |
|---|---|---|
| `prereq` | 学 A 之前最好先会 B | 教学断言，可人工确认；新写入 `kb_edges` |
| `part_of` | A 是 B 的子手法/子步骤 | 教学断言，可人工确认 |
| `alternative` | A 与 B 是同类不同路径 | 教学断言，可人工确认 |
| `uses` | 概念/手法使用某工具 | 必须能指向本题 step/activity |

约束：

- 不允许自环。
- 同一 `(src, dst, kind)` 只存一条。
- `uses` 边的目标必须是 `kind='tool'`。
- 默认每节点最多 3 条 `prereq` 入边、5 条 `alternative`；超出要人工确认。

### 6.5 粒度标准

- 每题 **5–9 个元概念**（不含工具节点）、**6–12 个关键步骤**。
- 一个节点应能用一段话讲清，并能被一个「下一步做什么」问题检验。
- 如果一个节点需要 3 段以上互不相同的流程，拆。
- 如果两个节点在同一题中总是同时出现且操作步骤相同，合并。
- 失败/回退分支不占 6–12 的主步骤编号，放在步骤卡的折叠区。

### 6.6 状态与来源

| 字段 | 取值 | 说明 |
|---|---|---|
| `status` | draft / review / published / archived | 学生只读 published |
| `source` | seed / agent / human | 种子、LLM 提取、人工创建/修改 |
| `confidence` | 0–1 | LLM 自评，仅用于排序，不作为真值 |

### 6.7 去重与合并

MVP 只做确定性去重：

1. ID 完全相同 → 复用。
2. `aliases` 精确命中 → 复用或人工合并。
3. 名称归一化（去空格/大小写/全半角）后相同 → 提示合并，人工确认。
4. 不做 embedding 相似度；后续有 30+ 题目再评估。

合并操作必须保留旧 ID 作为 alias，避免 checkpoint 的 `concept` 文本断链。

### 6.8 `teaching` JSON 示例

```json
{
  "definition": "通过 UNION SELECT 把查询结果拼接到页面可回显位置，从而逐列读取数据。",
  "recognition": ["页面有回显位", "错误信息暴露 SQL 语法", "ORDER BY 列数可探测"],
  "procedure": [
    "用 ORDER BY 或 UNION SELECT NULL 探测列数",
    "确认回显列与数据类型",
    "把目标表/列替换进回显位",
    "逐步读取 schema、表名、字段、数据"
  ],
  "tools": ["curl", "sqlmap"],
  "pitfalls": ["列数不匹配会报错", "回显位类型不兼容需 CAST", "WAF 可能拦截 UNION 关键字"],
  "examples": [
    {"pack_id": 1, "task_id": 2, "step_no": 3, "activity_ids": [101, 102]}
  ]
}
```

## 7. 数据模型

### 7.1 兼容原则

- **不改表名、不删旧表**；新增列/表一律 `IF NOT EXISTS`，重启即迁移。
- `kb_prereq` 与 `kb_review_state` 保留，旧 `/api/review/*`、`/api/kb/prereq` 不删除。
- 新图查询读取 `kb_edges`，并 union 旧的 `kb_prereq` 种子边；写入前置边时双写，避免两套数据漂移。
- `kb_nodes.material`（旧的 doc/challenge/url 数组）保留；新增 `teaching` JSONB，不破坏 `KBNodeMaterial`。

### 7.2 DDL 草案

```sql
-- 节点扩展：类型、状态、别名、教学字段
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'concept';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'published';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS aliases TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS teaching JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- 通用边；kb_prereq 继续存在，作为旧 API 兼容
CREATE TABLE IF NOT EXISTS kb_edges (
    id         BIGSERIAL PRIMARY KEY,
    src_id     TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    dst_id     TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('prereq','part_of','alternative','uses')),
    source     TEXT NOT NULL DEFAULT 'agent' CHECK (source IN ('seed','agent','human')),
    status     TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','review','published','archived')),
    evidence   JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (src_id, dst_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_kb_edges_src ON kb_edges(src_id, kind);
CREATE INDEX IF NOT EXISTS idx_kb_edges_dst ON kb_edges(dst_id, kind);

-- 知识包：一题一次提取，版本化
CREATE TABLE IF NOT EXISTS kb_packs (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    exploration_id  BIGINT,
    version         INT NOT NULL DEFAULT 1,
    status          TEXT NOT NULL DEFAULT 'extracting'
                     CHECK (status IN ('extracting','draft','review','published','failed','archived')),
    title           TEXT NOT NULL DEFAULT '',
    summary         TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    prompt_version  TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    review_notes    TEXT NOT NULL DEFAULT '',
    reviewed_by     BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at    TIMESTAMPTZ,
    UNIQUE (task_id, version)
);
CREATE INDEX IF NOT EXISTS idx_kb_packs_task ON kb_packs(task_id, status);

-- 题目子图成员：哪道题引入/使用了哪些节点
CREATE TABLE IF NOT EXISTS kb_pack_nodes (
    pack_id   BIGINT NOT NULL REFERENCES kb_packs(id) ON DELETE CASCADE,
    node_id   TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    role      TEXT NOT NULL DEFAULT 'used' CHECK (role IN ('introduced','used')),
    step_nos  INT[] NOT NULL DEFAULT '{}',
    evidence  JSONB NOT NULL DEFAULT '{}'::jsonb,
    position  INT NOT NULL DEFAULT 0,
    PRIMARY KEY (pack_id, node_id)
);

-- 解题步骤：观察/假设/动作/结果 + 证据 + 预测
CREATE TABLE IF NOT EXISTS kb_steps (
    id                 BIGSERIAL PRIMARY KEY,
    pack_id            BIGINT NOT NULL REFERENCES kb_packs(id) ON DELETE CASCADE,
    step_no            INT NOT NULL,
    title              TEXT NOT NULL DEFAULT '',
    observation        TEXT NOT NULL DEFAULT '',
    hypothesis         TEXT NOT NULL DEFAULT '',
    action             TEXT NOT NULL DEFAULT '',
    result             TEXT NOT NULL DEFAULT '',
    tool_node_id       TEXT REFERENCES kb_nodes(id) ON DELETE SET NULL,
    concept_ids        TEXT[] NOT NULL DEFAULT '{}',
    activity_ids       BIGINT[] NOT NULL DEFAULT '{}',
    is_key_step        BOOLEAN NOT NULL DEFAULT false,
    prediction_prompt  TEXT NOT NULL DEFAULT '',
    prediction_answer  TEXT NOT NULL DEFAULT '',
    UNIQUE (pack_id, step_no)
);
```

不建 `kb_tool_examples`：工具页由 `kb_steps.tool_node_id` + `teaching.examples` 聚合，避免多一张无人维护的表。

### 7.3 迁移与兼容

1. 启动时 `schema.sql` 幂等加列/建表。
2. 启动后把 `kb_prereq` 的种子边 upsert 到 `kb_edges(kind='prereq', source='seed', status='published')`。
3. `SetKBPrereq` 双写 `kb_prereq` 与 `kb_edges`；`ListKBPrereqs` 继续读旧表，保证旧测试绿。
4. 新图查询：`kb_edges` union `kb_prereq`（去重后）。
5. 不迁移 `kb_review_state`；本期不读不写，保留原地。

### 7.4 版本与内容变更

- `kb_packs.version` 保存每次提取的版本；重新生成 = 新版本，旧版本可归档。
- 发布后的节点内容修改会影响所有引用它的题；审阅页必须提示这一点。
- MVP 不做节点历史版本；需要时再加 `kb_node_versions`，不在本期。

## 8. 提取管线

### 8.1 触发条件

只有满足以下全部条件才允许生成：

1. 任务属于 Web 题，`mode='solve'`（或明确允许的 CTF 模式）。
2. 任务状态完成，checkpoint 全部通过；flag 类 checkpoint 必须走 `probe`，不得由 LLM 自证。
3. 任务有 `exploration_id`，且 `activity` 行数 > 0。
4. 同一任务没有处于 `extracting` 的 pack；重试创建新版本。

生成入口：题目详情页「生成知识包」按钮（owner/admin 可见）。接口返回 `pack_id`，前台轮询状态。

### 8.2 轨迹读取

- 新增 `db.TaskActivityFull(expID, limit)`：返回未截断的 `id/kind/tool/summary/detail/metadata/is_error`；硬上限 200k 字符，超出按工具调用边界分块。
- 保留现有 `TaskActivity` 的 4000 字符截断，供 hint/报告使用；不要改旧行为。
- 提取器按 `activity.id` 分块，保证每块能回溯。
- 不把完整 LLM 对话（`data/transcripts`）作为默认输入；activity 已含工具入参/输出。需要时再单独加开关。

### 8.3 脱敏

输入 LLM 前：

- 用 challenge card 的 flag 值/正则/哈希生成动态掩码，替换为 `[REDACTED_FLAG]`。
- 掩码默认口令、Cookie、Authorization、API key 形态的字符串。
- 把本地靶场真实地址替换为 `[TARGET]`（导出与公开文档不写真实地址）。
- 保留命令结构、payload 形态和输出语义；只去掉秘密值。

输出后：

- 扫描 flag 形态、`flag{...}`、已知凭据、`api_key`/`token`/`cookie` 字段；命中即拒绝发布。
- 导出前再跑一次同样的扫描；测试覆盖。

### 8.4 两遍提取

**Pass A：轨迹切步骤**

输出 6–12 个关键步骤 + 折叠的失败分支。每步：

```json
{
  "step_no": 3,
  "title": "探测列数",
  "observation": "输入 1' order by 3-- 返回正常，4 报错",
  "hypothesis": "查询列数为 3",
  "action": "用 UNION SELECT 1,2,3 确认回显位",
  "result": "页面回显 2、3 两个位置",
  "tool": "curl",
  "concept_ids": ["sqli-basic", "union-based-extraction"],
  "activity_ids": [101, 102],
  "is_key_step": true,
  "prediction_prompt": "下一步应该先确认什么？",
  "prediction_answer": "先确认回显位与列类型，再决定读哪张表"
}
```

**Pass B：抽概念与边**

输入 Pass A 的步骤 + 现有节点词汇表（ID/名称/别名/分类），要求：

- 优先复用现有 ID；新节点给 slug/名称/kind/别名/理由。
- 每个概念至少挂 1 个 step；每个 step 至少 1 个 concept。
- 每条 `uses` 边必须挂 step/activity。
- 产出 2–3 个预测点（优先关键决策步骤）和 1 个三句复述模型答案。
- 产出 pack 摘要（≤200 字）。

### 8.5 确定性校验（Go，不经 LLM）

校验失败 → pack `failed`，错误写 `kb_packs.error`，不进入审阅。

| 校验 | 规则 |
|---|---|
| schema | 必填字段齐全；kind/edge kind 枚举合法 |
| 证据存在 | 每个 step/节点/uses 边至少 1 个 `activity.id` 存在于本任务轨迹 |
| 证据覆盖 | 每个 step 至少 1 个 concept；每个 concept 至少 1 个 step |
| 粒度 | 概念 5–9、关键步骤 6–12；超出给 warning，严重超出拒绝 |
| 去重 | 新节点 ID/别名不得与现有节点冲突；冲突则要求复用或改名 |
| 关系 | 无自环；`uses` 目标必须 tool；同三元组不重复 |
| 脱敏 | 全量输出扫描 flag/凭据/真实地址形态 |
| 工具 | technique 节点至少 1 个工具；tool 节点必须有至少 1 条本题用法 |

### 8.6 人工审阅

审阅页：`/ctf/knowledge/review?pack=<id>`（owner/admin）。

- 左：pack 摘要、节点/边/步骤列表；右：选中项的详情与证据。
- 每条证据可点开脱敏后的 activity 片段。
- 操作：通过 / 编辑 / 驳回 / 合并重复节点 / 发布。
- 新节点只在 draft 状态可编辑；已存在的全局节点在审阅页只读（避免一题改动影响所有题）。
- 发布：pack → published；新节点/新边 → published；旧 draft 归档。
- 驳回：pack → archived，保留原因；不删除证据。

### 8.7 Gold set 与质量指标

1. 第一道 Web 题先人工写一份 gold pack（节点、边、步骤、预测）。
2. LLM 输出与 gold 对账：
   - 节点 precision ≥ 0.9（发布节点中错误概念占比 ≤10%）
   - 节点 recall ≥ 0.8（gold 概念覆盖率 ≥80%）
   - 边 precision ≥ 0.8
   - 证据覆盖率 100%（每个 step/node/uses 都有 activity）
   - 脱敏扫描 0 命中
3. 连续 3 道 Web 题达标后，再放宽人工逐条审阅为「只审新增/高风险项」。
4. 未达标先改 prompt/校验，不扩题型。

### 8.8 LLM 与异步任务

- 复用现有默认 `llm_profiles` 与 `server/task_llm.go` 的 profile 选择/重试/用量记录；不新增 key。
- 每次提取记录 `model`、`prompt_version`、耗时、token 用量；不保存完整模型对话。
- 提取用后台 goroutine；`kb_packs.status='extracting'`；失败写 `failed`。
- 服务重启时把遗留 `extracting` 标记为 `failed`（error="server restarted"），允许重试。
- 单次提取超时 5 分钟；超时/限流按现有 LLM 重试策略，最终失败不阻塞解题主流程。

## 9. 学生端信息架构

### 9.1 路由

| 路由 | 用途 | 说明 |
|---|---|---|
| `/ctf/challenges` | 题库 | 现有页面保留 |
| `/ctf/challenges/detail?id=` | 题目详情 | 增加 4 个 tab |
| `/ctf/knowledge` | 全局知识库 | 搜索/筛选/最近发布 |
| `/ctf/knowledge/detail?id=` | 节点详情 | concept/technique/tool/heuristic 共用 |
| `/ctf/knowledge/review?pack=` | 知识包审阅 | owner/admin |

Next.js 静态导出不支持动态路由，继续用 `?id=` 模式。侧栏：题库 / 知识库；不恢复复习/选手页。

### 9.2 题目详情 tab

1. **概览**：目标、靶场、checkpoint 进度、附件、派发/启动（保留现有卡片）。
2. **解题演示**：主视图，见 9.3。
3. **知识图**：题目子图，见 9.4。
4. **工具与附件**：本题用到的工具卡 + 附件。

### 9.3 解题演示

- 纵向步骤卡；每卡四块：观察、假设、动作、结果。
- 顶部进度：第 N / M 步；已读标记；「只看关键步」开关。
- 概念 chips：点击打开节点抽屉/详情页。
- 工具 chip：点击打开工具卡。
- 证据：显示 `activity #id`；点开脱敏后的命令与输出摘要。
- 原始输出默认折叠；展开前提示「可能含靶场数据，已脱敏」。
- 失败分支：折叠在对应步骤下，标注「失败/回退」，不计入主步骤数。
- 预测：关键步骤显示「先想一想」；选择题 + 可选「为什么」；展开答案后不计分。
- 复述：末尾三句输入框；提交后显示模型答案；不计分、不存储。
- 已读：localStorage `ctfkb:read:<pack_id>`；提供清除按钮；不做掌握度。

### 9.4 知识图

- 应用内：ReactFlow（复用 `web/src/components/exploration-graph.tsx` 的交互基础）。
- 题目子图：只显示该 pack 的 published 节点与边；默认 1 跳；按 kind 过滤；节点点击打开抽屉。
- 全局图：`/ctf/knowledge`，默认按 category 过滤；无选中时只显示「最近发布 + 高频节点」，避免毛球。
- 边样式：prereq 实线、part_of 虚线、alternative 点线、uses 灰色细线；工具节点默认折叠。
- 大图性能：>150 节点时关闭动画、按需加载邻居；移动端只读列表，不渲染全图。

### 9.5 节点详情与工具卡

节点详情（所有 kind 共用）：

1. 一句话定义
2. 识别信号
3. 操作步骤
4. 工具/命令（tool 节点显示完整卡）
5. 常见坑
6. 本题例子（步骤 + activity 证据）
7. 相关概念（边）
8. 来源/状态/更新时间

工具卡额外：

- 用途、常用参数、命令模板、输出解读、常见报错。
- 「本题真实用法」按 pack/step 分组，带 `activity.id`。
- 通用用法只放必要链接，不复制大段官方文档。

## 10. 导出

### 10.1 目录与配置

- 默认目录：`./obsidian-note`（项目根下，本机留存）。
- 配置优先级：`ARTEX_KB_EXPORT_DIR` 环境变量 > `config.json` 的 `knowledge_export_dir` > 默认。
- `obsidian-note/` 加入 `.gitignore`：含解题过程与可能的靶场信息，属于本机资料，不入公共库。
- Docker 部署时该目录未挂载则导出失败；提供 `GET /api/kb/export/zip?pack_id=` 下载 zip，或给容器加 volume。

### 10.2 目录结构

```text
obsidian-note/
├── index.md                         # 知识库索引
├── challenges/
│   ├── <task-slug>-<task-id>.md     # 题目索引：步骤摘要 + 概念/工具链接
│   └── <task-slug>-<task-id>.html   # 单文件离线关系图
├── concepts/
│   └── <node-id>.md                 # concept/technique/heuristic
└── tools/
    └── <tool-id>.md                 # tool
```

### 10.3 Markdown 规范

frontmatter 示例：

```yaml
---
id: union-based-extraction
kind: technique
title: UNION 联合查询提取
category: web
status: published
aliases: [union注入, union-based]
prerequisites: [sqli-basic]
related: [sqli-blind]
tools: [curl, sqlmap]
challenges: ["2"]
evidence: ["task:2/step:3/activity:101"]
updated: 2026-11-12
---
```

正文固定小节：定义 / 识别信号 / 操作步骤 / 工具与命令 / 常见坑 / 本题例子 / 相关概念。

- 使用 `[[node-id]]` wikilink；题目索引链接到概念/工具页。
- 题目索引只写步骤摘要、概念、工具、activity 编号；**不复制原始输出、不写 flag、不写凭据、不写真实靶场地址**。
- 所有导出内容在写入前跑一次 secret scan；命中即中止并报错。

### 10.4 离线 HTML 图

- 单文件，数据内嵌；不依赖 CDN/网络。
- 渲染器：Cytoscape.js 离线内嵌（若体积不可接受，改自绘 SVG/Canvas；不在本期引入 React 运行时）。
- 内容：题目子图 + 图例 + kind 过滤 + 节点点击显示定义/步骤摘要；不包含原始输出/flag。
- 导出测试：无网络打开、节点可点、无 console error、文件大小 < 2MB。

## 11. API 设计

| 方法 | 路径 | 用途 | 权限 |
|---|---|---|---|
| POST | `/api/kb/packs/generate` | 为任务生成知识包草稿 | owner/admin；任务可访问 |
| GET | `/api/kb/packs?task_id=` | 列出任务的 pack 版本 | owner/admin |
| GET | `/api/kb/packs/{id}` | pack + steps + nodes + edges + 状态 | owner/admin |
| POST | `/api/kb/packs/{id}/review` | 通过/驳回/发布（带 notes） | owner/admin |
| PATCH | `/api/kb/packs/{id}` | 编辑 pack 摘要/步骤/草稿节点 | owner/admin |
| GET | `/api/kb/graph?pack_id=` | 题目子图 | 登录用户 |
| GET | `/api/kb/graph?scope=global&category=` | 全局图 | 登录用户 |
| GET | `/api/kb/nodes/{id}` | 节点详情 + 例子 | 登录用户 |
| GET | `/api/kb/search?q=` | 名称/别名/定义搜索 | 登录用户 |
| POST | `/api/kb/packs/{id}/export` | 写 `obsidian-note/` | owner/admin |
| GET | `/api/kb/export/zip?pack_id=` | 下载 zip | owner/admin |

约定：

- 继续使用现有 JSON 错误格式；越权一律 404。
- 生成前检查 checkpoint；未通过返回 409 + 未通过列表。
- 发布前再跑确定性校验；失败返回 422 + 具体项。
- 生成是异步：202 + `pack_id`；前台轮询 `GET /api/kb/packs/{id}`。
- 旧 `/api/kb/nodes`、`/api/kb/prereq` 保留；新增接口不破坏旧响应。

## 12. 与现有系统的集成

| 系统 | 集成方式 | 注意 |
|---|---|---|
| solver 轨迹 | `tasks.exploration_id` → `activity` | 只用 activity，不读隐藏 CoT |
| 确定性探针 | 复用 `probe/`；生成前检查 checkpoint | 不得让 LLM 判定 flag |
| hint ladder | 本期隐藏；代码保留 | 不把 hint 文本混入知识包 |
| coach | 不参与解题 | 术语上不要把它当 solver |
| review/SM-2 | 隐藏；API 保留 | 不写入新复习状态 |
| writeup/report | 隐藏；本期不作为提取源 | 未来可作为补充来源 |
| 脱敏 | 复用 `server/challenge_redact.go`，新增 `redactForKnowledge` | 输入/输出/导出三处都扫 |
| LLM | 现有默认 profile + `task_llm` | 不新增 key；记录用量 |
| skills | `skills/ctf-web/SKILL.md` 作为词汇/流程参考 | 不整段复制 |
| 前端 | ReactFlow + 静态导出 + `?id=` | 不引入动态路由 |
| 文档 | 本计划 + `docs/index.md` + `AGENTS.md` + 热状态 | 单一 owner |

## 13. 分阶段实施

| 阶段 | 内容 | 交付 | 验证 |
|---|---|---|---|
| P0 标准与 schema | DDL、Go 类型、`teaching` JSON 校验、旧表兼容、种子边同步 | 可启动、旧测试绿 | `go test ./db/ ./server/` |
| P1 提取管线 | 全量 activity、脱敏、两遍 prompt、异步任务、确定性校验、审阅 API | 一道题生成 pack 草稿 | 单测 + 手动跑一道题 |
| P2 学生端 | 详情 tab、解题演示、ReactFlow 子图、知识库列表/详情、工具卡、已读 | 学生可读 | `npm run check` + 浏览器验收 |
| P3 导出 | Obsidian Markdown、离线 HTML、配置路径、secret scan | `obsidian-note/` 可打开 | 快照测试 + 手动打开 |
| P4 黄金题与评测 | DVWA CTF 包装、3 道 Web 题、gold pack、质量指标 | 端到端验收 | 指标达标 |
| P5 可选 | 修改建议队列、embedding 去重、节点版本、Pwn/Misc | 按需 | 另开计划 |

**验证命令**

```bash
go test ./db/ ./server/ ./probe/
cd web && npm run check
cd web && NEXT_EXPORT=1 npm run build:static
```

数据库测试需要 `ARTEX_PG_DSN`；不可达时自动 skip。含库的包不要并行跑（会互相污染测试库）。

## 14. 验收标准

### 14.1 端到端

1. 本地 DVWA 包装成 CTF 题（planted flag + `flag_match`/`output_matches` checkpoint），solver 在 `solve` 模式全部通过。
2. 生成 pack：5–9 概念、6–12 关键步骤；失败分支折叠；所有 step/node/uses 有 activity 证据。
3. 人工审阅通过并发布；学生端 4 个 tab 可访问。
4. 导出 `obsidian-note/`：Markdown 可打开、wikilink 可跳、HTML 离线可开。
5. 全流程无 flag、flag hash、凭据、真实靶场地址进入 pack/导出/日志。

### 14.2 质量

- 节点 precision ≥ 0.9、recall ≥ 0.8（对 gold pack）。
- 边 precision ≥ 0.8。
- 证据覆盖率 100%。
- 3 道 Web 题达到上述指标；未达标不扩题型。

### 14.3 回归

- 旧 `go test` 基线不新增失败；旧 review/writeup API 仍可用。
- 旧题库页、题目详情、派发/导入流程不受影响。
- 不修改 `tasks.mode` 默认值。

### 14.4 P4 实测记录（2026-11-12）

| 题 | 任务 | pack | 节点 P/R | 边 P | 证据 | 步骤/概念/预测 | 状态 |
|---|---|---|---|---|---|---|---|
| DVWA SQLi | #2382 | 5 v2 | 1.0 / 1.0 | 0.889 (8/9) | 19/19 | 10/6/3 | published |
| DVWA 命令注入 | #2383 | 6 v1 | 1.0 / 1.0 | 0.857 (6/7) | 18/18 | 9/5/3 | published |
| DVWA 文件包含 | #2384 | 7 v1 | 1.0 / 1.0 | 0.875 (7/8) | 18/18 | 9/6/3 | published |

- 三题共 9 个 checkpoint 的最新 `probe_results` 全部 `pass=true`，任务均为 `done`。
- 指标复算：`server/testdata/gold/*.json` + `scripts/kb_metrics.mjs`；pack JSON 来自 `GET /api/kb/packs/{id}`。
- 已知误报：pack 6 `ctf-artifact-persistence→command-injection prereq`；pack 7 `dvwa-low-security-bypass→local-file-inclusion prereq`。两者均在边 precision 阈值内。
- 导出验收：69 个 Markdown + 1 个离线 HTML；wikilink 0 断链；flag/哈希/Bearer/真实靶场地址 0 命中；HTML 内联 CSS/SVG/JS，节点点击展开、kind 过滤可用，无 console error。
- 脱敏复审仅有 3 条非秘密命中：`admin/admin` 为 DVWA users 表首名/姓氏回显，`app@localhost` 为数据库当前用户，`http://www.w3.org/2000/svg` 为 SVG 命名空间。

## 15. 平衡参数（game-balance）

| 参数 | 默认值 | 影响 | 调整信号 |
|---|---|---|---|
| 每题元概念数 | 5–9 | 太少没结构，太多认知过载 | 审阅驳回率高 → 减少/合并 |
| 每题关键步骤 | 6–12 | 太碎像日志，太粗丢判断 | 学生跳过阅读 → 合并 |
| 预测点 | 2–3/题 | 太多打断阅读，太少回到被动 | 跳过率高 → 减到 2 |
| 复述 | 1 次/题 | 建构活动，不评分 | 不填 → 保留但不强制 |
| 图默认深度 | 1 跳 | 防止毛球 | 点击率低 → 提供「展开邻居」 |
| 每节点前置入边 | ≤3 | 控制图密度 | 图过密 → 降为 2 |
| 子图节点上限 | 20（含工具） | 控制渲染与阅读 | 超出 → 工具折叠 |
| 原始输出 | 默认折叠 | 安全 + 降噪 | 需要时展开 |

平衡原则：**每个选择都要有存在的理由**；不追求形式对称，优先保证「读完能说出下一步为什么」。

## 16. 风险与缓解

| 风险 | 缓解 |
|---|---|
| LLM 编造概念/步骤 | 证据必填 + 确定性校验 + 人工审阅 + gold set |
| 轨迹太长/截断 | `TaskActivityFull` + 分块 + 5 分钟超时 + 失败可重试 |
| 知识图毛球 | 5–9 概念上限 + 1 跳默认 + 工具折叠 + kind 过滤 |
| 节点重复/同义词 | 现有 ID 优先 + alias + 人工合并；后续再加 embedding |
| flag/凭据泄漏 | 输入/输出/导出三处脱敏 + secret scan + 测试 |
| 异步任务丢失 | 状态落库；重启标记 failed；可重试 |
| Docker 导出路径 | volume 或 zip 下载 |
| 修改全局节点影响多题 | 审阅页只允许编辑新节点；全局节点只读；警告提示 |
| 旧 flow 被破坏 | 新增路由/表；旧 API/表不删；回滚只隐藏新导航 |
| 文档漂移 | 本计划单一 owner；`docs/index.md`/`AGENTS.md`/热状态登记 |
| AGENTS/PROJECT_STATE 超预算 | 本轮只加最小行；后续单独做文档瘦身，不混入本任务 |
| 工作区已有未提交改动 | 本任务只新增文档；不覆盖/不提交用户改动 |

## 17. 关键决策记录

| ID | 决策 | 理由 | 状态 |
|---|---|---|---|
| D1 | 教学模式替换主流程；旧 coach 模式隐藏不删 | 用户只保留最小学习闭环；回滚成本低 | accepted |
| D2 | 全局概念图 + 每题子图双层 | 跨题复用 + 单题可读 | accepted |
| D3 | PG 为 SSOT；导出 Obsidian/HTML | 应用内查询稳定；导出只是快照 | accepted |
| D4 | 隐藏复习/复现/writeup；保留代码数据 | 用户不需要；避免破坏旧能力 | accepted |
| D5 | 单人单机 | 降低权限/多租户复杂度 | accepted |
| D6 | Web 优先 + 本地靶场 | 轨迹最易结构化；先验证管线 | accepted |
| D7 | doc-keeper 最小集，计划放 `docs/plans/` | 统一任务与计划；不建空目录 | accepted |
| D8 | 5–9 概念、6–12 步、四类节点、四类边 | 认知负荷与图可读性 | accepted |
| D9 | 确定性成功后才提取；人工审阅；3 道 gold set | LLM 提取证据不足 | accepted |
| D10 | 解题演示含预测/复述；原始输出折叠脱敏 | ICAP 防被动；安全 | accepted |
| D11 | ReactFlow + 离线 HTML；概念一文件 | 复用现有组件；Obsidian 友好 | accepted |
| D12 | 工具卡按工具聚合，`uses` 边 | 查阅体验优先 | accepted |
| D13 | 不做 SM-2/掌握度；只保留已读标记 | 用户明确不要复习 | accepted |
| D14 | 不自动发布；不自动改全局节点 | 质量与可回滚 | accepted |

被否决的替代：纯观察无预测、纯苏格拉底导师、完整 ITS 模型追踪、自动发布、文件式 SSOT、多租户、Pwn 首批、embedding 去重、独立 CONTEXT.md/ADR 目录。

## 18. 术语表

| 术语 | 含义 |
|---|---|
| 元概念 | 本题要带走的一个可解释、可检验的知识单元 |
| 知识包 | 一道题的一次提取产物，含步骤、概念、边、工具用法 |
| 子图 | 某知识包在全局图中的节点/边视图 |
| gold pack | 人工标准答案，用于评测提取质量 |
| 证据覆盖率 | 有 activity 引用的 step/node/uses 占比 |
| 已读标记 | 本地 localStorage 的阅读状态；不是掌握度 |

## 19. 调研依据

> 以下为设计调研阶段收集的来源；部分为预印本/厂商材料，证据强度已标注。对外引用前需复核原文。

| 主题 | 来源 | 强度 |
|---|---|---|
| ICAP 学习投入层级 | Chi & Wylie, 2014（框架论文） | 强 |
| 范例学习 + 渐隐 | Sweller & Cooper, 1985；Chen 等 2023 元分析 | 强 |
| 认知学徒制 | Collins & Brown, 1989 | 中 |
| 概念图元分析 | [Nesbit & Adesope 2006](https://www.sfu.ca/~jcnesbit/research/NesbitAdesope2006.pdf) | 中 |
| ITS/模型追踪 | VanLehn 2011；Kulik & Fletcher 2016（综述） | 强/中 |
| Khanmigo 真实试验 | [NBER w35620](https://www.nber.org/system/files/working_papers/w35620/w35620.pdf) | 中 |
| LearnLM 教学微调 | [arXiv 2412.16429](https://arxiv.org/abs/2412.16429) | 弱（偏好评测） |
| SocraticLM | [NeurIPS 2024](https://proceedings.neurips.cc/paper_files/paper/2024/hash/9bae399d1f34b8650351c1bd3692aeae-Abstract-Conference.html) | 弱（benchmark） |
| pwn.college | [ACM 2026](https://dl.acm.org/doi/pdf/10.1145/3770762.3772636) | 中 |
| picoCTF 提示分级 | [picoCTF](https://picoctf.org/) | 中/弱（平台经验） |
| DeepTutor（预印本） | [HKUDS/DeepTutor](https://github.com/HKUDS/DeepTutor) | 弱/中 |

调研结论只用于选择教学结构；不把厂商指标当作学习效果承诺。

## 20. 实现默认与开放问题

| 项 | 默认 | 说明 |
|---|---|---|
| DVWA CTF 包装 | 在 DVWA 中植入 flag；用 `flag_match` + `output_matches` checkpoint | 具体植入位置在 P4 定；不写入公开文档 |
| 已读标记 | localStorage | 不落库；跨浏览器不同步 |
| 失败分支 | 折叠，不计入 6–12 主步骤 | 保留完整过程 |
| HTML 渲染器 | Cytoscape.js 离线内嵌 | 体积不可接受则自绘 SVG |
| 审阅编辑范围 | 只编辑新 draft 节点；全局节点只读 | 避免影响其他题 |
| 原始 LLM 对话 | 不保存；只存 model/prompt_version/用量 | 隐私与体积 |
| 导出目录 | `./obsidian-note` | 可配置；gitignore |
| 学生建议队列 | P5 可选 | 本期不做 |

## 21. 任务清单

| ID | 任务 | 状态 | 验收 |
|---|---|---|---|
| P0-1 | 新增 DDL/Go 类型/`teaching` 校验 | done | `go test ./db/ ./server/` 绿；旧库迁移成功 |
| P0-2 | `kb_prereq` → `kb_edges` 双写/union | done | 旧测试绿 + `/api/kb/graph` 实测 49 节点/19 边 |
| P1-1 | `TaskActivityFull` + 脱敏 | done | 单测覆盖截断/掩码/证据存在 |
| P1-2 | 两遍提取器 + 异步 job | done | 任务 #2076 生成 pack #2（5 节点草稿→发布） |
| P1-3 | 确定性校验 + 审阅 API | done | 发布闸门拒绝缺证据/残留秘密项 |
| P2-1 | 详情页 4 tab + 步骤卡 | done | `tsc --noEmit` / `biome check` 通过 |
| P2-2 | ReactFlow 子图 + 知识库页 | done | headless Edge 实测：子图 2 节点/1 边，知识库图 49 节点 |
| P2-3 | 概念/工具详情 + 已读 | done | 详情页渲染、`kb-steps` 本地已读、空数组归一 |
| P3-1 | Obsidian 导出 | done | 69 Markdown 落盘 `obsidian-note/`，wikilink 0 断链 |
| P3-2 | 离线 HTML 图 | done | 内联 CSS/SVG/JS，无外链；节点点击展开 + kind 过滤（P4-3 补强） |
| P3-3 | secret scan | done | 发布闸门与导出前各扫一次；导出 0 硬秘密 |
| P4-1 | DVWA CTF 包装 | done | 3 题 #2382–2384；9/9 checkpoint 探针通过，solver 均 `done` |
| P4-2 | 3 道 Web 题 + gold pack | done | pack 5–7 已发布；节点 P/R 1.0，边 P 0.857–0.889，证据 100%（§14.4） |
| P4-3 | 端到端验收 | done | 70 文件导出、0 断链、0 硬秘密；离线图可点/可过滤、无 console error（§14.4） |

状态取值：`pending` / `in_progress` / `done` / `accepted` / `deferred` / `dropped`。`accepted` 只能由用户验收触发。

## 22. 变更记录

- 2026-11-12：初版。基于 grilling 第一/二轮决策、仓库现状核查、外部教学模式调研；按 doc-keeper 最小集落地。
- 2026-11-12：P0–P3 实现完成并实测：schema/类型/校验、轨迹提取与审阅 API、
  学生端 4 tab 与知识库图、Obsidian 导出（55 文件、secret scan 0 命中）与离线 HTML 图。
  P4-3 的 §14.1 第 2–5 项通过；P4-1（DVWA 包装）与 P4-2（gold pack 指标）仍未做，
  是剩余唯一缺口。
- 2026-11-12：P4 全部完成。3 道 DVWA Web 题（#2382–2384）checkpoint 9/9 通过；
  3 个 pack（5–7）发布，节点 P/R 1.0、边 P 0.857–0.889、证据 100%；
  导出 69 Markdown + 1 HTML，0 断链/0 硬秘密，离线图支持点击展开与 kind 过滤；
  `scripts/kb_metrics.mjs` 固化 §14.2 对账。
