# docs/ 导航

本目录收录本维护层的结构化文档（状态型与手册型）。

| 文档 | 类型 | 内容 |
|---|---|---|
| [architecture.md](architecture.md) | 状态 | 包职责速览、能力→落点对照、构建与验证命令、测试库隔离规则 |
| [deploy.md](deploy.md) | 手册 | 本机 Docker 部署：源码构建、启动、运维、排障 |
| [windows-connector.md](windows-connector.md) | 手册 | Windows 本机连接器：构建对账、`pair`/`serve`、发现与快速添加、授权撤销、停止清理、故障分类（唯一 owner） |
| [playbooks/](playbooks/README.md) | 手册集 | 开发者上手路径、使用、概念、日常操作等手册 |
| [ctftutor-architecture.html](playbooks/ctftutor-architecture.html) | 架构图 | 当前架构的可视化总览（HTML） |
| [plans/2026-11-12-ctf-teaching-mode.md](plans/2026-11-12-ctf-teaching-mode.md) | 计划 | CTF 教学模式：解题轨迹 → 知识提取 → 学习 UI → Obsidian 导出 |
| [plans/2026-11-14-ctf2-agent-integration.md](plans/2026-11-14-ctf2-agent-integration.md) | 计划 | CTF2 双向接入（D2）：7 表账本、凭据加密、提交状态机、入站只读 MCP |
| [plans/2026-11-15-agent-platform-hub.md](plans/2026-11-15-agent-platform-hub.md) | 计划 | AgentPlatformHub：线上 agent 平台接入枢纽（P0–P4 已落地） |
| [plans/2026-11-16-platform-adapter-framework.md](plans/2026-11-16-platform-adapter-framework.md) | 计划 | CTF 平台适配层框架：国内平台接口调研 + 数据驱动 spec + 生成式接入（设计稿，已拍板） |
| [plans/2026-11-16-platform-adapter-framework-impl.md](plans/2026-11-16-platform-adapter-framework-impl.md) | 计划 | 上述设计稿的可执行实现计划：21 个 Task、P0 中立化重构 → P1 spec 引擎与预设 → P2 生成式接入与前端 → P3 真实平台验证 |
| [plans/2026-11-16-agent-orchestration.md](plans/2026-11-16-agent-orchestration.md) | 计划 | 智能体编排与拉题主流程化：智能体统一模型（CLI/API 混合）、内建 MCP server、拉题拆分按钮与 LLM 找题（设计快照；交付与剩余验收见任务卡） |
| [plans/2026-11-16-agent-orchestration-impl.md](plans/2026-11-16-agent-orchestration-impl.md) | 计划 | 上述设计稿的可执行实现计划：15 个 Task、P1 模型与管理页 → P2 MCP 七工具 → P3 CLI 驱动链 → P4 拉题主流程 → P5 真机 e2e |
| [checkpoints/2026-11-16-nssctf-probe.md](checkpoints/2026-11-16-nssctf-probe.md) | 验证记录 | NSSCTF Agent Arena 官方协议实测：token 认证通过、探活 ok=true、领题/提交流程与待授权项 |
| [plans/2026-11-16-unified-challenge-workspace.md](plans/2026-11-16-unified-challenge-workspace.md) | 计划 | 最新案例驱动的状态修复、统一建题四步、文字/图片填题助手、题库与执行视图合并、精简导航 |
| [plans/2026-11-16-unified-challenge-workspace-impl.md](plans/2026-11-16-unified-challenge-workspace-impl.md) | 实施计划 | 13 个任务：草稿/幂等建题、文字图片助手、执行区与导航收口；3 批验收 |
| [plans/2026-11-16-de-upstream-self-hosted-image.md](plans/2026-11-16-de-upstream-self-hosted-image.md) | 计划 | 去上游自建镜像：norma 本地固化、多阶段 Dockerfile、移除 selfupdate、CTF_* 环境变量硬切、模块路径与品牌重命名、图标重做（P0–P3 已落地） |
| [plans/2026-11-19-solve-run-dual-mode.md](plans/2026-11-19-solve-run-dual-mode.md) | 计划 | 解题运行统一化：人工派题/固定评测集双入口；实现与用户验收见对应任务卡，发布产物另行验收 |
| [plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md](plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md) | 计划 | 本机受控 runner 发布验收：可追踪构建、最小配置、隔离网络、进程树及批次收尾门禁；6 个实施单元 |
| [plans/2026-11-20-0002-feat-windows-agent-connector-plan.md](plans/2026-11-20-0002-feat-windows-agent-connector-plan.md) | 计划 | Windows Claude/pi 自动发现、配对与快速添加、LLM profile 复用、宿主受管新进程；8 个实施单元，U1–U6 已落地、U7/U8 未完成 |
| [plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md](plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md) | 计划 | 每次运行独立 Docker 容器与 Hyper-V 临时 Linux VM；统一租约/MCP/裁决，分别收集隔离证据 |
| [plans/2026-11-22-hyperv-real-cli-acceptance.md](plans/2026-11-22-hyperv-real-cli-acceptance.md) | 验收计划 | U9–U13：权限/基础盘、VM 无模型闭环、容器真实 CLI、VM Claude/pi 与独立复验；逐次授权 |
| [plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md](plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md) | 实施计划 | 平台 planner、隔离完整 LLM worker：统一派题、MCP 协作、双厂商模型中继与运行验收；U1–U8 落地，容器/双 slot/双厂商/VM 批次 PASS |
| [plans/2026-11-23-1110-refactor-platform-account-ui-plan.md](plans/2026-11-23-1110-refactor-platform-account-ui-plan.md) | 实施计划 | 平台分组账号、账号内凭据管理、基础/高级设置分层；5 个实施单元，仅规划 |
| [plans/2026-11-18-lean-and-doc-consolidation.md](plans/2026-11-18-lean-and-doc-consolidation.md) | 计划 | 项目精简与收口：磁盘释放清单（删/保护/正式测试边界）、文档体系登记、收尾清理协议；上游计划的执行配套轮 |
| [plans/2026-11-18-platform-vpn-gateway.md](plans/2026-11-18-platform-vpn-gateway.md) | 计划 | 平台网关 VPN 连接层：容器 sidecar（已拍板）、双层白名单合规、生命周期/凭据/重叠仲裁、P1–P3 分期 |
| [checkpoints/2026-11-17-unified-workspace-acceptance.md](checkpoints/2026-11-17-unified-workspace-acceptance.md) | 验收清单 | 手填、文字助手、图片、平台选题四条路径；状态重试、归属隔离、三档布局及反馈模板 |
| [checkpoints/runner-release-acceptance.md](checkpoints/runner-release-acceptance.md) | 验收证据 | runner 发布 U1–U6：构建清单 99 项、全量回归、隔离网络/配置、Linux 进程树、假 CLI 三题与浏览器、独立恢复库回滚、V6 真机记录 |
| [checkpoints/windows-agent-connector.md](checkpoints/windows-agent-connector.md) | 验收证据 | Windows 连接器 U1–U8 证据骨架：已回填项、待回填的 V5/V6/V7、安全边界与未证项 |
| [checkpoints/isolated-execution-backends.md](checkpoints/isolated-execution-backends.md) | 验收证据 | 隔离执行后端：容器正向+负向实机证据、VM 实机 blocked 原因、未证项与安全边界（分支未合并） |
| [checkpoints/unified-planner-worker-acceptance.md](checkpoints/unified-planner-worker-acceptance.md) | 验收证据 | 统一解题 planner_worker：U1–U7 落点、确定性验收绿、GPT 隔离 4 critical 闭合、verify 15 PASS、真实容器/双 slot/双厂商批次 PASS |
| [plans/2026-12-01-benchmark-harness-skill-retro-design.md](plans/2026-12-01-benchmark-harness-skill-retro-design.md) | 设计 | Benchmark harness（语料/跑批/指标/两组对比）+ 技能自动沉淀 M3（独立评审、门禁、自动应用与回滚）；设计稿，实施计划另出 |
| [plans/2026-12-01-benchmark-harness-skill-retro-impl.md](plans/2026-12-01-benchmark-harness-skill-retro-impl.md) | 实施计划 | 上述设计的 P0–P6 任务拆分、冻结接口合同、文件职责与验收命令；未开工 |

