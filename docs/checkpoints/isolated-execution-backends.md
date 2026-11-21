# 隔离执行后端验收证据（2026-11-20）

> 本文件是分支 `feat/isolated-execution-backends` 的本机验证快照，脱敏、无凭据、无答案正文。
> 分支尚未合并、未推送；用户验收前状态至多 done。

## 身份

- 计划：[docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md](../plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md)
- 任务卡：[tasks/2026-11-20-isolated-execution/card.md](../../tasks/2026-11-20-isolated-execution/card.md)
- 基线：`master@2d2b2c2`；分支本地提交 `fa9ddec` → `7197a47`（含 U1–U6a）
- Docker Server：29.8.2；worker smoke 镜像：本机 `node:22-bookworm`（未拉取新镜像）

## 门禁结论

| 门禁 | 结果 | 证据 |
|---|---|---|
| V1 合同与账本 | passed | 独立库 `ctftutor_isolated_execution_test`：并发幂等、旧 epoch fencing、跨用户 404、cleanup_failed 熔断 |
| V2 Worker 构建 | not_run | `deploy/executor/docker-worker.Dockerfile` 已交付但未构建；镜像身份固定属后续发布 |
| V3 Docker 实机（正向） | passed | `CTF_EXECUTOR_DOCKER_SMOKE=1 node scripts/verify-container-isolation.mjs`：inspect 复核 privileged=false、readonly=true、cap-drop ALL；诱饵容器存活；零残留 |
| V3 Docker 实机（负向） | passed | `CTF_EXECUTOR_DOCKER_SMOKE=1 node scripts/verify-isolated-backends.mjs`：21 PASS / 0 FAIL / 1 SKIP |
| V4 Hyper-V 实机 | blocked | 账户未提升、不在 Hyper-V Administrators（`Get-VMSwitch` 权限错误）；无任何基础 VHDX；预检脚本 exit 1 |
| V5 运行闭环 | partial | 平台侧 5/5 集成用例 PASS（登记→claim→stop→cleanup）；真实 CLI/模型闭环未跑 |
| V6 竞态与失败 | partial | 旧 epoch、缺证据清理、重复清理、他机 claim 均有测试；执行器进程崩溃/管理器重启未实跑 |
| V7 页面与文档 | partial | 文档门禁 PASS；**前端未接线**（工作树无 `web/node_modules`，U6b deferred） |
| V8 授权真机 | not_run | 真实模型/外部目标未获当次授权 |

## Docker 负向验收明细（21 PASS）

专用 internal 网络 `ctftutor-exec-neg`，两个独立工作区容器：

- 参数：无特权、`cap-drop ALL`、`no-new-privileges`、只读根 + tmpfs、非 root 10001、pids-limit 128、内存/CPU 上限、仅挂本次工作区。
- 容器内无 `/var/run/docker.sock`；B 容器读不到 A 工作区；A 读自己工作区正常。
- internal 网络无外网出口，域名解析失败。
- 删除容器后容器消失、对端端口不可达；清理后零容器残留、专用网络不存在。
- Hyper-V 侧 SKIP 并给出 blocked 原因（不计通过）。

## 未证项

1. fixture-only 的 claim/lease/events/stop/cleanup 循环及 `serve` 已实现；独立两进程实际启动部署未验，真实 Claude/pi worker 尚不支持。
2. 前端没有隔离后端选择入口（U6b deferred）。
3. Hyper-V VM 创建/启动/readiness/销毁/网络强制全部未跑。
4. Worker 镜像未按发布清单构建，策略内镜像/VHDX 摘要仍是占位值。
5. cmd/ctftutor 与 cmd/ctftutor-executor 未在同一部署中联调。

## 无模型容器闭环补证

`server/container_loop_e2e_test.go` 以实际 `ConfigureIsolatedExecutionFromEnv` 加载可信策略，启动真实 HTTP Server，`Loop.Serve` 领取一次性授权，`FixtureRuntime` 创建真实容器与独立 internal 网络，通过有界 stdin/stdout JSONL 中继固定 MCP 工具，由平台探针裁决，最后确认停止与清理。

- 命令：设置独立测试库 `CTF_PG_DSN` 与 `CTF_CONTAINER_LOOP_E2E=1`，执行 `go test ./server/ -run '^TestContainerLoopRealPlatform$' -count=1 -v`。
- 正确候选：session 13 → done；错误候选：session 14 → failed（直接断言假 CLI exit=0）；取消：session 15 → canceled。三条均 environment=closed、`container=absent network=absent`，3 PASS / 0 FAIL / 0 SKIP，退出码 0。
- 无任何 provider 配置或真实模型调用；镜像使用本机缓存 node:22-bookworm，未下载。
- 修复：隔离连接自检 409 拒绝宿主命令；设备路径精确白名单不再受 Windows 前缀误过滤；清理未确认不得 closed；有效续租不提前截断 MCP 能力，owner/epoch/当前租约/硬截止仍校验。
- 限制：测试服务退出后仍有既有 notify/task-archive 的 `database is closed` 日志，未当作无噪音回归；当前运行中的 UI 验收服务未重启，不代表已部署本轮补丁。

