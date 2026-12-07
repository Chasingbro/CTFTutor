# 统一解题工作引擎重构设计（1+2+3 融合方案）

> 状态：待审阅（Draft）  
> 目标：融合 **D-CIPHER（多策略异构子 Agent）+ MAPTA（显式成本/进度预算与早停）+ CAI（统一 Solver 接口与赛马机制）**，收敛 CTFTutor 现有内置引擎与外接 CLI 双轨割裂问题；CRAKEN 自反思检索与 Tree-Search 回溯预留接口、留作二期演进。

---

## 1. 现状痛点与重构目标

当前 CTFTutor 存在三条并行解题通路（内置 `agent/`、`agenthub/` 外接 CLI、隔离 `planner_worker`），导致：
1. **双轨割裂**：内置引擎与外接 CLI 各自维护启动、取消、流式事件、状态结算与前端展示逻辑；
2. **策略单一**：内置 Worker 通用工具杂糅，缺乏按赛道/攻击阶段分派的异构子 Agent；
3. **缺少硬止损**：现有 `critic` 仅做软提醒，未将 token、墙钟耗时、工具调用数与**有效进展（Progress Signal）**绑定为统一早停闸门；
4. **无法并发赛马**：无法在同一题上同时启动多个不同策略/模型/CLI 竞争，命中即停。

**重构目标（一期硬边界）**：
- 引入独立包 `engine/` 作为唯一调度内核，向上承接 `server/` 的派发与控制，向下统一驱动 **内置策略子 Agent** 与 **外接 CLI（AgentHub / Connector / Executor）**；
- 严格保留现有硬规则：`probe.AllowedTarget`（ScopeGuard）与 `probe/`（`flag_match` 唯一裁决）不可绕过，`coach` 模式 dry-run 与多用户归属过滤保持不变。

---

## 2. 总体架构

```mermaid
flowchart TB
    API["server/ 统一派发与控制 API<br/>单跑 / 赛马启动 · 暂停 · 取消 · SSE 事件流"] --> Orch

    subgraph Engine["engine/ 统一工作引擎内核"]
        Orch["Orchestrator（赛马与多策略编排器）<br/>策略路由 · 并发赛马 · Winner-Takes-All 广播取消"]
        Budget["BudgetGovernor（显式成本/进度预算器）<br/>Token / ToolCalls / WallTime / NoProgress 软提醒+硬早停"]
        Bus["Unified EventBus（统一事件流）<br/>step / tool / progress / budget_warn / flag_candidate / terminal"]
        Orch <--> Budget
        Orch --> Bus
    end

    Orch -->|"统一 Solver 接口"| S1["BuiltinSpecialistSolver<br/>多策略异构子 Agent<br/>(Web / Pwn / Rev / Crypto / Misc / Recon)"]
    Orch -->|"统一 Solver 接口"| S2["ExternalCLISolver<br/>外接 CLI 适配<br/>(Claude Code / pi-cli / Codex / Connector)"]
    Orch -->|"统一 Solver 接口"| S3["IsolatedSandboxSolver<br/>隔离容器/VM 执行器<br/>(ctftutor-executor)"]

    S1 & S2 & S3 -->|"所有出站工具与提交"| Guard["统一护栏 & 确定性裁决<br/>ScopeGuard · Intercept · probe/flag_match"]
    Guard -->|"Flag 命中事件"| Orch
    Bus --> PG[("PostgreSQL 权威账本<br/>sessions · turns · run_model_calls · exploration")]
```

---

## 3. 三大核心抽象设计

### 3.1 统一 Solver 接口与赛马机制（CAI 范式）

所有解题执行体（无论是内置 Go Agent、外接 CLI 进程，还是隔离容器 Worker）统一实现同一个极简契约 `engine.Solver`：

```go
// Solver 是所有解题执行体的统一抽象（内置策略 Agent / 外接 CLI / 隔离容器）。
type Solver interface {
    Kind() SolverKind // "builtin_specialist" | "external_cli" | "isolated_sandbox"
    ID() string       // 实例标识，如 "web-recon-deepseek" 或 "cli-claude-code"
    Run(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error)
}
```

**赛马编排（`RaceGroup`）**：
- 一次解题运行（`Run`）对应一个 `RaceGroup`，可配置 **1 个（单跑）或 N 个（赛马，默认上限 ≤ 3）** `SolverSpec`；
- 共享同一个 `parentCtx` 与 `WinnerGate`（原子 `Once`）：
  1. 任意一个 Solver 提交的 flag 经 `probe.FlagMatch` 确定性验证通过 → `WinnerGate` 立即锁定胜者，向其余正在运行的 Solver 广播 `cancel(ErrRaceLost)` 并通过进程树/容器清理回收资源；
  2. 任一 Solver 触发自身预算早停（`BudgetExhausted` / `Stalled`）不影响其他赛马分支，直到全部分支终结才结算整次运行；
  3. 同一 `task_id` 仍受现有任务级互斥租约保护（一题同时只允许一个 `RaceGroup` 活跃，组内各分支共享租约与隔离工作目录 `sess-<id>/branch-<k>`）。

### 3.2 多策略异构子 Agent（D-CIPHER 范式）

在 `BuiltinSpecialistSolver` 内部，用「**Auto-Brief 预研 → Strategist 路由 → 异构 Specialist 执行**」替代单一全能 Worker：

