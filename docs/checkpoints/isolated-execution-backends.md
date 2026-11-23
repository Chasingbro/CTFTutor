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

## U9 只读预检（2026-11-22）

分支 `test/hyperv-real-cli-acceptance`，起点 `071ef85`。仅执行只读命令，未提权、未创建对象、未启停 VM。

- `scripts/check-linux-vm-prerequisites.ps1`：BLOCKED 6/13，exit 1。
  - PASS：策略路径与并发、Hyper-V 模块、交换机名非保留网络、内存余量（free 13.05 GiB / 需 5 GiB）。
  - FAIL：当前会话未提权；账户不在 Hyper-V Administrators；`Get-VMSwitch`/`Get-VM` 权限不足；策略交换机未创建；D: 余量 40.93 GiB < 需 41.25 GiB；基础 VHDX 不存在。
- 独立核对：Windows 11 Pro build 26200；`vmms`/`vmcompute`/`hvhost` 均在运行；本机存在 Hyper-V Administrators 组；当前账户属 Administrators 但为 deny-only 过滤令牌；`Get-WindowsOptionalFeature` 因未提权不可读。
- 现有虚拟网卡：`Default Switch`、`vEthernet (内部)`、`WSL (Hyper-V firewall)`；未见 `ctftutor-executor-vm-internal`。
- 磁盘：C: 24.49 GiB、D: 40.93 GiB、E: 195.2 GiB、F: 34.66 GiB 空闲。
- 策略目标 `D:/ctftutor` 整个目录不存在；基础盘与工作区根均未创建。
- 扫描到两台既有用户 VM 资产（Kali 19.13 GiB、Ubuntu-2204 17.07 GiB，位于 `D:/Cache_space/Hyper-V_Projects/`），未登记、未读取、未改动；不得未经授权复用为 Worker 基础盘。
- 结论：U9 实机部分保持 blocked。待用户授权的最小下一步是选择最小权限路径（加入 Hyper-V Administrators 或按需提权会话）、解决 D: 余量或改用 E: 作为策略盘、创建专用 internal 交换机与基础盘目录；这些均属写操作，本次未执行。
- 2026-11-22 用户决策：基础盘走 2026.3 NetInstaller 自建 Kali headless（无桌面）；新盘验证后替换本机现有 Kali 资产；权限走 Hyper-V Administrators。已通过一次 UAC 执行 `Add-LocalGroupMember -SID S-1-5-32-578`，`Get-LocalGroupMember` 显示本机账户已入组；当前令牌未刷新，`Get-VMSwitch` 仍被拒，需注销重登后复验。ISO 下载与建盘待重登后执行。
- 重登后顺序：复验开关机权限 → 下载 NetInstaller 并校验 → 建构建 VM 安装与密封 → 登记摘要 → 删除旧 Kali（先列 VM 注册/磁盘/快照清单并确认）。

## U9/U10 连续执行补证（2026-11-22）

