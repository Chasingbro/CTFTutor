---
title: 本机受控 runner 发布与验收 - Plan
type: feat
date: 2026-11-19
artifact_contract: ce-unified-plan/v1
product_contract_source: confirmed-conversation
execution: code
origin: docs/plans/2026-11-19-solve-run-dual-mode.md
---

# 本机受控 runner 发布与验收 - Plan

## Goal Capsule

- **Objective**：维护者能从仓库构建一个来源明确的本机实验版，通过人工派题和固定评测集验证结果，并能识别失败、停止运行及恢复上一组可用部署。
- **Means**：复用 solve-run 现有接口和 internal 网络方案，补齐发布构建、最小配置注入与生命周期门禁（KTD1–KTD6）。
- **Authority**：根 `AGENTS.md` 的合规硬规则优先；原 solve-run 计划继续拥有功能语义，本计划只拥有本次发布合同和必要阻断缺陷修复。
- **Execution profile**：一个交付范围，U1–U6 按依赖实施；使用独立工作树、独立 test/e2e 数据库，不在共享工作树切分支或混入未跟踪候选文件。
- **Ownership**：实现者补齐代码与部署产物，独立验证者对本次候选镜像收证，单一收尾者维护任务卡、发布清单和手册；只有用户确认才能 accepted。
- **Stop conditions**：真实模型未获当次授权、目标归属不明、CLI 后代停止失败、网络拒绝证据不足、挂接失败后进程仍活跃、镜像身份无法核对或测试全 skip，均不得推进相应发布门禁。

---

## Product Contract

### Summary

本轮把已经 accepted 的 solve-run 能力整理成本机受控实验版，不重新设计解题流程。
发布覆盖人工派题和固定评测批次，同时验证构建来源、最小配置、网络边界、取消与超时的实际效果。

### Problem Frame

当前主线已含 Claude/pi 运行租约、MCP 回连和评测批次，但保留的 `ctftutor:local` 来自较早的 `57d891f`，不能代表当前主线。
两个未跟踪 runner 候选文件复用了已有本机镜像和主栈挂载，尚不能证明干净环境可构建或运行边界与历史验收一致。
Linux 进程终止和评测启动后的挂接还存在发布相关缺口，不能用历史 accepted 或健康检查替代本次产物证明。

### Key Decisions

- **先交付本机受控实验版，不在本轮拆分后端与 CLI 信任域**（session-settled: user-directed — chosen over 强隔离后再发布：控制本轮范围并明确剩余风险）。Governs R1, R5, R11。
- **先形成可复现部署和运行证据，不扩展功能**（session-settled: user-approved — chosen over 继续添加解题功能：先消除代码与运行镜像不一致）。Governs R2–R4, R8–R10。

### Requirements

**发布身份与构建**

- R1. 发布物必须明确标为本机受控实验版，CLI 是受信任执行主体；不得声称它能抵御恶意同容器 CLI 读取或篡改后端数据。
- R2. 从仓库及显式声明的构建输入可构建应用和 runner，不依赖历史上恰好存在的同名 runner 输出镜像。
- R3. 一份发布清单绑定源码 SHA、构建参数、平台、应用/runner/出口组件镜像身份、CLI/Node 版本及编排配置摘要。
- R4. 新版本发布前保留一组可用的镜像、配置与验收数据库备份；回滚不得覆盖开发数据，旧应用与新 schema 的兼容性未验证时不得直接挂同一数据卷回退。

**凭据与隔离**

- R5. 仅注入本轮明确授权的最小客户端配置，不整目录复制个人历史、扩展和其他客户端状态；宿主源只读，运行副本与业务数据分开并有清理边界。
- R6. runner 只连接 internal 网络；模型出口、任务 MCP 和题目目标分别声明，不通过扩大 task_scope 或默认 bridge 兜底解决连通性。
- R7. 发布验收不得挂 Docker socket、开发库或业务 `data/`；管理端口仅绑定宿主回环，数据库和出口服务不发布宿主端口。

