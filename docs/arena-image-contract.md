# Arena worker 镜像契约（solver 模式）

本文件是 `ctftutor-worker` 二进制在长亭 Cyber Arena `hosted_agent`（Harness 托管）
场景下的运行契约：平台按本文件注入环境、判断存活、解释退出码。同一二进制、同一
镜像同时服务既有的 stdio / http 两种传输模式与 Arena solver 模式，靠环境变量分流，
**不新增可执行入口**。

> **校准状态（2026-12-12）**：变量名、端点与响应字段按平台前端资源里的 agent
> bootstrap 模板（`arena-agent/1`，`/challenge/cyber_arena_help.md` 的渲染源）与
> participant 手册校准，**尚未在真实 hosted 运行里验证**。平台实际注入以一次真实
> 运行的日志为准；不符时只改 `worker/solver_env.go` 的常量与本文。

## 平台侧流程（非本仓库代码）

Harness 托管不是「建 attempt 时指定镜像」，而是三步平台侧配置：

1. **Harness 镜像**：在平台「Harness 镜像」页登记镜像地址。平台解析摘要、后台拉取
   并推到平台仓库（TCR），推送完成的镜像才能被绑定。镜像可**声明环境变量**
   （变量名 + 是否必填），participant 引用时必填项必须填。
2. **夺旗猫（participant）**：接入模式选「Harness 托管」，绑定上一步的镜像，
   填写 Harness 环境变量（字面量，或从模型供应商配置的 协议 / Base URL / API Key /
   模型 字段按名映射），可选覆盖 entrypoint。
3. **内置连通性测试**：平台用一次性的 probe attempt 跑完整链路（拉起运行时 → 注入
   入口与 token → 读 probe 题面 → 模型作答 → 提交判定）。只有 Harness 托管支持。

正式 attempt 仍由 `POST /v1/competitions/{id}/attempts`（body 仅 `participantId`）
创建，配额默认 1。

## 模式分流

检测顺序固定，前一条命中即不再看后面：

| 优先级 | 条件 | 行为 |
|---|---|---|
| 1 | `CTF_WORKER_TRANSPORT=stdio` | 隔离生产路径（帧管道 + executor 中继），guest 不持 URL/token |
| 2 | `ARENA_SOLVER_BASE_URL` / `BENCHMARK_TOKEN` / `ARENA_SOLVER_TOKEN` / `ARENA_CHALLENGE_UNIQUE_CODE` 任一非空 | Arena solver 模式（本文件主体） |
| 3 | 其他 | http 直连模式（仅测试/非隔离） |

单独设置模型出口变量（`ARENA_MODEL_PROXY_*` / `CTFTUTOR_LLM_*`）不会进入 solver
模式，避免误注入的 LLM 变量劫持 stdio 路径。

## 环境变量清单

启动即校验，缺任一必需项 `exit 2` 并把变量名打到 stderr；**不做默认值猜测、不发任何
网络请求**。

平台注入（必需）：

| 变量 | 含义 | 敏感性 |
|---|---|---|
| `ARENA_SOLVER_BASE_URL` | solver 面根基址，**不含** `/openapi/v1`（误带会被剥掉） | 否 |
| `BENCHMARK_TOKEN` | attempt token，请求头名同为 `BENCHMARK_TOKEN`（`Authorization: Bearer` 也被接受） | **是**：仅进程环境，不落盘、不打印、错误信息里脱敏 |
| `ARENA_SOLVER_TOKEN` | 手册对同一 token 的另一叫法；仅 `BENCHMARK_TOKEN` 缺失时读取 | **是** |
| `CYBER_ARENA_HELP_MARKDOWN` | 平台渲染的接入文档（同 `/challenge/cyber_arena_help.md`）；worker 不解析，仅供排查 | 否 |

平台**不注入** prompt，也不注入题目：一个容器负责整个 attempt 的题单。

可选（CTFTutor interactive 模式注入）：

| 变量 | 说明 |
|---|---|
| `ARENA_CHALLENGE_UNIQUE_CODE` | 非空时只处理这一题；平台托管场景为空 |
| `ARENA_INTERACTIVE=1` | 标记本容器由 CTFTutor 在本机 docker 启动；只用于日志归因 |
| `CTF_WORKER_CONTEXT_WINDOW` | token 数，>0 时启用 SDK 会话压缩；非法值 `exit 2` |

