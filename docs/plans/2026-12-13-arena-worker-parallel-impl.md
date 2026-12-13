# Arena worker 并发多路与调度优化实施计划

状态：**阶段 A–E 已实施并通过 `-race` 验证**（2026-12-13；阶段 F 文档已同步、本地镜像构建与阶段 G 线上校准待按需执行）。
前置基线：[arena-hardening-presets](2026-12-13-arena-hardening-presets.md) A–F 与 v5 镜像官方 8 阶段连通性已全 PASS，本计划叠在其上继续，不回滚。

**目标**：按 P0-0 → P0-1 → P0-2 → P1-1 → P1-2 顺序落地 Arena solver 模式的并发多路、孤儿环境清理、
优雅收尾、跨轮接力与进度优先调度，消除 v4「3 槽孤儿占满 → 409 秒跳 44 题 → 误调 Finish」事故链，
提升 CG-50 实际覆盖率与期望解出数。

**不做事项**：不动 A6 re-exec 安全链路；不动 stdio/http 分支与模式分流条件；不改 `server/`、`agent/`、
前端、`db/`、`third_party/norma/`（原生已具备 `WorkingDir`/`MaxDuration`/`Settlement`）；
不重建冻结底座镜像；不改平台侧（提 issue 清单见提案）；本地 commit/push、镜像上传、连通性测试、
线上 attempt 重跑均不在本计划默认授权内。

## 实施项分解

- [x] **阶段 A（P0-0）：启动孤儿环境回收 + `409` 防误终结**（最高优先）
  - A1 **启动清道夫**：`SolverSupervisor.Run` 首次 `ChallengeList` 成功后，扫描所有 `!ch.IsCompleted` 且
    `ContainerStatus` 为活跃/挂起态（非空且非 `closed`/`stopped`/`canceled`/`succeeded`/`failed`）的题目，
    逐一调用 `reapEnvironment` 主动 `Close()` 回收重启前遗留孤儿环境（记 `event=environment.reaped`）。
  - A2 **`409 environment_limit` 退避重入队 + 临时降并发**：`startEnvironment` 返回明确哨兵错误
    `errEnvLimit`（不再返回 `(false, nil)` 静默跳过）；调度器将本题放回队列尾部并等待退避（15–30s，
    测试可注入短间隔）；连续撞限（如 ≥2 次）时触发一次孤儿重扫，并临时将有效并发上限减 1（最低为 1）。
  - A3 **禁止 `409` 占主导时误调 `Finish()`**：追踪本轮 `skippedByEnvLimit` 计数；若队列因全员撞限排空
    （未完成题中多数因 `errEnvLimit` 未能执行）且墙钟预算未耗尽，**禁止调用 `Channel.Finish()`**，
    改为退避重拉题单继续尝试，直到预算耗尽或槽位恢复。

- [x] **阶段 B（P0-1）：3 路并发 worker pool + 单路硬限隔离 + 工作目录隔离 + 双预算门禁**
  - B1 **并发调度池**：`SolverSupervisor.Run` 串行 for-loop 改为共享任务队列 + N 路 worker goroutine
    （`N = cfg.Concurrency`，缺省 3，单题限定 `cfg.Challenge != ""` 时强制为 1），按 `UniqueCode`
    去重认领；每路日志统一带 `lane=%d` 字段。
  - B2 **单路硬限隔离（消除 `os.Exit(1)` 连坐）**：取消单路触发硬限即 `os.Exit(1)`。每路在软限 +
    Settlement 结束后保留外层硬超时（如软限 ×1.6）；若到点 `RunIntent` 仍未返回：
    1) 记录 `event=challenge.lane_hung lane=%d code=%q`；
    2) 放弃该路（不阻塞其他路，有效并发减 1，后台 goroutine 尽力调 `reapEnvironment` 关环境）；
    3) 仅当**全部活跃路均陷入卡死**时才执行 `os.Exit(1)` 交由平台重启容器。
  - B3 **按题隔离 `WorkingDir` 与每轮清理**：`CoreConfig` 新增 `WorkingDir string`，透传到
    `agentcore.Options.WorkingDir`；`solveOne` 为每题分配独立工作目录（如 `filepath.Join(workRoot, code)`，
    测试可注入临时目录），并在 `solveOne` 结束 `defer` 中 `os.RemoveAll` 清理防 50 题并发爆盘。
    （`handouts/<code>/` 仍保持按题独立目录，提示词中写清绝对/相对路径。）
  - B4 **墙钟 + Token 双门禁**：
    - 墙钟门禁保持并行共享（不原子预留，剩余 `< 当前轮软限` 不开新题）；
    - 新增 `SolverSupervisorConfig.TokenBudget int64`（`CTF_WORKER_TOKEN_BUDGET`，默认 0 不限），
      用 `atomic.Int64` 累加各路 `res.Usage.InputTokens + res.Usage.OutputTokens`，达到软上限时
      记 `event=token_budget.exhausted` 并停止派发新题、等在途路收尾后正常 `Finish()`。

