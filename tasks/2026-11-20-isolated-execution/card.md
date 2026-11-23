---
status: done
acceptance_source: docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md
---

# 任务卡：任务级隔离执行后端与环境账本（U1–U3）

- 分支：`feat/isolated-execution-backends`；工作树 `D:/_Project/CTFTutor-isolated-execution`
- 计划：[docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md](../../docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md)
- 范围：U1 账本与合同、U2 受信管理器、U3 Docker 后端；U4–U8 未开始
- 内部矛盾裁决：`closed` 必须有实例停止/销毁证据；`blocked` 仅表示尚未创建实例的预检失败；创建后的失败必须经过清理状态。cleanup_failed 按 backend 熔断，不能仅由 session 终态替代。

## U1 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| schema 幂等环境账本 | done | `execution_environments` 表含 session+epoch、backend、manager owner、实例标识、资源预算、策略摘要、cleanup 状态/证据；同一 schema 重跑保留数据 |
| db API 与测试 | done | 并发创建幂等、旧 epoch fencing、owner 隐藏为 `sql.ErrNoRows`、状态转移、cleanup_failed 后端领取熔断；独立库目标测试 4 个顶层 PASS、8 个子测试 PASS |
| server 合同与测试 | done | 显式 container/linux_vm 选择；无实现时 unavailable，不回退宿主；资源未找到映射 404；目标测试 2 个顶层 PASS |

## U2 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| 受信执行器管理器边界 | done | 策略门禁 + 状态机 + 能力令牌 + `ctftutor-executor check` 入口；U2 缺陷修复：`Manager.Prepare` 重放已存在实例时，仅 preparing/starting/running/stopping 返回 `(view, nil)`，blocked/cleanup_failed/closed 返回包装 `ErrStateTransition` 且含当前状态的错误；请求不同仍为 `ErrInstanceConflict`。新增表驱动 `TestPrepareReplayRequiresLiveState`（4 例），RED 后 GREEN。`go test ./executor/ ./cmd/ctftutor-executor/ -count=1` exit 0（60 RUN = 32 顶层 + 28 子测试 PASS / 0 FAIL / 0 SKIP）；`go vet` 与 `gofmt -l` exit 0 无输出。详见 `.superpowers/sdd/2026-11-20-1312-feat-isolated-execution-backends-plan/task-2-report.md` |

未跑项：Hyper-V 真实后端与 VM 实机（U4/U5 未实现；当前账户无 Hyper-V 管理权限且本机无 Linux 基础 VHDX）、真实模型与页面（U6 未接线）。U3 真实 Docker smoke 已执行并清理。未 push。

## U3 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| 每运行 Docker 容器后端 | done | 硬化参数（cap-drop ALL、no-new-privileges、pids-limit 256、memory/cpus 来自预算、只读根 + tmpfs、非 root 10001、无 socket、仅挂本次工作区）由假 CLI 单测与静态检查双重覆盖；Destroy 先按 `ctftutor.executor` + `ctftutor.run_id` 标签核验再删容器与工作区，重复调用返回同一证据；空引用清理只盘点本项目标签容器。真实 smoke：`CTF_EXECUTOR_DOCKER_SMOKE=1 node scripts/verify-container-isolation.mjs` exit 0；自建自删 `ctftutor-executor-smoke` internal 网络，inspect 复核 privileged=false/readonly=true，诱饵容器存活证明只动本 RunID，结束时容器与网络零残留。详见 `.superpowers/sdd/2026-11-20-1312-feat-isolated-execution-backends-plan/task-3-report.md` |

## U4 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| Linux VM 基础镜像与资源策略 | active | 交付 `deploy/executor/vm/policy.yml`（只登记 `linux_vm`、2 vCPU / 4 GiB / 40 GiB 差分盘 / 256 MiB 制品、并发 1、内部网络名、VHDX ID+sha256 占位）、`cloud-init/{user-data,meta-data}`（非 root `worker`、禁 root 与密码登录、mask 无关服务、无凭据）、`scripts/check-linux-vm-image.mjs`（29 项静态检查 PASS，坏样本 exit 1）、`scripts/check-linux-vm-prerequisites.ps1`（只读预检）。测试：`node --test scripts/check-linux-vm-image.test.mjs` 17 PASS / 0 FAIL（RED 时 15 FAIL）。**实机 blocked**：当前账户未提升且不在 Hyper-V Administrators，`Get-VMSwitch` 报权限不足；本机无任何基础 VHDX，D: 余量 26.72 GiB < 所需 41.25 GiB，内部交换机未创建。真实 VM 启动与 guest readiness smoke 未跑，不记 passed。**集成修复**：`concurrency` 与 `disks[].digest` 已进入 `executor.Policy`（`base_vhdx` 段改为 `disks` 列表），`go run ./cmd/ctftutor-executor check -policy deploy/executor/vm/policy.yml` exit 0，`go test ./executor/ ./cmd/ctftutor-executor/ -count=1` 48 顶层 PASS / 0 FAIL / 1 SKIP；`digest` 仍为占位值，`Concurrency` 限流待 U5。详见 `.superpowers/sdd/2026-11-20-1312-feat-isolated-execution-backends-plan/task-4-report.md` |