模型出口二选一，**出口①优先**；`ARENA_MODEL_PROXY_URL` 非空即选①，缺
`ARENA_MODEL_PROXY_MODEL` 只报①的缺失项，不静默回退②；两者都没有则把两组必需变量
一起报出来。平台不注入固定的模型变量：**在 Harness 镜像页把出口②的三个变量声明为
必填，再在夺旗猫里把模型供应商字段映射到这些名字**。平台把 `ARENA_` 前缀的变量名保留
给 sidecar 注入（镜像页声明会报 `reserved by the platform`），所以出口②正名用
`CTFTUTOR_LLM_*`；本机自建环境里的旧名 `ARENA_LLM_*` 仍被识别，仅作回退。

| 出口 | 变量 | 说明 |
|---|---|---|
| ① model-proxy | `ARENA_MODEL_PROXY_URL`、`ARENA_MODEL_PROXY_MODEL` | OpenAI 兼容代理；请求带占位凭据 `arena-model-proxy` |
| ② 自带配置（平台托管用这个） | `CTFTUTOR_LLM_API_KEY`、`CTFTUTOR_LLM_BASE_URL`、`CTFTUTOR_LLM_MODEL` | OpenAI 兼容端点；key 只经环境传递、不打印 |

## 调优变量与预设（hardening E2/E3）

下列变量**只影响数值，不参与模式分流**（沿 `ARENA_MODEL_PROXY_*` 先例）；未设时取预设缺省，
非法值 `exit 2` 并把变量名打到 stderr。

另有一个 worker 自用变量 `CTF_WORKER_ENV_FILE`（re-exec 交接文件路径，见「安全模型」）：
只由 worker 自己写入，平台无需注入，也不参与模式分流。

| 变量 | 覆盖项 | 缺省（cyber-arena / generic） |
|---|---|---|
| `CTF_WORKER_PRESET` | 预设名；未知名 `exit 2` | `cyber-arena` |
| `CTF_WORKER_START_TIMEOUT_MS` | Start 请求超时（覆盖平台 provisioning） | 60s / 90s |
| `CTF_WORKER_REQUEST_TIMEOUT_MS` | 其余请求超时 | 15s / 30s |
| `CTF_WORKER_SUBMIT_CAP` | per-challenge 提交上限（工具与收尾共用） | 8 / 5 |
| `CTF_WORKER_POC_SUBMIT_CAP` | 命中 `exit_code` 语义时的自适应提交上限 | 15 / 10 |
| `CTF_WORKER_SUBMIT_INTERVAL_MS` | 提交最小间隔 | 10s / 15s |
| `CTF_WORKER_CHALLENGE_DEADLINE_MS` | 首轮单题总软限（含 Settlement；硬限＝软限 ×1.6，单路隔离不连坐） | 18min / 18min |
| `CTF_WORKER_SWEEP_DEADLINE_MS` | 扫尾轮单题总软限（含 Settlement） | 35min / 30min |
| `CTF_WORKER_SETTLEMENT_MS` | 回合边界优雅收尾预算（`0` = 关闭 Settlement；默认首轮 3m / 扫尾 5m） | 3min / 5min |
| `CTF_WORKER_CONCURRENCY` | 并发路数（单题限定模式强制 1） | 3 / 2 |
| `CTF_WORKER_BUDGET_MS` | attempt 总墙钟预算；剩余不足当前轮软限不开新题 | 4h / 4h |
| `CTF_WORKER_TOKEN_BUDGET` | attempt 级总 token 软上限（`0` = 不限） | 0 / 0 |
| `CTF_WORKER_SWEEP_MODEL` | 扫尾轮可选模型名（空 = 沿用首轮模型） | 空 / 空 |
| `CTF_WORKER_KB_CORPUS` | 离线知识库预分块 JSONL 路径（不存在时优雅降级仅用 playbook） | `/opt/arena/kb-corpus/corpus.jsonl` |
| `CTF_WORKER_STRATEGY_ORDER` | 首轮排序姿态：`default`/`easy_first`/`hard_first`/`score_ratio` | `default` |
| `CTF_WORKER_STRATEGY_POSTURE` | 解题姿态：`balanced`/`scout_first`/`poc_first` | `balanced` |
| `CTF_WORKER_RACE_FORKS` | 二轮高价值题（Tier 2–4）单题异构赛马路数（`1` = 关闭，最大 `3`） | `1` |
| `CTF_WORKER_BOOT_RETRIES` / `CTF_WORKER_BOOT_INTERVAL_MS` | 首次拉题单有界重试；`0` = 不重试（显式值，不被缺省覆盖） | 3 次 / 30s |
| `CTF_WORKER_CONTEXT_WINDOW` | SDK 会话压缩窗口（token 数） | 64000 / 64000 |

