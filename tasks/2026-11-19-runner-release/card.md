---
status: accepted
acceptance_source: docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md
---

# 任务卡：本机受控 runner 发布验收（U1–U6）

- 分支：`feat/runner-release-acceptance`；工作树 `D:/_Project/CTFTutor-runner-release`
- 基线：`d612ff6`；实现提交 `2b69168`（U1/U2）、`55e9f22`（U3/U4/U5）、`e50a2f1`（凭据 smoke）、`084c1a2`（构建缓存修复）、`bc88af7`（runner 校验语法）、`0579e8c`（CLI 符号链接修复）
- 计划：[docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md](../../docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md)
- 边界：只交付「本机受控实验版」；V6 经当次授权，用一次性配置副本与既有登录态，宿主配置未写回；未触碰第三方目标、未切换正式部署
- 未做：正式切换；真实批次 1/1/1 未达成已列为后续；真实回合正文已修复（thinking 回退）
- 后续修复（2026-11-19，`87ddd5a`）：真实工具回合无 text 时以 thinking 落正文；`agenthub/cli` 单测 + server 回归 + 真实验证（Claude 9 条中 8 条非空；pi 5 条中 4 条非空，3 条仅来自 thinking）；发布物已重建为 `cdec49081bff`，并用假 CLI `thinking` 模式在新镜像实跑通过（0 次模型调用）
- 验收：**2026-11-19 用户确认通过**；偏差接受（真实三题批次 1 passed + 2 timeout、真实 CLI 回合正文为空列为后续修复）
- 正式切换：**done（2026-11-19）**；compose 正式栈 `ctftutor` 运行 `ctftutor:cdec49081bff`（9787 管理 / 9788 traffic 回环），健康/登录/schema 通过；8787 旧 ARTEX 未动；恢复点与回滚步骤在仓库外切换记录，待用户验收

## 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U1 构建入口与清单 | done | `scripts/build-runner-release.sh` 从同一 SHA 构建应用→runner→两个出口组件并写清单；`Dockerfile.from-app` 已删除；runner `APP_IMAGE` 无默认值且拒绝 CLI-已装底座；`check-runner-release.mjs` 静态 74 项、清单模式 99 项全过 + Node 测试 40 项通过 |
| U2 隔离编排与出口 | done | 自包含 compose（独立 project/网络/卷、无 socket/data/skills、内部无宿主发布）；proxy 精确 host:port + DNS 私网拒绝 + 拨号用已校验地址；proxy 单测 9 项、network 检查 21 静态 + 7 live 通过 |
| U3 最小配置 | done | `entry.sh` 只复制四个声明文件，缺失跳过、坏 JSON/不可读非零；Go 侧启动扫除与退出清理；凭据 smoke 18 项通过（源摘要不变、无标记泄漏） |
| U4 Linux 后代停止 | done | `agenthub_process_unix.go` 进程组 + `/proc` ppid 链补杀、服务关闭 `CancelAll`；容器内实跑 6 PASS（取消/超时/父退出/停栈/setsid 脱组/并发取消） |
| U5 评测归属 | done | claim 锁批次行校验状态/截止/并发；挂接先行且零行失败；二次检查与 spawn 同锁；重启回收未过期外实例租约；server 646 PASS、db 319 PASS |
| U6 发布验收 | done | 证据汇总 [checkpoint](../../docs/checkpoints/runner-release-acceptance.md)：假 CLI 三题批次 1/1/1 + 13 项浏览器断言、独立恢复库回滚 passed、`verify-runner-release` 30/30；V6 真实运行 Claude/pi 单题 PASS、三题批次 1 passed + 2 timeout（错误题探针判失败但 CLI 超时不退出），6 会话/2m30s，均在预算内；真实回合正文已修复（thinking 回退） |

## 门禁（Verification Contract）

| 门 | 状态 | 证据 |
|---|---|---|
| V1 构建输入 | passed | 清单 `dist/runner-release/manifest-cdec49081bff.json`（含回合正文修复）；`check-runner-release` 99/99、`verify-runner-release` 30/30；runner 内 node v22.23.5、claude 2.1.326、pi 1.5.2、uid 10001；旧 `ctftutor:local`（f8ff2e8a32aa）未变 |
| V2 基础回归 | passed | `./server/` 646 PASS / 0 FAIL / 5 已知 SKIP（355s）；`./db/` 319 PASS / 0 FAIL（78s）；probe/score/coach/report/agenthub-cli 各 ok |
| V3 网络与文件 | passed | `verify-runner-credentials.mjs` 18 项；`verify-runner-network.mjs --static/--live` 0 失败；验收栈实跑：runner 仅 internal、runner/pg 无宿主端口、宿主网关直连与未列域经代理均 BLOCKED、DB/代理/forwarder 声明端口可达、本任务 MCP 回环可达（无令牌 GET 405）、健康页可开且日志 `client config: none` + `engine idle`、无残留临时凭据 |
| V4 进程与调度 | passed | Linux 容器 6 PASS；Windows 定向回归 10 PASS（agent 执行，taskkill 语义不变）；AE5 用例含 spawn 计数 0 |
| V5 页面与协议 | passed | `tsc --noEmit` 0 错、`next build` 静态导出成功；容器内 Playwright 真实浏览器 13 项断言（批次详情 + passed/timeout 深链接）；`/mcp` 无令牌 401 |
| V6 真机 | passed（有偏差） | Claude/Magpie 单题 20s PASS；pi/deepseek 单题 5s PASS；三题批次 1 passed + 2 timeout（错误题探针两次判失败，CLI 未在 20s 内退出）；6 会话、2m30s，均在预算内 |
| V7 恢复收尾 | passed | `ctftutor:local` + `acceptance-postgres.dump`（sha256 校验）在独立库恢复 79 表，健康/登录/读写通过；临时资源与副本已清理 |

## 交接统计（试行口径）

- 读取：计划书 25.8KB、项目契约与 3 份项目记忆；改动文档 5 个（index/README/deploy/architecture/本卡/checkpoint/热状态）
- 纠正过期指令：2（`AGENTS.md` 记 pi 1.0.2，实测 1.5.2；宿主 pi `defaultProvider=magpie` 与容器可用 provider 不符）
- 用户行动次数：1（V6 受控授权）
