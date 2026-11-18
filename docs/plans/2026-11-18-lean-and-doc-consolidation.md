# 计划书：项目精简与收口（lean & consolidation）

- 日期：2026-11-18　状态：**待拍板**　作者会话：Qoder
- 依据：[2026-11-16 去上游自建镜像计划](2026-11-16-de-upstream-self-hosted-image.md)（下称「上游计划」，40KB 详案）。
  本文**不重复**上游计划已列的清理项（install.sh/update.sh/bench compose/override/selfupdate 等），
  只定义其之外的增量：磁盘瘦身、文档体系收口、收尾清理协议固化。
- 定位：上游计划的**执行配套轮**。上游计划 P0–P3 尚未动代码；本精简轮先行落地，
  为镜像构建腾出磁盘（上游计划构建前置需约 5GB 空闲磁盘，见 [../deploy.md](../deploy.md)）。

## 0. 已拍板项（本轮四问四答，2026-11-18）

| 问题 | 拍板 |
|---|---|
| 上游本机栈（容器/卷/五份 autumn27 镜像/artex:local 族） | **全删** |
| `.superpowers/sdd` 残留与根目录 `ui_verify*.mjs` | **全删** |
| DVWA 容器（ctftutor-dvwa / lab-dvwa） | **删容器，保留镜像** |
| `data/pg-backup-2026-11-12-pre-cleanup.sql` | **gzip 归档 `data/archives/`，30 天后删** |

## 1. 目标与非目标

**目标**

1. 释放磁盘约 **15–18GB**（镜像层共享，实际以 `docker system df` 前后差为准）。
2. 文档体系收口：docs/index 登记补全、收尾状态刷新、收尾协议落成可复用手册。
3. 固化「任务完结 → 分支提交 → 合并 → 清理门禁 → 释放记录」的收尾协议。

**非目标**

- 不执行上游计划 P0–P3 的任何代码改动（那是独立轮，按其详案走）。
- 不动数据库 schema、不动任何 Go/前端代码。
- 不删任何**正式测试与仓库脚本**（边界见 §2.3）。
- 不清空 `data/`（`jwt.key` 等运行时数据仍在用）。

## 2. 释放空间清单

### 2.1 删除（拍板结果）

| 类别 | 对象 | 处置命令要点 | 量级 |
|---|---|---|---|
| 上游容器 | `artex-artex-1`、`artex-postgres-1` | `docker rm -f` | — |
| 上游卷 | `artex_pgdata` | `docker volume rm` | — |
| autumn27 镜像 | `autumn27/artex:v0.8.1`、`autumn27/artex-ctf-tools:20261113`、`autumn27/artex-ctf-wg:0.8.1`、`autumn27/artex-ctf-runner:0.8.1`、`autumn27/artex-ctf-runner:20261109` | `docker rmi` | ~10.3GB |
| 本地旧镜像 | `artex:local`、`artex:local-v0.8.1-a08f205e`、`artex:local-v0.8.0-20261113` | `docker rmi`（先确认无容器引用） | ~2.5GB 增量层 |
| SDD 残留 | `.superpowers/sdd/` 下已完成任务目录 | `rm -rf` 逐目录 | ~4.8GB |
| 临时脚本 | 根目录 5 个 `ui_verify*.mjs` | `rm` | — |
| DVWA | 容器 `ctftutor-dvwa`、`lab-dvwa` | `docker rm -f`；**镜像保留** | 容器层 ~230MB |
| 临时 PG 容器 | `ctftutor-e2e-q38lpomu-pg`、`ctftutor-uiverify-23668`、`ctftutor-owner-fixture-b452d5de`（均已退出） | `docker rm` | — |
| 匿名卷 | 6 个无引用 hash 卷 | `docker volume rm` | — |
| 封存容器 | `ctftutor`（golang:1.26 底座，非当前开发路径） | `docker rm -f`；镜像保留，`start.sh` 可重建 | — |
| pg 备份 | `data/pg-backup-2026-11-12-pre-cleanup.sql` | `gzip -9` 移入 `data/archives/`，原文件删；30 天后删归档 | 省 ~45MB |
| 本机杂项 | `dist/`（39M，含 `dist/artex;C`）、`screenshots/`（3.4M）、`.archify/`（856K） | `rm -rf`；三者均 gitignored 本地产物 | ~43MB |

### 2.2 保护不动

| 对象 | 理由 |
|---|---|
| `ctftutor-postgres` 容器 + `ctftutor-pgdata` 卷 | **当前开发库**（127.0.0.1:5433，dev.sh 依赖） |
| `ctftutor-pgdata-newadmin-backup` 卷 | 管理账号迁移前备份，未到保留期 |
| `gateway-mysql-data`、`unipickle-local`、`netease-api` | 无关服务，非本仓资产 |
| `ctftutor-gomod` / `ctftutor-gocache` / `ctftutor-node-modules` | 构建缓存；删了上游计划 P0 构建要重拉全部依赖 |
| `golang:1.26`、`node:22-bookworm`、`postgres:16-alpine`、DVWA 镜像 | 基础镜像，仍在用或重建成本低 |

### 2.3 「测试脚本」边界（防误删，硬规则）

用户要求删的「测试脚本」指**临时验证产物**：`.superpowers/sdd/` 内验证脚本、根目录
`ui_verify*.mjs` 草稿、临时 e2e/uiverify/fixture 容器。**以下永不删**：

- Go 测试（`go test ./probe/ ./score/ ...` 指向的 `*_test.go`）；
- `web/` 前端测试与 `scripts/check-docs.mjs`、`scripts/check-docs.test.mjs`、`scripts/kb_metrics.mjs`；
- `docs/checkpoints/` 验收记录（append-only 证据层）。