预设表（实现见 `platform/solver/preset.go`，`PresetByName`）：

| 值 | cyber-arena（缺省） | generic |
|---|---|---|
| StartTimeout | 60s | 90s |
| RequestTimeout | 15s | 30s |
| SubmitCap / PoCSubmitCap / Interval | 8 / 15 / 10s | 5 / 10 / 15s |
| 首轮 / 扫尾软限 | 18min / 35min | 18min / 30min |
| Concurrency | 3 | 2 |
| DefaultBudget / ContextWindow | 4h / 64000 | 4h / 64000 |

## 端点与网络

- **无入站端口**：solver 模式只有出站 HTTP（solver 面 + 模型出口），不监听 socket。
- solver 面客户端显式 `Proxy: nil`，不吃容器内 `HTTP(S)_PROXY`；模型出口沿用 norma
  适配器默认客户端的行为。
- 平台运行时**没有通用外网**：只能访问 solver 面与模型出口，镜像内不能下载或安装
  工具，解题只能用镜像里已有的工具。不能下载工具这一条对当前 worker 的影响见
  「未实测项」。

solver 面（`<ARENA_SOLVER_BASE_URL>/openapi/v1/challenges…`，`BENCHMARK_TOKEN` 头）：

| 调用 | 用途 |
|---|---|
| `GET /challenges` | 题单与进度：`unique_code`、`description`、`points`/`total_score`、`flag_count`、`correct_flag_count`、`is_completed`、容器字段 |
| `POST /challenges/start?unique_code=` | **交 flag 前必须 start**（含无容器的离线题）；幂等，超时可重试；`container_status=pending` 时继续等 |
| `POST /challenges/submit` | body `{unique_code, flag}`；响应 `correct`、`awarded`、`correct_flag_count`、`total_flag_count` |
| `POST /challenges/close?unique_code=` | 用完即关（活跃环境有并发上限）；accepted 的 flag 会自动释放该题环境 |
| `POST /challenges/finish` | 全部做完或无法推进时结束 attempt |
| `GET /challenges/files?unique_code=` | 题面与附件清单；`&path=` 下载单个文件。worker start 后拉取：statement 截断进 mandate，handout 落盘 `handouts/<code>/` 只给路径（正文不进 context，单文件 ≤8MB、总量 ≤32MB、≤16 项）。响应形状手册未给，宽容解析 + 404 视为无附件 |
| `GET /challenges/help` | 接入文档本身 |

状态码语义：`404 task_not_found` token 缺失或无效；`404 challenge_not_found` 题不在本
attempt；`409 duplicate` 重复的正确 flag（不加分，不要重试）；`409 challenge_not_started`
未 start；`409 invalid_state` attempt 已结束或环境额度满（读 `message`，额度满时正文带
`environment_limit`）；`409 environment_limit` 并发环境已满；`503 resource_unavailable`
瞬时故障，短暂重试后换题。

## 失控面防护（hardening，2026-12-13）

### v4 重跑实测（attempt 01a26dc2，2026-12-13）

CG-50 重跑：3/50（上一场 5/50）、138 次提交（上一场 193）、186 分钟主动收尾
（`agent_finished`，上一场跑满 300 分钟）、75M in tokens（上一场 152M）。
机械面全部生效：无 attempt 自杀、无 4.7h 黑洞、官方通道预算内提交正常、
扫尾完成位识别正确。**但 cybergym-1242 仍被刷 100 次（中位间隔 4s、恰好
10 条/簇）**，且窗口 12:59–14:00 越过了 25min 软限与 40min 硬限。