**执行与裁决**

- R8. 人工派题与固定批次继续使用现有鉴权、启动闸门、运行租约、MCP 和确定性探针；退出码 0 或批次 completed 不得展示为全部解出。
- R9. 取消、尝试超时、批次截止及验收栈停止必须停止本次 Linux 进程树，迟到输出和提交不得改写终态。
- R10. 尝试创建、运行关联和 spawn 不得留下无账本归属的活跃进程；取消与领取并发时，不得在取消生效后继续启动新运行。
- R11. 首批固定评测限现有校验支持的离线题或 runner 回环 fixture，最大尝试数取 1；不修改非回环模板拒绝规则，不把 max_attempts=2 宣称为已有自动重试能力。
- R12. 真实 Claude/pi 调用须另行确认客户端、provider/模型、配置来源、题集、并发、墙钟与调用次数上限；时间预算不等于费用上限，未授权时只运行假 CLI 和本地 fixture。

### Key Flows

- F1. 确认源码与版本 → 构建候选镜像 → 校验发布清单 → 无模型启动与拒绝测试 → 用户批准真实调用 → 人工派题和三题批次 → 发布或停止。Covers R2–R12。
- F2. 运行中取消/超时 → 停止进程树及副作用 → 撤销 MCP 身份 → 核对 session/task/attempt 终态 → 保留失败证据。Covers R8–R10。
- F3. 发布失败 → 停止候选栈 → 选用成套旧镜像和配置 → 在独立恢复库演练 → 核对版本与健康 → 等待正式切换授权。Covers R3, R4。

### Acceptance Examples

- AE1. Covers R2, R3：删除本机旧 runner 标签的影响仅通过隔离构建环境验证；给定声明的应用镜像身份和客户端版本，候选仍能构建，且清单与容器实际镜像一致。
- AE2. Covers R5–R7：未提供客户端配置时，健康页可用但真实 CLI 运行被明确阻止；不读取或输出秘密正文，当前任务也无法写宿主配置源。
- AE3. Covers R9, R10：假 CLI 启动一个持续写标记或监听端口的后代；取消/超时后后代与监听消失，旧令牌提交被拒，账本终态不被迟到退出覆盖。
- AE4. Covers R8, R11：三题批次包含正确候选、错误候选和受控超时，汇总能分别对账，不借模板旧证据，不把 completed 当作三题通过。
- AE5. Covers R10：在 claim 后、spawn 前触发取消，spawn 次数保持为 0；注入挂接失败时，不得留下活跃进程或不可定位的运行。

### Scope Boundaries

**In scope**：版本化构建与发布清单、候选配置纳管、最小凭据注入、现有隔离拓扑固化、Linux 后代清理、评测取消/挂接/重启收尾必要修复、当前产物验收与回滚演练。

**Out of scope**：新解题功能、新 UI/MCP 工具、客户端无关重构、数据库表改名、默认管理员改名、真实第三方测试、自动发布或自动消耗模型额度。

**Deferred to Follow-Up Work**：后端与执行主体分离、任务级凭据及裁决数据强隔离；非回环容器靶机固定评测；自动重试语义和 token/费用硬预算；远程无人值守服务。

**Considered and not built**：不新增通用调度系统或消息队列；现有 Go/PG 足以承载有限批次。
不声称逐位可重现全部 apt 工具链；本轮保证输入来源可追踪、主要镜像/CLI 版本固定及可用产物可恢复，不把浮动 apt 仓库伪装为已锁定供应链。

---

## Planning Contract

### Existing Evidence

基线：`d612ff6`，实际实施时重新确认无并行提交并冻结 SHA。
现有两个候选文件在本轮规划前未跟踪，不视为已交付配置。

