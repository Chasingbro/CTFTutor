# ARTEX 操作契约

AI 自主渗透测试系统：Go 单体后端（内嵌 Next.js 静态前端）+ PostgreSQL。
本文件是 agent 每次会话的入口，只放**规则与导航**；细节一律链接。

**合规边界（硬规则）**：本项目按 AGPL-3.0 发布，作者限定**仅用于本地隔离环境的学习验证，
禁止对任何线上系统发起扫描、探测或攻击**（见 [README.md](README.md#许可与免责声明)）。
在本仓库内做开发、构建、测试时，不得连接任何真实外部目标。

## 文档地图

| 知识类型 | 位置 | 说明 |
|---|---|---|
| 契约 | `AGENTS.md`（本文件） | 规则、命令、导航 |
| 架构与用法 | [README.md](README.md) | 双图架构、意图生命周期、安装与更新 |
| 部署手册 | [docs/deploy.md](docs/deploy.md) | 本机 Docker 部署、源码构建、排障 |
| 操作手册 | [docs/playbooks/](docs/playbooks/README.md) | 上手 / 概念 / 日常操作三本，按任务查 |
| 热状态 | [.context/PROJECT_STATE.md](.context/PROJECT_STATE.md) | 当前部署与环境事实快照 |
| 事件 | [CHANGELOG.md](CHANGELOG.md) + [changelog/](changelog/README.md) | 最近 3 版；更早按月归档 |
| 领域专题 | [docs/漏洞流量证据.md](docs/漏洞流量证据.md) | 漏洞证据与流量绑定的接口约定 |

未建层：`decisions/`、`tasks/`、`investigations/`。项目目前没有这些需求，不要空建目录；
真需要时再按 doc-keeper 的分层协议增量添加。

## 常用命令

```bash
# 本地开发：后端 :8787 + 流量代理 :8788 + 前端 next dev :5173
./dev.sh

# 测试（Go）
go test ./...

# 前端类型检查与 lint
cd web && npm run check

# 前端静态导出（内嵌进二进制用）
cd web && NEXT_EXPORT=1 npm run build:static

# 单二进制编译（必须先导出前端并拷入 server/webui/dist）
CGO_ENABLED=0 go build -tags embedui -o artex ./cmd/artex

# Docker 部署
docker compose up -d
```

## 环境事实

运维型事实的风险是"远端漂移"，不是代码 mtime。定期执行下表命令核验，并把结果写回
[.context/PROJECT_STATE.md](.context/PROJECT_STATE.md)。

| 项 | 值 | 验证命令 | 上次核验 |
|---|---|---|---|
| 后端健康 | 返回 `{"ok":true}` | `curl -s localhost:8787/api/health` | 2026-11-08 |
| 后端监听 | `:8787`（前端 + API + SSE 同端口） | `docker compose ps` | 2026-11-08 |
| 流量录制代理 | `127.0.0.1:8788`（仅本机） | `docker compose ps` | 2026-11-08 |
| 数据库表 | 库/用户均为 `artex` | `docker compose exec postgres psql -U artex -d artex -c '\dt'` | 2026-11-08 |
| 管理员用户名 | 固定 `ARTEX`（硬编码，非邮箱） | `grep -n 'req.Username' server/auth.go` | 2026-11-08 |
| 数据持久化 | 卷 `artex_pgdata` + `./data/`（jwt.key） | `docker volume ls` | 2026-11-08 |

## 工程规则

- **Go 版本**：`go.mod` 声明 `go 1.26.3`，构建镜像用 `golang:1.26`。
- **前端**：Next.js 16 + React 19，静态导出（`output: "export"`）；`_next/` 目录靠 `go:embed all:` 前缀才能内嵌。
- **数据库迁移**：无需手动执行。每次启动幂等重跑 `schema.sql`（`ADD COLUMN` / `CREATE INDEX IF NOT EXISTS`），即"重启即迁移"。
- **启动入口**：必须用 `start.sh` / `start.bat`，不要直接跑 `artex` —— 页面"一键更新"依赖守护脚本在退出后重新拉起（退出码 75 = 请求重启）。
- **官方镜像失效**：`autumn27/artex` 已不可拉取，一律本地构建（见 [docs/deploy.md](docs/deploy.md)）。
- **凭据**：`.env`、`jwt.key`、`config.json` 均在 `.gitignore` 中，不得提交或写入文档正文。

## 文档维护约定

分层与 owner 遵循 doc-keeper：

- 状态型事实（现在是什么）→ `README.md`、`docs/*.md`、本文件
- 事件流水（何时改了什么）→ `CHANGELOG.md`（热区 ≤32KB）+ `changelog/YYYY-MM.md`（归档）
- 热状态（当前阶段与阻塞）→ `.context/PROJECT_STATE.md`（≤4KB，每轮任务收尾刷新）
- 唯一 owner：同一事实只写一处，跨层只允许"链接 + 一行摘要"，不复制整段

体积预算：本文件 ≤16KB、单行 ≤400 字、表格单元格 ≤150 字。
超过预算时把细节下沉到 `docs/` 或事件层，不要把本文件写成第二个 README。

`docs/` 的入库边界由 `.gitignore` 白名单控制（见该文件 `# docs` 段）：只有本文件登记过的
结构化文档入库，作者原稿 [docs/漏洞流量证据.md](docs/漏洞流量证据.md) 保持本机留存。

## 已知约束

- 未配置 LLM 时后端 `engine idle`：能登录、看界面，但任务不会真正执行。
- 单二进制内的 Playwright 浏览器、nmap 等工具链随镜像固定；页面"一键更新"只换二进制，不换工具链。
- 仓库当前不是 git 仓库（无 `.git`），"版本"仅指镜像 tag 与 CHANGELOG 条目。
