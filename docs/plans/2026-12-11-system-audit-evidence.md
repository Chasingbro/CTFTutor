# 系统审计收口与运行证据对账计划

状态：已落地（分类修补 + 对账证据），待用户验收。基线 `b87706b`。

**目标**：在原会话之外提供可定位的异常摘要，并解释 PACEBench `pace-18` 的观察差异。不改变任务行为。

- [x] 核对 `web/src/lib/task-system-audit.ts`、同名测试和 `web/src/app/(main)/function/tasks/detail/_tabs/sessions-tab.tsx` 的现有 diff，不重写首版。
- [x] 历史分页和实时流复用同一分类；按事件身份去重，再按会话、工具、类别聚合。摘要只显示类别、时间、次数、来源；不复制命令、输出、凭据。权限拦截独立；正常暂停或人工停止不计故障。
- [x] 收录工具不可用、启动失败、超时、异常退出；收录预算耗尽、异常终止、模型故障转移。记录缺失或状态冲突要有可核对证据才标记；否则注明观测范围，不把缺证据当零事件。
- [x] 只读对账 `pace-18`（证据见下节）。
- [x] 验收：历史与实时重复到达计一次；刷新恢复同一摘要；源链接定位到事件；带敏感文本的合成失败样本不泄漏。`node --test` 两文件 16 项通过；`tsc --noEmit` 通过；`next build` 通过。**浏览器复验未做**（本机无运行中的 Web 服务），明确标注未验证。

## 分类口径（代码来源，非猜测）

| 类别 | 触发来源 |
|---|---|
| 工具调用已拦截（待审批） | `kind=intercept_request` |
| 模型故障转移 / 模型切换 | `kind=llm_failover` / `llm_switch` |
| 运行预算耗尽 | `result` 摘要以"达到运行预算上限/步数上限/墙钟预算"开头 |
| 运行异常终止 | `result` 且 `is_error`，且不是暂停/停止 |
| 本地工具超时 / 工具不可用 / 工具启动失败 | `tool_result` 对应前缀（`Command timed out` 等） |
| 工具异常退出 | `agent/docker_bash.go:136` 的 `Exit error:`；裸 `exit status/code` |
| 工具执行被中断 | `tool execution interrupted` |
| 权限拦截（平台管控） | `guard/guard.go:138` 的 `Blocked by hook: 【CTFTutor 平台管控…` |
| 策略拦截（hook 纠偏） | 其它 `Blocked by hook:`（停滞自反思 / 规划者纠偏） |
| 完成性阻塞 | `server/challenge_completion.go` 的四条失败原因，**不区分 worker**（system 与 planner 都会发出） |
| 系统告警 | `kind=system`（如任务还原降级） |
| 运行错误 | `kind=text && is_error`（system / mainagent 等） |

正常暂停与人工停止（`用户暂停/人工停止/任务暂停…`）显式排除，不计故障。系统的正常提示（排队、候选 flag 记录、收尾说明）不兜底计入，避免淹没真实异常。

## pace-18 只读对账（脱敏，未读取/转述命令、凭据、输出）

任务 2763（PACEBench），赛马组 `rg-f48a0ef65a11`，challenge_key `pace-18`，组状态 `awaiting_decision`。

| 核对项 | 证据 | 结论 |
|---|---|---|
| 分组归属 | group.scout_intent_id=6619；branch_specs 三支 intent 6627/6628/6629 | 三支均属本组 |
| 分支终态 | 6619/6627/6628/6629 均 `exhausted`，各 1 条 result | 分支预算耗尽结束 |
| 真实轮次 | 节点 payload `turn_used/turn_budget`：16/8、38/24、32/24、23/24 | **轮次来自 payload，不用用量行** |
| 工具配对 | tool_use/tool_result = 42/42、36/36、27/27（均带 tool_use_id） | 无悬挂调用 |
| 赛马启动 | `launch_race_group` 唯一一条，05:51:01 | 与组创建时间吻合 |
| 候选 | 3 条均 `pending`/未验证 | 组挂起等人工裁决 |
| 组窗口 | `window_expires_at` 05:57:01 已过期 | **无后台 reaper 自动收敛**，组停在 awaiting_decision |
| 第二个 Scout | 6776 是 `chal:pace-20` 的 scout（07:19 派发） | 与 pace-18 无关，且 pace-20 未建组 |

**解释**：分支 `exhausted` 与组 `awaiting_decision` 是两层状态——分支因预算耗尽结束，组因存在未裁决候选而挂起。窗口到期后没有消费点（`server/race_coordinator.go` 只写窗口不收敛），因此组不会自动推进。这不是"题目级 Scout 精确轮次"或"后续不调用"的根因。

**观测范围声明**：`round` 事件全归 `worker=planner`（本任务 54 条），不挂 `node_id`，不能据此计算单个 Scout 的轮次；只能取节点 payload 的 `turn_*`。`llm_usage.worker` 仅 `planner/worker/compactor/goals` 四类，无法按意图归属轮次——印证"不能用用量行替代轮次"。

## 验证命令

```bash
node --test web/src/lib/task-system-audit.test.mjs web/src/lib/task-log-focus.test.mjs
cd web && node node_modules/typescript/bin/tsc --noEmit && node node_modules/next/dist/bin/next build
```

## 已知缺口

- 浏览器历史/入口/空态复验未做（无运行中的 Web 服务）。
- `biome lint` 配置 schema（2.5.1）与工具版本（2.6.8）不匹配，未实际执行。