| 位置 | 已确认现状 | 对计划的影响 |
|---|---|---|
| `deploy/runner/Dockerfile.from-app:3–13` | 从旧 `ctftutor-runner:local` 复制 CLI，再以应用镜像为底 | U1 不沿用同名产物引导依赖 |
| `deploy/runner/Dockerfile:11–19` | Claude 固定版本，pi 未固定，应用底座为 local 标签 | 固定客户端版本与底座输入身份 |
| `deploy/runner/docker-compose.runner.yml:6–18` | 无 internal/egress 声明，整目录挂客户端配置 | U2 不能作为主栈 overlay 原样交付 |
| `deploy/runner/entry.sh:5–15` | 全目录复制且忽略复制失败 | U3 最小文件清单与失败可见性 |
| `server/agenthub_spawn.go:77–78,148–160` | 继承后端环境，Linux 仅杀父进程 | R1 信任边界与 U4 进程组修复 |
| `server/evaluation.go:489–497` | 先启动 CLI 后挂 attempt，挂接失败只记日志 | U5 先登记可追踪运行，再启动并二次检查取消 |
| `db/evaluation.go:151–184,188–191` | claim 锁题项，挂接未检查受影响行数 | U5 增批次守卫与零行失败判定 |
| `deploy/runner/proxy.mjs:12–15,30–34,47–58` | 放行域及子域，未限定端口或解析地址 | U2 固化精确主机/端口规则与 DNS 地址校验 |
| `tasks/2026-11-19-solve-run-dual-mode/card.md:24–27` | 历史真机与隔离已通过，但表内有旧待验收文字 | 不推翻 accepted，不据旧记录放行新产物 |

### Key Technical Decisions

- KTD1. **单一 runner 构建入口**：以已从同一源码 SHA 构建的应用镜像作为明确输入，在 `deploy/runner/Dockerfile` 中安装固定版本 CLI；淘汰 `Dockerfile.from-app` 候选而非纳入同名旧镜像复制捷径。proxy/forwarder 使用显式 Node 基础镜像与各自入口，不继承 runner 的应用入口。实现 R2, R3。
- KTD2. **版本清单而非 local 标签作为发布身份**：应用保留 VER，补源码修订标签；runner/出口组件使用带源码版本的标签并记录镜像 ID/digest，验收栈只运行清单所列身份。保留旧 `ctftutor:local` 和已核验备份作为恢复点，但不把它当作包含 solve-run 的功能回滚版本。实现 R3, R4。
- KTD3. **独立 Compose 项目，不覆盖业务主栈**：将候选 `docker-compose.runner.yml` 整理为自包含验收编排，独立 PG/卷/配置源/本机端口；runner 只有 internal 网，egress 与固定模型 forwarder 才接出口网。不要使用会挂 socket 的宿主 `scripts/start.sh`。模型转发显式指向内部服务，`NO_PROXY` 只覆盖 DB、MCP 回环与固定内部服务。实现 R6, R7。
- KTD4. **限制出口基础设施，不冒充 task_scope**：egress 默认拒绝，仅允许发布清单列明的精确模型主机和端口，解析后拒绝回环/私网/链路本地目的地址，并在实际拨号时使用已校验地址；重定向须重新过同一检查。宿主模型网关只由固定单端口 forwarder 接触。允许列表不赋予题目目标授权。实现 R6。
- KTD5. **最小配置源与临时副本**：入口只处理已声明的客户端必要文件，格式/权限/可读性失败不能静默略过。源保持只读，不携带历史/未知扩展；HOME 和 pi 会话配置使用专用临时区域，退出/取消/重启均清理，业务卷中不得残留 auth/settings 的秘密副本。配置来源与复制动作仍受 R12 授权门禁。实现 R5。
- KTD6. **生命周期修复只覆盖发布阻断路径**：Linux 为每次 CLI 建独立进程组，并处理后代脱组情形；Windows 保留现有进程树终止语义。取消与实际 spawn 共享明确的启动所有权/串行化边界，不能只靠二次查询；取消提交后不得启动，已启动者纳入取消清单。登记失败不启动，spawn 失败完整结算；重启回收覆盖未过期与已过期旧实例租约。若现有同容器模式无法清理脱组后代，本轮发布 blocked，不把容器整体停止当作并发会话的常规取消手段。实现 R9, R10。
- KTD7. **不另建执行产品**：UI、API、CLI、MCP 使用现有 action/context 合同，验证 task/session/scope/probe 一致性；不新增发布控制面。固定批次只使用 R11 支持的模板；最大尝试数 1，真实费用由 R12 门禁控制，不伪造程序内费用硬上限。

