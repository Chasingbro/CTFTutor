# Windows 本机连接器（ctftutor-connector）

> 本文件是 Windows 连接器**安装、配对、发现、授权与排障**的唯一 owner；
> 构建/编排层部署细节归 [deploy.md](../deploy.md) 与 [deploy/runner/README.md](../../deploy/runner/README.md)，
> 能力落点归 [architecture.md](../architecture.md)。
> 计划：[2026-11-20-0002-feat-windows-agent-connector-plan.md](../plans/2026-11-20-0002-feat-windows-agent-connector-plan.md)。
> 本文不含本机路径、token、配对码或任何凭据正文。

## 1. 定位与硬边界

连接器是 Windows 上的**用户态前台进程**，主动连平台领取命令；平台不扫描宿主、不从浏览器跨源访问本机端口，
也不在容器里直接启动宿主 CLI。

| 边界 | 事实 | 不能声称 |
|---|---|---|
| 执行位置 | 宿主执行，**受信任 Windows 执行，非容器沙箱** | 不是隔离环境；同用户进程可读用户数据 |
| 进程管理 | 每次运行一个受管 Job Object（kill-on-close、禁 breakaway），只覆盖其内普通后代 | 不承诺拦 WMI/schtasks 等显式逃逸，也不杀用户已有客户端 |
| 网络 | ScopeGuard 仍裁决**平台探针**的目标与网段 | 不能阻止 CLI 自己的 Bash/PowerShell 联网；`task_scope` 不是宿主网络强隔离 |
| 权限 | Windows 连接创建时拒绝 `bypass_perms=true`，默认不绕过权限 | 不因「本机连接」放宽权限 |
| 模型调用 | 真实 Claude/pi 调用、真实登录态与外部 provider 访问**需当次授权** | 计划获批 ≠ 真实调用授权 |
| 平台门禁 | Windows 专用实现只在 Windows 上跑；其他平台 SKIP | SKIP 不等于通过，门禁记录必须带 `GOOS=windows` |

## 2. 构建与版本对账

```bash
scripts/build-windows-connector.sh            # 交叉编译 windows/amd64 + 写清单
scripts/build-windows-connector.sh --dry-run  # 只打印身份与将执行的构建
```

- 产物目录 `dist/windows-connector/`：`ctftutor-connector.exe`、`manifest-<sha>.json`、`SHA256SUMS`。
- 构建固定 `CGO_ENABLED=0 GOOS=windows GOARCH=amd64`，带 `-trimpath`（二进制不含本机绝对路径）。
- 源码身份取 `git rev-parse HEAD`；`cmd/ctftutor-connector`、`connector/`、`go.mod`、`go.sum` 有未提交改动时
  清单 `source.dirty=true`、`build_id` 带 `-dirty`。**dirty 产物只能本机验证，不对外分发。**
- 清单字段（schema `ctftutor-connector-build/v1`）：`build_id`、`source{commit,short,dirty,version}`、
  `target{goos,goarch,cgo}`、`toolchain`、`artifact{file,sha256,bytes}`、`built_at`、`excluded`。
  版本号来自 `cmd/ctftutor-connector/main.go` 的 `connectorVersion`。
- 脚本在构建后用 `go version -m` 核对产物内嵌的 `GOOS/GOARCH/CGO_ENABLED/package path`，不符即失败；
  并拒绝目录里出现疑似 token/配置/密钥文件。**清单是产物唯一身份来源**，改名或手工复制即脱离对账。
- 对账方式：`ctftutor-connector.exe version` 的版本与平台必须等于清单 `source.version` 与 `target`；
  分发后按 `SHA256SUMS` 校验。不装系统服务、不写开机自启；按设计不需要管理员权限（真机未实测，见 §11）。

## 3. 安装与启动

1. 解压/复制产物到用户自行选择的目录（命令路径含空格可直接使用，不需要改写 PATH）。
2. 在终端前台运行；`Ctrl-C` 即停止。没有常驻服务、托盘或自启。
3. 平台地址规则（`pair`/`serve` 共用）：只接受 `https`；回环地址用明文 `http` 必须显式加
   `-allow-plaintext-loopback`；地址不能内嵌凭据、不能带 query/fragment；TLS 证书校验不可关闭，
   跨主机重定向一律拒绝。

## 4. 配对

平台侧：owner 在智能体中枢的连接入口选择「发现本机智能体」，生成**短时单次**配对码；
配对码只显示一次，不进 URL，过期后重新生成。

