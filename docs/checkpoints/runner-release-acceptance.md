# runner 发布验收证据（2026-11-19）

> 计划：[2026-11-19-1720-feat-runner-release-acceptance-plan.md](../plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md)
> 任务卡：[tasks/2026-11-19-runner-release/card.md](../../tasks/2026-11-19-runner-release/card.md)
> 摘要与指针；凭据、口令、真实 flag 正文不在此文。
> **验收：2026-11-19 用户确认通过；偏差接受（见 V6 记录）。**

## 候选身份

- 分支 `feat/runner-release-acceptance`（工作树 `D:/_Project/CTFTutor-runner-release`），基线 `d612ff6`。
- 源码短 SHA `cdec49081bff`（含回合正文修复 `87ddd5a`）；清单 `dist/runner-release/manifest-cdec49081bff.json`（schema `ctftutor-runner-release/v1`）。
- 镜像：`ctftutor:cdec49081bff`、`ctftutor-runner:cdec49081bff`、`ctftutor-egress-proxy:cdec49081bff`、`ctftutor-model-forward:cdec49081bff`；`verify-runner-release` 30/30，镜像 ID/标签与清单一致，应用镜像 revision label = `cdec49081bff…`。
- 历史候选 `0579e8cae967`（回合正文修复前）保留但不再作为当前发布物。
- 容器内客户端：node v22.23.5、claude 2.1.326、pi 1.5.2；runner uid 10001。
- 边界：本机受控实验版；CLI 为受信任执行主体（R1），不声称同容器秘密隔离。

## 门禁结论

| 门 | 结论 | 证据指针 |
|---|---|---|
| V1 构建输入 | passed | 清单 `dist/runner-release/manifest-cdec49081bff.json`（含回合正文修复，应用镜像 revision 一致）；`check-runner-release` 清单模式 99/99、`verify-runner-release` 30/30、Node 测试 49/49；runner 内 node v22.23.5、claude 2.1.326、pi 1.5.2；旧 `ctftutor:local`（f8ff2e8a32aa）未被覆盖 |
| V2 基础回归 | passed | server 646 PASS / 0 FAIL / 5 已知 SKIP（355s）；db 319/0/0（78s）；probe/score/coach/report/agenthub-cli 全 ok；独立新库 |
| V3 网络与文件 | passed | 凭据 smoke 18 项；network 静态 21 + live 7 项；验收栈仅 internal、无宿主端口、宿主网关直连与未列域经代理 BLOCKED、声明端口可达、MCP 回环可达（无令牌 GET 405）、`client config: none`、无残留秘密副本 |
| V4 进程与调度 | passed | Linux 容器实跑 6 PASS（取消/watchdog/父退出/停栈/setsid 脱组/并发取消）；Windows 全包回归未退化；AE5 spawn=0 断言 |
| V5 页面与协议 | passed | `tsc --noEmit` 0 错、`next build` 静态导出成功；容器内 Playwright 真实浏览器 13 项断言（批次详情 + passed/timeout 深链接） |
| V6 真机 | passed（有偏差） | Claude Code 2.1.326 经 Magpie 单题 20s PASS；pi 1.5.2/deepseek 单题 5s PASS；三题真实批次 1 passed + 2 timeout（错误题探针两次判失败，但 CLI 未在 20s 时限内退出 → 终态 timeout）；6 个 CLI 会话、墙钟 2m30s，均在授权预算内 |
| V7 恢复与收尾 | passed | 独立恢复库演练：`ctftutor:local`(f8ff2e8a32aa) + `acceptance-postgres.dump`（sha256 校验）恢复 79 表，健康/登录/读写成功；临时容器/卷/网络/凭据文件已清理；开发库与共享数据零触碰 |

## AE 对账

- AE1：新构建不引用同名旧 runner 产物；`Dockerfile.from-app` 已淘汰；`APP_IMAGE` 无默认值且拒绝 CLI-已装底座。
- AE2：无客户端配置时健康页可用、`client config: none`、engine idle；源目录只读、替身标记不泄漏。
- AE3：取消/超时/父退出/停栈后后代 pid、监听端口与写入均停止；脱组 `setsid` 后代亦被清除。
- AE4：三题批次（假 CLI correct/wrong/timeout）终态 1/1/1，新任务不借模板证据；`completed` 未当作三题通过。
- AE5：claim 后与 spawn 边界取消均零新进程；挂接零行/失败完整结算、无孤儿。