| 子 Agent 策略 | 适用场景 | 绑定工具子集（最小权限） | 默认模型角色 |
|---|---|---|---|
| `recon`（侦察手） | 开题前 2–3 轮快速摸底 | `http_probe` / `file_info` / `strings` / `checksec` / 只读命令 | 轻量快模型 |
| `web`（Web 专精） | Web 注入/SSTI/SSRF/逻辑洞 | `http_client` / `python` / `playwright` / `sql_tools` | 强推理模型 |
| `pwn_rev`（二进制专精） | Pwn / Reverse | `gdb` / `pwntools` / `objdump` / `radare2` / `python` | 代码/推理模型 |
| `crypto`（密码专精） | 数学/古典/现代密码 | `python` + `z3` / `sympy` / `sage` | 强数学推理模型 |
| `misc_forensics`（杂项取证） | 流量/隐写/取证 | `tshark` / `binwalk` / `exiftool` / `python` | 均衡模型 |

- **解耦路由**：由题目 `category`（若已标注）+ `recon` 产出指纹（端口/文件魔数/框架特征）自动选定 1–2 个高匹配策略，也可在赛马模式下同时派出「策略 A（内置专精）+ 策略 B（外接 CLI）」。
- **二期预留口**：`SpecialistConfig` 预留 `HintProvider`（供二期 CRAKEN 自反思技能检索注入）和 `StateSnapshotter`（供二期 Tree-Search 快照回溯）。

### 3.3 显式成本 / 进度预算器（MAPTA 范式）

在 `engine/budget.go` 建立显式三维硬预算 + 进展度监控（`BudgetPolicy`），同时覆盖单分支（per-branch）与整组赛马（per-race）：

```go
type BudgetPolicy struct {
    MaxTokens            int64         // 最大总 token（复用 run_model_calls 账本）
    MaxToolCalls         int           // 最大工具调用次数
    MaxWallTime          time.Duration // 最大墙钟时长
    MaxConsecutiveStalls int           // 连续无进展轮数上限（触发早停）
    WarnRatio            float64       // 软警告阈值（默认 0.75，注入收敛提示）
}
```

**什么是「有效进展（Progress Signal）」**（避免纯靠 LLM 主观自评）：
- 确定性信号：新发现有效资产/接口、程序崩溃信号变化（如 SIGSEGV 偏移变化）、HTTP 状态/回显结构显著变化、成功解出中间密文/源码、或命中中间探针；
- 连续 `N` 轮（如 `MaxConsecutiveStalls = 5`）既无新工具发现又无新进展信号：
  - 第 3 轮：发软信号 `budget_warn`（兼容现有 `critic` 换路提醒）；
  - 第 5 轮：直接触发硬早停 `StopReason = "stalled_early_stop"`，释放资源给同组赛马或把剩余预算切给备选策略。
- **外接 CLI 的预算对齐**：外接 CLI 无法在平台侧精确统计全部内部 token 时，由 `MaxWallTime` + `MaxToolCalls`（经入站 MCP 计数）+ `MaxConsecutiveStalls`（基于 `report_progress` / 输出活跃度）执行硬早停，token 栏显式记 `n/a`（与现有评测指标口径一致）。

---

## 4. 与现有系统的兼容与分阶段实施

为确保改造期间「什么都不弄坏」，分 4 个独立可验收阶段推进：

1. **阶段 P1：抽象内核（`engine/`）+ 预算器（`BudgetGovernor`）**
   - 纯新增 `engine/` 包：`Solver` 接口、`RaceGroup` 赛马编排、`BudgetGovernor`（含单测覆盖胜者取消、预算早停、无进展早停）。不改现有运行路径，零风险。
2. **阶段 P2：双轨适配器落地**
   - 将现有内置 `agent/` 封装为 `BuiltinSpecialistSolver`（先落 `recon` + 4 个赛道策略最小工具集）；
   - 将现有 `agenthub` CLI 封装为 `ExternalCLISolver`（统一输出到 `EventBus`，复用进程树清理与 MCP 令牌）。
3. **阶段 P3：接入统一派发入口与前端赛马视图**
   - `server/` 新增统一启动入口（默认单跑，兼容现有按钮；支持勾选多策略/外接 CLI 并发赛马）；
   - 前端执行面板展示各分支状态、实时成本/预算进度条（Tokens / ToolCalls / 耗时 / 进展状态）与胜出分支高亮。
4. **阶段 P4：清理旧双轨冗余胶水代码**
   - 在实测（含 NYUUctf 本地靶场 + DeepSeek 真实跑题）验证通过后，逐步下线被 `engine/` 替代的重复调度胶水。

---

## 5. 待你审阅确认的 3 个关键决策

1. **赛马并发上限**：默认单题最多允许 **3 个** Solver 并发赛马（例如 1 个内置策略 + 1 个外接 CLI，或 2 个不同模型），是否合适？
2. **外接 CLI 预算口径**：外接 CLI（无法直接拦截内部 token 时）按「墙钟时长 + MCP 调用数 + 无输出/无进展超时」做硬早停，是否接受？
3. **一期落地范围**：先在 P1–P3 完成「`engine/` 内核 + 内置 4 赛道策略子 Agent + 外接 CLI 统一接入 + 显式预算早停 + 前端实时预算条与赛马选择」，验证跑通后再做 P4 清理旧胶水，是否按此节奏推进？
