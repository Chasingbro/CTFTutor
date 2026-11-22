---
title: Hyper-V 实机与真实 Claude/pi 验收 - Plan
type: test
date: 2026-11-22
artifact_contract: ce-unified-plan/v1
product_contract_source: existing-isolated-execution-plan
execution: code
---

# Hyper-V 实机与真实 Claude/pi 验收 - Plan

## Goal Capsule

- **Objective**：维护者能从平台派发本地测试题，在一次性 Linux VM 中使用真实 Claude/pi，看到可追溯的会话与确定性裁决，并确认取消或结束后无本轮运行残留。
- **Means**：按 KTD1 分阶段验证现有隔离执行链，只补阻断验收的接线与缺陷。
- **Authority**：[原隔离后端计划](2026-11-20-1312-feat-isolated-execution-backends-plan.md)拥有产品合同 R1–R13、F1–F3、AE1–AE6；本文件只拥有本轮实施顺序、实机验收与授权检查点。Product Contract unchanged。
- **Execution profile**：分支 `test/hyperv-real-cli-acceptance`，起点 `071ef85`；单分支交付，不自动合并、推送、发布或重启既有服务。并发沿用原计划 R12。
- **Ownership**：实现者先复现再修复；独立验证者核对实机证据；单一收尾者维护现有任务卡与 checkpoint。只有用户确认才能置 accepted。
- **Stop conditions**：沿用原计划 R4–R13。发现未授权网络可达、宿主秘密可读、答案泄漏、清理不确定或取消被迟到裁决覆盖，停止后续真实调用；先撤销本轮能力并处置本轮实例，不清理无关资源。

---

## Product Contract

### Summary

先验证 Hyper-V 前置与基础盘，再跑 VM 无模型闭环；通过后在容器中验证真实 CLI，最后分别在 VM 中复验 Claude 与 pi。容器结果不替代 VM 结果，历史宿主客户端验收不替代本轮隔离验收。

### Problem Frame

现有容器假 CLI 三场景已有独立进程和浏览器证据，但 VM 与真实模型不在该结论内。Hyper-V 生命周期实现存在，不代表 guest 输入、Worker、MCP 与制品回传已联通；执行器目前还拒绝非 fixture 模式。仅准备基础盘或看到 VM Running，无法证明用户能完成隔离解题。

### Requirements

本轮直接引用原计划的稳定编号，不重新定义或放宽要求：

| 原计划要求 | 本轮覆盖 |
|---|---|
| R1–R3 | 显式后端、统一 session/epoch 与运行隔离；U10、U11、U12 |
| R4–R7 | 管理器分权、外部网络强制、受限输入与裁决数据隔离；U9–U12 |
| R8–R10 | 生命周期、取消/超时/丢租/进程异常、清理失败熔断；U10、U12 |
| R11–R13 | 本地确定性测试题、资源预算、独立库与逐次授权；U9–U13 |

### Scope Boundaries

- **In scope**：权限与资源预检、无秘密基础盘、每运行差分盘、guest 通道、运行时接线、受控出口、真实 Claude/pi、必要缺陷修复及浏览器验收。
- **Deferred to Follow-Up Work**：新执行后端、共享 VM 池、并发扩容、远程真实平台题、无人值守在线评测、完整前端连接创建向导。
- **Considered and not built**：不借助宿主执行或 Default Switch 绕过阻塞；不为本轮另建结果账本、问卷或历史进度体系。现有入口能完成验收就不改 UI；入口确实阻断派题时，仅补满足原计划 R1 的最小选择与状态展示。

---

## Planning Contract

### Existing Evidence

| 已核对位置 | 规划基线 | 限制 |
|---|---|---|
| `docs/checkpoints/isolated-execution-backends.md` | 容器假 CLI 正确、错误、取消及浏览器最终复验有记录 | 历史证据；VM、真实 Claude/pi 未证 |
| `cmd/ctftutor-executor/serve.go` | 入口要求 `-fixture-only`，构造 `NewFixtureRuntime` | 非 fixture 的真实客户端运行尚未开放 |
| `executor/fixture_runtime.go` | runtime 只接 container | VM 平台闭环需要接线，不能只替换策略 |
| `executor/hyperv_backend.go`、`deploy/executor/vm/scripts/` | 已有差分盘及生命周期实现 | 不等于 VM guest 数据面可运行 |
| `deploy/executor/vm/scripts/start-run-vm.ps1` | 启动检测 Hyper-V heartbeat | 心跳不证明 Worker、SSH 或 MCP 就绪 |
| `deploy/executor/vm/cloud-init/user-data` | 非 root、禁密码登录；授权公钥列表为空 | 运行级 seed 注入与认证通道须核对并补齐 |
| `deploy/executor/vm/README.md`、现有任务卡 | 历史权限、基础盘及磁盘空间阻塞 | 当前权限、剩余空间与已有资产必须重新预检 |

