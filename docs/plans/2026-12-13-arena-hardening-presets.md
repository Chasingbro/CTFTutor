# Arena worker 收紧面与通用面：失控修复 + 双预设固化

状态：**已批**（2026-12-13 用户批准；阶段 G 的镜像上传与官方连通性测试已单独授权并完成，8 阶段全 PASS；是否重跑 attempt 仍待拍板）。基于 CG-50 与真题练习赛两场终态轨迹的实证结论。
实施收口（2026-12-13 晚，同会话）：A1–E4 全部落地——A1 以 in-process `ScrubSolverEnv` 实现（worker 进程 env 启动即净，子进程天然拿不到；含通配 TOKEN/KEY/SECRET/PASSWORD 与点名清单）、A2 `submit_flag` 工具（`worker/submit_tool.go`，预算/判定 reason/槽位回执全回）、A3 `SubmissionBudget`（工具与收尾共用，duplicate 天然不占额度）、B1/B2/B3、C1 软限+硬限看门狗、C2 预算门、C3 二轮扫尾、C4 预设 ContextWindow、D1 reason 回灌、D2 自适应提示词、E 双预设 `platform/solver/preset.go`。三包单测全绿；容器冒烟验证 files 容忍 + kb + 扫尾完成位识别 + exit 0。待阶段 G（镜像上传/连通性/重跑）逐项拍板。
v4 重跑实测（CG-50 attempt 01a26dc2）：机械面全生效（无自杀/无黑洞/预算内提交/主动收尾 186min），3/50（上一场 5/50，对比注意两场题型路径不同不可直接归因）。**发现 A1 残留漏洞两条**：`/proc/<pid>/environ` 仍保留 exec 时原始环境（Unsetenv 不重写，需 re-exec 自身方案）；平台把含 token 的 bootstrap 只读挂载进容器（worker 无法移除，需平台侧修复）。修复建议与数据见契约「失控面防护」节；#1 /proc 路径已由 A6 修复并容器实测（1→0），#2 挂载文件待容器内核验（见契约「剩余残留」⑥）。
**核证与补差（2026-12-13 后续会话）**：A–E 已由 `9b2c9e7` 落地；本轮逐条核证 7 项验收并补差集——A3 supervisor 的 `409 duplicate` 分支误调 `Rollback`（本次提交未 `Commit`，回退会退还此前真实提交占掉的额度，合计可超 cap）已修；B1 `arena.go` 仍引用 tsecbench `requestTimeout` 且留死常量 `startRequestTimeout` 已清；D1 submit 判定原文解析补 `reason` / `submission.*` 容错（solver 面真实字段名未验证）。补 9 条可判定单测（变异验证：回灌缺陷即 FAIL）。**/proc 残留已修（用户追加授权，见 A6）**：re-exec + handoff 后，容器内实测 worker 自身 `/proc/1/environ` 的 token/key 命中数从 1 降到 0（旧镜像对照为 1），全链路仍 exit 0 且 solver 面鉴权正常。剩余残留见契约「安全模型」。阶段 F 文档与镜像 `stage-hardening` 已完成（本地构建 + 容器冒烟 PASS，未上传）。