## U5 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| 每次运行 Hyper-V Linux VM 后端 | done（实机 blocked，未 accepted） | 交付 `executor/hyperv_backend.go` + 7 个固定 PowerShell 脚本（`deploy/executor/vm/scripts/`：名称/差分盘/交换机/Notes 守卫、Stop→`Remove-VM -Force`→删差分盘→复核→key=value 证据、Collect 只给相对名+sha256、`-ListOwned` 残留盘点）。测试：`go test ./executor/ ./cmd/ctftutor-executor/ -count=1 -v` exit 0，141 结果 = 139 PASS（66 顶层 + 73 子测试）+ 2 SKIP / 0 FAIL；`go vet`、`gofmt -l` 无输出；`node scripts/check-docs.mjs` errors=0；8 个 `.ps1` 语法解析 8/8 OK；`_vm-common.ps1` 守卫只读探针 13/13 PASS。**实机 blocked**：账户未提升且不在 Hyper-V Administrators（`elevated=False`、`hyperv_admin=False`、`Get-VMSwitch` 权限错误），策略基础盘 `D:\ctftutor\executor\vm\images\linux-worker-base.vhdx` 不存在且 `digest` 仍是全零占位（`CTF_EXECUTOR_HYPERV_SMOKE=1` 亦按预期 SKIP 并给出该原因）。真实 VM 创建/启动/readiness/销毁与 VM 外网络强制均未跑，不记 passed；制品 guest→宿主传输属 U6。详见 `.superpowers/sdd/2026-11-20-1312-feat-isolated-execution-backends-plan/task-5-report.md` |

## 验证门

- 基线：`go test -count=1 ./agenthub/cli/ ./probe/` → exit 0，2 包 PASS。
- U1 定向：`go test -count=1 -run '^TestExecution' ./db/ ./server/ -v`，使用独立库 `ctftutor_isolated_execution_test` → db 4 顶层 PASS / 0 FAIL / 0 SKIP（8 子测试 PASS）；server 2 顶层 PASS / 0 FAIL / 0 SKIP；exit 0。
- 基线计数复验：分别执行 `go test -json -count=1 ./agenthub/cli/` 和 `go test -json -count=1 ./probe/` → exit 0；CLI 27 PASS / 0 FAIL / 0 SKIP，probe 20 PASS / 0 FAIL / 0 SKIP。
- 静态/文档：`go vet ./db/ ./server/`、`node scripts/check-docs.mjs`、doc-keeper `lint_docs.mjs --root .`、`git diff --check` 均 exit 0；文档门禁 errors=0，lint 0 error / 0 warning。
- 完整回归（控制器补证）：全新库 `ctftutor_isolated_r2_test` 上 `go test -count=1 -p 1 ./db/` → ok 117.9s；`./server/` → ok 332.9s。此前复用库的 5 例失败属已知复用污染（4 例为记忆基线记录，另 1 例同源），换新库后全部消失，不计为回归。
- stale 检查 exit 0，但 architecture 缺 covers，实际检测 0 份、跳过 1 份，不表示架构语义已自动验证。

## U6 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U6a 服务端协议与登记 | done | 新增隔离执行器协议（`executor/run_protocol.go`）与平台设备端点 `/api/agenthub/executor/runs/{claim,events,lease,stop,cleanup}`（设备 token 鉴权、owner+epoch 守卫、cleanup 证据门）；派题分支先过 `IsolatedDispatchGate` 再登记 session+环境+启动授权，未登记/未就绪一律拒绝且零 spawn；`execution_location` 约束幂等放宽到 container/linux_vm，旧库升级同样生效。独立库 `ctftutor_u6_test` 上 5/5 集成用例 PASS（未登记零副作用、claim 归属、缺证据不复 closed、重复 cleanup 幂等、设备路径 JWT 豁免）。详见 `.superpowers/sdd/2026-11-20-1312-feat-isolated-execution-backends-plan/task-6a-report.md` |
| U6b 前端执行位置入口 | partial | 已做：`executionBadge` 区分 `Docker 容器（隔离）` / `临时 Linux VM（隔离）`，连接卡片显示执行位置；`dispatchBlockReason` 对隔离连接要求绑定执行器 + 连接级授权（与 Windows 同闸门、文案区分）。验证：`connector-quick-add.test.ts` PASS、`tsc --noEmit` exit 0、改动文件 biome 0 error。未做：创建隔离连接的页面入口（连接与执行器配对仍需 API/SQL 预置），R1 的「页面显式选择」只到展示与拦截层 |

