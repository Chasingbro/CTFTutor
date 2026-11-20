# Windows 连接器验收证据（骨架）

> 计划：[2026-11-20-0002-feat-windows-agent-connector-plan.md](../plans/2026-11-20-0002-feat-windows-agent-connector-plan.md)
> 任务卡：[tasks/2026-11-20-windows-agent-connector/card.md](../../tasks/2026-11-20-windows-agent-connector/card.md)
> 操作手册：[windows-connector.md](../windows-connector.md)
> **验收（2026-11-20，用户确认）**：本轮范围限定为「连接器 + 外部 Claude/pi 识别与接入」；真实自动判题（V6）不作为本次验收项。
> 状态：骨架，待 V5/V6/V7 证据回填。本文件不写凭据、token、配对码、真实 flag 或本机路径。
> 未执行的检查不得写成通过；V6 未获当次授权时记 `blocked`。

## 候选身份

- 分支 `feat/windows-agent-connector`（工作树 `D:/_Project/CTFTutor-windows-connector`），基线 `2e3b368`。
- 连接器产物由 `scripts/build-windows-connector.sh` 生成，清单 `dist/windows-connector/manifest-<sha>.json`
  （schema `ctftutor-connector-build/v1`），身份字段：源码提交、`dirty`、`source.version`、
  `target{goos,goarch,cgo}`、`artifact.sha256`。
- 2026-11-20 本机构建自检（**工作区 dirty，仅作本机验证，不是发布身份**）：提交 `2e3b36855fd9` +
  `-dirty`，`source.version=0.1.0-u2`，`target=windows/amd64/CGO 0`，`ctftutor-connector.exe version`
  输出 `ctftutor-connector 0.1.0-u2 (protocol 1, windows/amd64)`，清单 sha256 与 `SHA256SUMS` 一致。
- 门禁环境：Windows 主机；Windows 专属用例记录 `GOOS=windows`，其他平台 SKIP 不计通过。
- 干净构建（提交 `7ae638f67453`）：`manifest-7ae638f67453.json`，`dirty=false`，产物 SHA256 记录在 `SHA256SUMS`。

## 门禁结论

| 门 | 结论 | 证据指针 |
|---|---|---|
| V1 合同与权限 | passed | 独立库最终回归：db **338 PASS / 0 FAIL**（ok 81s）、server **685 PASS / 0 FAIL / 5 SKIP**（ok 258s）；配对单次/过期、设备与用户 token 不可互换、跨 owner 404、secret 不序列化、旧连接兼容均有用例 |
| V2 发现与配置 | passed | connector 与 cmd 合计 **94 PASS / 0 FAIL**（含 16 项发现、19 项配置、serve 循环）；真实 smoke：Claude 2.1.326（原生 `bin/claude.exe`）与 pi 1.5.2（node bundle）均 `state=discovered`，无 `.cmd` 进 argv，0 次模型调用 |
| V3 生命周期 | passed（有限承诺） | 服务端运行/取消/租约 24 PASS；connector serve 循环含 `-race` 通过；零重复 spawn、lease stop 关 Job、输出 seq 去重。限制：控制通道 `cancel_run` 未实现，取消经 lease 下发（最长一个租约周期）；Job 不拦 WMI/schtasks 逃逸 |
| V4 协议闭环 | passed（假 CLI） | 服务端运行全链用假 CLI/fixture：claim→start→events→lease stop→cleanup、MCP 中继 127.0.0.1+随机密钥+session 校验；真实派题未跑（会启动真实模型，未获授权） |
| V5 页面回归 | partial | `tsc --noEmit` 0 错、biome 0 错、`next build` 静态导出成功；快速添加/风险提示/评测拒绝只做了状态测试与 API smoke，**真实浏览器未验收** |
| V6 真机 | failed（链路已验证，裁决未达成） | 真实 Claude 经连接器运行 `[0CTF 2016]piapiapia`（远程、手工验证、无 checkpoint）：49 条回合 / 70,601 字符 / 49 条工具回合，模型完成多步利用并产出多个 flag 候选；任务无确定性探针，无法自动判定，10 分钟上限后人工取消并确认进程树停止。运行需在验证库同时开启连接 `bypass_perms` 与 `agent_platforms.connector_allow_bypass=1`，产品接口目前无此显式授权路径（缺口） |
| V7 文档与部署 | passed | 手册、构建脚本与 manifest 就位；`check-docs` PASS、doc lint 0 error/0 warning。构建清单带 `dirty`，提交后应重跑构建取干净身份 |

## 安全边界记录

- 宿主执行是**受信任 Windows 执行，非容器沙箱**（R13）：Job Object 只收其内普通后代，不拦 WMI/schtasks
  等显式逃逸；不杀用户已有 Claude/pi 会话。
- ScopeGuard 仍裁决平台探针；不宣称 `task_scope` 是宿主网络强隔离，CLI 自身联网不受限（R13）。
- Windows 连接默认不绕过权限（创建接口拒绝 `bypass_perms=true`）；派题前需连接级一次性授权（R5/R14）。
- 密钥不进前端、argv、`env_json`、任务快照与日志；运行副本带标记、退出即清理，宿主原件只读（R12）。
- 配对 token 服务端只存摘要，本机 DPAPI 当前用户作用域保存；跨用户/跨机器不可用（R10/KTD2）。
- 真实模型调用、真实登录态、外部 provider 费用默认不做，须当次授权（R16）。

## 本轮已执行（2026-11-20）

| 命令 | 结果 |
|---|---|
| `go test -count=1 ./connector/ ./cmd/ctftutor-connector/` | `ok`（connector 14.0s、cmd 0.9s） |
| `bash scripts/build-windows-connector.sh --dry-run` / 正式 | 退出 0；产物内嵌 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` 校验通过 |
| `dist/windows-connector/ctftutor-connector.exe version` | `ctftutor-connector 0.1.0-u2 (protocol 1, windows/amd64)` |
| `node scripts/check-docs.mjs` | 硬检查 PASS（errors=0） |
| doc-keeper `lint_docs.mjs --root .` | 0 error, 0 warning |

## 未证项

1. **可判定的真实解出**：本次远程手工题无 checkpoint，未能由探针确认 flag；需另用本地 solve + `flag_match` 题复验。
2. **产品化 bypass**：真实运行需连接 `bypass_perms=true` 且部署开关 `connector_allow_bypass=1`；当前 API 禁止网页设置，验证采用测试库人工开启，属待补的显式授权入口。
3. **V5 浏览器验收**：快速添加四步、风险提示、评测拒绝未在真实浏览器复测。
4. **非管理员账户启动**：产物无提权清单、无服务安装，但未在标准用户会话实测。
5. **Windows Job Object 边界**：显式逃逸（WMI/schtasks）、嵌套 Job、跨会话行为未构造用例；取消控制命令未实现，依赖 lease 下发。
6. **真实模型临时配置**：源摘要不变与运行副本清理仅在 fixture/单元层验证，需真机复核。