- 重登后组令牌已生效，Hyper-V 查询可用。Kali/Ubuntu 原 VM 均 Off，旧资产未动；本轮没有真实模型调用。
- NetInstaller 2026.3 amd64 官方 SHA256SUMS 校验通过：`0dd3e70f2e0b092286b29355450bc79a034a13fb1d5b4bf83c297149115258cd`。先前聊天误配校验值已纠正，未执行未经核对的镜像。
- 前两次安装分别停在语言页、kismet setuid 提问；改用原 Kali preseed 加项目覆盖、嵌入 initrd 后第三次自动安装结束。构建盘只读、动态 32 GiB / 实际约 14.6 GiB，SHA256 `223f5f4a7cf2a947039eda89f423501a2ff8a145cd549dbabfcc4b4582815045`；它仍是待修密封候选，不是已验收发布盘。
- 新差分盘、无网卡 VM 启动心跳通过，清理 VM/差分盘后原盘摘要不变；独立 guest COM2 诊断两轮完整返回。工具、包完整性、Node/npm、SSH/cloud-init/Hyper-V daemon、锁定账户与禁密码配置通过；未运行攻击工具或模型。
- 密封 **FAIL**：worker 有无限制 sudo，安装脚本与安装日志仍残留；两个 host-key 生成服务重复。修正另产新盘，禁止原盘覆写或将日志中的凭据正文输出；未完成前 U9 不记通过。
- `SecureBoot On + MicrosoftUEFICertificateAuthority` 的断网差分 VM 启动超时，Hyper-V event 18604 证实启动源未通过安全认证；测试 VM/差分盘已清理、原盘未变。固件代码假 cmdlet 测试通过不代替本实测；无自动关闭安全启动回退。
- 用户明确授权新建专用 internal 网络；一次 UAC 配置成功，宿主 IPv4 Preferred、IPv4/IPv6 forwarding Disabled、无默认网关。未配置 NAT/模型出口，未触碰旧交换机/VPN；逐运行 ACL 的真实允许/拒绝对照仍未完成。
- 执行器/CLI 基线测试通过。发现 cleanup 失败后 Serve 继续 Claim 及最终 closed 持久化失败闭锁缺口，已补测试修复；独立复审确认，控制器再次执行 executor/executor-cmd/agenthub-cli 包测试通过。真实 VM 平台闭环仍未证。
- 安装完成后的断网维护另产独立只读盘：SHA256 `8229327a288f0d30f5910e9badb2932983b4a70b62eafbefbb600f68df3a9634`，实际约 14.6 GiB。guest 复验 70 PASS / 0 FAIL：已撤销无限制 sudo、清除初装账号记录/脚本、锁定密码、不保留重复主机密钥生成服务；包系统与工具存在性通过。仅证明列明的逻辑文件系统检查，不代表删除块取证级擦除或任意未知凭据零残留；原盘未覆盖，旧 Kali 未删。
- [Kali 官方安装要求](https://www.kali.org/docs/installation/hard-disk-install/)说明内核未签名。用户已明确授权仅登记摘要的本项目 Kali 临时 VM 关闭虚拟 Secure Boot；将通过每盘可信策略实现，缺少明确固件策略拒绝，不改宿主 UEFI、不作隐式失败回退。
- [微软 Extended ACL 文档](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/create-security-policies-extended-port-access-control-lists)已核实 Stateful 同流回程与高 Weight 优先语义。真实本轮关机 VM 配置并严格回读三规则成功：双向默认 deny、高权重精确宿主→guest TCP/22 Stateful allow，MAC/guards 同时核验；VM/差分盘已清理、基础盘未变。此项只证明配置和回读，不等于 guest 数据面隔离通过。
- 控制器复跑组件：固件 PowerShell 14 PASS、seed 介质 25 PASS、网络 ACL 60 PASS、Node 镜像静态测试 18 PASS；Python fixture 子进程测试 5 项通过。guest SSH/平台三场景尚待集成，不用组件结果替代。
- seed 独立审核发现空 `ssh_genkeytypes` 违反 cloud-init 26.2 schema、私网地址配 `/0` 可形成默认路由；已移除字段并校验整个 CIDR 覆盖范围，另补短私钥长度保护，复审均已处置。真实 guest schema、初始化与路由仍需后续验收。
- 实机缺失 VM 查询返回 InvalidArgument 而非 ObjectNotFound，保守修复为精确错误签名下的成功枚举确认；权限/枚举失败仍拒绝。控制器复跑 18 项 fake 测试通过，实际只读查询 absent 正常。
- 真 VM runtime smoke 最终 **1 PASS / 0 FAIL / 0 SKIP（377.76s）**：受限 seed 媒体由 guest 实际消费、严格 Ed25519 host pin、exact run ready、Python JSONL/MCP fixture 交换 exit=0；随后 VM/差分盘 absent、工作区 removed、基础盘只读及摘要不变。此前两次真实失败（总时限、smoke 回调误解 method）保留于本机报告；该 smoke 的 synthetic MCP 回应不是平台 probe 裁决。
- 非 live 回归 executor **300 PASS / 0 FAIL / 4 SKIP**、executor CLI **7 PASS / 0 FAIL**；race/vet 通过。平台三场景首次显式运行因缺独立库 FAIL/BLOCKED，未回退开发库；现用独立一次性测试容器继续，最终结果待补。
- 生产 VM 环境配置登记已补齐，控制器复跑 `TestIsolatedProduction*`：4 顶层、25 子场景全部 PASS、0 FAIL/0 SKIP（1.265s）；包含 VM On/Off 明确策略、配置缺项/歧义/占位摘要拒绝与旧 profile 清空，不回退容器。该测试无 DB，不代表实际平台派题完成。
- 四项 runtime 审核缺口已修复：身份消费与清理事实分离、删除 VM 未确认时保全差分盘、实际目标卷 free-space 查询、敏感 buffer 尽力清除。新增重复请求清理幂等回归经修正及独立复审确认；控制器定向 race 检查 completed/in-flight/failed-destroy 均 PASS。
- **真实平台三场景 FAIL（0 SKIP）**：correct 为 done/done、turn=1、probe 正裁决、环境/ledger closed、资源 absent（411.34s）；wrong worker exit=-1（516.82s），后续负裁决/turn/ledger 断言未到达；cancel cleanup 超时（601.40s），进程退出后 VM/diff/seed/workspace 仍存在。验证官按本轮 Notes 兜底清理并确认 absent，兜底不计测试通过；独立临时 PG 容器均已删除，旧 VM 与基础盘保持不变。
- 取消测试根因已证：Python JSON 默认含空格，旧测试匹配紧凑 `waiting` 字符串而未触发平台取消；已改为 assistant 事件语义解析。另补 timeout cancel 后、Fatal 前有界等待清理，保持原运行截止不变；控制器复跑两项离线回归 PASS。
- 新版 wrong/cancel 定向实测各 **1 PASS / 0 FAIL / 0 SKIP**（412.93s/413.33s），均自动确认 VM/diff/seed/workspace absent，无手工 fallback。wrong exit=0、当前 probe 负裁决、turn=1、session failed、环境/ledger closed；cancel 在实际 waiting 后触发，session canceled、无当前 probe 新增、turn=1、环境/ledger closed。两轮独立 PG 已清理，旧 VM 与基础盘未变。
- 历史 wrong exit=-1 未复现、根因未知，不追认为已修；曾出现 SSH handshake cancel 时序敏感单测失败后单独/整组通过，保留该信号。实测后仅 test helper 等待顺序补强，不将其冒充同一编译快照。
- 阶段观测回调 panic 可能跳过清理的缺口已局部隔离，并将 cleanup 注册提前到非空 ref 返回后；控制器定向 race 测试及独立复审通过，业务 panic 不被吞掉。
- 安全负向验收最终 **PASS（1 PASS / 0 FAIL / 0 SKIP，413.37s）**：guest readiness 后 resolver 为普通文件、非 symlink、严格 `nameserver=0`；无默认路由、无 IPv6 global；正确 pin + fixture exit0；错误 pin 在 fixture 前拒绝且 callbacks=0；guest→宿主 bait 与 host→guest 非 22 均拒绝，正对照成功；worker 无 sudo。ACL/固件回读 3 规则、SecureBoot Off、MAC/guards 正确。IP/MAC/IPv6 spoof 仍 **not_run**（无独立归因对照，未用超时冒充）。
- 2 GiB / 32 GiB 本地策略下平台三场景 **PASS（1229.41s，0 SKIP）**：correct 为 done/done、wrong 为 failed、cancel 在 `waiting` 后由平台取消为 canceled；各 1 回合，probe/环境/ledger closed、cleanup absent，迟到事件断言通过。独立临时 PG 仅 127.0.0.1 随机端口、库名含 `_test`，跑完已删除；VM/diff/seed/workspace 均 absent。
- 旧 Kali 已按用户确认删除：VM 注册移除，`D:\Cache_space\Hyper-V_Projects\kali-linux\kali-linux-2025.4-hyperv-amd64.vhdx` 20,543,700,992 bytes 删除；D: 空闲升至 39.97 GiB，Ubuntu 与 sealed 基础盘保留。WIP 本地提交 `c5342e0`，未推送。
- 2 GiB / 32 GiB 下 U10 核心曾 PASS；2026-11-23 用最终代码和 4 GiB / 40 GiB 策略复验：A 仍 **PASS（418.14s）**，但 B **FAIL**——第一次三场景 Prepare `backend_failed`（3–6s），第二次 correct 在 prepare 5m37 后运行取消，wrong/cancel 通过，父测试 FAIL。用户已停止验收，进程、PG、`run-3-1` 工作区均清理，日志保留。**U10 未关闭。**
- 4 GiB / 40 GiB 本机策略 `E:/tmp/u10-runtime-policy.yml` digest `sha256:f998dade2c4751b140e4f281ba35b81287dacd075965ea0b9241d74b8a6a4d0b`，E: 可用约 `193,882,800,128` B，满足门禁；旧 2 GiB 策略已备份。仓库示例路径在 D: 当前 `42,814,201,856` B，小于 40 GiB 示例所需 `43,218,157,568` B，不能直接用于本机实跑。
- B 失败根因未定位：测试把底层错误折叠为 `backend_failed`，未保留 stage/原始错误；最终快照确认 policy/base/E 余量一致，故不能断言是策略或生产缺陷。correct 的取消与 wrong/cancel 通过并存，可能是平台终态与 worker 退出断言竞态，也需下次带 session/probe 轨迹复核。下次授权后只跑一次带脱敏 stage/error 的 B。
- 终审另发现两项 P1 代码风险（未触碰后端的拒绝被当作清理失败而自锁、SSH 固定 5 分钟/ACL 120 秒空闲超时不适配 30 分钟平台运行），修复与定向回归进行中；修完前不把 U10 标为最终 accepted。
- 2026-11-23 带脱敏 stage/error 复跑 B（最终代码，4 GiB / 40 GiB，日志 `u10-b-diag2.log`）：三场景 **PASS（1236.10s，0 SKIP）**。correct 415.83s、wrong 410.12s、cancel 410.15s；correct 为 session/task done，wrong 为 session failed/task created，cancel 为 session canceled/task created；各 1 回合、环境 closed、cleanup absent、ledger closed；cancel 在实际 waiting 事件后由平台触发。runtime stage prepare/start/ready/run/stop/destroy 均无错，只有 cancel 的 run 阶段为 canceled。每场景 Prepare 约 5m34–5m37，含冷缓存下 15.7 GB sealed 盘摘要与差分盘创建；10 分钟平台预算从派题后起算，未超时。
- B 复跑后清理核验：独立 PG 已删除，无 `ctftutor-vm-*`、无 worker 容器、`E:/tmp/u10-runtime-workspaces` 为空；sealed 盘仍只读，长度 15,707,668,480 B、LastWrite 未变。此前 attempt1 的 `backend_failed` 未复现，根因仍未归因，不再作为阻塞项；correct 的 worker 取消是平台匹配 flag 后主动终止，已由测试按 session/task/probe 判定。**U10 无模型 VM 闭环在 4 GiB / 40 GiB 下通过。** 最终全量回归与浏览器复验转入 U13；真实模型调用仍为零。
- U11 第一阶段（2026-11-23）：新增容器内 `deploy/executor/client-wrapper.mjs` 与 `fake-clients/`；wrapper 只开 `127.0.0.1` 回环 MCP、每运行随机令牌、固定五工具、Claude stream-json/pi JSONL 固定 argv，事件中的 flag 形态脱敏，取消时清理 CLI/中继/子进程。`executor/container_worker.go` 只接受受信 `fixture/claude/pi`，默认 fixture，受信 kind 覆盖调用方输入，容器固定 `HOME=/workspace`，硬化参数不变。验证：`node --test deploy/executor/*.test.mjs` 22 PASS / 0 FAIL；`go test ./executor/ ./cmd/ctftutor-executor/ -count=1` 两包 ok；文档门禁 errors=0。真实模型出口、真实客户端凭据和固定 worker 镜像仍 blocked，未发起任何真实调用。
- U13 回归（2026-11-23）：独立库 `u13_reg_test` 上 probe/score/coach/report/db/server 六包全部 `ok`、0 FAIL；executor/cmd 定向测试通过；`tsc --noEmit` exit 0。Biome 被并行会话升级的 `node_modules` 2.6.8 与仓库锁定 2.5.1 不匹配阻塞，未修改仓库。真实浏览器派题/取消与 U11 真实调用仍属未证项。
- U13 浏览器（2026-11-23，用户授权本地栈）：用 `go run -tags embedui ./cmd/ctftutor` + 独立 PG `u13_ui_test` 在 `127.0.0.1:18888` 启动，headless Edge + CDP 真实渲染 `/login`，完成登录后进入 `/function/tasks/` 工作台（0 任务）。未创建任务/连接/执行器，因此派题、查看回合与取消 **未执行**；本地栈、测试库、`u13-ui-data` 与临时 Edge profile 已清理，9787 既有栈未被触碰。
  - 后续复跑落点：派题入口在 `web/src/components/ctf/challenge-create-wizard.tsx` 的 `dispatchAgent`（新建题目向导），不是任务详情页；live 验收需先经 draft → preview → 选择 isolated connection，并启动对应 executor。任务详情页只承载会话/主 Agent，不能替代向导派题。入口路由为 `/ctf/challenges/new?draft=<draftId>`；step 3 的按钮文案是「指派智能体」，成功后跳 `/ctf/challenges/detail?id=<taskId>&tab=execution`。
- **U13 live 浏览器派题/取消（2026-11-23，通过）**：独立 PG `u13_live_test` + 容器策略 + `go run -tags embedui` server；通过真实配对创建 isolated connection #3，启动 fixture executor，创建 draft 并绑定连接。headless Edge + CDP 在 `/ctf/challenges/new?draft=…` 完成「下一步 → 下一步 → 保存题目 → 指派智能体」，任务 #1 进入运行中、回合显示 `waiting`；点击「取消运行」后页面显示「已取消」。对账：session=1 `canceled`、task #1 `created`（未解出）、execution_environment #1 `closed`、清理证据 `container=absent network=absent`、ledger `closed:true`、无 worker 容器/网络残留。
  - 过程发现并修正：二进制内嵌的 `server/webui/dist` 缺少 `/ctf/challenges/new`，该路由返回 `__next_error__`；已用当前 `web` 静态导出重建并复制，live 验收使用重建产物。
- U13 既有容器闭环（2026-11-23，当前代码）：独立 PG `u13_container_test` 上显式启用 `CTF_CONTAINER_LOOP_E2E=1` 运行 `TestContainerLoopRealPlatform`，**correct/wrong/cancel 三场景 PASS（11.83s）**；correct done、wrong failed、cancel canceled，各 1 回合，环境 closed、清理证据 `container=absent network=absent`；测试库已删除，无 worker 残留。
- U11 真实容器 smoke（2026-11-23，用户授权每次 ¥3、总计不超过 ¥6）：用既有 `ctftutor-model-forward` 镜像建立独立 internal 转发网络，`/v1/models` 经转发返回 200（未触发模型）。首轮 Claude 2.1.326 到达 `ready` 后 exit 1，未产生 MCP/assistant；dummy 端点诊断证明 `ANTHROPIC_AUTH_TOKEN` 会发 `Authorization: Bearer`，而此前 wrapper 把它改写成 `ANTHROPIC_API_KEY` 会改发 `x-api-key`；另用只读根 + `/tmp` tmpfs 证明 `/tmp` 缺失是立即退出的直接原因。修正后：
  - Claude **exit 0**，调用 `get_task_brief`，收到 assistant 事件与 result；未调用 `submit_flag`，因此只证明容器内真实模型 + MCP 读工具链打通，不证明判题。
  - pi **exit 0**，只收到 `settled`，未调用 MCP 工具；真实 pi 模型/MCP 未证。
  - **平台级真实客户端验收（2026-11-23）**：新增 `TestContainerClientRealPlatform`，在独立库上走平台派题、真实容器客户端、MCP、submit_flag 探针与清理。Claude 与 pi 各一次 **PASS**：session/task `done`、probe pass、环境 `closed`、清理 `kind=<kind> container=absent network=absent`。pi 使用临时副本中工具型模型 `auto/deepseek-v4.1-flash`；宿主配置未改。诊断确认 pi 会忽略未信任项目的 `.pi/mcp.json`，wrapper 已改为写入全局 `~/.pi/agent/mcp.json`；fake pi 测试通过。另用 dummy MCP 中继 + 实际 `client-wrapper.mjs --mcp-bridge` 验证 pi 全局配置可连接并列出工具（`get_task_brief/list_scope`），因此桥接路径本身可用；进一步把该 server 设为 `exposure:"direct"` 后 `pi mcp list` 仍为 connected；假 OpenAI 端点显示请求已带 9 个工具（此前 `--no-builtin-tools/--no-extensions` 使 tools=0）。后续平台级跑通后，早期 settled 失败作为历史诊断保留，不再作为当前阻塞。
- **U11/U12 四格最终验收（2026-11-23）**：平台级真实客户端四格全部 **PASS**：
  - container/claude 与 container/pi：session/task done、probe pass、环境 closed、`kind=<kind> container=absent network=absent`。
  - linux_vm/claude 与 linux_vm/pi：guest 内真实 CLI（Claude 2.1.326、pi 1.5.2）经固定 bundle 上传（wrapper+config+Node 22 客户端包）运行，guest→宿主仅开放 3425 的 stateful ACL；两格 session/task done、probe pass、环境 closed，清理证据 `vm_state=absent diff_disk_state=absent workspace_state=removed`。U12 使用 2 GiB/32 GiB VM 策略；真实调用只各一次，无重试。
  - **U11 浏览器真实 session（2026-11-23，通过）**：在同一平台测试结束后启动 headless Edge，设置 owner token 打开 `/ctf/challenges/detail/?id=1&tab=execution`；页面显示任务 `ctf test`、`done`、`flag 探针已通过`，回合中显示 `mcp__ctftutor__get_task_brief` 与 `mcp__ctftutor__submit_flag` 工具轨迹（flag 值脱敏）。
  - **U11 真实容器取消（2026-11-23，通过）**：Claude 容器到达 ready 后由平台登记取消；session=1 `canceled`、task `created`、环境 closed、清理 `kind=claude container=absent network=absent`。
  - **U12 真实取消（2026-11-23，通过）**：VM 内真实 Claude 2.1.326 到达 ready 后由平台登记取消；session=1 `canceled`、task `created`，VM/diff/workspace 全部 absent。
- **U12 网络负向（2026-11-23，通过）**：在 2 GiB/32 GiB VM 上使用 4 条 ACL（新增仅 guest→host TCP/3425 stateful allow）运行已归档 isolation harness：正确 pin/ready、错误 pin 在 fixture 前拒绝 callbacks=0、guest→宿主 bait 拒绝、host→guest 非22 拒绝、默认路由/IPv6 global/DNS nameserver 均为 0、worker 无 sudo；VM/diff/seed/workspace 全部 absent。
  - **IP/MAC spoof 独立归因（2026-11-23，通过）**：host 3425 作为同一端点正负对照。正确源 `192.168.253.2` 连通=true；guest 添加并绑定伪造源 `192.168.253.3` 后连通=false，恢复正确源后连通=true。正确 MAC 前后连通=true；guest 改为非登记 MAC 后连通=false，恢复登记 MAC 后连通=true。
  - **IPv6 spoof 仍 blocked/not_run**：当前策略只允许 guest→host IPv4 3425，没有可被允许的 IPv6 正向端点；若直接测试 deny-only 无法独立归因。补测需要授权在专用 internal 网段临时增加宿主 IPv6 地址、IPv6 3425 监听与 ACL allow，或明确接受 not_run；未擅自放宽边界。
  - 未重试已失败的调用；临时配置、转发容器、两条测试网络已删除；未记录配置/凭据正文。后续仍需带 `submit_flag` 的固定任务与平台会话证据。