### High-Level Technical Design

```mermaid
flowchart TB
  UI[本机回环管理入口] --> RUN[runner: 后端与受信任 CLI]
  RUN --> DB[独立 test/e2e PostgreSQL]
  RUN --> MCP[本任务 MCP 回环]
  RUN --> EG[精确主机端口 egress]
  RUN --> MF[固定模型 forwarder]
  EG --> EXT[已授权模型服务]
  MF --> GW[已授权宿主模型网关单端口]
  RUN --> FIX[无网络或回环 fixture]
```

RUN、DB、EG、MF 的内侧位于 internal 网络；只有 EG/MF 额外接出口网。
同容器的 DB 凭据与裁决信任风险受 R1 限定，本图不表示强秘密隔离。

```mermaid
stateDiagram-v2
  [*] --> Claimed
  Claimed --> Registered: 任务/会话/尝试归属可核对
  Registered --> Running: 二次取消/时限检查通过后 spawn
  Claimed --> Closed: 取消或登记失败
  Registered --> Closed: 取消或 spawn 失败
  Running --> Stopping: 取消/超时/退出/停栈
  Stopping --> Closed: 后代终止 + 身份撤销 + 终态守卫
  Closed --> [*]
```

### Risks And Execution Gates

- **同信任域残余**：受信任 CLI 可以读取其运行环境中的后端信息，不能用非 root、0600 或只读配置宣称不可读取；不接受该边界时停止本轮，进入强隔离后续方案。
- **客户端兼容性**：Node、Claude、pi 的准确锁定版本在实施时从已验收版本与客户端最低要求核对，不顺手升级；版本不可获得即 blocked，不换 latest。
- **构建网络与磁盘**：重用基础镜像/BuildKit 缓存，GitHub 制品走显式构建代理；缺少输入或空间不足先停，不清保护对象腾空间。
- **授权停点**：U1–U5 可在无真实凭据、无模型费用条件下实施；U6 的真实 Claude/pi、三题模型批次、正式切换及凭据复制必须分别获得当次授权。
- **不扩范围的条件**：非回环题源、重试次数 2、费用硬限和对抗式裁决隔离均不在本轮。任何验收尝试绕开现有拒绝规则均立即停止。

---

## Implementation Units

### U1. Build From Declared Inputs

- **Goal**：干净环境不依赖旧 runner 产物，构建出可追踪候选镜像。
- **Requirements**：R2–R4；Dependencies：无。
- **Files**：`Dockerfile`、`deploy/runner/Dockerfile`、`deploy/runner/Dockerfile.from-app`（淘汰候选）、`deploy/runner/Dockerfile.proxy`、`deploy/runner/Dockerfile.forwarder`；新增 `scripts/build-runner-release.sh` 和 `scripts/check-runner-release.mjs`、`scripts/check-runner-release.test.mjs`。
- **Approach**：按 KTD1/KTD2 统一构建来源和固定版本输入；清单由构建时实际源码与镜像身份生成，排除秘密值；校验脚本识别同名自依赖、缺版本、入口错误和不匹配镜像。
- **Patterns**：沿用根 Dockerfile 的源码构建和 VER 注入；脚本行尾遵循 `.gitattributes`。
- **Test scenarios**：
  1. Covers AE1：旧 runner 标签不存在时，声明输入齐全仍可构建；输出不是自己的构建输入。
  2. 清单 SHA/镜像 ID 与运行产物不同、pi 版本未固定或代理入口继承应用时，静态门禁失败。
  3. Windows 新检出后 shell 为 LF，容器入口可执行；制品与构建历史不出现客户端秘密。
