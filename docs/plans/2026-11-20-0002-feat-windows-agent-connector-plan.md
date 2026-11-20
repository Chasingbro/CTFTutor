---
title: Windows 本机智能体发现与模型配置复用 - Plan
type: feat
date: 2026-11-20
artifact_contract: ce-unified-plan/v1
product_contract_source: confirmed-conversation
execution: code
---

# Windows 本机智能体发现与模型配置复用 - Plan

## Goal Capsule

- **Objective**：不熟悉 CLI 配置的维护者能在平台发现 Windows 已安装的 Claude/pi，选择模型配置并添加连接，随后派发一道已授权的题，看到同一次运行的输出、裁决和停止结果。
- **Means**：新增 Windows 本机连接器，通过主动连接平台领取运行；沿用 agenthub 连接、任务会话、运行租约和确定性探针（KTD1–KTD6）。
- **Authority**：根 `AGENTS.md` 合规边界优先；solve-run 计划继续拥有解题与批次语义，本计划只拥有 Windows 接入、配置绑定和宿主执行合同。
- **Execution profile**：一个交付范围，U1–U8 按依赖实施；独立工作树与独立 test/e2e 库，不重启或替换当前正式部署。
- **Ownership**：实现者交付连接器、后端和接入界面；独立验证者核对宿主进程与凭据边界；单一收尾者维护任务卡与证据，只有用户可置 accepted。
- **Stop conditions**：未配对即可执行、跨 owner 可访问、私有配置被写回、旧租约能重放、断线后后代继续运行、前端得到明文密钥、真实模型未获当次授权或测试整体 skip，均阻断交付。

---

## Product Contract

### Summary

平台新增“发现 Windows 智能体”入口，展示已配对电脑上的 Claude/pi，检查版本和配置就绪状态后快速添加。
用户可沿用客户端模型配置，也可选择平台已有 LLM profile；配置只对新的平台运行生效，不改个人客户端配置或已打开的会话。
保存 LLM 配置不会自动启动智能体或消费额度；已绑定该 profile 的连接在下一次运行使用最新配置。

### Problem Frame

当前 CLI 连接依赖手填 command、工作目录与 env，并由后端检查可执行文件。
后端部署在 Docker 时只能发现容器程序，不能直接启动 Windows 的 Claude/pi。
LLM profile 与外部 CLI 的模型配置分离，用户重复填写地址、模型和密钥，且容易把订阅登录与 API key 当成同一种认证。

### Key Decisions

- **执行 Windows 已安装的客户端，而非只接容器客户端**（session-settled: user-directed — chosen over 容器内快速添加：用户主要使用 Windows 现有安装）。Governs R1, R3。
- **每次派题新建后台进程，不接管现有终端或会话**（session-settled: user-approved — chosen over 附着既有桌面会话：执行归属和停止边界明确）。Governs R3, R9。
- **配置绑定按运行临时生成，不覆盖个人配置**（session-settled: user-approved — chosen over 自动写回宿主配置：保留现有登录与使用习惯）。Governs R5–R7。

### Requirements

**发现与快速添加**

- R1. 首版支持 Windows 原生 Claude Code 与 pi；用户只需启动连接器、配对、选择发现项、选择模型来源并确认添加，无需手写命令。
- R2. 发现结果区分“已发现”“本地配置可用/待确认”“真实调用已验证”；发现和静态检查不调用模型，也不把安装或文件存在等同于可运行。
- R3. 派题在所选 Windows 电脑新建进程和平台专用运行目录；平台会话历史仍是唯一运行入口，不操作已有终端、桌面会话或个人项目目录。
- R4. 保留现有 HTTP adapter、容器本地 CLI 和已登记自定义命令；Windows 连接使用明确的执行位置，不借 `is_local_endpoint` 猜测。

**模型配置复用**

- R5. 每个 Windows 连接选择“沿用客户端配置”或“绑定平台 LLM profile”；授权在连接上一次性确认并记录可撤销的授权事件，运行只校验授权仍有效，不逐次弹窗。profile 保存后不自动绑定或推送密钥，已绑定连接仅在下一次启动时取新快照，进行中运行不热改。
- R6. 平台配置按客户端协议能力适配：pi 首版适配已验证的 OpenAI chat-completions 与 Anthropic messages；Claude 仅接受 Anthropic-compatible 端点或明确具备 Anthropic 转换能力的网关，不能把 OpenAI 端点直接改名使用。
- R7. 复用共通字段为协议、base URL、模型和 API 认证；代理地址须单独确认其在 Windows 上的语义。不支持的 reasoning、header、重试、输出上限等字段逐项提示，不静默宣称完整等价。
- R9. 新进程放入受管 Job Object；取消、墙钟截止、配对撤销、连接器退出或失去租约均终止该 Job 及其内普通后代并清除临时秘密；不承诺清除经 WMI/schtasks 等显式逃逸的进程，不得杀用户既有客户端。
- R8. CLI 私有认证、订阅登录和 OAuth 不上传平台；沿用客户端配置时在连接器本地使用受控副本/凭据访问，支持能力外的登录方式明确返回需人工登录，不导出凭据管理器或执行配置里的任意认证命令。