- [x] **阶段 C（P0-2）：`MaxDuration` + `Settlement` 优雅收尾 + 两段重标定 + 轻量跨轮接力 + 二轮模型路由**
  - C1 **原生优雅收尾**：`CoreConfig` 新增 `MaxDuration time.Duration` 与 `Settlement *harness.Settlement`，
    透传到 `agentcore.Options`。`solveOne` 将本轮软限拆为「解题时长 + 收尾时长」：
    - `MaxDuration` 设为解题时长；
    - `Settlement` 配置 `MaxTurns: 2`、`DisabledTools: []string{"Bash", "Write", "Edit", "MultiEdit", "Sleep"}`
      （保留 `submit_flag` 与只读工具），Prompt 要求模型立即提交当前最佳候选/PoC 并输出结构化复盘摘要
      （已验证思路、已排除方向、最接近的突破口）；
    - 外层 `loopCtx` 仍设总软限超时（解题 + 收尾 + 小余量）作为兜底。
  - C2 **两段时长重标定**（基于实测 8/8 解出题 ≤16.8m）：
    - 更新 `platform/solver/preset.go`：`CyberArenaPreset.ChallengeSoftDeadline = 18 * time.Minute`
      （15m 解题 + 3m Settlement），新增 `SweepSoftDeadline = 35 * time.Minute`（30m 解题 + 5m Settlement）；
      `GenericPreset` 对应 18m / 30m；均支持 env 覆盖。
  - C3 **轻量跨轮接力**：内存态 `attemptNotes map[string]roundNote`（mutex 保护），首轮未解出时记录
    `Summary`（截断至 ≤2000 runes）与 `RejectReasons []string`（去重 ≤8 条）；二轮 `buildSolverMandate`
    自动附加「Previous round findings & rejected attempts」段落，避免二轮从零重跑，且不保留首轮大文件。
  - C4 **二轮可选模型路由（原 P2-2 合并）**：`SolverSupervisorConfig` 新增可选 `SweepProvider llm.Provider`；
    `cmd/ctftutor-worker/solver_mode.go` 读取 `CTF_WORKER_SWEEP_MODEL`，非空时复用同一 `BaseURL`/`APIKey`/`Mode`
    构造第二份 `Provider` 供扫尾轮使用，为空则沿用首轮 `Provider`。

- [x] **阶段 D（P1-1）：进度信号驱动二轮排序 + `difficulty` 对象宽容解析**
  - D1 **首轮进度打分与二轮排序**：每题首轮结束记录 `progressTier`（内存态）：
    - Tier 4：`CorrectFlagCount > 0 && !IsCompleted`（部分 flag 槽已命中）
    - Tier 3：提交过 PoC/候选且收到非空判定进展（如 `vul_exit_code` 异常退出码）
    - Tier 2：打满首轮软限（`deadline` 触发，说明仍在推进）
    - Tier 1：正常早退（未打满软限、无报错但未解出）
    - Tier 0：连续运行期报错 / `start` 多次失败空耗
    二轮扫尾按 `progressTier` 降序排列（同档保持原序），优先把 35m 补时与强模型给最接近解出的题。
  - D2 **`difficulty` 对象宽容解析**：修 `platform/solver/solver.go` 的 `ChallengeStatus.UnmarshalJSON`，
    当 `difficulty` 为 JSON 对象（如 `{"b":0,"a":0,"level":3}`）时提取 `level` 转字符串（同时保留纯字符串/数字兼容），
    不再静默丢为空串。

- [x] **阶段 E（P1-2）：PoC 提交预算放宽 + 本地载荷去重 + 连续同 reason 止损**
  - E1 **本地 payload SHA256 去重**：`SubmissionBudget` 新增 `CheckDuplicate(payload string) bool` / `RecordPayload(payload string)`
    （或在 `SubmitFlagTool` 内与 `SubmissionBudget` 协同）：同一题重复提交完全相同的 `flag`/`value`（trim 后哈希相同）
    直接本地拦截返回提示，不发网络请求、不占额度。
  - E2 **`exit_code` 语义自适应扩 cap**：`SubmissionBudget` 支持单向扩容 `ExpandCap(newCap int)`（只增不减，mutex 保护）；
    `SubmitFlagTool` 检测到平台 `out.Message` 含 `vul_exit_code` 或 `fix_exit_code` 时，将本题 cap 从 8 扩到
    `PoCSubmitCap`（默认 15，`CTF_WORKER_POC_SUBMIT_CAP` 覆盖）。
  - E3 **连续同 `reason` 止损提示**：`SubmitFlagTool` 追踪连续收到完全相同非空拒收 `out.Message` 的次数；
    连续 ≥3 次相同时，在工具返回文案中附加明确警告（要求停止无效微调、检查崩溃条件或换方向）。