不在规划阶段运行 VM 或验证模型；上述事实来自源码及现有证据。后续依赖具体 Hyper-V、Linux cloud image 或 CLI 版本的配置，执行前查该版本官方说明，不把历史版本与文档当当前事实。

### Key Technical Decisions

- KTD1. **先 VM 无模型，再容器真实 CLI，最后 VM 真实 CLI**（session-settled: user-approved — chosen over 直接在 VM 调真实模型：先分离虚拟化、客户端协议和模型调用故障）。顺序为 U9 → U10 → U11 → U12 → U13；不改变原计划 R13 的当次授权要求。
- KTD2. **沿用现有 Loop 与 CLI 驱动**：复用 claim/lease/events/stop/cleanup、`agenthub/cli/` 的 Claude/pi 事件语义及固定 SessionMCP；fixture 保留独立可运行，不新增另一套任务状态机。
- KTD3. **guest 通道使用运行级密钥与固定操作**：通过专用 internal 交换机上的受限 SSH 传输任务输入、启动固定 Worker 和回收制品；校验 guest 主机身份，不关闭 host-key 校验。运行级授权公钥经只读 NoCloud seed 注入，私钥只在受信管理器本轮目录，基础盘无密钥。销毁时回收 seed、密钥与通道；遵守原计划 R4、R6、R7。
- KTD4. **网络按外部强制门验证**：internal 交换机只是前提，不是出站白名单证明。先无默认出口，后使用专用受控网关或宿主侧等效策略，仅开放固定 MCP、模型中继和声明 fixture；guest 不得访问宿主业务端口或借中继转发任意地址。不能证明时保留 blocked，禁止改用默认 NAT/桥接。遵守原计划 KTD5。
- KTD5. **真实认证运行级最小注入**：不挂整个宿主 Claude/pi 目录，不执行配置内认证 helper。用户选择的认证方式必须支持 Linux 隔离运行；不支持即 blocked。只复制必要配置到本轮临时目录，取消、失败和结束均回收；基础盘、日志、截图和公开文档不含秘密。遵守原计划 R3、R4、R7、R13。
- KTD6. **缺陷先留复现证据**：环境缺失记 blocked，不伪造产品 bug；实现缺陷先写失败回归，再做最小修复。真实模型只证明客户端互通，错误候选、竞态与故障注入优先用假 CLI，避免模型不确定性和重复费用。
- KTD9. **基础盘采用 Kali headless 自建并替换本机现有 Kali**（session-settled: user-directed — chosen over 官方预装 Hyper-V 镜像与 Debian 最小盘：需要现成工具集并接受重建成本）：从 2026.3 NetInstaller 安装 `kali-linux-headless` 与按需工具，无桌面；新基础盘验证通过后才移除 `D:/Cache_space/Hyper-V_Projects/kali-linux` 资产，删除前核对 VM 注册、快照与其他磁盘并取得确认。

### Authorization Gates

| 动作 | 执行前需要确认 | 未确认时 |
|---|---|---|
| 加组、提权、ACL 或系统功能变更 | 最小权限、对象、影响与恢复方式；不默认给网页后端权限 | 仅输出只读预检和管理员操作建议 |
| 下载 Linux 镜像、工具或 CLI | 官方来源、版本/校验值、下载与临时构建空间、存放位置 | 不下载，不换用不明本地盘 |
| 创建交换机、网关或修改网络规则 | 专用名称、网段、出口白名单及撤销方式；核对不碰既有网络 | VM 网络与闭环保持 blocked |
| 创建/启动/销毁测试实例 | 本轮资源前缀、预算和清理范围；保留基础盘与用户资产 | 不运行实机脚本 |
| 真实 Claude/pi 或 provider 调用 | 后端、CLI、模型/provider、认证来源、题目范围、次数/时限/费用上限与停止条件 | 零真实调用，不读取凭据正文确认 |
| 重启、部署、外部目标与发布 | 单独明确授权 | 不以计划确认代替授权 |