**执行、授权与合规**

- R9. 新进程使用受管进程树，取消、墙钟截止、配对撤销、连接器退出或失去租约均停止本次后代并清除临时秘密；不得杀用户既有客户端。
- R10. 连接器只信任用户本机确认的部署与配对身份；绑定 owner，发现、连接、任务、输出、取消和配置下载逐资源检查归属，跨 owner 按既有资源隐藏语义返回 404。
- R11. profile 为现有部署级配置，不冒充用户私有资源；首版仅 owner 角色可授权给自己配对的电脑，密钥导出需明确选择和本机确认，并记录无秘密审计摘要。
- R12. 密钥不进入前端、argv、连接 `env_json`、任务快照或日志；每次运行临时配置不落业务 data/题目目录，宿主原件摘要不变，异常重启能清理遗留副本。
- R13. 宿主执行标为“受信任 Windows 执行，非容器沙箱”；ScopeGuard 仍裁决平台探针，但不能阻止 CLI 自己的 Bash/PowerShell 联网，不宣称 task_scope 是宿主网络强隔离。
- R14. 首版只开放人工派题，默认并发 1；固定评测拒绝 Windows 连接。运行前确认宿主执行风险和本次授权目标，不改变原有 declared/sandbox/local 探针规则。
- R15. 一次启动仍对应一个 run/session；任务互斥、请求幂等、owner+epoch、会话 MCP 身份、确定性 flag 裁决和输出脱敏保持一致，迟到输出或完成回报不能改写终态。
- R16. 真实 Claude/pi 调用、真实登录态使用、外部 provider 访问与费用必须取得当次授权；默认验收用假 CLI、本机 fixture 和独立 test/e2e 库。

### Key Flows

- F1. 用户在平台生成短时配对信息 → 启动连接器并在本机核对部署与账户 → 主动连接平台 → 请求发现 → 选择客户端和模型来源 → 无模型检查 → **本机一次性确认该连接使用所选配置**（记录授权与撤销能力）→ 确认添加。Covers R1, R2, R5, R10–R12。
- F2. 人工派题 → 既有启动闸门建 session → 固定执行身份与配置快照 → 连接器校验本机授权 → 受管新进程 → 脱敏事件与会话 MCP → 探针裁决 → 退出清理。Covers R3, R9, R13–R16。
- F3. 取消/断线/撤销 → 服务端撤销启动权与 MCP 身份 → 本机停止进程树 → 终态与清理回报；恢复连接只对账，不自动重跑或重发已执行任务。Covers R9, R10, R15。

### Acceptance Examples

- AE1. Covers R1–R3：Windows 上 Claude 是原生 exe、pi 是 Node 包，安装路径含空格和中文；平台发现并添加后能执行假 CLI，不要求用户拼 command，也不影响已经打开的 Claude/pi。
- AE2. Covers R5–R8：保存 profile A 后选择“用于 pi”，下一次运行使用 A 的配置快照；改存 A 不影响正在运行的进程，宿主 settings/auth 文件不变；OpenAI-only A 配给 Claude 时明确拒绝。
- AE3. Covers R9, R15：假 CLI 派生持续写文件的后代，取消或连接器崩溃后写入停止；重放旧 epoch 任务或重复领取不会再启动一个进程。
- AE4. Covers R10–R12：第二 owner 不能枚举、配对或控制第一 owner 的电脑，不能读取其运行配置；前端响应、日志和存库字段不含替身秘密。
- AE5. Covers R13–R16：Windows 连接在派题页显示宿主风险；固定评测明确拒绝；无配对或未确认真实调用时不会启动模型。

### Scope Boundaries