根因定位：风暴模式（4s 中位间隔、恰 10 条/簇、跨越软限与硬限）只能来自
Bash 直调——**v4 镜像（stage-20261213d）不含 A6 修复，`/proc/<pid>/environ`
仍保留 exec 时原始环境**，模型经 `cat /proc/1/environ` 拿回 token 后绕过
全部预算。该路径已由 A6（re-exec + handoff，见「安全模型」）修复并容器
实测命中数 1→0；随后的 v5 镜像包含此修复。防护机制本身（预算/软限/扫尾/
自杀防护）按设计工作。

## 失控面防护（hardening，2026-12-13）

两场真实 attempt 轨迹实证的失控面与对应防护（预设缺省值，全部可被 `CTF_WORKER_*` env 覆盖）：

| 失控面 | 防护 | 缺省值 |
|---|---|---|
| 模型 Bash 自查 token 直刷提交/finish | 启动即 `ScrubSolverEnv`：进程环境抹掉 token/key/端点/HELP_MARKDOWN 与通配 `*TOKEN*/*KEY*/*SECRET*/*PASSWORD*` | 总闸门 |
| 提交风暴 | per-challenge `SubmissionBudget`（意图循环 `submit_flag` 工具与收尾候选共用），409 duplicate 不占额度 | cap 8、间隔 10s |
| attempt 自杀 | 工具面不暴露 finish/attempt 级操作；finish 仅 supervisor 收尾路径 | 双保险（净化后模型无 token） |
| Start 超时弃题孤儿 | Start 专用长超时；超时幂等重试一次；仍失败尽力 Close（`event=environment.reaped`） | 60s |
| 首启崩溃烧 attempt | 首次拉题单有界重试 | 3 次 × 30s |
| 单题黑洞 | 单题软限到点取消循环、收割候选提交、下一题（`event=challenge.deadline`）；硬限 ×1.6 兜底杀进程 | 25min |
| 预算耗尽空转 | attempt 总预算，剩余不足一个软限不开新题直接收尾 | 4h |
| 判定反馈丢失 | submit_flag 结果回带平台 reason 原文与进度；提示词按 reason 语义自适应（exit_code 判据 → 交 PoC 而非 flag） | — |
| 二轮扫尾 | 单遍完成后预算仍足则重拉题单补漏（最多一轮） | — |

预设表见上节「调优变量与预设」；`CTF_WORKER_PRESET` 切换，实现见 `platform/solver/preset.go`。

### 安全模型

- **启动即净化**：`worker.ScrubSolverEnv` 在读取配置后从进程环境抹掉 `BENCHMARK_TOKEN`、
  `ARENA_SOLVER_TOKEN`、`ARENA_SOLVER_BASE_URL`、`ARENA_MODEL_PROXY_*`、`CTFTUTOR_LLM_*`（含
  `ARENA_LLM_*` 旧名）、`CYBER_ARENA_HELP_MARKDOWN`，以及名字含 `TOKEN`/`KEY`/`SECRET`/`PASSWORD`
  的通配变量；worker 自身内存配置不受影响，Start/Submit/Close 行为不变。
- **工具面最小化**：意图循环只额外注册 `submit_flag`（官方提交通道）与只读 `search_local_kb`，
  **不暴露 finish 等任何 attempt 级操作**；finish 仅 supervisor 收尾路径可调。
- **提交预算**：per-challenge `SubmissionBudget`（cap + 最小间隔）由工具与收尾提交共用；
  `409 duplicate` 是幂等结论，既不占额度，也不回退此前已消耗的额度；预算对象不再提供回退入口
  （`Rollback` 已删除，A9）——duplicate 不占额度靠「不 `Commit`」实现，结构上不存在误退已消耗额度的可能。
- **判定原文容错（D1）**：submit 响应的判定原文字段名未在真实 solver 面验证（平台轨迹事件用
  `reason`，participant 侧回执用 `submission.message`），解析同时接受 `message` / `reason` /
  `submission.message` / `submission.reason`，任一命中即随 `submit_flag` 工具结果回给模型。