真实调用初始批次建议 container/claude、container/pi、linux_vm/claude、linux_vm/pi 各一次固定本地题，并发 1、每次硬截止 5 分钟、无自动重试；这只是授权申请默认值，不是费用授权。金额上限由用户在调用前确认，无可靠费用限制时不得宣称可保证金额上限，须说明限制并缩小批次。

### High-Level Technical Design

```mermaid
flowchart TB
  PRE[U9 权限 资源 基础盘] --> VM[U10 VM 假 CLI 闭环]
  VM --> CT[U11 容器真实 Claude 与 pi]
  CT --> LIVE[U12 VM 真实 Claude 与 pi]
  LIVE --> CLOSE[U13 独立复验与浏览器收口]
  PRE -->|前置未满足| BLOCK[blocked 不启动真实模型]
  VM -->|隔离或清理失败| HALT[停止该后端 修复后复验]
  CT -->|协议或认证失败| HALT
  LIVE -->|越界或终态错误| HALT
```

运行生命周期与分权交互沿用原计划的状态图及序列图。管理器持有 Hyper-V 权限和设备凭据；guest 只获得运行能力与当次必要模型认证，裁决仍在外部。

### Execution-Time Questions

- **阻断 U9 实机操作**：当前 Hyper-V 权限、资源余量、基础盘与虚拟交换资产尚未重新预检；恢复方式是先只读核验，再按 Authorization Gates 申请最小变更。
- **阻断 U10 网络放行**：宿主侧外部强制方案必须在专用网络上做允许/拒绝对照；无法执行的网络门不能用 guest 防火墙或代码单测顶替。
- **阻断 U11/U12 真实调用**：用户尚未选择并授权本轮 provider/模型、认证来源与预算；历史客户端成功不构成当次授权。
- **延后到实现确定**：cloud image 的具体构建/转换工具、Hyper-V 固件启动配置、SSH 主机身份可信注入和 CLI 精确版本；先核对现有工具与版本说明，固定方案后再生成基础盘，不安装整套新虚拟化栈。

---

## Implementation Units

U9–U13 延续原计划编号；原 U1–U8 不重编号。本文件不重复维护其执行进度。

### U9. Recheck Host And Prepare The Base Disk

- **Goal**：确认当前阻塞项，并在授权后取得可启动、无秘密、指纹固定的基础盘。
- **Requirements**：原 R4–R7、R11–R13；**Dependencies**：原 U4/U5 代码，Authorization Gates。
- **Files**：`scripts/check-linux-vm-prerequisites.ps1`、`scripts/check-linux-vm-image.mjs`、`scripts/check-linux-vm-image.test.mjs`、`deploy/executor/vm/{README.md,policy.yml,cloud-init/}`；必要时新增基础盘准备脚本及相邻测试。
- **Approach**：先只读盘点权限/资源/已有 VM、VHDX、交换机；不给历史权限与磁盘数字续期。授权后构建最小 Linux guest，固定 Worker、SSH、CLI 与工具版本，清除构建期认证及 cloud-init 痕迹后关机、固定指纹。实际本机路径和秘密只放 gitignored 本地配置，示例策略不改成本机凭据载体。
- **Test scenarios**：
  1. 权限不足、镜像缺失、摘要占位或资源不足，返回具体 blocked 且零实例创建。
  2. 摘要不匹配、运行盘越界或同名非本轮 VM，拒绝操作并保留原资产。
  3. Covers AE1：两个授权运行生成不同差分盘；基础盘前后摘要一致。
- **Verification**：预检结果与实际权限一致；基础盘版本、来源、摘要、构建空间与资源预算可核对。静态镜像测试不代替开机证明。

### U10. Complete The VM No-Model Runtime