## 独立进程与浏览器实机验收

隔离平台与 `ctftutor-executor serve -fixture-only` 分别运行，使用独立验收库和静态前端；没有配置 LLM provider，没有调用付费模型。

- 首轮浏览器实际点击派题：正确 task 1/session 1 为 done/closed，错误 task 2/session 2 为 failed/closed；取消 task 3/session 35 在真实容器 running 后通过「取消运行」变为 canceled/closed。探针记录分别为 true、false（哈希不匹配）；取消无通过证据。现场 worker 容器与网络查询为空，持久账本三条均 closed。
- 完成审计发现首轮正确题总状态仍 created、正确/取消缺回合，因此首轮只证明运行与清理，不能记为完整验收。
- 已修复：stop 确认即使输掉 CloseAgentRun，也按本 task/session 的通过证据结算任务；fixture 提交前发送无秘密 assistant JSONL，等待场景同样使用可解析回合，不放宽终态写入。独立 Docker 三场景新增 task 状态、回合数、秘密脱敏和终态拒写断言后通过。
- 最新两个二进制已重建，准备新题 4–6 保留给浏览器复验；连接器出现 QUEUE_TIMEOUT/COMMAND_DRAINING，新题尚无运行，最终浏览器复验待恢复，不计通过。
- 全包回归首次发现测试硬编码库名导致失败，普通策略测试已改为沿用仓库独立测试库守卫；新库重跑 server/executor/agenthub-cli/executor-cmd：931 PASS / 0 FAIL / 10 SKIP（含子测试），退出码 0。db 包在前一轮通过；probe/score/coach/report 分包通过。实机 smoke 在默认回归中跳过，必须另读定向实跑证据。
- 新版独立双进程 HTTP 补充验收（不是浏览器）：task7/session36 done，task8/session37 failed，task9/session38 canceled；正确 task=done，其他 task 不为 done，各有 1 回合、环境/ledger closed、Docker exit=0、0 worker/网络/模型 profile，验证32 PASS / 0 FAIL。题4–6仍保留给浏览器。
- 合规复核发现 in-flight submit_flag 与取消交错可覆盖终态，已修复：会话级 advisory 锁 + 原子 active/owner/epoch/有效租约/无停止意图/探针归属守卫；探针只留尝试历史，VerifiedFlag 在接受后才随事务写入；取消/停止与裁决共用同一锁序（task→session），避免死锁。新增 fencing 用例 RED 后 GREEN，真实 Docker 三场景复跑通过；回归曾暴露 6 个既有用例失败（租约要求误伤无租约历史会话、空 challenge_card），修正后全过。
- 最终版本（重建二进制）浏览器验收：headless Edge + CDP 真实页面渲染与真实鼠标事件，新题 13/14/15：正确 session48 done、错误 session49 failed、运行中页面点击“取消运行”后 session50 canceled；页面分别显示“已解出 / 未解出 / 已取消”。对账：三条均 env closed、清理证据 `container=absent network=absent`、各 1 回合；task13 done，14/15 不为 done；探针 task13 通过、task14 哈希不匹配；ledger 16/16 closed；worker 容器与网络 0；llm_profiles 0。
- 期间修复两个实机暴露的问题：执行器对单次运行错误即整体退出 → 改为记录并继续服务（仅领取/授权错误退出），新增回归；取消场景 fixture 等待期保持运行，使“用户取消”可稳定验证。
- 全量相关包最终回归：db/server/executor/agenthub-cli/executor-cmd/probe/score/coach/report 共 1335 PASS / 0 FAIL / 11 SKIP，退出码 0；SKIP 为环境专属或未启用的实机门，不计通过（实机证据另见上）。
- VM、真实 Claude/pi 仍不在本轮无模型验收结论内。

## 安全边界记录

- 网页后端未获得 Docker/Hyper-V 权限；权限只在 `cmd/ctftutor-executor` 设计的进程边界内。
- 设备 token 只用于执行器↔平台；Worker 只拿单运行能力（协议里无设备 token、无 DSN、无宿主路径）。
- 平台在 cleanup 证据到达前不会把环境记为 closed。
- Windows 连接器未改动，仍是「可信宿主执行，非沙箱」。
