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
| db API 与测试 | done | 并发创建幂等、旧 epoch fencing、owner 隐藏为 `sql.ErrNoRows`、状态转移、cleanup_failed 后端领取熔断；独立库目标测试 4 个顶层 PASS、12 个子测试 PASS |
| server 合同与测试 | done | 显式 container/linux_vm 选择；无实现时 unavailable，不回退宿主；资源未找到映射 404；目标测试 2 个顶层 PASS |

## 验证门

- 基线：`go test -count=1 ./agenthub/cli/ ./probe/` → exit 0，2 包 PASS。
- U1 定向：`go test -count=1 -run '^TestExecution' ./db/ ./server/ -v`，使用独立库 `ctftutor_isolated_execution_test` → db 4 顶层 PASS / 0 FAIL / 0 SKIP（12 子测试 PASS）；server 2 顶层 PASS / 0 FAIL / 0 SKIP；exit 0。
- 尚未执行：完整 `db`/`server` 回归与文档门禁，待收尾验证者执行。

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
- 读取文档：根 `AGENTS.md`、热状态、`docs/architecture.md` 测试规则、U1 计划章节及现有 db/server 相关实现（约 12 个文件）。改动文档：本任务卡 1 个；代码/测试 5 个文件。
