# docs/ 导航

本目录只保留当前契约外的事实：架构、部署、操作手册、进行中计划与验收证据。
历史计划按目录追溯，不再逐条堆进入口。

## 当前文档

| 文档 | 类型 | 内容 |
|---|---|---|
| [architecture.md](architecture.md) | 状态 | 包职责、能力→落点、构建与验证命令、测试库隔离 |
| [deploy.md](deploy.md) | 手册 | 本机 Docker/开发栈部署、镜像变体、交付形态总览（含 Arena 托管交付）、日常运维与排障 |
| [arena-image-contract.md](arena-image-contract.md) | 契约 | Arena 托管 worker 镜像的运行契约：变量、端点、退出码、失控面防护与线上实测 |
| [windows-connector.md](windows-connector.md) | 手册 | Windows 连接器：构建对账、配对、发现、授权与清理 |
| [playbooks/](playbooks/README.md) | 手册集 | 上手、使用、概念、日常操作、收尾清理 |
| [ctftutor-architecture.html](playbooks/ctftutor-architecture.html) | 架构图 | 组件、主链路与硬约束的可视化总览 |

## 进行中计划

> 本节只列 `docs/plans/` 的设计与实施计划；`/improve` 产出的交接计划与状态见 [../plans/README.md](../plans/README.md)。

- [TSecBench v1 测试前实施计划](plans/2026-12-14-tsecbench-v1-readiness.md) · 已接入本地观测、离线报告对比、实验变量与 Judge 抽检，含样例说明。
- [题目统计与个人复盘资料](plans/2026-12-15-study-stats-review.md) · 累计计时、90 天对照、跨平台题单档案、冻结与跨任务对比、复盘问题和个人资料。
- [任务运行质量与可观测性 S1–S6](plans/2026-12-14-runtime-quality-s1-s6.md) · 只读统计、会话展示、复盘和离线报告已实现，验收边界见 §11。

- [任务工作台剩余事项收口](plans/2026-12-12-task-workbench-closeout.md)：先验 Work，再补系统审计浏览器证据；附新会话 Prompt。
- [Arena 托管 worker 平台能力迁移](plans/2026-12-13-arena-capability-migration.md)：草案——策略语义/漏洞知识库/赛马三线迁移本地已验证能力；M0 盘点先行，待审计后执行。
- [Arena worker 并发多路与调度优化提案](plans/2026-12-13-arena-worker-parallel-proposals.md)：草案待审计——并发 3 路/两段式软限/难度调度等七项建议，含审计要点清单；未批未实施。
- [Arena 托管 worker 短板修复](plans/2026-12-13-arena-worker-gaps.md)：files 读取、多 flag 槽、离线知识库三阶段；线上校准（阶段 D）等 attempt 终态后单独授权。
- 任务工作台原始意图计划：[系统审计与证据对账](plans/2026-12-11-system-audit-evidence.md) · [Work 会话整理](plans/2026-12-11-work-session-organization.md) · [知识库与设置融合](plans/2026-12-11-knowledge-settings-hub.md) · [Agent 模型策略](plans/2026-12-11-agent-model-policy.md) · [任务审计 Agent](plans/2026-12-11-task-audit-agent.md) · [任务复盘中心](plans/2026-12-11-task-retro-center.md)。