过程偏差：两次实现代理因上游连接中断失败，第二次遗留 9 处 API 签名误用与未接线；控制器修复并补齐路由注册/豁免表/dispatch 分支与集成测试，本轮无独立子代理审查。

## 剩余单元

- U6b 前端执行位置入口（deferred，见上）
- U7 隔离负向与资源验收套件（Docker 侧可实跑，VM 侧 blocked）
- U8 打包、文档与授权真机运行

宿主部署位置、VM 外网络策略和真实后端实现留待对应单元细化，本卡不预先猜测。

## U7 / U8 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U7 双后端负向验收 | done（VM 侧 blocked） | `CTF_EXECUTOR_DOCKER_SMOKE=1 node scripts/verify-isolated-backends.mjs` → 21 PASS / 0 FAIL / 1 SKIP。容器侧实测：无特权、cap-drop ALL、no-new-privileges、只读根、非 root、无 docker socket、仅挂本次工作区；跨运行工作区不可见；internal 网络无外网出口且解析失败；删除后容器与端口消失；清理零残留。VM 侧 SKIP 并记录 blocked 原因（无管理权限、无基础 VHDX），不计通过 |
| U8 发布记录与文档 | done（发布物未建） | 新增 [checkpoint](../../docs/checkpoints/isolated-execution-backends.md)（门禁结论、21 项明细、5 条未证项、安全边界）；更新 `docs/architecture.md` 能力落点与 `docs/index.md` 导航；热状态已刷新。Worker 镜像未按发布清单构建，策略内镜像/VHDX 摘要仍为占位值；未合并、未推送、未部署 |

