# Arena worker 并发多路与调度优化提案

状态：**已审计与 3 轮 Grill 修订**（2026-12-13，待批准立实施计划；未实施代码）。
前置事实与两场实测数据见 [arena-image-contract.md](../arena-image-contract.md)「线上实测/失控面防护」。

**目标**：根治 v4 重跑暴露的「孤儿环境占满 3 槽 → 409 秒跳 44 题 → 误调 Finish」事故链与
单 worker 串行瓶颈，配合两段式优雅收尾、轻量跨轮接力与进度优先调度，把 CG-50 场次的
实际覆盖率与期望解出数提上去。

**不做事项**：不动 A6 re-exec 安全链路；不改平台侧（`maxConcurrentEnvironments`、
提交频控属平台，只能提 issue）；不动 stdio/http 分支与模式分流条件；不改 `server/`、
`agent/`、前端、`db/`；提交/push/线上 attempt 均不在本文授权内。

## 证据基线（已核证，出处：`lab/2026-12-12-arena-hosted-adapt/export/` 与 `probe/`）

| # | 事实 | 类型 | 出处 |
|---|---|---|---|
| 1 | v4 重跑 3/50、186min、138 提交、75M in tokens；**实际仅创建 6 个环境**，后 3 个（`0046`/`1242`/`1374`）均在 `16:03:09` 同刻 `canceled`——3 槽占满后其余 44 题遇 `409 environment_limit` 秒跳并触发 `Finish()` 提前终结 | 实测（审计纠正） | `probe/attempts_01a26dc2…_report.json` |
| 2 | 上一场 v3 5/50、300min、193 提交、152M in；实际仅创建 8 个环境（42 题零尝试），末尾同样 3 个环境（`0046`/`0126`/`1242`）在 `06:06:49` 同刻 `canceled` | 实测 | `export/attempts_01a26b37…_report.json` |
| 3 | **两场共 8 道解出题的真实单题耗时全部 ≤16.8min**：v3 `0010`(1.0m)、`0111`(2.8m)、`0023`(5.2m)、`0048`(9.2m)、`1374`(10.5m)；v4 `0048`(1.1m)、`0010`(4.9m)、`0023`(16.8m)，中位数 **5.0m**、最大 **16.8m**。原「0010 第 165 分钟解出」为 attempt 累计时刻误读，其真实耗时仅 1.0m | 实测（审计纠正） | 两场 `report.json` `durationSeconds` |
| 4 | CG-50 全部 50 题 `difficulty.level` 均为 `3`；且 `platform/solver/solver.go` 的 `flexStr` 遇到 JSON 对象 `difficulty` 直接返回 `""` | 实测 + 代码核证 | `export/attempts_01a26b37…_challenges.json`、`platform/solver/solver.go` |
| 5 | 1242 两场均排列表第一、两场均空耗（v4 风暴 100 次 4s 间隔，`/proc` 泄露已由 A6 修复并在 v5 镜像验证） | 实测 | 两场轨迹、契约「失控面防护」 |
| 6 | 平台 `maxConcurrentEnvironments=3`（CG-50 settings） | 实测 | competitions settings |
| 7 | 本地已有赛马组先例：`engine-race-fusion` 计划（RaceGroup、异构分叉） | 文档 | `docs/plans/2026-12-09-engine-race-fusion.md` |
| 8 | 本场上下文压缩 64k 开启（上一场关闭、单请求涨到 1MB+） | 实测 | llm-usage |
| 9 | **并发安全核证通过，但存在 2 处并发阻断缺口**：`openaiProvider`、`solver.Arena`、`log.Logger` 无可变共享态，`RunIntent` 每次新建独立 `agentcore.Session`；**缺口①** `solveOne` 硬限直接 `os.Exit(1)` 会误杀其余活跃路并泄漏其环境；**缺口②** `RunIntent` 未设 `Options.WorkingDir`，并发路共享 cwd 会互写覆盖 PoC/脚本 | 代码核证（审计完成） | `third_party/norma/llm/openai.go`、`retry.go`、`agentcore/agentcore.go`、`worker/core.go`、`worker/solver.go` |

## 提案清单（按 Grill 3 轮拍板修订）

### P0-0 启动孤儿环境回收 + `409 environment_limit` 防误终结（新增，最高优先）

- 问题：硬限 `os.Exit(1)` 或容器重启会跳过 `defer Close()`，在平台侧遗留孤儿环境；
  重启后 `Run()` 不清理孤儿，3 槽占满后 `409 environment_limit` 被当成「跳过本题」，
  循环几秒内跳过剩余 44 题并调用 `Finish()` 提前杀死整个 4h attempt（证据 1/2）。