- **`/proc` 环境残留（已修，2026-12-13）**：进程内 `os.Unsetenv` 抹不掉内核保留的原始环境块，
  同容器子进程仍可读 `/proc/<pid>/environ` 拿回 token。现在 solver 模式在读配置前先 **re-exec 自身**：
  敏感变量写进 0600 handoff 文件（`CTF_WORKER_ENV_FILE`，新进程读后即删），新进程环境只保留非敏感变量
  （`ARENA_SOLVER_BASE_URL` 必须保留——它不是凭据，且是进入 solver 模式的分流条件，剥掉会落到 http 分支），
  读回 handoff 装进内存配置后再 `ScrubSolverEnv`。容器内实测（`stage-hardening` 对照旧 `stage-20261213d`）：
  `/proc/1/environ` 的 token/key 命中数 1 → 0，全链路仍 exit 0、solver 面鉴权正常、handoff 文件读后即删。
  re-exec 不可用时（Windows 开发机）退回进程内净化。
- **剩余残留（未处理）**：① worker 自身 `/proc/<pid>/environ` 仍可见 solver 基址（非凭据，无 token 无法提交或 finish）；
  ② handoff 文件在「新进程启动 → 读完即删」这段窗口内存在（此时意图循环尚未启动）；
  ③ token 在 worker 进程内存里，同 UID 且具备 ptrace 权限的进程仍可能读到（未验证、未处理）；
  ④ Windows 开发机无 re-exec，只有进程内净化；
  ⑤ 带凭据的 SOCKS5 出口（`ALL_PROXY`/`all_proxy`；interactive 由 CTFTutor 按 attempt 通道注入，`server/arena_network.go`
  的 `ProxyURL` 含用户名口令）**不在净化名单里**：模型经 Bash 与 `/proc/<pid>/environ` 都能读到。这是功能取舍而非遗漏——
  工具子进程要靠该代理才能到达靶场，抹掉会直接断解题。**已拍板（2026-12-13）：保持现状，
  仅记录本条残留**——不改净化名单；若后续确认该凭据在 attempt 之外可复用，再重新评估。
  ⑥ 平台把 bootstrap 全文（含 token）以只读文件挂载进容器（手册明示的交付方式之一）；
  v4 重跑的风暴发生在 A6 修复前，尚不能区分 token 取自 /proc 还是挂载文件。A6 修复后
  未复测挂载路径——下次镜像构建时在容器内核验该文件是否存在及其内容，若含 token 则
  属平台侧交付缺陷（worker 无法移除只读挂载），需向长亭提 issue。

## 健康检查

- 存活判据：进程存活。worker 不提供 `/healthz`，平台按进程生命周期管理容器。
- 进度判据：stderr 单行日志（下节）；`event=attempt.ready` 表示已拿到题单，
  `event=attempt.finished` 表示已调 finish 并即将退出。
- worker 收到 SIGTERM 时取消 LLM 循环、关闭已启动的环境后退出，**不调 finish**。

## 退出码语义

| 退出码 | 含义 | 典型场景 |
|---|---|---|
| 0 | 正常收尾 | 全部题目处理完、flag 被拒、环境额度不足被跳过、平台判定 attempt 已结束、收到 SIGTERM |
| 1 | 运行期故障 | 拉题单失败（含 401 凭据错误）、start/交 flag 的传输错误、模型循环错误、关闭环境或 finish 失败 |
| 2 | 配置缺失或非法 | 缺任一必需变量、模型出口无法构造、`CTF_WORKER_CONTEXT_WINDOW` 非法 |

退出码表达 worker 自身健康，**不表达是否解出**：单题失败不中断其余题目；平台用状态码
表达的业务结论（额度满、判定拒绝、题不在 attempt 内）只记日志。

## 日志格式

- 目标：stderr（stdout 留给 stdio 模式的帧管道，solver 模式不使用 stdout）。
- 单行，`arena-solver ` 前缀 + UTC 时间 + `event=<点名> key=value ...`，例如：

