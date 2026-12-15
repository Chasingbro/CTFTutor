# 调度槽位动态化、接力蒸馏与可观测性打磨计划（R1–R5）

状态：**R1–R5 全部落地并通过分层验证（`go vet`、`artex_test`、`tsc --noEmit`、`check-docs.mjs` 全 PASS）**（2026-12-15）。
前置基线：`2a03490`（无人评测 0 秒快速启动、引导期幂等锁、物理槽位满载感知）与 `6ed13d7`（C1–C4 三套专精工具镜像 + 82 张种子实战卡）。

## 问题基线（来自 `#2776` 实测）

1. **Flash 规划模型不用 `TodoWrite`**：`deepseek-flash` 0 次调 `TodoWrite`，改靠每轮狂调 64 次 `Bash` + 57 次 `get_worker_trace` + 55 次 `get_worker_output` 人肉对账，浪费步数与上下文。
2. **推理链显示「推理 · 长度未知」**：`#2776` 全部 1,467 条 `thinking` 均有正文，但列表接口不传 `detail` 也不传 `detail_len`，导致前端显示长度未知。
3. **接力子 Worker 掉入「未分组」**：`maybeSpawnContinuationIntent` 把 `[接力 #...]` 套娃拼接 4 层挤掉原始题号，且前端 `sessions-tab.tsx` 未沿 `continues_from` 追溯祖先 `challenge_key`。
4. **静态 `workers=3` 卡死策略与满容器并发**：`a-18` 双路赛马 + `b-01` 占满 3/3 物理槽位，导致补位的 `d-01` 饿死在 `open` 队列。
5. **接力上下文膨胀 + 平台关闭超时/空转善后**：长链多轮接力上下文冗长、冗余噪声多；收尾时平台 `close` 偶发 `context deadline exceeded` 缺重试。

## 架构切分原则（对「审计角色」审之又审）

不引入常驻轮询、带工具的「万能管家 LLM Agent」（避免自烧 Token、抢并发与幻觉误杀），严格切两刀：
- **确定性 Go 代码负责**：分组血缘继承与去套娃、动态并发槽位与 Easy 防饿死隔离、Planner 首屏实时题单表、`close` 失败退避重试与空转看门狗。
- **事件驱动单次快模型（Handover Curator）负责**：仅在 `continuation_depth >= 1` 且累计前序上下文 > 4KB 时，执行一次无工具纯文本蒸馏（15s 超时 + 规则降级），压缩为 ≤ 1.5KB 结构化交接简报；终局报告复用现有 Retro Judge。

---

## 分阶段计划（R1–R5）

| 阶段 | 核心产物 | 文件落点 | 验收标准 |
|---|---|---|---|
| **R1** 推理真实字符数 | 列表查询返回 `char_length(COALESCE(detail,'')) AS detail_len`，前端优先读 `detail_len` | `db/exploration.go`、`web/src/lib/types.ts`、`web/src/lib/transcript-display.ts` | 折叠态显示精确字符数，列表零正文带宽膨胀，`tsc` 0 错 |
| **R2** 接力分组去套娃与血缘追溯 | 后端剥离嵌套 `[接力 #...]` 前缀并强制继承 `challenge_key`；前端 `sessions-tab.tsx` 沿 `continues_from` 追溯祖先 | `server/engine.go`、`web/src/app/(main)/function/tasks/detail/_tabs/sessions-tab.tsx` | 接力第 2–5 轮均准确归入原题分组，单测 + `tsc` PASS |
| **R3** Planner 首屏实时题单板 | Go 确定性汇总「已解 / 在跑+路数 / 排队 / 物理槽位」注入 Planner 首屏，大幅减少 Flash 重复 `Bash`/`get_worker_trace` | `server/engine.go` | 单测验证格式与边界，`artex_test` PASS |
| **R4** 动态并发 Worker 池 + Easy 防饿死 | 无人评测按策略自动计算有效并发槽位（`min(10, 难度槽位总和 + scout)`），并为 Easy/单路保留防饿死调度优先级 | `server/engine.go`、`server/worker_continuation_test.go` | 动态槽位计算与防饿死单测 PASS |
| **R5** 接力蒸馏 Curator + 看门狗与 Close 重试 | 新增事件驱动 `DistillHandoverBrief`（>4KB 触发，≤1.5KB 输出，失败规则降级）；`close` 失败指数退避重试 2 次 + 空转看门狗 | `server/handover_curator.go`、`server/handover_curator_test.go`、`server/benchmark_scheduler.go` | `go vet` + 隔离库单测全 PASS |
