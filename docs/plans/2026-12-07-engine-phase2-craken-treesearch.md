# 统一解题工作引擎二期设计：CRAKEN 自反思检索 + Tree-Search 快照回溯

> 状态：实施中  
> 上游设计：[统一解题工作引擎重构设计（1+2+3）](2026-12-07-unified-solver-engine-design.md)  
> 目标：在不引入重型外部向量库的前提下，落地一期预留的两大进阶扩展点——**CRAKEN 自反思技能检索（`HintProvider`）**与 **Tree-Search 状态快照回溯（`StateSnapshotter`）**，并与现有赛马编排（`Orchestrator`）、显式预算器（`BudgetGovernor`）及前端赛马面板无缝融合。

---

## 1. 两大核心能力

### 1.1 CRAKEN 自反思技能检索（`engine/craken.go`）

实现 `engine.HintProvider`：

- **知识源**：实时扫描本地 `skills/` 目录下的 CTF 攻防手册（`ctf-web`, `ctf-pwn`, `ctf-rev`, `ctf-crypto`, `ctf-misc`, `ctf-forensics`, `ctf-intel-graph` 等 `SKILL.md`），按二级/三级标题切分为独立技巧片段（`SkillChunk`）。
- **确定性混合检索（零外部依赖）**：
  1. **策略加权**：根据当前分支 `Strategy` 对同赛道 Skill 片段给予加权；
  2. **关键词与术语匹配**：对 `stallSummary`（卡点症状、报错特征、上下文）提取中英文词元与安全术语（如 SSTI、SSRF、ROP、RSA、binwalk、JWT、反序列化等）打分，返回 Top-K（默认 2 条），并按字符上限截断防上下文膨胀。
- **防重复与配额护栏**：
  - 按 `taskID + branchID` 记录已注入片段 ID，避免反复注入同一条提示；
  - 单分支默认最多触发 `MaxReflections = 3` 次反思注入。
- **统一事件**：命中提示时向 `EventSink` 发送 `reflection_hint` 事件，记录命中来源、得分与摘要。

### 1.2 Tree-Search 状态快照与回溯（`engine/treesearch.go`）

实现 `engine.StateSnapshotter` 并扩展轻量状态搜索树 `SearchTree`：

- **快照节点（`SnapshotNode`）**：
  - 记录 `ID`、`ParentID`、`BranchID`、`Round`、`Summary`、`Score`、`Status`（`active` / `dead_end` / `backtracked` / `solved`）、`TriedPaths`、`Payload`（深拷贝的对话/上下文状态）与 `CreatedAt`。
- **回溯决策**：
  - 每轮产生有效进展时自动打快照并更新父子链路；
  - 当分支走入死胡同（连续无进展、输出重复或模型明确表示当前思路不通）时：
    1. 将当前节点标记为 `dead_end`，并将失败路径写入父节点 `TriedPaths`；
    2. 选取尚未耗尽且得分最高的历史检查点作为回溯目标（受 `MaxBacktracks = 2` 防死循环上限约束）；
    3. 恢复该节点的 `Payload` 上下文，并注入「已排除路径 + CRAKEN 检索到的新技巧」继续分叉探索。
- **统一事件与视图**：
  - 发送 `snapshot` 与 `backtrack` 事件；
  - 通过 `SearchTree.SnapshotViews()` 输出扁平节点列表，供前端赛马面板实时渲染搜索树状态。

---

## 2. 边界与合规约束

- 所有候选 flag 仍必须经 `FlagVerifier`（生产环境绑定 `probe.FlagMatch`）确定性裁决；
- `ScopeGuard`（`probe.AllowedTarget`）与预算早停（`BudgetGovernor`）优先级高于回溯——预算耗尽或赛马他路胜出时立刻收敛，不触发额外回溯。

---

## 3. 验收标准

1. `go test -count=1 ./engine/` 覆盖 CRAKEN 检索相关性/去重/上限、Tree-Search 快照/死胡同标记/回溯选择/防死循环以及与 `Orchestrator.Run` 协同；
2. `server/engine_race_api.go` 接入 `enable_reflection` 与 `enable_tree_search`（默认开启），并在状态快照中返回 `tree_nodes` 及分支的反思/快照/回溯计数；
3. 前端 `EngineRacePanel` 支持开关控制、分支徽标展示以及搜索树与反思轨迹可视化，`tsc --noEmit` 与 `node scripts/check-docs.mjs` 全部通过。