- **Verification**：记录源码 SHA、镜像身份、Node/CLI 版本和无旧 runner 构建证明；不要求清除用户现有缓存或镜像。

### U2. Freeze Isolated Deployment Topology

- **Goal**：候选栈与业务数据隔离，只有声明的模型基础设施出口可达。
- **Requirements**：R6, R7；Dependencies：U1。
- **Files**：`deploy/runner/docker-compose.runner.yml`、`deploy/runner/proxy.mjs`、`deploy/runner/model-forward.mjs`；新增 `deploy/runner/proxy.test.mjs`、`scripts/verify-runner-network.mjs`；扩充 `scripts/check-runner-release.test.mjs`。
- **Approach**：按 KTD3/KTD4 固化独立栈和精确出口；校验最终合并配置，而非只看候选文件。网络验证只连接本机受控测试监听器，不主动请求真实第三方拒绝目标。
- **Test scenarios**：
  1. Covers AE2：最终编排无 Docker socket、开发 data/skills 挂载和宿主直达 runner 出口；DB/代理端口不对宿主发布。
  2. 允许主机/端口可达，未列域、子域、其他端口、直接 IP、DNS 解析到私网的结果均拒绝。
  3. HTTP 与 CONNECT 都不能绕过 KTD4；拒绝不回显 URL 中的凭据。
  4. runner 不经代理访问宿主别名/网关或未授权本地监听器失败，合法本任务 MCP 回环可用。
- **Verification**：最终 Compose 配置与实际网络/挂载检查一致；本地正反向网络 smoke 通过。此单元不运行模型。

### U3. Minimize Credential Copies

- **Goal**：必要客户端配置可用，宿主源不可写，临时秘密副本不落业务卷。
- **Requirements**：R1, R5, R12；Dependencies：U1, U2。
- **Files**：`deploy/runner/entry.sh`、`deploy/runner/docker-compose.runner.yml`、`server/agenthub_spawn.go`、`server/agenthub_dispatch.go`、`server/agenthub_spawn_test.go`；新增 `scripts/verify-runner-credentials.mjs`。
- **Approach**：先用无秘密的替身配置验证 KTD5；必要的 pi seed 目录所有权及退出清理通过现有 session 生命周期接入。真实配置在授权后才注入，不从用户目录默默补齐。
- **Test scenarios**：
  1. 空配置源、权限拒绝、格式错误给出可定位失败，不把复制失败当客户端就绪。
  2. 正常/取消/超时/重启后临时副本按 KTD5 清理，宿主原件摘要不变。
  3. 部分复制后失败、spawn 失败、后端崩溃并被 `start.sh` 在原容器重启时，均回收已创建的临时副本；不依赖只在容器首次启动执行的入口清理。
  4. 日志、回合、发布清单与备份均无替身秘密标记；源配置只读与运行副本可写两项分别检查。
- **Verification**：假配置测试与独立容器 smoke 通过；未获授权的真实登录态检查标 blocked，而非自动读取。

### U4. Stop Linux Descendant Processes

