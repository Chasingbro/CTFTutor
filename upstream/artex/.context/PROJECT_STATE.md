# 项目状态

> 本文件是快照不是日志：每轮任务收尾整体更新下列字段。历史进展写进 `CHANGELOG.md`。

- **当前阶段**：本机 Docker 部署已跑通并验收；文档层与 playbook 体系已建立
- **活跃工作**：无（部署与文档任务均已收尾）
- **阻塞项**：未配置 LLM —— 后端 `engine idle`，任务可创建但不会执行
- **下一步**：填 `.env` 的 `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` 或走 UI「系统 → LLM」

## 文档层现状（2026-11-08 建立）

| 层 | 文件 | 状态 |
|---|---|---|
| 契约 | `AGENTS.md` | 4.9KB，含文档地图与事实锚点表 |
| 热状态 | `.context/PROJECT_STATE.md` | 本文件 |
| 部署手册 | `docs/deploy.md` | 4.4KB |
| 操作手册 | `docs/playbooks/` 四本 | 合计 18.5KB |
| 事件 | `CHANGELOG.md` + `changelog/` | 热区 16KB，归档 61KB |
| docs 导航 | `docs/index.md` | 1.4KB |

校验命令：

```bash
node "C:/Users/MECHREVO/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root . --strict
# 期望：0 error, 0 warning
```

已知限制：`check_stale.sh` 只扫描 `docs/architecture.md` 与 `docs/modules/*.md`，
本项目无这两类文件，过期检测需人工执行（触发条件见 `docs/playbooks/README.md`）。

## 部署现状（2026-11-08 核验）

| 项 | 值 |
|---|---|
| 镜像 | `artex:local`（本地构建，非官方镜像） |
| 二进制版本 | `0.3.3-local`（源码编译，`-X main.version` 注入） |
| 容器 | `artex-artex-1` Up、`artex-postgres-1` Up (healthy) |
| 访问地址 | http://localhost:8787 |
| 管理员 | 用户名 `ARTEX`，密码已初始化（登录后可改） |
| 构建源 | 源码 `D:/_Project/ARTEX`，前端静态导出 + Go 交叉编译 |

## 待确认

- 管理员密码是部署时随机设定的临时值，是否已在「系统配置」中改掉，待用户确认
- `Dockerfile` 有一处本机适配改动（Playwright 下载重试），是否需要回撤或上游化，待定