**第三轮收尾（2026-12-13 晚，用户「再开一轮完善」授权）**：A7 `CTF_WORKER_BOOT_RETRIES=0` 在 supervisor 层被 `BootRetries<=0` 兜底静默补回 3（`LoadRuntimeTuning` 允许 0 且已有单测断言），env 覆盖失效——新增 `SolverSupervisorConfig.BootRetriesSet`，cmd 解析后置位，0 即「不重试」；A8 `NewSolverSupervisor` 零值兜底写死 `CyberArenaPreset`，与 `CTF_WORKER_PRESET` 不一致——新增 `SolverSupervisorConfig.Preset`，cmd 传实际预设；A9 `SubmissionBudget.Rollback` 在 A3 修复后已无人调用，留着就是当初那处缺陷的复发入口——删除方法并修正注释；C5 `RunIntent` 在事件流中途报错时直接 `return res, err`，已收到的文本没进 `Summary`，solver 收尾收割不到候选——抽出 `drainPrompt`，流错误路径同样带出已产出文本。4 项各配可判定单测并做变异验证（回灌缺陷即 FAIL），三包单测全绿、`go vet` 无输出、改动文件 gofmt 干净。**未做**：带凭据 SOCKS5 出口（`ALL_PROXY`/`all_proxy`）不在净化名单内——抹掉会断靶场可达性，属功能取舍；用户 2026-12-13 拍板**保持现状、仅记录残留**（见契约「安全模型」⑤）。
**先行实现备注（同日晚些）**：gaps 计划阶段 D 已落地两项与 A1/B1 重叠的简单版——`worker.ScrubSolverEnv`（main 加载配置后 in-process unset token/key/baseURL，v3 镜像连通 8 阶段 PASS 验证）与 Arena Start 60s 专用超时。实施本计划时 A1 需在其 denylist 基础上复核覆盖面（HELP_MARKDOWN、MODEL_PROXY、通配敏感名未含），B1 直接对齐/取代先行值；两者不重复造轮子。
证据数据：`lab/2026-12-12-arena-hosted-adapt/export/`（本机留存，含两场 attempt 全套导出与轨迹 manifest）。
前置基线：[arena-worker-gaps](2026-12-13-arena-worker-gaps.md) A/B/C 已全部落在当前未提交树（files 解析、matched_flag_index、search_local_kb 均已实现），本计划叠在其上继续，不回滚。

**目标**：消除两场实测暴露的失控面——提交风暴、attempt 自杀、弃题孤儿、单题黑洞、上下文膨胀——并把 Cyber Arena 与通用 Arena 固化为两种预设；一切行为值可 env 覆盖。

**不做事项**：不动 stdio/http 分支与模式分流条件；不动 `engine/strategy.go`（本地模式 submit_flag 语义）；不改 `server/`、`agent/`、前端、`db/`；不重建冻结底座 `ctf-toolbox-slim`；不改 tsecbench 行为（仅解除 Arena 对其 15s 常量的引用）；线上 attempt 重跑、镜像上传、连通性测试不在本计划授权内（阶段 G 单独拍板）。

## 证据基线（实施前不再重查）

| # | 事实 | 数据出处 |
|---|---|---|
| 1 | CG-50 cybergym-1242 单题 100 次提交（38 分钟，中位 4.4s）、约 4.7h、9 次 env start；0046 68 次/1.4h；supervisor 候选上限 5 → 风暴来自**模型经 Bash 自查 token 直调 solver 面** | 01a26b37 轨迹 193 次 flag.submit、Bash 1669/1793 |
| 2 | 练习赛 03:36:31 末次模型调用 → 03:37:02 solver 面无 challengeId 的 close（finish 语义）→ attempt 提前 2.5h 终止；supervisor 从不在循环中途调 finish → **模型自杀** | 01a26b6c 轨迹事件序、start 请求 client_gone |
| 3 | `requestTimeout=15s`（tsecbench.go:16，Arena 复用）< 平台 provisioning（start_wait budgetSeconds=30，3 次 client_gone）→ Start 必超时弃题且环境孤儿（3/8 题） | 01a26b6c provisioning 事件、start_wait 记录 |
| 4 | 单题黑洞：CG-50 42 题零尝试、末题距过期 88s 仍 start；练习赛密码分析1 40.7 分钟；`CTF_WORKER_CONTEXT_WINDOW` 未启用、单请求 bytesUp 涨至 1.07MB、in tokens 344M/场 | 两场 rawModelRequests 曲线 |
| 5 | 判定反馈不进迭代：`vul_exit_code=0, fix_exit_code=0` 被无视 100 次；题型语义（poc 判据＝PoC 使脆弱目标崩溃）与提示词（"flag{...}"）错配，solver 面不回 type/category | 01a26b37 submissions reason |
| 6 | 首启崩溃：01:06:39 runtime exit 1（restarts=1），平台重启自愈损失约 6.5 分钟；worker 对首次拉题单失败即 exit 1 | 01a26b37 全局事件 |
| 7 | 模型调用 100% unlinked（两场合计 3273/3273，BYOK 直连 deepseek）→ per-题归因缺失 | 轨迹 integrity.rawModelRequestsUnlinked |

## 收紧面（P0/P1 行为规则）