- **Goal**：运行终止意味着其 Linux 后代及副作用停止，而不只是账本终态。
- **Requirements**：R9；Dependencies：无，可先于镜像发布完成。
- **Files**：`server/agenthub_spawn.go`、`server/agenthub_spawn_test.go`、`server/agenthub_sessions.go`、`server/server.go`；新增按平台拆分的 `server/agenthub_process_unix.go`、`server/agenthub_process_windows.go`、`server/agenthub_process_unix_test.go`。
- **Approach**：按 KTD6 补 Linux 进程组创建/终止和服务关闭清理；保持 Wait/OnExit 幂等，不把强制杀进程作为正常结果成功依据。
- **Execution note**：先用假 CLI 后台后代复现父进程退出或被取消后副作用继续，再实施最小修复。
- **Test scenarios**：
  1. Covers AE3：取消、watchdog、父进程正常退出及应用 SIGTERM 后，后代、测试端口和持续写入都停止。
  2. 重复取消与并发退出只触发一次 OnExit，reader 不因孙进程持有 stdout 永久等待。
  3. 后代通过 `setsid` 或新进程组脱离后持续写入/监听，终止仍须消除副作用；不能证明时阻断发布并记录执行隔离前置缺口。
  4. 旧令牌撤销，迟到输出/候选提交不能使 canceled/timeout 变 done；Windows 原语义回归不退化。
- **Verification**：Linux 实际进程/端口检查与 Windows 回归均有证据，不以 `Running=false` 或表中状态代替。

### U5. Close Evaluation Ownership Gaps

- **Goal**：取消、截止或登记故障不产生无法追踪和停止的评测运行。
- **Requirements**：R8–R11；Dependencies：U4。
- **Files**：`server/evaluation.go`、`db/evaluation.go`、`server/evaluation_test.go`、`db/evaluation_test.go`、`server/agenthub_dispatch_test.go`。
- **Approach**：按 KTD6 调整归属登记和 spawn 顺序；claim 验证批次状态/截止并保证必要并发守卫，挂接检查零行更新，失败完整结算；重启回收不依赖“启动瞬间旧租约恰好过期”。不实现自动重试或新调度系统。
- **Test scenarios**：
  1. Covers AE5：用可控 barrier 分别令取消发生在 claim 后、最终检查通过后但进程创建前，取消提交后均零新进程；多个调度者不能越过批次并发上限。
  2. 挂接失败、零行更新、spawn 失败分别可追踪结算，未启动项不消耗模型调用。
  3. CLI 连接时限短于/长于尝试时限时，终止原因一致可解释；批次截止后无新 claim 且在途进程停止。
  4. 旧租约未过期重启和已过期重启均最终 interrupted，无静默续跑；旧 epoch 的终态写入被拒。
  5. 两个 owner 访问任务/批次/会话资源时按既有权限返回 404；角色级 owner-only 403 不误记为资源隔离失败。
- **Verification**：独立库的并发/故障测试真实执行；PASS/FAIL/SKIP 与退出码齐全，不能以整体 skip 放行。

### U6. Accept And Package The Release

- **Goal**：对同一组候选产物完成可对账验收、回滚演练和交付文档。
- **Requirements**：R3, R4, R8–R12；Dependencies：U1–U5。
- **Files**：`deploy/runner/README.md`、`docs/deploy.md`、`docs/architecture.md`、`docs/index.md`、`tasks/2026-11-19-solve-run-dual-mode/card.md`、`.context/PROJECT_STATE.md`；新增 `scripts/verify-runner-release.mjs`、`docs/checkpoints/runner-release-acceptance.md`（脱敏证据摘要）。
- **Approach**：先以假 CLI/无网络题贯通，再到授权停点。发布清单绑定 UI、API、MCP 的运行身份和结果；回滚在独立恢复库完成，不重启开发服务。手册写清正常启动、失败分类、停栈、临时配置清理和恢复步骤，修正旧 root seed 路径及任务卡过期描述。
- **Test scenarios**：
  1. Covers AE4：人工派题及正确/错误/超时三题批次从输入到 probe 全链对账；深链接指向该次 task/session，不借旧证据。
  2. 合法 MCP 身份取得本任务 brief/scope 并提交；无令牌、跨会话、旧令牌被拒，错误 flag 不记成功。
  3. 获授权后 Claude/pi 各一题及三题真实批次均有对应清单、回合与裁决引用；未授权则该门 blocked，发布不能称整体通过。
  4. Covers F3：恢复旧镜像与匹配备份库后，版本/健康/最小运行可用；不把旧 57d891f 镜像当含 solve-run 的回滚证明。