- **Goal**：平台能经独立执行器向临时 VM 派题并完成确定性三场景及清理。
- **Requirements**：原 R1–R12、F1–F3、AE1–AE6；**Dependencies**：U9；KTD2–KTD4。
- **Files**：`executor/hyperv_backend.go`、`executor/hyperv_backend_test.go`、`executor/loop.go`、`cmd/ctftutor-executor/{serve.go,main_test.go}`、`deploy/executor/vm/scripts/`；拟新增 `executor/vm_runtime.go`、`executor/vm_runtime_test.go`、`server/vm_loop_e2e_test.go`；复用 `server/container_loop_e2e_test.go` 与假 CLI fixture。
- **Approach**：按 KTD3 补 seed/认证/输入与制品传输、Worker readiness；按 KTD2 让 VM runtime 接入现有 Loop。启动 heartbeat 成功后仍需运行身份绑定的 Worker 握手，握手前不得标 running。先在无模型受控网络中取证，再开放白名单；真实模型出口此时不启用。
- **Test scenarios**：
  1. 正确候选 done、错误候选即使 exit=0 仍 failed；两者各有回合与 probe 证据，环境最终 closed。
  2. VM Running 但 Worker 未启动、SSH 身份不匹配或输入传输失败，必须清理已创建实例，不记运行成功。
  3. Covers AE2/AE3：可访问允许 fixture/MCP；读取宿主诱饵文件、数据库端口、答案角色附件、未授权地址/端口均失败。用非敏感诱饵验证，不读取真实秘密。
  4. Covers AE4：分别在启动前和运行中取消，以及超时、丢租、管理器退出，后代/端口/持续写入停止；迟到事件与 flag 不能改终态。
  5. Covers AE1/AE5：重跑看不到旧工作区；销毁失败进入 cleanup_failed 并暂停该后端，诱饵非本轮 VM 不受影响。
- **Verification**：Windows 上独立平台进程、执行器进程与真实 VM，三场景逐条对账；宿主另行盘点 VM、差分盘、seed、运行密钥、网络端点。单测只证明参数/状态，不能替代该证据。

### U11. Enable And Verify Real Clients In Containers

- **Goal**：先隔离验证 Claude/pi 协议与临时认证，避免把客户端故障混入 VM 故障。
- **Requirements**：原 R2–R10、R13；**Dependencies**：U10；当次真实调用授权；KTD2、KTD5、KTD6。
- **Files**：`cmd/ctftutor-executor/{serve.go,main_test.go}`、`executor/container_worker.go`、`executor/container_worker_test.go`、`executor/run_protocol.go`、`executor/run_protocol_test.go`、`agenthub/cli/`、`deploy/executor/docker-worker.Dockerfile`；拟新增 `executor/client_runtime.go`、`executor/client_runtime_test.go`。
- **Approach**：保留 fixture-only 的零模型路径，新增明确选择的真实 runtime；复用 CLI 驱动与 SessionMCP，只注入已授权最小临时配置。安装和构建固定版本，在镜像构建期不携带认证；网络只增加本轮被授权的模型出口。
- **Test scenarios**：
  1. 未授权、认证缺失或不支持的客户端配置零 spawn/零模型调用；不能落回宿主。
  2. 假协议 fixture 覆盖 Claude/pi 的文本、工具调用、截断/非法事件、非零退出与无 probe 退出，结果不误判。
  3. 真实 Claude、pi 各完成固定离线题，浏览器能打开对应 session 的真实回复及工具轨迹；probe 裁决与清理证据齐全。
  4. 取消/硬截止停止真实进程并撤销本轮 MCP 能力，临时配置消失，日志不含认证内容。
- **Verification**：分别记录 CLI/provider/模型版本与授权范围；不把握手或一句问候计为解题闭环。协议单测不证明 provider 可达；真实调用不替代错误候选与竞态回归。

### U12. Verify Both Real Clients In Temporary VMs

- **Goal**：证明 U11 的客户端能力在 Hyper-V 隔离运行中同样可用，且不削弱 U10 的边界。
- **Requirements**：原 R1–R13、AE1–AE6；**Dependencies**：U10、U11；分别取得 VM 真实调用授权。
- **Files**：`executor/vm_runtime.go`、`executor/vm_runtime_test.go`、`server/vm_loop_e2e_test.go`、`deploy/executor/vm/`；仅按复现缺陷修改 `executor/loop.go`、`server/isolated_run_dispatch.go` 或 `agenthub/cli/` 的相邻实现与测试。
- **Approach**：将 U11 的固定 Worker/客户端版本固化到无认证基础盘，运行期才注入最小认证。每个 CLI 使用新 VM/差分盘，先检查身份和网络，再调用固定本地题；逐条记录客户端协议失败、网络失败与模型解题失败，不混为同类。
- **Test scenarios**：
  1. Claude 与 pi 各完成输入→事件→MCP→确定性 probe→清理，session 与环境身份一致。
  2. 模型正常输出但未产生通过 probe，任务不能 done；用假 CLI 固定复现，不靠真实模型随机产生错误。
  3. Covers AE1/AE4：一轮正常结束，一轮取消/超时后新建实例；临时配置、profile 和输出不跨运行可见。
  4. 开放模型出口后重跑 U10 网络拒绝对照，不能因模型中继而访问宿主业务或任意目标。