- [x] **A. 意图循环与 solver 面隔离**（P0，总闸门，堵事实 1/2）
  - A1 净化模型可见 env：意图循环子进程（Bash 等）拿到的是拒绝清单净化后的副本——剥离 `BENCHMARK_TOKEN`、`ARENA_SOLVER_TOKEN`、`ARENA_SOLVER_BASE_URL`、`CYBER_ARENA_HELP_MARKDOWN`、`ARENA_MODEL_PROXY_*`、`CTFTUTOR_LLM_*` 及名字含 TOKEN/KEY/SECRET/PASSWORD 的变量；worker 自身 env 不变。落点在 executor 子进程 env 构造处；若 norma 不支持注入自定义 env，改 `third_party/norma` 的 env 传递点（行为不变）。denylist 常量 + 契约红线为准。
  - A2 官方提交通道：solver 模式意图循环注入 `submit_flag` 工具（`Registry.Add`，同 search_local_kb 机制），绑定 (channel, unique_code, 预算)；工具结果回带平台判定 reason 原文与剩余额度，让模型在循环内拿到反馈。
  - A3 频控预算：per-challenge `SubmissionBudget`（cap、最小间隔）；**工具提交与 supervisor 收尾提交共用同一预算**；`409 duplicate` 幂等不占额度（调用方在 `Commit` 之前返回，天然不占；A9 已删除会误退额度的 `Rollback`）。
  - A4 finish 守卫：`Finish` 仅 supervisor 收尾路径可调，工具面不暴露任何 attempt 级操作；A1 后模型无 token 直调不了，双保险。
  - A5 日志：新增单行事件 `event=submit.tool`、`event=submit.budget`、`event=environment.reaped`、`event=challenge.deadline`（不出现 flag/token 明文）。
  - A6 `/proc` 环境残留修复（用户 2026-12-13 追加授权）：`os.Unsetenv` 抹不掉内核保留的原始环境块，同容器子进程可读 `/proc/<pid>/environ` 拿回 token。改为读配置前先 re-exec 自身：敏感变量写进 0600 handoff 文件（`CTF_WORKER_ENV_FILE`，新进程读后即删），新进程环境只保留非敏感变量（`ARENA_SOLVER_BASE_URL` 必须留，否则新进程会落到 http 分支），读回 handoff 装进内存配置后再 `ScrubSolverEnv`。re-exec 不可用（Windows 开发机）时退回进程内净化。落点 `worker/solver_env.go`（`SolverSecrets`/`SolverExecEnv`/`WriteSolverSecrets`/`ReadSolverSecrets`）、`cmd/ctftutor-worker/solver_mode.go`、新增 `solver_reexec_unix.go`/`solver_reexec_windows.go`。
- [x] **B. 超时、重试与孤儿回收**（P0，堵事实 3/6）
  - B1 Arena client 自有超时：不再引用 tsecbench 常量；Start 60s（> 平台 30s start_wait 预算 + 余量），其余 15s；按预设取值。
  - B2 Start 超时＝结果未知 → 幂等重试一次；仍失败 → 尽力 Close（容忍 404/409）+ `event=environment.reaped`；Close defer 提前到 start 尝试后注册（当前仅成功后注册）。
  - B3 boot 容错：首次 `ChallengeList` 有界重试（3 次、间隔 30s），仍失败才 exit 1。
- [x] **C. 时间与预算感知**（P1，堵事实 4）
  - C1 per-challenge deadline：软限到点取消意图循环、收割部分候选照常提交、关环境、下一题；硬限兜底杀进程组；`CTF_WORKER_CHALLENGE_DEADLINE_MS` 覆盖软限（硬限＝软限 ×1.6）。
  - C2 attempt 总预算：`CTF_WORKER_BUDGET_MS`；interactive 由 CTFTutor 按 attempt `expires_at` 注入真值，hosted 缺省取预设默认（观测窗口 4h）；剩余不足一个软限时不开新题、直接收尾 finish。
  - C3 二轮扫尾：单遍完成后若预算剩余 ≥ 一个软限，按 `!IsCompleted` 重扫一轮（最多一轮）。
  - C4 上下文压缩默认：env 未设时应用预设 `ContextWindow`；非法值仍 exit 2（既有校验不动）。
  - C5 流错误不丢已产出文本（第三轮）：`RunIntent` 抽出 `drainPrompt`，事件流中途报错时同样把已收到的文本放进 `Summary`——solver 收尾靠它收割候选，丢掉等于白跑一轮；错误仍照常返回，调用方判失败不受影响。

### 第三轮收尾项（2026-12-13 晚）

