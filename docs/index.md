# docs/ 导航

本目录收录本维护层的结构化文档（状态型与手册型）。

| 文档 | 类型 | 内容 |
|---|---|---|
| [deploy.md](deploy.md) | 手册 | 本机 Docker 部署：源码构建、启动、运维、排障 |
| [playbooks/](playbooks/README.md) | 手册集 | 上手、概念、日常操作三本手册 |
| [ctftutor-architecture.html](playbooks/ctftutor-architecture.html) | 架构图 | 当前架构的可视化总览（HTML） |
| [plans/2026-11-12-ctf-teaching-mode.md](plans/2026-11-12-ctf-teaching-mode.md) | 计划 | CTF 教学模式：解题轨迹 → 知识提取 → 学习 UI → Obsidian 导出 |

## playbooks/

面向"我要做什么"的操作手册，入口见 [playbooks/README.md](playbooks/README.md)。

| 手册 | 场景 |
|---|---|
| [ctftutor-architecture.html](playbooks/ctftutor-architecture.html) | 先看全局：组件、主链路与硬约束 |
| [quickstart.md](playbooks/quickstart.md) | 第一次用，从零到跑出第一个任务 |
| [concepts.md](playbooks/concepts.md) | 理解双图架构与自主推进机制 |
| [operations.md](playbooks/operations.md) | 巡检、排障、调参、复测、备份 |

## 入库边界

`docs/` 采用白名单模式（见仓库根 `.gitignore` 的 `# docs` 段）：
新建文档后必须同时做两件事，否则不会进版本控制 ——

1. 在 `.gitignore` 加 `!/docs/<文件名>`（子目录加 `!/docs/<目录>/`）放行；
2. 在本表和 [../AGENTS.md](../AGENTS.md) 的「文档地图」登记。

未登记的文件保持本机留存，例如作者原稿 `docs/漏洞流量证据.md`。

## 相关入口

- 项目契约与命令：[../AGENTS.md](../AGENTS.md)
- 架构与功能说明：[../README.md](../README.md)
- 变更历史：[../CHANGELOG.md](../CHANGELOG.md) / [../changelog/README.md](../changelog/README.md)