## V6 记录

- 授权口径：Claude（经本机 Magpie）与 pi 各 1 题 + 三题批次；并发 1；单题 ≤10 分钟；总墙钟 ≤40 分钟；调用 ≤10 次。
- 结果（2026-11-19 22:26–22:29，墙钟 2m30s，CLI 会话 6 个）：
  - Claude 单题：session/task `done`、`flag_probe_id` 非空、20s，PASS。
  - pi 单题：session/task `done`、`flag_probe_id` 非空、5s，PASS。
  - 三题批次：`passed=1`（correct，probe 通过）、`timeout=2`；错误题探针实际判失败（哈希不匹配，重跑 1 次仍同样），但真实 CLI 收到拒绝后未在 20s 内退出，先触发尝试时限，故尝试终态为 `timeout` 而非 `failed`。
  - 对账：尝试均在新任务 #6–#9；模板 #3–#5 未被借用；egress 仅放行 `api.deepseek.com:443`，28 次 `api.anthropic.com:443` 被拒；model-forward 5 条会话与 5 次 Claude 运行对应。
  - 清理：隧道/栈/卷/网络已删，一次性配置副本已删，宿主配置未写回。
- 已记录偏差：
  1. 真实三题批次未达成 1/1/1（错误题终态为 timeout；探针层失败成立）。
  2. 真实 CLI 的 assistant 回合正文落库为空（假 CLI 正常）——**已修复（2026-11-19，`87ddd5a`）**：真实回合只有 `thinking+tool_use`、text 块为 0，解析器现于无 text 时以 thinking 落正文；`agenthub/cli` 单测、server 定向回归与真实验证通过——Claude 9 条助手回合 8 条非空；pi（宿主 1.5.2，5 个模型请求）5 条回合 4 条非空，其中 3 条仅来自 thinking，session/task `done`、探针 3/3。
  3. 宿主 pi 配置实际为 `defaultProvider=magpie` 且容器内无该 provider；仅在一次性副本改为 `deepseek/deepseek-flash`，宿主未改。

## 判定口径与切换状态

- 批次判定：错误候选以 flag 探针结果为准（探针失败即未解出）；CLI 未在尝试时限内退出时，尝试终态记 `timeout`。`completed` 或退出码 0 都不计为通过。
- 新镜像行为验证（2026-11-19，0 次模型调用）：假 CLI `thinking` 模式在 `cdec49081bff` 上落库 assistant 正文 = `thinking-fallback-e2e…` 且保留 1 个工具事件；runner/egress/forwarder 容器镜像 ID 与清单逐一一致。
- 正式切换（2026-11-19）：已切到发布镜像 `ctftutor:cdec49081bff`（容器镜像 ID 与清单 `images.app.id` 一致），compose 正式栈（project `ctftutor`）在 `9787`（管理）/`9788`（traffic，仅回环）提供服务；`/api/health` = `version runner-release-cdec49081bff`、`/login` 200、`evaluation_*` 表 3 张（schema 已迁移）；8787 的旧 ARTEX 未触碰。首次启动生成新 JWT key，旧登录令牌失效需重新登录。
- 恢复点：仓库外切换目录保存卷快照 `pgdata-volume-pre-switch.tar.gz`（12.7MB）、旧镜像 ID（`ctftutor:local` f8ff2e8a32aa）、`config.json` 副本与回滚步骤；回滚未执行，步骤见该目录 `README-switch.md`。

## 未证项与后续

- 正式切换（停候选栈、换发布标签、恢复正式配置）仍需单独授权。
- 自动重试语义、token/费用硬预算、非回环容器靶机固定评测不在本轮。
- 未跑 `-race`；CLI 正常退出后才 setsid 的后代仅靠进程组兜底，未构造该组合用例。