- [ ] **阶段 F（文档 + 镜像本地验收）**
  - 同步 [docs/arena-image-contract.md](../arena-image-contract.md)（新增 env 表、预设表更新、新日志事件 `lane=` / `challenge.lane_hung` / `token_budget.exhausted` / `submit.local_dup`）、
    [docs/architecture.md](../architecture.md)、`.context/PROJECT_STATE.md`（保持 ≤4KB）。
  - 跑 `node scripts/check-docs.mjs` PASS。
  - 跑全量单测与竞态检测：`go test -race ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1`。
  - 本地构建新镜像 tag（如 `ctftutor-arena-worker:stage-parallel`）并跑 fake_arena 并发冒烟（3 路并发 + 孤儿回收 + Settlement + 扫尾），确认退出码 0、日志无 token/flag 明文。

- [ ] **阶段 G（线上校准，单独拍板）**
  - 上传新镜像 → 官方 8 阶段连通性测试 → 决定是否重跑 CG-50 attempt 及 P2-1 上下文压缩 A/B。

## 新增环境变量清单（不进模式分流，非法值 `exit 2`）

| 变量 | 含义 | 缺省（cyber-arena / generic） |
|---|---|---|
| `CTF_WORKER_CONCURRENCY` | 并发路数（单题限定模式强制 1） | `3` / `2` |
| `CTF_WORKER_CHALLENGE_DEADLINE_MS` | 首轮单题总软限（已有变量，调优缺省值） | `18min` / `18min` |
| `CTF_WORKER_SWEEP_DEADLINE_MS` | 扫尾轮单题总软限 | `35min` / `30min` |
| `CTF_WORKER_SETTLEMENT_MS` | 收尾阶段预算（0=禁用 Settlement；默认按轮次 3m/5m） | `3min`（首轮）/ `5min`（扫尾） |
| `CTF_WORKER_TOKEN_BUDGET` | attempt 级总 token 软上限（`0` = 不限） | `0` / `0` |
| `CTF_WORKER_SWEEP_MODEL` | 扫尾轮可选模型名（空 = 沿用首轮模型） | 空 / 空 |
| `CTF_WORKER_POC_SUBMIT_CAP` | 命中 `exit_code` 语义时的自适应提交上限 | `15` / `10` |

## 阶段表

| 阶段 | 依赖 / 负责人 | 产物 / 验证 | 人工或授权门槛 | 审查 |
|---|---|---|---|---|
| A（P0-0） | 基线树 / 实现 Agent | 孤儿启动回收单测、409 重入队+降并发+禁 Finish 单测 | 无 | 自审 + 竞态检查 |
| B（P0-1） | A / 实现 Agent | 3 路并发单测、WorkingDir 隔离与清理、单路卡死不连坐、token 软上限、`go test -race` | 无 | 同上 |
| C（P0-2） | B / 实现 Agent | `MaxDuration`+`Settlement` 单测、18m/35m 分段、二轮接力 mandate、`SWEEP_MODEL` 路由 | 无 | 同上 |
| D+E（P1-1/2） | C / 实现 Agent | 5 档进度排序、`difficulty` 对象解析、SHA256 本地去重、exit_code 扩 cap、连续同 reason 提示 | 无 | 同上 |
| F 契约镜像 | D+E / 实现 Agent | 契约/架构/热状态同步、`check-docs` PASS、本地构建 `stage-parallel` + 并发容器冒烟 | 本地构建（授权内）；**上传/连通性/重跑不在内** | 最终复核 |
| G 线上校准 | F / 主 Agent | 镜像上传、官方 8 阶段连通性、CG-50 重跑 / P2-1 实验 | **逐项单独拍板** | — |

## 验收（一条目标一条可判定证据）