- **Verification**：container/claude、container/pi、linux_vm/claude、linux_vm/pi 四格分别举证，VM 实例与基础盘指纹可对账。未通过或未授权的格子保持 blocked/not_run。

### U13. Regress And Close With Independent Evidence

- **Goal**：修复有回归证据，用户能实际派题、浏览会话并取消；未证项有唯一去向。
- **Requirements**：原 R1–R13；**Dependencies**：U9–U12，无法放行项明确保留阻塞。
- **Files**：现有 `tasks/2026-11-20-isolated-execution/card.md`、`docs/checkpoints/isolated-execution-backends.md`、`docs/playbooks/isolated-execution.md`、`docs/architecture.md`、`.context/PROJECT_STATE.md`；只在必要时修改相邻前端实现与测试。
- **Approach**：独立验证者先确认测试目标与停止条件，再核对关键正负场景；复用 checkpoint 保存脱敏版本证据，任务卡只记进展。历史 checkpoint 与任务卡中的旧“未合并/未提交”作为历史记录保留，不据此覆盖 git 当前事实。
- **Test scenarios**：
  1. 独立 test/e2e 库上的账本、归属、fencing、旧连接与探针回归非整体 skip。
  2. 真实浏览器派题、查看回合与工具轨迹、取消；UI 状态与 task/session/environment/ledger 一致。
  3. 检查本轮实例和临时认证为零残留，保留基础盘与明确登记的发布资产；不停止用户既有开发栈。
- **Verification**：按下表出报告；实测完成后才申请用户验收。节点完整结束时按既有反馈机制收口，计划落盘本身不新增问卷。

---

## Verification Contract

| 门禁 | 命令或入口 | 通过判据 |
|---|---|---|
| 主机预检 | `scripts/check-linux-vm-prerequisites.ps1` | 权限/资源/镜像/网络逐项可判定；失败阻断实机启动 |
| 镜像静态 | `node --test scripts/check-linux-vm-image.test.mjs` | 模板与策略一致；不把静态通过记为 VM 启动通过 |
| 执行器 | `go test ./executor/ ./cmd/ctftutor-executor/ -count=1` | runtime/协议/清理新增回归通过，实机 SKIP 单列 |
| 平台回归 | `go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/ -count=1` | 全新独立 test/e2e 库；统计 PASS/FAIL/SKIP，库不可达不算绿 |
| 既有容器闭环 | `TestContainerLoopRealPlatform`，按仓库要求显式启用 Docker E2E | 正确/错误/取消仍有效，无模型副作用 |
| VM 无模型闭环 | U10 新增的 `server/vm_loop_e2e_test.go` 与独立进程实测 | 真 VM、受控网络、三场景及异常终止有证据；默认回归 SKIP 不算通过 |
| 授权真实调用 | U11/U12 四格矩阵 | 每格可回溯授权、版本、session、probe 和清理；不重复消费额度造同一证据 |
| 页面 | 仓库既有前端检查 + 真实浏览器 | 实际派题、会话、取消及状态对账；未改前端也要核验用户操作链 |
| 文档 | `node scripts/check-docs.mjs`、doc-keeper lint、`git diff --check` | 无新增错误；文档预算与公开/本地边界满足 |

证据最低字段：源码 SHA 与未提交改动范围、二进制/镜像/基础盘身份、策略摘要、CLI 版本、backend、run/session/epoch、预期与实际、清理盘点、PASS/FAIL/SKIP/blocked。敏感日志留在 gitignored 本地目录，checkpoint 只记脱敏摘要。

---

## Definition of Done

- U9–U13 有证据或明确未完成原因；任何 blocked 不写成全量完成。
- VM 假 CLI 正确/错误/取消、网络与文件拒绝、异常终止和跨运行隔离已分别证明。
- Claude/pi 在容器与 VM 的四格证据完整，真实调用未突破本轮授权；无授权格不计完成。
- 修复均有复现与回归；原 ScopeGuard、owner/epoch、外部确定性裁决和宿主防回退不退化。
- 网页实际交互与账本一致；独立验证未被单测、历史截图或模型自证替代。
- 本轮 VM/容器、差分盘、seed、临时认证、网络端点与废弃试验代码已清理；保留资产登记清楚。
- 文档门禁无新增错误，用户确认前不标 accepted，不擅自重启、发布、合并或推送。
