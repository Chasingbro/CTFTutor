# playbooks/ — 操作手册

面向"我要做什么"，给出可照做的步骤。与状态型文档的分工：
本目录写**怎么操作**，[../../README.md](../../README.md) 写**系统是什么**，
[../deploy.md](../deploy.md) 写**怎么部署**。

## 架构总览

先看全局再看步骤：[当前架构图](ctftutor-architecture.html)（HTML，可缩放/导出），
覆盖双模式、planner/worker、确定性裁决、教学闭环与数据落点。

## 手册一览

| 手册 | 适用场景 | 读者 |
|---|---|---|
| [onboarding.md](onboarding.md) | 开发者上手：四段学习路径 + 判据 + 代码阅读路线（新人第一读） | 第一次接触本仓库的开发/使用者 |
| [quickstart.md](quickstart.md) | 第一次用，从零到跑出第一个任务 | 新用户 |
| [concepts.md](concepts.md) | 想搞懂它为什么能自主推进 | 需要理解机制的人 |
| [operations.md](operations.md) | 日常巡检、卡住排查、调并发与拦截 | 日常使用者 |
| [end-of-round-cleanup.md](end-of-round-cleanup.md) | 任务轮收尾：分支合并后删临时产物、释放磁盘、记录释放量 | agent / 收尾者 |

## 阅读顺序

```mermaid
flowchart LR
  O[onboarding<br/>开发者四段路径] --> A[quickstart<br/>跑通一次]
  A --> B[concepts<br/>理解双图]
  B --> C[operations<br/>日常使用]
```

**时间预算**：onboarding 是开发者的总路线（含下面三本的阅读时机）；quickstart 约 15 分钟（含配 LLM），concepts 约 20 分钟读完，operations 按需查阅。

## 写作约定

- 每个步骤写清四要素：**目的、操作、预期结果、出错怎么办**。
- 背景原理不塞进步骤，链接到 [concepts.md](concepts.md)。
- 界面路径用「A → B → C」格式，与 UI 文案保持一致。
- 涉及命令时给出可直接复制的完整命令，不省略参数。

## 本目录的维护

`check_stale.sh` 只扫描 `docs/architecture.md` 与 `docs/modules/*.md`，不覆盖本目录，
所以过期检测需人工执行。出现以下任一改动时，逐本复核：

| 改动 | 需复核的手册 |
|---|---|
| 任务表单字段或任务状态枚举变化 | quickstart.md |
| 意图状态机、双图表结构变化 | concepts.md |
| 审批、任务归档或系统设置项变化 | operations.md |
| 端口、启动方式、镜像构建变化 | 三本全部 + [../deploy.md](../deploy.md) |

```bash
# 快速核对手册里引用的界面路径是否还存在
grep -ohE '「[^」]+」' docs/playbooks/*.md | sort -u
```

另外：新增手册时同步更新本表与 [../index.md](../index.md)、[../../AGENTS.md](../../AGENTS.md) 的文档地图。
手册只写稳定的操作流程；某个具体版本的临时问题写进 [../../CHANGELOG.md](../../CHANGELOG.md)。