1. **孤儿回收与 409 门禁（P0-0）**：fake solver 预设 3 个活跃遗留环境，启动后被全部 `Close()` 并记 `environment.reaped`；全员持续返回 `409 environment_limit` 时，断言 `Finish()` 调用次数为 0。
2. **并发池与隔离（P0-1）**：3 路并发解 6 题，断言同时活跃环境数峰值 ≥2 且 ≤3、无重复认领、每题在各自独立 `WorkingDir` 写同名文件互不覆盖且结束后目录已清理；注入 1 路永不返回的 fake provider 触发硬超时，断言其余 2 路照常完成（进程不退出），全路卡死才触发 `hardkill` 钩子。
3. **双预算门禁（P0-1）**：设 `TokenBudget=1000`，前两题累计超限后第三题不被派发且正常 `Finish()`；墙钟剩余不足软限时不开新题。
4. **优雅收尾与跨轮接力（P0-2）**：短 `MaxDuration` 下验证 `Settlement` 被触发且 `Bash` 被隐藏、`submit_flag` 仍可用；首轮未解出题的摘要与拒收 reason 出现在二轮 mandate 中；配置 `CTF_WORKER_SWEEP_MODEL` 时二轮请求命中新模型名。
5. **调度与解析（P1-1）**：构造 5 档首轮结果题单，断言二轮派发顺序严格按 Tier 4→0 降序；`difficulty: {"b":0,"a":0,"level":3}` 解析出 `"3"`。
6. **PoC 提交预算（P1-2）**：同一 payload 二次提交被本地拦截（fake channel 收到次数为 1、额度不扣）；收到 `vul_exit_code=0` 后 cap 扩到 15；连续 3 次相同拒收 reason 返回文案含转向警告。
7. **竞态与回归**：`go test -race ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1` 全绿；仅设新增 `CTF_WORKER_*` 变量不触发 solver 模式（分流零回归）；容器并发冒烟退出码 0 且日志无凭据/flag 明文；`node scripts/check-docs.mjs` PASS。

## 文件清单

- **必改**：`worker/solver.go`、`worker/solver_test.go`、`worker/core.go`、`worker/core_test.go`、`worker/solver_env.go`、`worker/solver_env_test.go`、`worker/submit_budget.go`、`worker/submit_tool.go`、`worker/submit_tool_test.go`、`platform/solver/preset.go`、`platform/solver/solver.go`、`platform/solver/arena_test.go`、`cmd/ctftutor-worker/solver_mode.go`、`cmd/ctftutor-worker/solver_mode_test.go`、`docs/arena-image-contract.md`、`docs/architecture.md`、`.context/PROJECT_STATE.md`。
- **附带最小修补**：`third_party/norma/harness/streaming.go` + `tools.go`（3 行竞态修复：`streamExec` 启动工具 goroutine 前捕获 `toolCtx` 值传递，消除 `MaxDuration` 到点触发 Settlement 修改 `l.toolCtx` 时被 `go test -race` 捕获的数据竞争）。

## 工作区 / 授权 / 回滚

- 在仓库根主树当前分支直接开发，不建 worktree。
- 授权内（批复本计划后）：阶段 A–E 代码与单测 + 阶段 F 文档与本地镜像构建/冒烟。
- **不在授权内（逐项单独确认）**：本地 commit/push、镜像上传、官方连通性测试、线上 CG-50 重跑。
- 回滚：纯代码与配置改动，`git revert` 即回；本地镜像用新 tag `stage-parallel`，不影响已验证的 v5 镜像。

## 开工授权待确认

| 项 | 推荐 | 不批准时的替代 |
|---|---|---|
| 批准按阶段 A→F 实施（代码 + `-race` 单测 + 文档 + 本地镜像冒烟） | 批准 | 指定裁剪阶段（如先只做 A+B） |
| 本地 commit（每阶段一提交） | 暂不自动提交，交付工作树由用户核验 | 授权每阶段一提交 |
| 阶段 G（镜像上传 + 官方连通性 + 线上重跑） | 等 F 验收后单独拍板 | 仅本地冒烟，不消耗平台配额 |

## 新会话 Prompt

> 在 CTFTutor 读取 `docs/plans/2026-12-13-arena-worker-parallel-impl.md` 与 `docs/arena-image-contract.md`。
> 按阶段 A→B→C→D+E→F 顺序实施（G 等单独拍板）：先 P0-0（启动孤儿清理 + 409 退避重入队/降并发/禁误调 Finish），
> 再 P0-1（3 路并发池 + 单路硬限隔离 + WorkingDir 隔离与清理 + 墙钟/Token 双门禁），再 P0-2（norma 原生
> MaxDuration+Settlement 优雅收尾 + 18m/35m 分段 + 轻量跨轮接力 + CTF_WORKER_SWEEP_MODEL 二轮路由），
> 再 P1-1/P1-2（5 档进度信号排序 + difficulty 对象解析 + 本地 SHA256 去重/exit_code 扩 cap/连续同 reason 止损），
> 最后同步契约与本地并发冒烟。每阶段跑 `go test -race` 回归，改动严格限于文件清单；未经授权不 commit/push/上传镜像/跑线上。