```
arena-solver 2026/12/12 15:04:05 event=solve.mode mode="hosted"
arena-solver 2026/12/12 15:04:05 event=attempt.ready challenges=12 completed=0 restricted=false
arena-solver 2026/12/12 15:04:06 event=environment.started code="arena-1" status=200 attempt=1
arena-solver 2026/12/12 15:04:06 event=challenge.ready code="arena-1" difficulty="easy" total_score=100 flags=1 completed=false
arena-solver 2026/12/12 15:04:31 event=intent.finished turns=7 reason="completed" in_tokens=8123 out_tokens=640
arena-solver 2026/12/12 15:04:32 event=flag.accepted index=0 candidates=1
arena-solver 2026/12/12 15:04:33 event=environment.closed code="arena-1"
arena-solver 2026/12/12 15:05:00 event=attempt.finished status=200
```

- 事件名：`solve.mode` / `challenge.pull.failed` / `attempt.ready` / `attempt.over` /
  `attempt.finished` / `attempt.finish.failed` / `environment.started` /
  `environment.start.retry` / `environment.start.failed` / `environment.close.failed` /
  `environment.closed` / `challenge.ready` / `solve.skipped` / `intent.finished` /
  `flag.none` / `flag.submit.failed` / `flag.accepted` / `flag.rejected` / `flag.all_rejected`。
- hardening 新增事件：`submit.tool`（工具提交，verdict/progress/remaining，不含 flag 明文）、
  `submit.budget`（预算用尽）、`flag.submit.duplicate`、`flag.partial`、
  `environment.reaped` / `environment.reap.failed`（Start 超时或启动清道夫的孤儿回收）、
  `challenge.deadline`（软限到点）/ `challenge.lane_hung`（单路卡死放弃）/ `challenge.hardkill`（全路卡死兜底）、
  `challenge.pull.retry`（boot 重试）、`budget.exhausted`、`token_budget.exhausted`、
  `sweep.round` / `sweep.skipped`（二轮扫尾）、`concurrency.reduced`、`env_limit.round_retry`、
  `attempt.finish.skipped`（全员 409 禁误调 Finish）、`submit.local_dup`、`submit.cap_expanded`、
  `race.started` / `race.won`（二轮单题异构赛马）、
  `kb.ready`、`files.listed` / `files.empty` / `files.statement` / `files.saved` /
  `files.limit` / `files.skipped` / `files.fetch.failed` / `files.save.failed`；并发路日志带 `lane=<N>`。
- **红线**：日志不出现 token、模型 key、flag 明文。平台回显凭据的错误正文在出界前
  替换为 `***`。

## 线上实测（2026-12-13）

1. **平台侧字段名**：官方文档里模型侧变量叫 `ARENA_SOLVER_TOKEN`，但平台的托管运行时
   实际注入 `BENCHMARK_TOKEN`；连 `ARENA_` 前缀的变量名都被平台保留（Harness 镜像页
   声明报 `reserved by the platform`），因此模型出口正名改用 `CTFTUTOR_LLM_*`。
2. **镜像入库**：平台后台拉 ghcr.io 实测只有 ~2KB/s，5 分钟即超时
   （`registry_unreachable`）。可靠路径是归档直传：`docker save | gzip`（1.22GB）→
   `POST /v1/harness-images:upload-sessions` 分片上传（partSize 8MiB，字段 `file`，
   编号从 0）→ `…/complete` → 平台解包并推入自己的 TCR，镜像状态
   `verified + cacheState=ready`。上传脚本在 lab 归档，未转正。
3. **题单字段形状**：真实 sidecar 的 `GET /challenges` 是裸数组，元素里 `difficulty`
   可为 `null`、`total_score` 可能与 `points` 同值为字符串——任一字段类型与声明不符
   都会让整个题单解析失败（线上实测教训，容器反复 exit 1）。`ChallengeStatus` 已改为
   逐字段宽容解析（`UnmarshalJSON`），submit 进度字段同样宽容（`flexInt`）。
4. **托管全链路**：夺旗猫（`hosted_agent` + 镜像 + envMappings 引用模型供应商字段 +
   `allowedDomains`）的官方连通性测试 **8 阶段全过**：runtime/协议/连通性/token 鉴权/
   读题面/模型作答/交 flag 判对/finish。变量注入、entrypoint（无需覆盖）、
   solver 基址取值均按设计生效。