- **In scope**：Windows 连接器、发现 Claude/pi、受控配对、快速添加、profile 绑定与运行快照、人工派题、输出/MCP 复用、停止与清理、文档与假 CLI 验收。
- **Out of scope**：附着既有会话、修改个人配置、自动安装/升级客户端、扫描用户磁盘、浏览器直接读取本机文件、任意远程 shell、密钥批量导入或协议自动转换网关。
- **Deferred to Follow-Up Work**：Windows 无人值守批次、远程跨互联网连接器、系统服务/托盘/开机自启、更多 agent、任务级 OS 沙箱和网络强制隔离、费用硬预算。
- **Considered and not built**：不引入通用 C2/消息队列；只用现有 Go/PG 与 HTTP。Job Object 用于本次进程生命周期，不作为安全沙箱承诺。

---

## Planning Contract

### Existing Evidence

| 位置 | 当前事实 | 计划影响 |
|---|---|---|
| `server/agenthub_api.go:242–269` | CLI 创建时后端 `LookPath`；command 拒引号、空格分词 | 不能将宿主连接沿用容器校验；结构化 executable+args 必须由本机发现结果生成 |
| `agenthub/cli/cli.go:44–63` | 当前命令合同不支持带空格路径，Claude 参数有既有模板 | 新执行位置走结构化 argv，不放宽存量 custom-cli 任意 shell 面 |
| `db/config.go:14–22,97–132` | profile 全局列表，APIKey `json:"-"`，单条查询取 key | 绑定 profile ID；只在启动授权后服务端解析密钥，不声称现有存储已按用户加密 |
| `server/server.go:996–997`、`server/server_mgmt.go:1781–1814` | profile 列表与 owner-only 保存路由分开 | 新密钥使用接口必须单独 owner-only，不能复用公开 DTO 当授权证明 |
| `db/agenthub.go:9–31,69–90` | 连接已有 created_by，凭据与 env 不序列化，创建默认绕过权限为 true | 新 Windows 路径需显式授权，不照抄默认绕过权限 |
| `db/agent_lease.go:31–128` | 任务互斥、请求幂等、运行 owner/epoch 已存在 | 复用一个会话账本，不新增第二套解题执行结果 |
| `server/mcp_agent.go:23–25,67–97` | MCP token 内存化，查会话活跃态、租约、连接停用 | 连接器运行和 MCP 中继必须绑定该 session/epoch，不能借用户 JWT 执行工具 |
| `server/agenthub_process_windows.go:11–26` | 当前 Windows 用 taskkill，父进程退出不补杀 | 本机连接器的崩溃/后代收尾需新增 Job Object，不把旧行为当强保证 |
| `web/src/components/ctf/agent-hub/connection-form-dialog.tsx:25–31,63–66` | 表单暴露 CLI 类型、command/workdir/env 等 | 快速添加分支隐藏高级命令输入，保留旧手动表单 |

上述为静态单次链路追踪；本轮未运行客户端、测试、配对或模型调用。

### Key Technical Decisions