- [Cyber Arena participant 接入与自建镜像无人托管](plans/2026-12-10-arena-participant-attempt.md)：隔离树 `feat/arena-participant` 上 Task 2–11 全部关账——账号+建题+attempt 驱动+评测批次+worker 镜像（hosted/interactive）+前端面板落地，线上接口级验收 PASS、两轮 scoped review APPROVE；Task 12 文档收尾完成，已随本分支合并。
- [内置引擎底座 × 多路赛马融合](plans/2026-12-09-engine-race-fusion.md)：实施中；以内置 Engine 为唯一运行时，落地 RaceGroup、按题局部共享黑板、L1侦察→异构分叉、4层人工切入与目标大框情报图。
- [渗透遗产拆除](plans/2026-12-03-pentest-demolition-impl.md)：已实施，回归、快照回放、阶段工具镜像验收通过，待用户验收。镜像快照见 [2026-12-04-tool-image-stage.md](checkpoints/2026-12-04-tool-image-stage.md)。
- [服务自检设计](plans/2026-12-04-self-check-design.md) / [实施计划](plans/2026-12-04-self-check-impl.md)：已实施，回归、静态导出与真实浏览器验收通过，待用户验收；后台心跳、owner-only 自检 API、热配置入口与手动探测。浏览器证据见 [2026-12-06-self-check-browser.md](checkpoints/2026-12-06-self-check-browser.md)。
- [生产数据库迁移与回滚](plans/2026-12-04-prod-db-migration.md)：方案已出、未执行；镜像与异库演练后再切换。
- [任务复盘与技能调用证据](plans/2026-12-03-task-retro-skill-evidence.md)：第一阶段 done 待验收；第二阶段未开工。
- [任务详情实时进度](plans/2026-12-03-task-detail-progress.md)：实现中，未验收。
- [Worker 配额与隔离边界](plans/2026-11-26-worker-capacity-isolation-plan.md)：仅规划。
- [侧边栏 AI 填表副驾](plans/2026-11-26-sidebar-form-assistant-design.md)：设计已确认；[实施计划](plans/2026-11-26-sidebar-form-assistant-impl.md)未验收。
- [Benchmark harness 与技能沉淀](plans/2026-12-01-benchmark-harness-skill-retro-impl.md)：P0–P6 计划，未开工。

历史设计与实施计划保留在 [plans/](plans/)，按文件名和 git 历史追溯；不再要求会话全读。

## playbooks/

| 手册 | 场景 |
|---|---|
| [onboarding.md](playbooks/onboarding.md) | 开发者上手：能跑→看懂→读代码→改代码 |
| [quickstart.md](playbooks/quickstart.md) | 第一次用，跑出第一个任务 |
| [concepts.md](playbooks/concepts.md) | 理解双图、自主推进与裁决 |
| [operations.md](playbooks/operations.md) | 巡检、排障、调参、归档与备份 |
| [end-of-round-cleanup.md](playbooks/end-of-round-cleanup.md) | 分支收尾、临时产物与磁盘释放 |

## 验收证据与反馈

- 版本化验收证据：[checkpoints/](checkpoints/)；按版本/环境查阅，不作为当前命令入口。
- 决策反馈事实源：[../feedback/](../feedback/)；同名 `.html` 只是填写页。

## 入库边界

`docs/` 采用白名单模式（见根 `.gitignore` 的 `# docs` 段）。目录级放行意味着新文件可能直接入库；
新建文档先运行 `git check-ignore -v -- <path>`，再决定是否登记。仅本机材料不得只靠“未登记”判断安全。

## 事实 owner

| 类型 | 唯一 owner | 阅读时机 |
|---|---|---|
| 硬规则 | 根 [AGENTS.md](../AGENTS.md) | 开工 |
| 当前阶段 | [.context/PROJECT_STATE.md](../.context/PROJECT_STATE.md) | 开工与收尾 |
| 当前实现 | [architecture.md](architecture.md) | 查能力落点 |
| 操作 | [deploy.md](deploy.md) / playbooks | 执行前 |
| Arena 托管契约 | [arena-image-contract.md](arena-image-contract.md) | 改 worker/solver、上传或登记镜像前 |
| 功能交付 | `tasks/*/card.md` | 接手对应任务 |
| 实施交接计划 | [../plans/README.md](../plans/README.md) | 接手 /improve 任务 |
| 用户回答 | `feedback/*.md` | 回填反馈 |
| 历史事件 | [CHANGELOG.md](../CHANGELOG.md) / [changelog/](../changelog/) | 追溯 |

## 相关入口

- 项目契约与命令：[../AGENTS.md](../AGENTS.md)
- 产品说明：[../README.md](../README.md)
- 原始总设计：[../CTF-Tutor-计划书.md](../CTF-Tutor-计划书.md)