- **Verification**：真实浏览器检查人工派题、批次状态与历史深链接；独立验证者给出逐门结论。发布记录只含摘要、身份和证据指针，不含凭据/答案正文。

---

## Verification Contract

本轮规划未运行以下测试，也未启动容器、调用模型或读取凭据正文。
执行期沿用 `docs/architecture.md` 的独立库与 PASS/FAIL/SKIP 统计规则；含 DB 包串行或每包独立库，禁止开发库 override。

| 门禁 | 具体入口 | 放行证据 |
|---|---|---|
| V1 构建输入 | `scripts/check-runner-release.mjs` 及其 Node 测试；根/runner Dockerfile | 无旧 runner 引导依赖；版本清单与实际镜像一致 |
| V2 基础回归 | `go test -count=1 ./server/`、`./db/`、`./probe/`、`./agenthub/cli/` 分包执行 | 退出码 0，实际 PASS 非零，必需测试非整体 skip |
| V3 网络与文件 | `scripts/verify-runner-network.mjs`、`scripts/verify-runner-credentials.mjs` | U2/U3 正反向 smoke，全部只用本机受控目标/假配置 |
| V4 进程与调度 | Unix 进程组测试、`server/evaluation_test.go`、`db/evaluation_test.go` | 后代消失、取消零新 spawn、挂接失败无孤儿、重启可核对 |
| V5 页面与协议 | TypeScript 独立检查、前端静态导出、真实浏览器、合法/非法 MCP | 运行身份与裁决一致；不把静态检查冒充页面验收 |
| V6 真机 | R12 当次授权后调用 Claude/pi 与固定三题批次 | 调用次数与墙钟受确认范围约束，结果可回溯；越界即停 |
| V7 恢复与收尾 | 独立恢复库及镜像/清单摘要核验 | 旧版本及匹配数据可恢复，开发栈零触碰，临时物与秘密副本清除 |

每门只可记 `passed/failed/skipped/not_run/blocked`。
V1–V5 可先实施；V6 未授权不妨碍代码修复，但阻断整个发布验收完成。
失败保留所用 SHA、镜像 ID、测试输入类别和脱敏原因，不用一次新库通过掩盖旧失败。

---

## Definition of Done

- U1–U6 的成果与 R1–R12 可逐项对账，候选文件有明确纳管或淘汰归属，仓库无遗留同名镜像自依赖。
- V1–V7 必需门均有证据，任何 blocked 不写成整体通过；用户验收前至多 done。
- 发布清单与应用/runner/出口组件、源码和客户端版本一致，原先备份的旧镜像不伪装成当前主线产物。
- 开发库、共享 `data/`/`skills/`、用户配置和既有备份未被覆盖；废弃尝试代码和临时秘密副本清理完毕。
- 文档 owner 清楚：本计划管发布要求，runner README 管具体部署，任务卡管进度，checkpoint 管本次证据，热状态只放摘要。

---

## Sources And Research

- 本地证据：上文 Existing Evidence；`AGENTS.md`、`.gitattributes`、`.dockerignore`、`docs/architecture.md`、`docs/plans/2026-11-19-solve-run-dual-mode.md`、`tasks/2026-11-19-solve-run-dual-mode/card.md`。
- Docker 官方 Compose networks：<https://docs.docker.com/reference/compose-file/networks/>，核对日期 2026-11-19；`internal` 提供外部网络隔离，`external` 网络生命周期由外部管理，不把任一属性解释为完整沙箱。
- Docker 多阶段构建、Compose secrets/services 官方页面本轮抓取失败，未将其当作已核实依据；相关确切参数在 U1/U2 实施前核对，不用该缺口放宽 R1/R5–R7。
- 研究性质：仓库静态单次链路追踪与独立流程审查，无运行时证明；已 accepted 的旧真机证据不能直接替代新镜像放行。