- KTD1. **连接器主动长轮询平台**，而非浏览器跨源访问 localhost 或容器扫描 Windows。平台地址由本机显式配置，仅接用户确认的本机部署；会话 MCP 由连接器的每运行回环代理转发到平台限定工具端点：只监听 `127.0.0.1`，每运行随机本机密钥，并校验 session 一致。HTTP 复用现有栈，避免新增 WebSocket 依赖。实现 R1, R3, R10, R15。
- KTD2. **短时单次配对 + owner/设备绑定**。平台生成只对当前 owner 可见的配对请求，本机显示部署指纹和账户后确认；长期连接器 token 服务端只存摘要，本地以 Windows DPAPI 保护。配对码、凭据不进 URL/query。默认仅同机部署；明文 HTTP 只允许明确确认的回环地址，其他情况要求 TLS，不关闭证书校验。实现 R10–R12。
- KTD3. **新建执行位置字段**：连接区分 `server_local` 与 `windows_connector`，`runtime_kind=claude/pi` 继续表示协议；`connector_id`、`discovered_client_id`、`config_source`、`llm_profile_id` 为显式字段。schema 幂等迁移，旧连接默认 `server_local`。新连接只接受本机登记的 executable+args，不接受网页下发自由 command/env/path。实现 R1, R4, R5。
- KTD4. **两种配置来源都经本机模板适配**。沿用客户端时只读取明确授权的必要配置；pi 的 `models.json` 中必要 provider 定义纳入静态白名单，不能只拷 auth/settings 后假定自定义 provider 存在。平台 profile 快照包含受支持字段与配置指纹，密钥只在本机已确认的一次性启动载荷传递；Claude 用专用 `CLAUDE_CONFIG_DIR`，pi 用 `PI_CODING_AGENT_DIR`，运行副本有 Windows ACL 和退出/启动扫除。managed settings 与客户端 auth 优先级按版本验收，不把设置环境变量等同于隔离。实现 R5–R8, R11, R12。
- KTD5. **自建暂停进程 + Job Object 管理新进程树**。Windows 标准 `exec.Command` 不暴露用于先归属后恢复的线程句柄，连接器需用 `CreateProcess(CREATE_SUSPENDED)` 或等价的受控封装：先完成 Job 归属（kill-on-close、禁主动 breakaway）再恢复线程；归 属失败不运行。stdout/stderr 分离；取消/丢失控制通道采用有界本地租约停止（心跳 5s、失联截止 20s）；恢复不自动重试。该 Job 只管理其内普通后代，不承诺拦截显式逃逸；相关实现与测试只在 Windows 主机执行并记录 `GOOS=windows`，其他环境明确 SKIP 并阻断对应放行。实现 R9, R15。
- KTD6. **共用账本与串行启动授权**。平台先登记 session/配置引用；连接器以 session+epoch 去重，在本机单一启动锁内处理 start/cancel。Windows 运行的 `execution_owner` 使用连接器设备身份，平台在连接器心跳时续租；平台不得再用“本地进程是否存在”判断该 owner 的活性。终态（done/canceled/timeout）必须下发停止命令，平台返回“停止待确认”直到连接器确认或租约过期；失联由本机租约到期杀树。重连只对账、不重跑；输出 seq 去重、旧 epoch/终态拒写，thinking/工具参数先脱敏再落库。实现 R9, R12, R15。
- KTD7. **协议能力矩阵优于逐字段硬拷贝**。Claude 只生成 Anthropic 认证/路由/model；pi 通过静态 `models.json` 的已支持 API 声明 provider/model。OpenAI responses、OAuth 转换、自定义认证 helper、配置内命令和任意扩展不自动迁移；不兼容时给出字段级原因。容器 URL 的 localhost 不自动换 host.docker.internal，必须明确 Windows 端地址并提示。实现 R6–R8。
- KTD8. **自动发现不是自动执行授权**。只扫描 PATH、用户明确安装位置及已知 npm 用户目录；对 exe 或受控 Node bundle做带超时的版本查询，不执行未审阅的 cmd/PowerShell 包装器。路径规范化后本机保存，客户端 ID+二进制身份摘要供平台引用；版本变化强制重新检查。最小模式只读文件版本/包元数据，不启动 CLI。实现 R1, R2, R9。

### Alternatives

- 浏览器直接调用本机 HTTP 服务：交互简单，但引入跨源、DNS rebinding 与本机开放执行端口，不选。
- Docker 直接挂 Windows 配置或执行宿主 shell：不能等价识别/管理 Windows 进程，且扩大宿主攻击面，不选。
- 引入现成通用 agent 远控框架：当前仅需两种客户端与现有会话合同，适配/许可成本超过复用收益；首版复用项目 Go HTTP/PG 组件，不引入外部执行服务。

### Proposed Output Structure

新增目录只是计划落点，实施时可按既有命名细化：

- `cmd/ctftutor-connector/`：用户态 Windows 启动入口。
- `connector/`：配对、发现、配置适配、本地运行账本、Job Object 与 MCP 中继。
- `server/agenthub_connector*.go`：平台侧配对、设备、发现、命令与事件通道。
- `db/agent_connectors.go`：设备归属、启动记录、配置绑定和 schema 访问。
- 前端沿用 `web/src/components/ctf/agent-hub/` 与连接 store，不另建一套管理台。

### High-Level Technical Design

```mermaid
flowchart TB
  UI[已登录平台界面] --> API[agenthub 平台 API]
  API --> PG[现有连接和 session 账本]
  WIN[Windows 连接器] -->|配对后主动长轮询| API
  WIN --> CFG[临时运行配置]
  WIN --> JOB[每运行 Job Object]
  JOB --> CLI[新建 Claude 或 pi 进程]
  CLI -->|本机回环 MCP| WIN
  WIN -->|绑定 session 的受限中继| API
  API --> PROBE[确定性探针]
```

```mermaid
sequenceDiagram
  participant U as 用户
  participant P as 平台
  participant C as Windows连接器
  participant A as 新CLI进程
  U->>P: 选择已发现客户端与配置来源
  P->>C: 绑定配置预览请求
  C-->>U: 本机确认密钥使用与宿主执行范围
  U->>P: 人工派题
  P->>P: AdmitCLIRun登记session及配置引用
  C->>P: 领取一次性启动授权
  P-->>C: session/epoch/期限/配置快照
  C->>C: 登记本地运行并先关联Job
  C->>A: 继续执行并输入题面
  A->>C: 输出或MCP调用
  C->>P: seq事件或限定工具中继
  P-->>C: 裁决或取消
  C->>C: 停止后代与清除副本
```