## 补充实施计划

- [渗透遗产拆除设计](plans/2026-12-03-pentest-demolition.md)：已实施，待用户验收；删除 ARTEX 渗透专属能力，保留 CTF 解题、教学和任务授权。
- [渗透遗产拆除实施计划](plans/2026-12-03-pentest-demolition-impl.md)：已实施，本地回归、全量历史快照回放与认证浏览器验收通过、待用户验收；最终六包已各用全新独立库通过，Docker 增量验收通过，完整镜像待精简构建，当前进度见 [项目热状态](../.context/PROJECT_STATE.md)。
- [生产数据库迁移与回滚](plans/2026-12-04-prod-db-migration.md)：方案已出，未执行；停应用、备份、异库演练、单事务迁移、验收与按库名切换回滚。Docker 镜像验收后再进入演练与切换。

- [任务复盘与技能调用证据](plans/2026-12-03-task-retro-skill-evidence.md)：第一阶段（复盘决策、只读技能目录、调用观测）done 待用户验收；第二阶段同页一键操作未开工。

- [任务详情实时进度与诊断](plans/2026-12-03-task-detail-progress.md)：已确认需求、实施边界与验证记录；实现中，尚未验收。

- [Worker 配额、多题准入与隔离边界](plans/2026-11-26-worker-capacity-isolation-plan.md)：三层配额、容量域预留、Docker 有界并发与共享 worker 边界；仅规划。