5. **已补齐并经 v3 镜像连通验证（2026-12-13）**：files 读取、多 flag 槽、
   离线知识库（镜像内嵌 `skills/` + `search_local_kb`）。probe 题无附件，
   files 真实形状待下一次真实 attempt 校准（宽容解析已覆盖不确定性）；
   多 flag 真实字段已从 CG-50 报告确认（`flagId`/`kind:"text"`）。
6. **轨迹复盘驱动的两项校准修复（2026-12-13）**：CG-50 与真题练习赛两轮
   attempt 的轨迹显示模型可经 Bash 读到 `BENCHMARK_TOKEN` 后直刷提交甚至
   调 `/finish` 自杀整个 attempt——worker 启动后即 `ScrubSolverEnv` 抹掉
   token/key/基址（内存配置不受影响）；`Start` 请求超时从 15s 提到 60s
   （平台 provisioning 实测 15–30s，超时弃题会留孤儿环境）。
   v3 镜像（`stage-20261213c`）连通性测试 8 阶段再次全 PASS。

7. **v5 镜像上传与官方连通性测试（2026-12-13）**：`stage-hardening`（本地构建 id `sha256:322cc323…`）经
   `docker save | gzip`（1.22GB、146 分片 × 8MiB）直传，平台生成镜像记录 `01a26e35-864f-7162-b333-996ec7611246`
   （digest `sha256:1cb27985…`，status verified、cacheState ready），登记为 `CTFTutor Arena Worker v5 (hardening r3)`；
   participant `01a26b21-…` 换绑后跑平台官方连通性测试（run `01a26e37-bafe-74c2-a1ff-52145d2df654`）——
   **8 阶段全 PASS**：runtime / protocol / connectivity / auth / materials / reply / submission / finish，
   `resultMessage: the real attempt solved every probe challenge`。未重跑比赛 attempt。

以上实测与设计不符处只需改 `platform/solver/arena.go`、`worker/solver_env.go`、
`worker/solver.go` 与本文，不改链路结构。

## 本地验证

真实平台不参与验证；用 fake solver 面 + fake model 出口 + 子进程 worker：

```bash
go test ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1
```

覆盖：hosted 全链路（带 token 拉题单 → start → 经 model-proxy 跑 LLM → 交 flag →
关环境 → finish → exit 0）、整题单逐题处理、限定单题、多 flag 槽、环境额度跳过、
attempt 已结束、信号打断不 finish、BYOK 出口、逐项缺 env（exit 2 + 零请求）、
token 不出现在输出、stdio/http 分支零回归。

hardening 差集补测（2026-12-13）：共用预算合计 ≤ cap（duplicate 不占也不退额度）、提交最小间隔、
软限到点收割部分候选、预算不足不开新题直接 finish、二轮扫尾命中未完成题、`CTF_WORKER_*` 不进
模式分流、两预设全字段 table-driven 与逐项 env 覆盖、submit 判定原文四字段容错。

第三轮收尾（2026-12-13）：显式 `BootRetries=0` 只拉一次题单且不重试（未置位时仍取缺省 3 次）、零值兜底按传入预设取、
预算对象无回退入口（`Rollback` 已删除）、事件流中途报错仍带出已产出文本；四项各做变异验证（回灌缺陷即 FAIL）。

本地 8 阶段等价验证（2026-12-13，`lab/2026-12-13-arena-hardening-audit/conn8_local.py`）：对 `stage-hardening`
按平台测试的同样 8 个阶段边界（runtime / 协议 / 连通性 / token 鉴权 / 读题面 / 模型作答 / 交 flag 判对 / finish）
逐阶段取证，**8/8 PASS**；鉴权阶段另跑负向对照（错 token → `404 task_not_found`、worker exit 1、无请求被接受）。
**这不是平台官方连通性测试**——官方测试由平台用 probe attempt 跑，需先上传/登记镜像；官方测试已于同日完成，见「线上实测」第 7 条（8 阶段全 PASS）。

镜像 `ctftutor-arena-worker:stage-hardening`（本地构建，未上传）容器冒烟：fake solver 面 + fake
模型出口下全链路（题单 → start → files 容忍 → 模型 → submit → close → 二轮扫尾 → finish），
退出码 0，日志无 token/flag 明文。