```mermaid
stateDiagram-v2
  [*] --> Unpaired
  Unpaired --> Paired: 本机确认
  Paired --> Discovered: 用户请求发现
  Discovered --> ConfigChecked: 无模型检查
  ConfigChecked --> Registered: 用户添加
  Registered --> Starting: session启动授权
  Starting --> Running: Job归属完成
  Starting --> Closed: 取消或校验失败
  Running --> Stopping: 取消或租约失效
  Stopping --> Closed: 后代停止且秘密清理
  Closed --> Registered: 用户再次显式派题
```

### Risks And Prerequisites

- Windows 同用户进程可读取用户数据，Job Object 不提供文件/网络安全隔离；执行者必须接受 R13 的信任前提。
- 当前全局 profile 与部分 agenthub 列表按 owner 角色而非逐资源 owner 隔离；本功能的设备、连接、session 新路径必须收紧归属，不把既有列表直接暴露给连接器。
- 安装位置、签名与 package metadata 不证明可执行文件安全；只接受用户本机确认的受信任安装，不自动修复或下载客户端。
- 配置模板以 Claude 2.1.326/pi 1.5.2 为初始验收基线；官方文档随版本变化，安装器类型、Windows ACL、认证访问和 Job 嵌套行为是实施期必须真机证明的事项。
- 配对身份持久化与断线启动竞态是安全门槛：未能证明“取消已提交不再启动”和“失去授权后进程树停止”时，不放行真实运行。
- Windows 专属发现/进程实现无法在 Linux/CI 运行，相关门禁必须在 Windows 主机执行并记录 GOOS；其余环境 SKIP 不等于通过。Job Object 不覆盖显式逃逸进程，测试需明确该不承诺项。

---

## Implementation Units

### U1. Connector Contracts And Ownership

- **Goal**：为设备、连接绑定和跨机运行定义最小持久化合同。
- **Requirements**：R4, R5, R10–R12, R15；Dependencies：无。
- **Files**：修改 `db/schema.sql`、`db/agenthub.go`；新增 `db/agent_connectors.go`、`db/agent_connectors_test.go`、`connector/protocol.go`、`connector/protocol_test.go`。
- **Approach**：按 KTD2/KTD3/KTD6 建设备 owner、配对摘要、发现客户端引用、profile 绑定与单次启动记录；秘密 DTO 独立于浏览器 DTO；旧连接迁移后行为不变；连接名唯一性按 `(connector_id,label)` 约束，列表逐 owner 过滤并以统一 404/409 不泄露他机存在性。
- **Patterns**：既有 `created_by`、`AdmitCLIRun`、secret `json:"-"` 与幂等 schema。
- **Test scenarios**：
  1. 旧 CLI/HTTP 连接保持 server_local，历史 session 可读。
  2. 重复迁移不丢数据；不存在的 profile/connector 引用拒绝。
  3. 密钥与 connector token 不出现在 JSON、列表、任务快照和错误中。
  4. 第二 owner 无法读第一 owner 的设备/连接/启动记录。
- **Verification**：独立库真实执行归属/迁移测试；协议测试覆盖字段兼容，不以 DTO 单测代替鉴权集成测试。

### U2. Pairing And Authenticated Control Channel

- **Goal**：用户能配对、查看在线状态、撤销本机连接器。
- **Requirements**：R2, R10–R12, R15；Dependencies：U1。
- **Files**：新增 `cmd/ctftutor-connector/main.go`、`connector/client.go`、`connector/identity_windows.go`、`connector/client_test.go`、`server/agenthub_connectors.go`、`server/agenthub_connectors_test.go`；修改 `server/server.go`、`server/auth.go`。
- **Approach**：按 KTD1/KTD2 建短时配对与独立控制长轮询；本机终端确认部署指纹/账户；DPAPI 保存 token；撤销、过期和错误版本直接拒绝。
- **Test scenarios**：
  1. 配对码过期、重复兑换、另一 owner 兑换、错误部署指纹均失败。
  2. 设备 token 只能领取本设备命令，不能访问用户管理 API。
  3. 非回环 HTTP、TLS 校验失败、redirect 到另一 host 不携带凭据继续连接。
  4. 撤销后后续心跳/领取/配置读取失败，前端只显示可定位的非秘密原因。