- [全局侧边栏 AI 填表副驾设计](plans/2026-11-26-sidebar-form-assistant-design.md)：已确认的产品与权限边界；尚未实施。
- [侧边栏实施计划与协作 prompt](plans/2026-11-26-sidebar-form-assistant-impl.md)：P0–P6，Gemini 派遣、DeepSeek/GLM 编码、GPT 审计与最终实机验证。

## playbooks/

面向"我要做什么"的操作手册，入口见 [playbooks/README.md](playbooks/README.md)。

| 手册 | 场景 |
|---|---|
| [onboarding.md](playbooks/onboarding.md) | 开发者上手：四段学习路径（能跑→看懂→读代码→改代码）+ 判据 + 代码阅读路线；新人第一读 |
| [ctftutor-architecture.html](playbooks/ctftutor-architecture.html) | 先看全局：组件、主链路与硬约束 |
| [quickstart.md](playbooks/quickstart.md) | 第一次用，从零到跑出第一个任务 |
| [concepts.md](playbooks/concepts.md) | 理解双图架构与自主推进机制 |
| [operations.md](playbooks/operations.md) | 巡检、排障、调参、归档、备份 |

## 入库边界

`docs/` 采用白名单模式（见仓库根 `.gitignore` 的 `# docs` 段）：
白名单包含目录级放行：已放行目录中的新文件可能直接进入版本控制，导航登记不是保密边界。
新建文档先用 `git check-ignore -v -- <path>` 核验（exit 0 为被忽略，exit 1 为未被忽略），再登记导航；本机材料不得仅凭“未登记”推断安全。

## 相关入口

- 项目契约与命令：[../AGENTS.md](../AGENTS.md)
- 架构与功能说明：[../README.md](../README.md)
- 变更历史：[../CHANGELOG.md](../CHANGELOG.md) / [../changelog/README.md](../changelog/README.md)

## 事实 owner 与阅读路由

| 类型 | 唯一 owner | 阅读时机 |
|---|---|---|
| 硬规则 | 根 AGENTS.md | 开工 |
| 产品意图 | 原始总计划及按模块确认的 docs/plans | 对应设计变更；不全读历史 |
| 当前阶段 | .context/PROJECT_STATE.md | 开工与收尾；≤4096 字节 |
| 当前实现 | docs/architecture.md | 查能力落点 |
| 操作 | docs/deploy.md / playbooks | 执行对应操作前 |
| 功能交付与未决项 | tasks/*/card.md | 接手对应任务；技术实测不等于用户验收 |
| 用户回答 | feedback/*.md | 回填反馈；HTML 仅辅助 |
| 顾问交接 | plans/README.md | 选择治理/改进任务 |
| 历史事件 | CHANGELOG.md / changelog/ | 追溯，非当前命令入口 |
| 验证摘要 | docs/checkpoints/ | 审核特定版本与环境 |

本轮治理：[验证与未决项去向](checkpoints/2026-11-16-doc-governance.md)、[脱敏旧热状态](../changelog/2026-11-16-project-state-snapshot.md)。