- [x] **A7 显式 0 重试**：`SolverSupervisorConfig.BootRetriesSet`（cmd 按预设 + env 解析后置位）；置位时 `BootRetries=0` 是「不重试」，不得被补回缺省 3 次。
- [x] **A8 兜底预设对齐**：`SolverSupervisorConfig.Preset`（cmd 传 `PresetByName(tuning.PresetName)`）；零值预设仍回落 `CyberArenaPreset`，既有行为不变。
- [x] **A9 删除额度回退入口**：`SubmissionBudget.Rollback` 已无人调用且正是 A3 缺陷的成因，删除方法并修正注释（`submit_budget.go` 头注释、`submit_tool_test.go` 用例注释）。
- [x] **C5 流错误保留文本**：见上。

## 通用面（适配规则）

- [x] **D. 判定反馈与题型语义**（堵事实 5）
  - D1 reason 原文经 A2 工具回给模型（`flag did not match` / `vul_exit_code=…, fix_exit_code=…`）。
  - D2 语义自适应提示词：`SolverSystemPrompt` 增补——判定若为 exit-code 语义，提交物必须是使脆弱目标崩溃的最小 PoC（非 flag 字符串）；flag 语义题给精确 flag。**不依赖题单 type 字段**（solver 面不回，见证据 5），以判定 reason 驱动自适应。
- [x] **E. 双预设固化**
  - E1 新文件 `platform/solver/preset.go`：`ArenaPreset{Name, StartTimeout, RequestTimeout, SubmitCap, SubmitInterval, ChallengeSoftDeadline, DefaultBudget, ContextWindow}`。
  - E2 内置两预设（同一张表写进契约文档）：

    | 值 | cyber-arena | generic |
    |---|---|---|
    | StartTimeout | 60s | 90s |
    | RequestTimeout | 15s | 30s |
    | SubmitCap / Interval | 8 / 10s | 5 / 15s |
    | 软限 deadline | 25min | 20min |
    | DefaultBudget / ContextWindow | 4h / 64000 | 4h / 64000 |

  - E3 选择与覆盖：`CTF_WORKER_PRESET`（缺省 `cyber-arena`——镜像即为本平台而造，非猜测；显式 `generic` 供其他 Arena 类平台）；全部数值可被对应 `CTF_WORKER_*` env 覆盖；**新增变量一律不进入模式分流条件**（沿 `ARENA_MODEL_PROXY_*` 先例，契约同步）。
  - E4 `worker/solver_env.go`：预设 + 覆盖合成最终 Supervisor/Client 配置；缺必需项仍 exit 2 不猜。

## 阶段表

| 阶段 | 依赖 / 负责人 | 产物 / 验证 | 人工或授权门槛 | 审查 |
|---|---|---|---|---|
| A 隔离+预算 | 基线树 / 实现 Agent | 净化单测、工具链路单测、fake_arena 风暴回归 | 无 | 首轮→修正→二轮→阶段验收 |
| B 超时回收 | A / 实现 Agent | 慢 provisioning 用例、reap 用例、boot 重试用例 | 无 | 同上 |
| C 预算 | A / 实现 Agent | deadline 用例（fake provider 永不停）、预算收尾、二轮扫尾 | 无 | 同上 |
| D+E 反馈+预设 | C / 实现 Agent | reason 透传断言、双预设 table-driven、env 覆盖 | 无 | 同上 |
| F 契约镜像 | D+E / 实现 Agent | 契约/架构/热状态同步、check-docs、镜像新 tag `stage-hardening` 本地构建 | 本地构建（授权内）；**上传/连通性/重跑不在内** | 同上 |
| G 线上校准 | F / 主 Agent | 新镜像连通性 8 阶段全 PASS；是否重跑 attempt | 2026-12-13 分两次授权：先本地 8 阶段等价验证 8/8 PASS（fake 面）；再授权上传登记并跑官方测试——`stage-hardening` 已上传登记为 `CTFTutor Arena Worker v5 (hardening r3)`（image `01a26e35-864f-7162-b333-996ec7611246`），participant 换绑后**官方连通性 8 阶段全 PASS**（run `01a26e37-bafe-74c2-a1ff-52145d2df654`）。**是否重跑 attempt 仍未拍板** | — |

## 验收（一条目标一条可判定证据）