- 内容：
  1. **启动清道夫**：`Run()` 首次拉完题单后，扫描 `container_status` 处于活跃/挂起态
     且未完成的题目，主动调 `Close()` 回收重启前遗留的孤儿环境（记 `event=environment.reaped`）。
  2. **`409` 退避重入队 + 降并发**：`startEnvironment` 遇 `409 environment_limit` 不再永久跳过，
     改为把该题放回队列尾部 + 短退避（15–30s）；连续撞限时临时降 1 路并发并尝试重新扫描回收孤儿。
  3. **禁止误调 `Finish()`**：若本轮大部分未完成题因 `environment_limit` 未能执行，禁止直接调用
     `Channel.Finish()` 提前终结 attempt（退避重试直至预算耗尽或槽位恢复）。
- 落点：`worker/solver.go`（启动回收 + `409` 处理 + `Finish` 前置门禁）。
- 验收：单测覆盖「启动存在 3 个遗留活跃环境 → 回收后正常解题」「全员 409 不得调 Finish」。

### P0-1 并发 worker pool（3 路）+ 单路硬限隔离 + 工作目录隔离 + 双预算门禁

- 内容：
  1. **N 路并发池**：`SolverSupervisor.Run` 串行 for-loop 改为 N 路并发
     （`N = min(平台上限, 配置值)`，默认 3，`CTF_WORKER_CONCURRENCY` 覆盖），按 `UniqueCode`
     去重认领；每条日志带 `lane=N` 区分路号。
  2. **单路硬限隔离（消除 `os.Exit(1)` 连坐）**：取消单路触发硬限即 `os.Exit(1)`；
     soft deadline + Settlement 后若某路仍卡死不返回，放弃该路（标记 lane 受损、有效并发减 1、
     后台尽力 `Close` 该题环境），**仅当全部路均卡死时才 `os.Exit(1)`** 交由平台重启容器。
  3. **工作目录隔离与每轮清理**：`CoreConfig` / `RunIntent` 透传 `agentcore.Options.WorkingDir`，
     每题分配独立目录（如 `work/<code>/`），与 `handouts/<code>/` 配合；每题每轮结束后清理
     `work/<code>/` 防止 50 题并发跑满容器磁盘。
  4. **墙钟 + Token 双门禁**：墙钟剩余为并行共享（不原子预留，剩余 < 当前轮软限不开新题）；
     新增 attempt 级总 token 软上限（`CTF_WORKER_TOKEN_BUDGET`，默认 0 不限，>0 时原子累加
     各路 `res.Usage`，超限后不再开新题并正常收尾）。
- 落点：`worker/solver.go`、`worker/core.go`、`worker/solver_env.go`。
- 验收：并发用例（2–3 路同时解多题、工作目录互不串写、单路卡死不杀其余路、token 软上限生效、
  `go test -race` 零数据竞争）；三包回归全绿；容器冒烟含并发场景。

### P0-2 两段式优雅软限（`MaxDuration` + `Settlement`）+ 轻量跨轮接力 + 二轮可选模型路由

- 内容：
  1. **原生 `MaxDuration` + `Settlement` 优雅收尾**：利用 `norma` 原生
     `agentcore.Options.MaxDuration` 与 `Settlement`（回合边界切入收尾提示、禁止再跑耗时工具、
     强制整理并提交最佳候选/PoC），替代纯 `context.WithTimeout` 中途硬断；外层仍保留硬超时兜底。
  2. **按实测分布重标定两段时长**（证据 3：8/8 解出题均在 1.0–16.8m）：
     - **首轮快扫**：总软限 **18min**（15m 解题 + 3m Settlement），3 路并发 4h 内可覆盖完 50 题；
     - **扫尾补时**：总软限 **35min**（30m 解题 + 5m Settlement），均支持 `CTF_WORKER_*` env 覆盖。
  3. **轻量跨轮接力**：首轮未解出时，仅在内存保留「首轮 Settlement 摘要 + 已提交拒收原因列表」
     注入二轮 mandate，工作目录每轮结束即清理防爆盘，避免二轮从零重复摸索。
  4. **二轮可选模型路由（原 P2-2 合并）**：新增 `CTF_WORKER_SWEEP_MODEL`（可选）；未设时二轮沿用
     首轮模型，设置后二轮高价值题自动切更强模型（如 `deepseek-reasoner`），复用同一出口凭据与 BaseURL。
- 落点：`worker/core.go`（透传 `MaxDuration`/`Settlement`）、`worker/solver.go`、`worker/solver_env.go`。
- 验收：单测断言首轮/扫尾轮分别采用 18m/35m 与 Settlement 收尾、二轮 mandate 带入首轮摘要、
  设置 `CTF_WORKER_SWEEP_MODEL` 时二轮路由到对应 provider。

### P1-1 首轮全量 → 二轮按进度信号排序（替代失效的 `difficulty.level` / ≥2 黑名单）

- 问题：CG-50 全部 50 题 `difficulty.level=3` 且 `flexStr` 未解析对象；仅 2 轮架构下内存态
  「失败 ≥2 沉底」在扫尾轮永不触发（证据 4）。