本机侧：

```bash
ctftutor-connector.exe pair -platform <平台地址> [-code <配对码>]
```

- 不带 `-code` 时交互输入；输入会去掉分隔符与空白再提交。
- 命令先显示**部署指纹、账户、有效期**，只有输入 `yes` 才兑换；回车/`y`/参数默认值都不算确认。
- 指纹不符、码过期、已被兑换、属于另一 owner 都直接失败且不产生 token；平台分别回
  `fingerprint_mismatch` / `pairing_invalid` / `pairing_consumed`，**指纹不符不消耗配对码**，可改正后重试。
- 成功后设备 token 以 Windows DPAPI（当前用户作用域）加密保存到
  `%LOCALAPPDATA%\CTFTutor\connector\connector-token.bin`（原子写入）；token 正文不打印、不写日志，
  复制到其他用户或机器不可用。换用户/换机器/删文件后必须重新配对。

## 5. serve（控制通道）

```bash
ctftutor-connector.exe serve -platform <平台地址> [-heartbeat 5s] [-poll 25s]
```

- 心跳默认 5s；控制通道是长轮询（单次上限 25s，客户端会自动钳制）。心跳与控制轮询并行，互不阻塞。
- 只 ack **处理成功**的命令；处理失败不 ack、退避 5s 后由平台重投，所以每个处理分支必须自身幂等。
- 当前二进制处理的命令：`discovery.request`（跑本机发现并回报）与 `notice`（打印非秘密通知）。
  其它 kind 明确返回「尚未实现」且不 ack，不会假装执行。
- 启动日志只显示 token 末 4 位；设备被撤销或令牌失效时以非零退出并提示重新配对。
- 断线不影响命令状态：重连只重新领取未 ack 的命令，不重跑已执行命令。

## 6. 发现（不启动模型）

- 范围只有三处：进程 `PATH`、`%APPDATA%`/`%LOCALAPPDATA%` 下的 `npm\node_modules` 用户目录，以及其中的受控 Node bundle。
- 只读文件与包元数据（含带超时的版本查询）；**不执行** `.cmd/.bat/.ps1` 包装器，不读用户配置正文，
  不扫描个人项目目录。包装器只在没有原生安装时作为定位提示返回。
- 首版识别 Windows 原生 `claude.exe` 与 `@earendil-works/pi-coding-agent` 的 Node bundle（需可用的 `node`）。
- 状态区分：`discovered`（静态身份+版本齐全，可用于添加）、`version_unavailable`（有前缀但版本未知）、
  `unsupported`（仅提示，不能添加、更不能启动）。**「已安装」不等于「可运行」，发现也不调用模型。**
- 二进制/包版本变化后旧发现项强制重新检查，平台以 409 拒绝用过期身份添加或运行。

## 7. 快速添加（平台页面）

界面路径：智能体中枢 → 发现本机智能体，四步 **选择电脑 → 选择客户端 → 模型来源 → 确认添加**。
全程不需要手填 command/workdir/env，这些来自本机发现结果的结构化 argv。

- 模型来源二选一：
  - **沿用客户端配置**（`client`）：只用本机已确认的必要配置，导出能力之外（订阅登录、OAuth、私有认证）
    明确返回「需人工登录」，不上传、不执行配置里的任意认证命令。
  - **绑定平台 LLM profile**（`llm_profile`）：运行期取快照，只对**新的**平台运行生效；
    不写回个人配置、不热改进程中运行；保存 profile 本身不会绑定、不会推送密钥、不会启动智能体。
- 协议能力按客户端裁决：Claude 只接受 Anthropic messages（或明确声明具备 Anthropic 转换能力的网关，
  不能把 OpenAI 端点改名使用）；pi 支持 Anthropic messages 与 OpenAI chat-completions。
  reasoning/header/重试/输出上限等不支持字段逐项提示，不静默宣称等价。
- profile 里的 `localhost` 不自动改写为宿主地址；代理语义需单独确认。
- 幂等与冲突：同一 (电脑, 发现项) 重复提交返回已有连接；同一电脑同名连接返回 409；
  未确认「在 Windows 宿主上执行」不能创建；`bypass_perms=true` 直接拒绝。

## 8. 授权与撤销