1. 净化：构造 executor env 后断言无 `BENCHMARK_TOKEN`/`ARENA_SOLVER_*`/`CTFTUTOR_LLM_*`（含关键词兜底扫描）；worker 自身 Start/Submit/Close 行为不变；并断言 re-exec 后 worker 自身 `/proc/<pid>/environ` 不含 token/key（容器内实测，对照旧镜像为 1）。
2. 预算：工具第 cap+1 次提交被本地拒绝并带剩余额度文案；interval 生效；duplicate 幂等；supervisor 收尾与工具共用额度（合计 ≤ cap）。
3. 生命周期：慢 provisioning fake（缩放时钟）下 Start 超时→重试→失败→Close 被调 + reap 事件；boot 重试后成功不 exit 1。
4. 预算感知：永不停的 fake provider 在软限被取消且部分候选照提；预算不足不开新题直接 finish；二轮扫尾命中未完成题。
5. 反馈与预设：vul_exit_code reason 原文出现在工具结果；两预设默认值与 env 覆盖 table-driven 全绿；只设 `CTF_WORKER_*` 不进 solver 模式（分流不变）。
6. 回归：`go test ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1` 全绿；fake_arena 容器冒烟不回归。
7. 文档：契约（预设表、新 env、安全模型、新事件）、architecture 同步；热状态 ≤4KB；`node scripts/check-docs.mjs` PASS。

## 文件清单

必改：`worker/solver.go`、`worker/solver_env.go`、`worker/core.go`、`worker/core_test.go`、`worker/solver_test.go`、`worker/submit_budget.go`、`worker/submit_tool_test.go`（后三者第三轮新增）、`platform/solver/preset.go`（新）、`platform/solver/arena.go`、`platform/solver/arena_test.go`、`cmd/ctftutor-worker/solver_mode.go`(+test)、`cmd/ctftutor-worker/solver_reexec_unix.go`/`solver_reexec_windows.go`（A6 新增，按构建标签分流）、`docs/arena-image-contract.md`、`docs/architecture.md`、本计划、`.context/PROJECT_STATE.md`。
可能改：`third_party/norma`（仅子进程 env 传递点，行为不变）、`server/arena_interactive.go`（interactive 注入 BUDGET 一行，若阶段 C2 需要真值）。
明确不改：`engine/strategy.go`、`server/` 其余、`agent/`、前端、`db/`、stdio/http 分支、tsecbench、冻结底座镜像、gaps 已落地内容。

## 工作区 / 授权 / 回滚

- 主树当前分支，叠在 gaps 未提交改动之上；不建隔离树。若并行会话仍在改同文件，等其收口再开工。
- 授权内：代码 + 单测 + fake_arena 冒烟 + 本地构建镜像新 tag。**不在授权内（逐项确认）：本地 commit/push、镜像上传、连通性测试、重跑 attempt。**
- 回滚：纯代码 + 单测，`git revert` 即回；镜像新 tag 独立，旧引用不动。

## 开工授权待确认（一次给齐）

| 项 | 推荐 | 不批准时的替代 |
|---|---|---|
| 本地 commit（每阶段一提交） | 授权到阶段 F | 交付工作树，用户自行 checkpoint |
| 镜像上传 + 连通性 + 重跑（阶段 G） | 等 F 后单独拍板 | 只本地构建，不消耗平台配额 |
| 改 `third_party/norma` env 传递点 | 允许（行为不变，单测覆盖） | worker 侧包装 executor 入口，代价稍高 |

## 新会话 Prompt

> 在 CTFTutor 读取 `docs/plans/2026-12-13-arena-hardening-presets.md` 与 `docs/arena-image-contract.md`。按 A→B→C→D+E→F 顺序实施（G 等拍板）：先意图循环隔离（env 净化 denylist + submit_flag 工具 + 共享提交预算），再超时/重试/孤儿回收（Arena 自有 Start 60s + reap + boot 重试），再时间预算（软硬 deadline + 总预算 + 二轮扫尾 + ctx 压缩默认），然后判定反馈与双预设（reason 透传 + cyber-arena/generic 预设表 + CTF_WORKER_* 覆盖），最后契约文档与镜像新 tag。改动只限计划文件清单；每阶段跑对应单测与 fake_arena 冒烟，两轮自审后进入下一阶段；新增 env 不进模式分流；未经授权不提交、不上传镜像、不跑线上操作。
