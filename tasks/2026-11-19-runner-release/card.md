---
status: active
acceptance_source: docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md
---

# 任务卡：本机受控 runner 发布验收（U1–U5）

- 分支：`feat/runner-release-acceptance`；工作树 `D:/_Project/CTFTutor-runner-release`
- 基线：`d612ff6`；实现提交 `2b69168`（U1/U2）、`55e9f22`（U3/U4/U5）、`e50a2f1`（凭据 smoke）、`084c1a2`（构建缓存修复）
- 计划：[docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md](../../docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md)
- 边界：只交付「本机受控实验版」；未注入真实凭据、未调用模型、未触碰第三方目标、未切换正式部署
- 未做：U6（真实 Claude/pi、三题模型批次、正式切换、回滚演练）须单独授权

## 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U1 构建入口与清单 | done | `scripts/build-runner-release.sh` 从同一 SHA 构建应用→runner→两个出口组件并写清单；`Dockerfile.from-app` 已删除；runner `APP_IMAGE` 无默认值且拒绝 CLI-已装底座；`check-runner-release.mjs` 74 项 + Node 测试 40 项通过 |
| U2 隔离编排与出口 | done | 自包含 compose（独立 project/网络/卷、无 socket/data/skills、内部无宿主发布）；proxy 精确 host:port + DNS 私网拒绝 + 拨号用已校验地址；proxy 单测 9 项、network 检查 21 静态 + 7 live 通过 |
| U3 最小配置 | done | `entry.sh` 只复制四个声明文件，缺失跳过、坏 JSON/不可读非零；Go 侧启动扫除与退出清理；凭据 smoke 18 项通过（源摘要不变、无标记泄漏） |
| U4 Linux 后代停止 | done | `agenthub_process_unix.go` 进程组 + `/proc` ppid 链补杀、服务关闭 `CancelAll`；容器内实跑 6 PASS（取消/超时/父退出/停栈/setsid 脱组/并发取消） |
| U5 评测归属 | done | claim 锁批次行校验状态/截止/并发；挂接先行且零行失败；二次检查与 spawn 同锁；重启回收未过期外实例租约；server 646 PASS、db 319 PASS |

## 门禁（Verification Contract）

| 门 | 状态 | 证据 |
|---|---|---|
| V1 构建输入 | passed | 清单 `dist/runner-release/manifest-084c1a2d97c3.json`；镜像 ID/版本与清单一致；旧 `ctftutor:local` 未被覆盖 |
| V2 基础回归 | passed | `./server/` 646 PASS / 0 FAIL / 5 已知 SKIP（355s）；`./db/` 319 PASS / 0 FAIL（78s）；probe/score/coach/report/agenthub-cli 各 ok |
| V3 网络与文件 | passed | `verify-runner-credentials.mjs` 18 项；`verify-runner-network.mjs --static/--live` 0 失败（仅本机监听器） |
| V4 进程与调度 | passed | Linux 容器 6 PASS；Windows 定向回归 10 PASS（agent 执行，taskkill 语义不变）；AE5 用例含 spawn 计数 0 |
| V5 页面与协议 | partial | `tsc --noEmit` 0 错、`next build` 静态导出成功；真实浏览器与 MCP 端到端留给 U6 |
| V6 真机 | blocked | R12 未授权 |
| V7 恢复收尾 | not_run | U6 |

## 交接统计（试行口径）

- 读取：计划书 25.8KB、项目契约与 3 份项目记忆；改动文档 4 个（index/README/本卡/热状态）
- 纠正过期指令：1（`AGENTS.md` 记 pi 1.0.2，实测 1.5.2）
- 用户行动次数：0（本轮无用户操作）
