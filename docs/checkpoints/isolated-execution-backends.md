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

1. 受信管理器进程尚未实现「向平台 claim」的传输层（协议类型已具备，管理器运行循环未接）。
2. 前端没有隔离后端选择入口（U6b deferred）。
3. Hyper-V VM 创建/启动/readiness/销毁/网络强制全部未跑。
4. Worker 镜像未按发布清单构建，策略内镜像/VHDX 摘要仍是占位值。
5. cmd/ctftutor 与 cmd/ctftutor-executor 未在同一部署中联调。

## 安全边界记录

- 网页后端未获得 Docker/Hyper-V 权限；权限只在 `cmd/ctftutor-executor` 设计的进程边界内。
- 设备 token 只用于执行器↔平台；Worker 只拿单运行能力（协议里无设备 token、无 DSN、无宿主路径）。
- 平台在 cleanup 证据到达前不会把环境记为 closed。
- Windows 连接器未改动，仍是「可信宿主执行，非沙箱」。
