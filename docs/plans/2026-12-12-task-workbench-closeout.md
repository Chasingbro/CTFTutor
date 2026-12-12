# 任务工作台剩余事项收口计划

> 执行者：先按下面的顺序核对现有实现与归属。需要修改行为时先补回归用例；仅验收或同步文档时不重做功能。

**目标**：收口原计划 2，补原计划 1 的浏览器证据，同步已交付的计划状态；Arena 仅作为独立后续交接。

**架构**：Work 分组、排序与折叠保持在前端展示层。系统审计沿用已提交的只读投影；两个验收共用隔离前端和合成 API，不启动任务运行时。

**技术栈**：Next.js、React、TypeScript、Node 内置测试、浏览器合成夹具。

**依据**：[系统审计](2026-12-11-system-audit-evidence.md) · [Work 会话整理](2026-12-11-work-session-organization.md) · [文档导航](../index.md)。核对基线：主树 `a4b53b6`，Arena 独立分支 `1e8bcad`（开工时以实际 Git 状态为准）。

## 全局约束

- 先查 `git status --short --branch`、`git log -8 --oneline`、`git worktree list` 及相关路径 diff。不能从未提交文件推断归属；有重叠写入时先确认归属，保留对方所有改动。无需为纯验收重写已经正确的实现。
- 不改变任务、意图或会话身份，不碰调度、目标、运行器或出站路径。使用合成数据；不启动、不恢复真实任务，不启动或重启现有开发服务，不访问真实任务数据、凭据或模型。
- 本计划不是提交、推送、合并、部署或线上操作授权。验收后列出建议的独立提交范围；是否提交由本次新会话中的明确授权决定。浏览器若失败，记录原始阻断与未覆盖项，不把类型检查或 mock 请求成功写成浏览器通过。

## A. 优先收口计划 2：Work 会话

**改动范围（仅确认确有缺陷后）**：`web/src/lib/work-session-list.ts`、`web/src/lib/work-session-list.test.mjs`、`web/src/app/(main)/function/tasks/detail/_tabs/sessions-tab.tsx` 中的 Work 展示片段。只读核对 `server/dto.go` 的 `TaskNode.ts` 时间源；不要为排序新增数据库字段。

- [x] 审现有 diff，确认只使用可信结构化 `challenge_key` 与来源归属分组；普通 Work 和同题赛马分支可以同组，`race_group_id` 仅标批次；同名异题、未知归属、跨来源冲突不能误合并。
- [x] 用合成数据核对创建时间倒序、同一时间按精确数值意图 ID 倒序、活动更新不重排。验证未结束项始终可见，分组视图至少保留 3 条、时间视图至少保留 5 条，不足全部显示；日志定位到折叠项会展开，不丢选中态。以原计划为验收口径。
- [x] 从仓库根执行 `node --test web/src/lib/work-session-list.test.mjs web/src/lib/task-log-focus.test.mjs`，再执行 `(cd web && node node_modules/typescript/bin/tsc --noEmit --incremental false)`。遇到现有测试失败，先判定是否属于本次，再补最小修改。
- [x] 浏览器用含同题多批次、同名异题、未分组和较多已结束 Work 的合成夹具，实际切换两种视图并从日志定位一个折叠项。确认主 Agent、Planner、Scout 和系统审计区域没有被 Work 重排。保留各项实测结果及尚未覆盖项。

## B. 补计划 1 的浏览器验收，不重写功能

- [x] 在 A 的合成前端中核对「系统审计」入口、空态和刷新；将同一事件编号从历史和实时各交付一次，只计一次；点击来源定位到对应事件。用合成敏感标记断言摘要不展示原始命令、输出或凭据；人工暂停不计故障，权限拦截不误归为工具故障。
- [x] 从仓库根执行 `node --test web/src/lib/task-system-audit.test.mjs web/src/lib/task-log-focus.test.mjs`。按需核对 `59c1a6c`；不重跑历史任务，也不要把此前证据不足的问题写成已定位根因。

## C. 状态同步与交付

- [x] 原计划 3、4 首版已在 `eaebf63`；原计划 5、6 用户已复验，分别本地提交 `57171d4` / `a4b53b6`。不重复实施；在各原计划状态行同步这些事实，若文档正在被并行会话编辑，先报告冲突。计划 5 保持规则模式，生产真实模型评审未启用，不列作本轮修复。
- [x] 检查 `git diff --check` 和 `node scripts/check-docs.mjs`。已有 `.context/PROJECT_STATE.md` 超出 4 KB 的基线问题单列，不混入本轮代码。汇报 A/B 逐项证据、用户尚需复验的项、建议提交文件及共享文件的精确改动范围。

## 验收记录（2026-12-12）

主树 `a4b53b6`，Arena 工作树未触碰。本轮没有修改仓库代码、测试或依赖，只同步文档；验收后经用户授权分两次本地提交（Work 实现 `ac682d4`、收口文档），未推送。

