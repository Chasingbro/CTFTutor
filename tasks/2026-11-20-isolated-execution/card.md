---
status: done
acceptance_source: docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md
---

# 任务卡：任务级隔离执行后端与环境账本（U1）

- 分支：`feat/isolated-execution-backends`；工作树 `D:/_Project/CTFTutor-isolated-execution`
- 计划：[docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md](../../docs/plans/2026-11-20-1312-feat-isolated-execution-backends-plan.md)
- 范围：仅 U1；不接入真实 Docker/Hyper-V、Worker、模型或外部目标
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

未跑项：真实 Docker/Hyper-V 后端（U3/U5 未实现，按要求不接触真实后端与网络）、真实模型与页面（U6 未接线）。未 commit/push。

## 验证门

- 基线：`go test -count=1 ./agenthub/cli/ ./probe/` → exit 0，2 包 PASS。
- U1 定向：`go test -count=1 -run '^TestExecution' ./db/ ./server/ -v`，使用独立库 `ctftutor_isolated_execution_test` → db 4 顶层 PASS / 0 FAIL / 0 SKIP（8 子测试 PASS）；server 2 顶层 PASS / 0 FAIL / 0 SKIP；exit 0。
- 基线计数复验：分别执行 `go test -json -count=1 ./agenthub/cli/` 和 `go test -json -count=1 ./probe/` → exit 0；CLI 27 PASS / 0 FAIL / 0 SKIP，probe 20 PASS / 0 FAIL / 0 SKIP。
- 静态/文档：`go vet ./db/ ./server/`、`node scripts/check-docs.mjs`、doc-keeper `lint_docs.mjs --root .`、`git diff --check` 均 exit 0；文档门禁 errors=0，lint 0 error / 0 warning。
- 完整回归：未通过收证。首次误用双包并行已停止；串行计数脚本先遇 Windows GBK 解码失败；UTF-8 重跑后专用库发生 advisory lock 等待（`pg_advisory_lock(7337741002)` 被另一会话阻塞），已停止后台命令。没有完整 PASS/FAIL/SKIP 计数，不计通过；需控制器确认本轮测试进程与锁残留后在该独立库串行复验，未强制断库或重启服务。
- stale 检查 exit 0，但 architecture 缺 covers，实际检测 0 份、跳过 1 份，不表示架构语义已自动验证。

## 剩余单元

- U2 受信执行器管理器边界
- U3 每次运行 Docker 后端
- U4 Hyper-V Linux VM 基础镜像与资源策略
- U5 每次运行 Hyper-V Linux VM 后端
- U6 接入现有运行与 MCP 合同
- U7 隔离负向与资源验收套件
- U8 打包、文档与授权真机运行

宿主部署位置、VM 外网络策略和真实后端实现留待对应单元细化，本卡不预先猜测。

## 交接

- 未提交改动须由控制器审查后决定是否提交。
- 测试库为本机临时独立库，仅供本轮 U1 验证；未修改开发库、未重启既有服务。
- 协作统计：读取仓库文档 6 份（按完整文件大小计 69,184 bytes，计划/架构按章节阅读）；改动文档 3 份；纠正过期指令 0 次；用户行动 0 次。代码/测试 5 个文件。
- 并发变动：执行中发现外部进程已创建 `fa9ddec`、`9cd1697`、`21e4f9c` 提交；本会话未执行 commit/push，未撤销这些提交。原有 AGENTS、index 与计划变更由外部进程收编。