## 3. 文档体系整理

> 现状实核（2026-11-18）：AGENTS.md 8186B / 预算 8192B 已压线；PROJECT_STATE 2742B 达标；
> plans/README 状态表 008/009/010 = TODO，与实际相符，**无需修正**。

| # | 动作 | 落点 |
|---|---|---|
| D1 | docs/index.md 补登记缺失计划（以 `ls docs/plans` 实核：de-upstream、agent-orchestration 及其 impl、platform-adapter-framework-impl、unified-challenge-workspace 及其 impl、本文） | [../index.md](../index.md) |
| D2 | 收尾清理协议落成手册（§4 内容，~1.5KB） | `docs/playbooks/` 新文件或并入 [../playbooks/operations.md](../playbooks/operations.md) |
| D3 | 本轮收尾刷新热状态（阶段、下一步） | `.context/PROJECT_STATE.md` |
| D4 | 事件登记（清理执行、释放量、协议固化） | `changelog/`（append-only） |
| D5 | AGENTS.md **零改动**：登记走 docs/index（文档地图已有「实施计划集」通配行），避免顶爆 8KB 预算 | — |

**待拍板（不默认做）**：根目录 `CTF-Tutor-计划书.md`（66KB）与 `CTF教学闭环落地路线图.html`（46KB）
是否下沉 `docs/`。不动则零成本；下沉需同步改 AGENTS.md 文档地图两处链接，且 HTML 44KB 超
单文件 32KB 预算（需拆分或豁免）。**建议：本轮不动**，待上游计划 P3（文档阶段）一并处理。

## 4. 收尾清理协议（本轮执行，并固化为手册）

```text
任务完结
  → 工作树分支上提交（一树一分支，见并行会话工作树约定）
  → 合并回 master
  → 清理门禁：
      1. 重新列删除清单（docker ps -a / volume ls / du），与 §2.1 逐项核对，防清单过期
      2. 执行删除（§2.1；先容器后镜像后卷）
      3. gzip 归档 pg 备份
      4. docker system df 前后对比 + du 对比 → 释放量写入 changelog
  → 更新 PROJECT_STATE / docs/index（若本轮有新文档）
```

**门禁判据**：合并未完成不删；`git status` 非干净不删；清单核对不通过不删；
保护清单（§2.2）任一对象出现在删除命令里即中止。

**固化**：§4 全文落成 `docs/playbooks/` 手册，后续每轮（含上游计划 P0–P3）收尾沿用；
AGENTS.md 不加行（预算压线，见 D5）。

## 5. 执行顺序

```text
本轮（精简轮，纯文档+磁盘，零代码改动）
  L1  本计划书 + D1 登记 + D2 手册          ─ 分支提交
  L2  合并 master
  L3  清理门禁：执行 §2.1 删除 + 归档 + 记录
下游（独立轮，不在本文展开）
  上游计划 P0–P3（norma 固化 → 镜像 → 移除 selfupdate → 文档）
    → 收尾沿用 §4 协议（删本轮构建中间物与临时容器）
```

理由：先删后建——上游计划 P0 构建需 ~5GB 空闲磁盘 + gomod 增量，先释放再构建；
镜像删除造成的「compose 栈不可用」窗口无影响（日常开发走 `dev.sh`，compose 本就停用，
且上游计划 P0-T5 将重写 compose 镜像引用）。

## 6. 验收与回滚

**验收命令**（清理门禁后执行）：

```bash
docker system df                          # 对比删前快照，释放 ≥15GB
docker ps -a --format 'table {{.Names}}\t{{.Status}}'   # 仅存 §2.2 保护清单
ls data/archives/                         # pg 备份 gzip 存在
git status                                # clean
node scripts/check-docs.mjs               # 0 errors
go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/   # 正式测试全绿（指向测试库）
```

**回滚**：

- 删错容器/卷：§2.2 对象均有「重建即恢复」路径（PG 容器 start.sh 可重建；
  pg 备份 30 天内 `gunzip` 可还原）。
- `artex:local` 等镜像：上游计划落地后由 `ctftutor:local` 替代，无需找回；
  autumn27 镜像上游已死，本就不可再拉——拍板时已知并接受。
- `.superpowers/sdd`：已完成任务的草稿区，不可恢复——拍板时已知并接受。
- 分支回滚：本轮纯文档改动，`git revert` 单提交可退。

## 7. 风险

| # | 风险 | 缓解 |
|---|---|---|
| R1 | 删除命令误伤正式测试/保护卷 | §2.3 边界硬规则 + 门禁核对步骤；命令逐类执行，不写 `docker system prune -a` 这类无差别命令 |
| R2 | 清单过期（本轮拍板到执行之间状态漂移） | 门禁第 1 步强制重列清单核对；差异项回到用户确认 |
| R3 | 删 `artex:local` 后 compose 栈彻底不可用 | 预期状态（§5）；dev.sh 栈不依赖它 |
| R4 | 释放量不达预期（镜像层共享） | 验收以 `docker system df` 差值为准，不承诺绝对值；changelog 如实记录 |
| R5 | 与上游计划并发执行造成窗口冲突 | 上游计划实施前先跑本轮（§5 顺序）；若已并发，以「磁盘清理先行」重排 |

## 附：未决问题

1. §3 待拍板：根目录两份大文档是否下沉（建议不动）。
2. `data/archives/` 30 天删除到期由谁触发——无自动机制，靠 PROJECT_STATE 下一步或手册
   备注提醒（接受：成本低于建 cron）。