- 内容：
  1. **首轮全量 + 进度打分**：首轮全量覆盖，每题结束后记录进度信号，用于扫尾轮降序排优：
     `部分 flag 槽已命中 > 交过接近成功的 PoC（如 exit_code 触发异常） > 打满首轮软限 > 早退（<5m 无进展） > 连续报错空耗`。
  2. **宽容解析补齐**：修 `platform/solver/solver.go` 的 `ChallengeStatus.UnmarshalJSON`，支持从
     `difficulty` JSON 对象提取 `level`（供非均匀题库兼容，不作为 CG-50 主调度依据）。
- 落点：`worker/solver.go`（进度记录与扫尾排序）、`platform/solver/solver.go`（`difficulty` 对象解析）。
- 验收：排序单测（覆盖 5 档进度信号排序）；`difficulty` 对象宽容解析单测。

### P1-2 PoC 题提交预算放宽 + 本地载荷去重 + 连续同 reason 止损

- 内容：
  1. **本地 payload SHA256 去重**：`SubmissionBudget` / `submit_flag` 记录本题已提交载荷哈希，
     重复提交相同载荷直接本地拦截返回提示，不发网络请求、不扣额度。
  2. **exit_code 语义自适应放宽**：最近一次判定 reason 含 `vul_exit_code` / `fix_exit_code` 时，
     提交 cap 从 8 放宽到 15。
  3. **连续同 reason 止损提示**：同一题连续 N 次（如 3 次）收到完全相同的非空拒收 `reason` 时，
     在工具结果中强提示模型切换思路/停止无效微调，收口放宽 cap 后的空转敞口。
- 落点：`worker/submit_budget.go`、`worker/submit_tool.go`。
- 验收：单测覆盖本地去重不发请求、exit_code 自适应扩 cap 8→15、连续同 reason 触发提示。

### P2-1 上下文压缩质量 A/B（实验）

- 内容：对同一题做「64k 压缩 ON vs OFF（或 128k）」对照实验，验证压缩是否丢失 PoC 关键细节（证据 8）。
- 落点：无代码；用 `CTF_WORKER_CONTEXT_WINDOW` 对照跑题。
- 验收：同题两跑的轨迹对比（解出与否 + token 消耗）。

### 平台侧（不在本仓库授权内，提 issue）

1. bootstrap 挂载文件含 token 核验（契约「剩余残留」⑥）；
2. sidecar 加 per-token 提交频控——worker 侧防线再多，平台一道闸门才是兜底；
3. 建议 solver 面 `/openapi/v1/challenges` 同步回 `type/category` 字段（participant 侧已有，solver 面当前不回）。

## 审计结论（2026-12-13 核证与 3 轮 Grill 收敛）

1. **证据 9（并发安全）— 已核证通过，但补齐 2 个阻断缺口**：`openaiProvider`（不可变 `Config` + 并发安全 `http.Client` + 共享 `limiter`）、`agentcore.NewSession`（每次 `RunIntent` 独立 `Session`/`tool.Manager`）、`solver.Arena` 均 goroutine 安全。必须同步修复 `solveOne` 的 `os.Exit(1)` 硬限连坐（改单路隔离降级）与缺失 `WorkingDir` 隔离（每题独立目录 + 每轮清理）。
2. **新增最高优先 P0-0**：实测 `report.json` 暴露 v3/v4 均因 3 个孤儿环境占满 `maxConcurrentEnvironments=3` 导致 `409` 秒跳 42–44 题并误调 `Finish()` 提前终结 attempt。P0-0 必须先于或随 P0-1 落地。
3. **预算并发记账与双门禁**：墙钟时间是并行共享资源，不需要原子预留；需要补的是 attempt 级总 token 软上限（原子累加）防 3 路并发失控烧钱。
4. **软限数值反推**：实测 8/8 解出题耗时 `1.0–16.8m`（中位 `5.0m`），原「0010 磨了 165m」系误读。首轮收紧为 **18min（15m + 3m Settlement）**，扫尾轮 **35min（30m + 5m Settlement）**，并合入轻量跨轮接力与 `CTF_WORKER_SWEEP_MODEL` 可选强模型路由。
5. **P1-1 纠偏**：CG-50 全员 `difficulty.level=3` 且两轮下「失败 ≥2」永不触发，改为「首轮全量 + 进度信号驱动二轮排序」，同时补齐 `difficulty` JSON 对象解析。
6. **P1-2 敞口收口**：放宽 PoC cap（8→15）配合「本地 payload SHA256 去重 + 连续 3 次同 reason 止损提示」，避免重复载荷或死循环消耗额度。

## 授权边界

本文为审计与 Grill 收敛后的提案结论，不含任何代码改动。下一步需另立正式实施计划卡并获批后再实施；
本地 commit / push / 镜像上传 / 连通性测试 / 线上 attempt 逐项单独授权。