- **Verification**：本机伪平台和双 owner HTTP 测试通过；无真实 token 或模型访问。

### U3. Windows Discovery And Quick Registration

- **Goal**：发现 Claude/pi 并快速生成不需手写命令的连接。
- **Requirements**：R1–R4；Dependencies：U2。
- **Files**：新增 `connector/discovery_windows.go`、`connector/discovery_windows_test.go`、`server/agenthub_connector_discovery.go`、`server/agenthub_connector_discovery_test.go`；修改 `db/agenthub.go`、`server/agenthub_api.go`。
- **Approach**：按 KTD3/KTD8 发现原生 exe 与 Node bundle，结构化保存 argv 与身份；服务器仅检查引用/归属，不对 Windows 路径执行容器 LookPath。
- **Test scenarios**：
  1. Covers AE1：带空格/中文路径、PATH 无命令但 npm 用户目录有包、原生 Claude 与 pi bundle 均可发现。
  2. 不执行恶意 cmd shim；缺 Node、重复安装、损坏 metadata、版本查询超时分别可定位。
  3. 只发现不启动模型；二进制更新后旧发现项须重新确认。
  4. 同一发现项重复添加幂等，不能伪造其他设备的 client ID。
- **Verification**：Windows 文件系统 fixture 与受控假可执行文件测试；不扫描真实个人目录或读取凭据正文。

### U4. LLM Profile Binding And Temporary Configuration

- **Goal**：绑定已有 profile 或沿用本地配置，在不写回个人配置的情况下创建可运行副本。
- **Requirements**：R5–R8, R11, R12；Dependencies：U1–U3。
- **Files**：新增 `connector/config_claude.go`、`connector/config_pi.go`、`connector/config_test.go`、`server/agenthub_profile_binding.go`、`server/agenthub_profile_binding_test.go`；修改 `db/config.go`、`db/agenthub.go`、`server/server_mgmt.go`。
- **Approach**：按 KTD4/KTD7 实现能力矩阵、字段预览、owner 确认、配置快照指纹和按运行受限密钥载荷；已有 profile 保存流程只提示可绑定连接，不自动下发。
- **Test scenarios**：
  1. Covers AE2：profile 更新只影响下一次启动；进行中副本保持不变，删除/解绑可预测。
  2. Claude 拒绝 OpenAI-only profile；pi 生成正确 API 类型与 provider；不支持字段明示。
  3. localhost/代理地址在 Windows 可达性未经确认时不静默改写。
  4. 本地 custom provider 必需 metadata 被保留，未知脚本/扩展不被复制执行。
  5. Covers AE4：替身秘密不进入前端/日志/argv/env_json，成功/部分失败/崩溃重启后临时副本清除，源摘要不变。
- **Verification**：两客户端配置 fixture、非秘密结构预览和快照/清理集成测试；真实登录态与模型验证独立授权。

### U5. Windows Run Lifecycle And Session MCP Relay

- **Goal**：同一次派题能可靠启动、回传、裁决与停止，且不影响用户已有会话。
- **Requirements**：R3, R9, R12, R13, R15；Dependencies：U2–U4。
- **Files**：新增 `connector/runner_windows.go`、`connector/runner_windows_test.go`、`connector/mcp_relay.go`、`connector/mcp_relay_test.go`、`server/agenthub_connector_runs.go`、`server/agenthub_connector_runs_test.go`；修改 `server/agenthub_dispatch.go`、`server/agenthub_sessions.go`、`server/mcp_agent.go`、`server/evaluation.go`、`db/agent_lease.go`。
- **Approach**：按 KTD5/KTD6 先登记/授权再启动；Windows 运行以连接器设备身份持租约，平台在连接器心跳时续租，且不得以本地进程缺失取消；done/canceled/timeout 均下发停止命令并等待确认，确认前显示停止待确认；固定评测在创建、claim 与 attempt 启动三处拒绝 `windows_connector`；Windows 连接禁用默认 bypass_perms，需连接级显式确认。输出走现有解析/脱敏并以 seq 去重；回环 MCP 代理只监听 127.0.0.1、使用每运行随机本机密钥并校验 session，仅中继本 session 既有七工具。
- **Test scenarios**：
  1. Covers AE3：在领取后/最终授权前后插入取消；连接器已接受取消后不得再 spawn，已创建树停止；网络分区时显示停止待确认，最迟于本机租约到期清树。
  2. 子孙写入/监听在超时、连接器崩溃、配对撤销、父进程正常退出后停止；已打开的独立客户端仍存活。
  3. done/canceled/timeout 触发停止命令；平台先显示停止待确认，连接器确认后 20s 内进程树消失；长于租约 TTL 的运行持续心跳续租，不因平台无本地进程被判失效。
  4. 合法 MCP 取得题面/scope/附件并提交候选；无 token、跨 session、已终态 token 被拒。
  5. thinking/工具参数含替身密钥或候选明文时按 transcript 口径脱敏；正文和工具事件均保留非秘密内容。
  6. Windows 连接不能进入固定评测（创建/claim/attempt 三处均拒），且连接创建不会默认绕过权限。