- 连接级**一次性确认**授权（记录确认人时间），运行只校验授权仍有效，不逐次弹窗。
- 派题闸门：连接对本 owner 可见、已绑定电脑、授权为 `authorized`；否则按 `authorization_required`
  等非秘密原因拒绝。闸门函数已实现并有单测，**尚未接入派题主链**（见 §11）。
  固定评测集**拒绝** Windows 连接（创建/claim/attempt 三处）。
- 撤销连接授权后不能静默复活，需重新添加连接；撤销连接器（设备）后所有后续心跳/领取/配置读取失败，
  前端只显示可定位的非秘密原因。

## 9. 停止与清理

1. 本机：`Ctrl-C` 停止 `serve`；重新运行前确认没有遗留自身进程。
2. 平台：撤销连接器后重新配对；不再使用某台电脑时先在页面撤销，再删除本机 token 文件。
3. 运行期临时配置只写本次运行目录（带标记文件，退出/启动扫除时幂等删除）；密钥不进 argv、
   `env_json`、日志、业务 data 目录或题目目录。宿主原件只读，摘要不变。
4. 不杀用户已有的 Claude/pi 会话；连接器崩溃时由平台租约过期兜底，恢复只对账、不自动重跑。

## 10. 故障分类

| 现象 | 原因 | 处理 |
|---|---|---|
| `读取设备令牌失败（先运行 pair）` | 未配对、token 文件被删/换用户 | 重新 `pair` |
| `设备令牌已失效或连接器已撤销` | 平台撤销或令牌轮换 | 重新配对；页面确认状态 |
| 页面显示电脑离线 | `serve` 未运行或心跳中断 | 前台重启 `serve`；检查平台地址与代理 |
| 配对前提示 `pairing_invalid` / `pairing_consumed` | 短时单次码过期或已被兑换 | 重新生成配对码 |
| 配对提示 `fingerprint_mismatch` | 本机确认的部署指纹与平台不一致（配对码未消耗） | 核对平台地址是否指向同一部署，改正后重试 |
| `协议版本不支持` / 版本不兼容 | 连接器与平台协议版本不一致 | 用同一源码清单重新构建两端口径一致的产物 |
| `非回环地址必须使用 https` | 明文 http 指向非回环 | 改用 https；仅本机调试可加 `-allow-plaintext-loopback` |
| `不会关闭 TLS 证书校验` / 跨主机重定向被拒 | 中间证书或反代跨 host | 修证书/反代，不要关校验或改 host |
| 匹配到 `unsupported` 或 `version_unavailable` | 只有 cmd 包装器 / 缺 node / 版本查询超时 | 装原生客户端或补 node，再重新发现 |
| 添加时 `发现项需要重新检查` | 二进制/包已变化 | 重新发现后再添加 |
| 派题提示 `authorization_required` | 连接未确认授权或已撤销 | 页面确认授权或重新添加 |
| 提示「需人工登录」 | 配置走订阅登录/OAuth 等能力外方式 | 在本机按客户端方式登录；平台不代管凭据 |
| 终态前显示「停止待确认」 | 平台已下发停止命令，等连接器 ack | 保持连接器在线；失联由本机租约到期清树 |

## 11. 当前实现状态与未证项

| 项 | 状态 | 说明 |
|---|---|---|
| 构建清单与版本对账 | 可用 | 本文件 §2；清单随产物生成 |
| `pair` + DPAPI token | 可用 | 单次配对、指纹确认、撤销/过期拒绝有测试 |
| `serve` 心跳与发现命令 | 可用 | 发现上报幂等；未知命令不 ack |
| 平台快速添加/授权/发现接口 | 可用（待联调） | 接口与单测在位；页面真实浏览器验收未做 |
| 运行领取与运行接口接线 | **未完成** | 当前 `serve` 尚未领取运行授权；设备端 `runs/*` 路由未在主 mux 注册；派题闸门 `ConnectorDispatchGate` 未接入派题主链。接线前不要用 Windows 连接派真实题 |
| V5 页面回归 / V6 真机 | 未回填 | 证据见 [checkpoints/windows-agent-connector.md](../checkpoints/windows-agent-connector.md) |
| V7 文档与部署 | 部分 | 手册、构建脚本与清单对账已验；门禁 `check-docs`、doc lint 0 error；真机照做未验 |
| 非管理员账户启动 | 未实测 | 产物无提权清单、无服务安装；仍需在标准用户会话复核 |
| 真实 Claude/pi 调用 | 未授权、未执行 | 需当次确认客户端、provider/model、配置来源、调用上限与目标 |