- A 通过，未发现缺陷：定向测试 12/12，`tsc --noEmit --incremental false` 退出码 0，纯函数核对 25 项，浏览器 9 项。明细见 [Work 会话整理](2026-12-11-work-session-organization.md)文末「验收记录」。
- B 通过：`node --test web/src/lib/task-system-audit.test.mjs web/src/lib/task-log-focus.test.mjs` 18/18，浏览器 5 项。明细见[系统审计](2026-12-11-system-audit-evidence.md)「浏览器复验」。
- C：原计划状态行已同步，编辑窗口内没有并行会话改这些文档。`git diff --check` 通过；`node scripts/check-docs.mjs` 仍报 1 个既有失败（`.context/PROJECT_STATE.md` 超过 4096 字节，基线 4722），非本轮引入；提交进仓库的热状态只加了 1 行短记录，4067 字节，未超预算。
- 浏览器环境限制：测试期间页面渲染帧停滞（`requestAnimationFrame` 不触发），交互改用真实坐标点击和键盘 Enter，截图强制渲染一帧后人工查看；滚轮滚动未覆盖。Next dev 转发的浏览器控制台只有内置浏览器注入的第三方 RUM 日志，没有应用的 error / warn。
- 未跑：真实后端、真实任务、真实模型；Go 测试；`next build`；biome（配置 schema 与工具版本不匹配）。真实界面待用户验收。
- 任务卡：读取文档 10 份约 45 KB；改动文档 8 份；纠正过期状态 10 处（6 份计划文档的状态行与过期事实）；用户行动 0 次。
- 证据：`lab/2026-12-12-workbench-closeout-browser/`（合成 API、纯函数核对脚本、13 张截图；本机留存，gitignore）。

## 归档（2026-12-12）

用户指示归档并结束本任务。真实界面没有单独的验收记录，按指示关闭，不记为用户验收通过。

- 提交：Work 实现 `ac682d4`、收口文档 `3ec369a`，均在 `master`。其后并行会话提交主树剩余改动 `ece1233`，并把 `feat/arena-participant` 合入 `master`（`d4f81d6`、`0e92467`）。
- 合并后复验：三组定向测试、`tsc --noEmit --incremental false`、`node scripts/check-docs.mjs` 退出码均为 0。
- 未做：推送（`master` 领先远端 68 个提交）；真实后端、真实任务、真实模型；Go 测试（未配置独立测试库）；`next build`；biome。
- 遗留：组名只显示标识与来源（见 [Work 会话整理](2026-12-11-work-session-organization.md)遗留 1）；自动展开的组不显示折叠按钮（遗留 2）。
- 收尾：Arena 工作树 `CTFTutor-arena` 与本地分支 `feat/arena-participant` 已删除（分支已完整合入 `master`）。树内独有的 `arena-pat.token`、验收证据与 SDD 审查状态先备份到 `lab/2026-12-12-arena-worktree-backup/` 及 `lab/` 同名目录，逐文件校验一致；`t9/edge-profile` 未保留。

## 独立后续：Arena Task 10

在 `feat/arena-participant` 独立工作树中，先只读核对 Task 2–9 的交付记录和已有测试结果，做代码质量、权限、数据隔离、错误处理的终审；必要时仅用本地合成夹具验证。**不并入本轮 Work diff**。Task 1/11 涉及 PAT 或线上环境，独立排期，不读取或要求在聊天中提供凭据；不安排真实目标、利用流程或无人执行测试。

## 复制给新会话的 Prompt

```text
在 CTFTutor 工作区执行 docs/plans/2026-12-12-task-workbench-closeout.md 的 A→B→C。先读根 AGENTS.md、交接计划及其链接的原计划，核对 Git 和并行改动归属。不要从头重写现有 Work 实现：优先验收原计划 2 的结构化分组、创建时间倒序、3/5 折叠、日志自动展开，有实证缺陷才最小修复并补测；再用合成数据补原计划 1 的系统审计浏览器缺口。复用同一隔离前端，浏览器实际点击和单测分别报告，不能把单测当页面证据。原计划 3/4 首版已提交，5/6 已由用户复验并本地提交，只同步原计划文档状态，不启用真实模型。保护并行会话改动；不启动/恢复任务，不重启现有服务，不接触真实数据、凭据或模型，不暂存、提交、推送或发布。交付逐项通过/失败/未跑证据、遗留项、建议独立提交范围。Arena Task 10 另开独立会话，只读防御性终审，不在这次一起执行。
```

**Arena 专用 Prompt（可选另开）**：在 `feat/arena-participant` 独立工作树进行 Task 10，只读核对 Task 2–9 的提交和验收证据；审查权限、数据隔离、错误处理与状态一致性。仅使用合成测试，不读取凭据，不碰真实目标、任务执行、Task 1/11 或主树改动；不提交、合并、推送或部署。列出阻断问题、验证证据及遗留项。