## 本轮无模型容器闭环
- 宿主自检防回退：container/linux_vm/未知位置返回 409；Windows、本地路径与跨 owner 行为回归通过，5 子例 PASS。
- 已接 fixture-only 独立执行器 `serve`、持久防重放账本、有界事件、租约与硬截止、固定 MCP 中继、实际策略装载。worker 仅在独立 internal 网络，以 stdin/stdout JSONL 与宿主中继交互，无模型和设备 token。
- 真 HTTP + 独立 PG + Docker：正确/错误/取消 3 PASS / 0 FAIL / 0 SKIP；错误候选直接断言 exit=0 且 session=failed；每条 environment=closed、容器与网络 absent。详见 [checkpoint](../../docs/checkpoints/isolated-execution-backends.md#无模型容器闭环补证)。
- 独立审核两项 P1（未确认清理误记 closed、续租截断 MCP token）已修复；回归通过。现有服务未重启、本轮改动未提交；真实 Claude/pi、VM、独立两进程部署验收未跑。
- 追加（最终版本）：修复迟到裁决覆盖取消（会话级原子守卫 + task→session 锁序）与“单次运行失败即退出”后，重建双进程二进制并以 headless Edge+CDP 真实点击复验题13/14/15：done/failed/canceled，页面显示“已解出/未解出/已取消”；均 1 回合、环境 closed、清理证据一致、ledger 16/16、worker 与网络 0、profiles 0。全量 1335 PASS / 0 FAIL / 11 SKIP。详见 checkpoint。

## U10 无模型 VM 闭环（2026-11-22）

| 判据 | 结果 |
|---|---|
| 真实隔离负向 | PASS（413.37s）：DNS 严格 0、正确/错误 pin、宿主诱饵与非 22 拒绝、无默认路由/IPv6、无 sudo |
| 平台三场景 | PASS（1236.10s，0 SKIP）：correct done / wrong failed / cancel canceled；各 1 回合、环境 closed、cleanup absent、ledger closed |
| 4G/40G 终局 | PASS：runtime prepare/start/ready/run/stop/destroy 均无错；correct 平台匹配后取消 worker；每场景 Prepare 约 5m34–5m37（冷缓存摘要） |
| 资源守恒 | VM/diff/seed/workspace、独立 PG 全清理；sealed 盘只读且 LastWrite 未变 |
| 旧 Kali | 已按确认删除 VM 注册与 19.13 GiB 磁盘；D: 空闲 39.97 GiB |
| 未证 | IP/MAC/IPv6 spoof、U13 浏览器/全量回归、U11 真实容器客户端 |
| 状态 | U10 无模型 VM 闭环通过；真实模型未调用；本地提交不推送 |

## U11 容器客户端第一阶段（2026-11-23）

| 判据 | 结果 |
|---|---|
| 容器 wrapper | `deploy/executor/client-wrapper.mjs`：回环 MCP 中继、每运行随机令牌、固定五工具、Claude/pi 固定 argv、取消清理；事件 flag 脱敏 |
| worker 选择 | `executor/container_worker.go` 仅接受受信 `fixture/claude/pi`，默认 fixture；受信 kind 覆盖调用方输入；`HOME=/workspace`，硬化参数不变 |
| 测试 | `node --test deploy/executor/*.test.mjs` 22 PASS / 0 FAIL；`go test ./executor/ ./cmd/ctftutor-executor/ -count=1` 两包 ok |
| 真实 smoke | Claude exit 0，调用 `get_task_brief` 并收到 assistant/result；pi exit 0 仅 settled、无 MCP；未再重试 |
| 修复 | 取消 AUTH_TOKEN→API_KEY 映射；只读根补 `/tmp` tmpfs；pi MCP 改全局 `.pi/agent/mcp.json` + `exposure:direct`；假端点确认请求已带 9 工具，但真实 pi 仍 settled、无 MCP |
| 平台级真实验收 | Claude/pi 各一次 PASS：session/task done、probe pass、环境 closed、清理证据齐全；pi 用临时工具型模型 |
| U12 VM 真实验收 | Claude 2.1.326 / pi 1.5.2 在 2G/32G VM 内各一次 PASS；固定 bundle + 3425 ACL；probe、环境 closed、VM/diff/workspace absent |
| U12 取消 | 真实 Claude ready 后平台取消：session canceled、task created、VM/diff/workspace absent |
| U12 网络负向 | 4 条 ACL 下 bait/非22 拒绝、默认路由/IPv6/DNS=0、错误 pin 拒绝、worker 无 sudo；清理 absent |
| spoof 归因 | IP/MAC 独立正负对照 PASS（正确源/MAC 连通，伪造源/MAC 拒绝，恢复后连通）；IPv6 `not_run` 已由用户接受（2026-11-23），不扩边界 |
| U11 浏览器 | 真实 Edge 打开真实 session：页面 done、flag 探针通过、工具轨迹 get_task_brief/submit_flag（flag 脱敏） |
| U11 取消 | 真实 Claude 容器 ready 后平台取消：session canceled、task created、环境 closed、容器清理 absent |
| 仍未启用 | 无（U11/U12 四格已通过；U12 仍需按项目发布/基线策略决定是否固化 bundle 来源） |

## U13 回归（2026-11-23）

- 独立库 `u13_reg_test` 上 `go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/ -count=1 -p 1`：六包全部 `ok`、0 FAIL；库已删除。
- `executor`/`cmd` 定向测试通过；`tsc --noEmit` exit 0。Biome 被并行会话升级的 `node_modules` 2.6.8 与锁定 2.5.1 不匹配阻塞，未改仓库。
- 本地栈（`-tags embedui` + 独立 PG）用 headless Edge 完成登录并加载工作台；派题入口在新建题目向导 `dispatchAgent`。
- **live 浏览器派题/取消已通过（2026-11-23）**：真实配对 isolated connection #3 + fixture executor + draft 绑定；Edge 向导完成保存与「指派智能体」，任务 #1 运行、回合 waiting；点击「取消运行」后页面「已取消」。session canceled、环境 closed、清理 `container=absent network=absent`、ledger closed、无 worker 残留。期间发现并重建了缺少该路由的旧内嵌 UI。
- 当前代码容器闭环：独立库启用 `CTF_CONTAINER_LOOP_E2E=1`，correct/wrong/cancel 三场景 PASS（11.83s），环境 closed、清理 absent。

## 交接

- 未提交改动须由控制器审查后决定是否提交。
- 测试库为本机临时独立库，仅供本轮 U1 验证；未修改开发库、未重启既有服务。
- 协作统计：读取仓库文档 6 份（按完整文件大小计 69,184 bytes，计划/架构按章节阅读）；改动文档 3 份；纠正过期指令 0 次；用户行动 0 次。代码/测试 5 个文件。
- 并发变动：`fa9ddec`、`9cd1697`、`21e4f9c` 等提交均由控制器在审查后创建，不是外部会话产物。