- **Verification**：Windows 真进程树与独立 PG 故障测试，不能用 Running=false 代替后代停止证明。

### U6. Platform Quick Add And Dispatch Experience

- **Goal**：用户从页面完成发现、配置选择与添加，并能区分 Windows/容器执行位置。
- **Requirements**：R1, R2, R4–R7, R10, R13, R14；Dependencies：U2–U5。
- **Files**：修改 `web/src/components/ctf/agent-hub/connection-form-dialog.tsx`、`connection-card-grid.tsx`、`web/src/stores/agent-hub/agent-hub-store.ts`、`web/src/app/(main)/ctf/challenges/detail/agent-hub-dispatch-card.tsx`、`web/src/app/(main)/ctf/evaluations/page.tsx`；新增相邻 `connector-quick-add.tsx`、`connector-quick-add.test.ts`。
- **Approach**：复用现有 API/store：配对引导、电脑在线状态、发现列表、模型来源选择、兼容性预览、无模型检查、单独真实测试授权；高级手动表单保留。首版 profile 保存后只给“用于智能体”快捷入口。
- **Test scenarios**：
  1. Covers AE1：无客户端/连接器离线/已发现未就绪/已添加各状态明确，正常流无需 command/env 手填。
  2. Covers AE5：选 Windows 后显示风险和执行位置、需确认不绕过权限；未确认不派发，评测入口拒绝该连接。
  3. 密钥预览只显示 hint；更换配置来源不残留旧字段，重复点击添加不重复创建。
  4. 真实浏览器复测快速添加、派题、输出与取消，既有容器 CLI/HTTP 连接页面不回归。
- **Verification**：类型检查与组件状态测试之后执行浏览器验收；纯状态测试不代替真实渲染。

### U7. Deterministic End-to-End And Authorization Evidence

- **Goal**：不用真实模型证明用户路径、隔离边界与故障处置。
- **Requirements**：R1–R16；Dependencies：U1–U6。
- **Files**：新增 `connector/e2e_test.go`、`server/agenthub_connector_e2e_test.go`、`scripts/verify-windows-connector.mjs`；复用 `deploy/runner/e2e/fake-cli.mjs` 并按需加 Windows fixture。
- **Approach**：先用假 Claude/pi 和替身 profile 串通发现→绑定→派题→MCP→裁决→取消→清理；两个 owner 与失联/撤销/启动竞态同时覆盖；旧 runner 作为回归对照。
- **Test scenarios**：
  1. 假 CLI 解出/错误候选/受控超时均能对账 task/session/probe，退出码 0 不当作解出。
  2. 两 owner、重复配对/添加/派题、旧 token/epoch、断线重连全部有可判定结果。
  3. 宿主源文件摘要、已有进程与个人配置不变；所有临时 token/秘密副本已清理。
  4. 无模型检查网络桩计数为 0，未获真实授权不访问 provider。
- **Verification**：独立库实际 PASS 非零；报告 FAIL/SKIP 与退出码，保留脱敏失败原因，不以整体 skip 通过。

### U8. Packaging And Authorized Live Acceptance

- **Goal**：维护者能启动 Windows 连接器并独立完成验收与退出。
- **Requirements**：R1–R3, R9, R12, R16；Dependencies：U7。
- **Files**：新增 `scripts/build-windows-connector.sh`、`docs/checkpoints/windows-agent-connector.md`；更新 `docs/deploy.md`、`docs/architecture.md`、`docs/index.md`，新增实施任务卡并刷新 `.context/PROJECT_STATE.md`。
- **Approach**：提供带源码版本的 Windows 用户态可执行文件与配对引导，写清启动/发现/撤销/清理步骤；不装系统服务、不默认自启。真实 Claude/pi 各一题与 profile 复用需当次确认客户端、provider/model、配置来源、调用上限与目标；计划获批不等于真实调用授权。
- **Test scenarios**：
  1. 新检出/打包后的连接器在非管理员账户可启动，命令路径含空格可用，版本可对账。
  2. 本机撤销、退出与重新启动行为可复现；用户现有 CLI 不受影响。
  3. 授权后 Claude/pi 各一题，使用已有 profile 成功或明确兼容性拒绝，源配置未变；未授权记 blocked。
