# 收尾清理协议（end-of-round cleanup）

> 面向 agent 与用户：每个任务轮（分支 → 合并）结束后的标准收尾动作。
> 来源：[2026-11-18 精简与收口计划](../plans/2026-11-18-lean-and-doc-consolidation.md) §4；
> 首次执行于该轮，此后每轮沿用（含去上游计划 P0–P3）。

## 流程

```text
任务完结
  → 工作树分支上提交（一树一分支）
  → 合并回 master
  → 清理门禁：
      1. 重新列删除清单（docker ps -a / volume ls / du），与计划书清单逐项核对，防清单过期
      2. 执行删除：先容器 → 后镜像 → 后卷；本地目录按清单
      3. 大体积备份 gzip 归档 data/archives/（30 天后删，无自动机制靠热状态提醒）
      4. docker system df 前后对比 + du 对比 → 释放量写入 changelog
  → 更新 .context/PROJECT_STATE.md 与 docs/index.md（若本轮有新文档）
```

## 门禁判据

- 合并未完成不删；`git status` 非干净不删；清单核对不通过不删。
- 删除命令中出现任何保护对象即中止。

## 边界（防误删，硬规则）

**删的**是本轮临时验证产物：`.superpowers/sdd/` 验证脚本、根目录 `ui_verify*.mjs` 草稿、
临时 e2e/uiverify/fixture 容器、已拍板的废弃镜像与容器。

**永不删**：

- 正式测试：`go test` 指向的 `*_test.go`、`web/` 前端测试、
  `scripts/check-docs.mjs` / `check-docs.test.mjs` / `kb_metrics.mjs`；
- `docs/checkpoints/` 验收记录（append-only 证据层）；
- 当前开发库容器与卷、构建缓存卷（`ctftutor-gomod` / `ctftutor-gocache` /
  `ctftutor-node-modules`）、基础镜像。

**命令纪律**：逐类执行、逐个点名；禁用 `docker system prune -a` 这类无差别命令。

## 预期结果与出错处理

- 预期：`git status` clean；`docker ps -a` 只剩保护清单；changelog 有释放量记录。
- 释放量与预期差距大：先查镜像层共享（`docker system df -v`），如实记录，不凑数。
- 删错对象：保护对象均有「重建即恢复」路径（PG 走 start.sh、备份 gunzip）；
  不可恢复对象必须在拍板阶段就让用户知情。