- **Verification**：Windows 实机 + 浏览器双证据，交付不含凭据；用户确认后方可 accepted。

---

## Verification Contract

本轮只写计划，不运行下述测试、不读取真实登录态、不调用模型、不启动连接器或修改正式栈。

| Gate | Evidence | Pass condition |
|---|---|---|
| V1 合同与权限 | `go test -count=1 -v ./db/ ./server/` 分包独立 test/e2e 库 | owner 隔离、配对单次性、secret DTO 与兼容迁移实际执行，非整体 skip |
| V2 发现与配置 | `go test -count=1 -v ./connector/...`（Windows 主机，记录 `GOOS`） | 原生 exe/Node bundle、带空格路径、配置矩阵与源摘要/清理覆盖；其他平台 SKIP 不计通过 |
| V3 生命周期 | Windows Job Object 测试、取消 barrier、断线/重放注入 | 后代停止、零重复 spawn、旧 epoch 回报被拒、done 后停树、>TTL 续租；已有进程不受影响 |
| V4 协议闭环 | 假 CLI → MCP → probe → session/task | 输出脱敏且可见，flag 仅探针裁决，无授权不访问模型 |
| V5 页面回归 | TypeScript 独立检查、静态导出与真实浏览器 | 发现→选择 profile→添加→派题→取消可操作，旧连接路径不回归 |
| V6 真机 | 当次授权后 Windows Claude/pi 各一题 | 明确调用数与 provider，临时副本清理、宿主配置未变 |
| V7 文档与部署 | 项目文档检查 + 连接器版本/打包身份 | 源码与产物对应，操作手册可照做，不擅自重启正式服务 |

db/server 包必须按 `docs/architecture.md` 的独立库要求分包执行；失败信号与预期 SKIP 分开报告。

---

## Definition of Done

- U1–U8 与 R1–R16 可逐项追溯，用户无需手填 command/env 即可添加一个已安装的 Windows Claude/pi。
- 发现、配置检查与真实调用状态分开；保存 LLM 配置不消费模型、不改宿主配置。
- 未配对/跨 owner/已撤销/旧 epoch 不能启动、控制或取得本次运行配置；临时秘密不入日志/业务目录。
- 取消、断线、崩溃后本次进程树和秘密副本均消失，用户原会话不受影响；不声称宿主网络强隔离。
- 所需门禁均有真实证据；V6 未授权记 blocked，不写整体通过；实现至多 done，accepted 由用户反馈触发。
- 旧 runner/HTTP 接入继续可用，未接管既有会话、未引入自动安装/系统服务/任意 shell 控制面。
- 失败尝试和临时夹具清理，文档唯一 owner 清楚、索引与证据一致，未擅自部署或重启正式服务。

---

## Sources And Research

- 仓库证据：`server/agenthub_api.go`、`server/agenthub_dispatch.go`、`server/mcp_agent.go`、`db/config.go`、`db/agenthub.go`、`db/agent_lease.go`、`agenthub/cli/cli.go`、`server/agenthub_process_windows.go` 与现有 agenthub 前端组件。
- 既有设计：`docs/plans/2026-11-19-solve-run-dual-mode.md`、`docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md`；不覆盖其解题和发布合同。
- Claude 官方环境配置：[Environment variables](https://code.claude.com/docs/en/env-vars)（核对 2026-11-20）：配置可覆盖继承环境，`CLAUDE_CONFIG_DIR` 必须明确，不能仅设 API key 即假定覆盖已有 settings。影响 KTD4/KTD7；最新文档不等同于已实测 2.1.326 全行为。
- Microsoft：[Job Objects](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects)（核对 2026-11-20）：kill-on-close 与默认子进程归属支持 KTD5；breakaway/WMI 等限制说明其不是安全沙箱。
- pi 1.5.2 随包公开文档：`docs/configuration.md`、`docs/environment-variables.md`、`docs/models.md`、`docs/models-configuration.md`（客户端文档路径，非仓库文件）；已核对 `PI_CODING_AGENT_DIR`、`auth.json`、`models.json` 的用途，模板细节需实施时以该版本 fixture 验收。
- 文档审阅：当前会话未提供 `ce-doc-review` 技能，正式技能审阅未运行；已进行本地合同/引用/权限与生命周期自审，不将其记为独立审阅通过。
