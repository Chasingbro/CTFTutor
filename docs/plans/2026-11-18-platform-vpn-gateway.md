# CTF 平台网关 VPN 连接层（设计稿）

> 本文保留原设计。现行出站代理只转发、不录制；任务模式仅有 `solve` 和 `coach`。代理与授权边界以[当前架构](../architecture.md)和[项目契约](../../AGENTS.md)为准。文中依赖流量录制的验收步骤已不适用。

- 日期：2026-11-18
- 状态：**设计稿，已拍板**（2026-11-18，四问全选推荐项，见 §10）。本轮只出方案与拍板问题，不动代码、不起 dev 栈、不装依赖；实施阶段另开任务卡。
- 分支 / 工作树：`feat/platform-vpn-gateway` / `D:/_Project/CTFTutor-vpn`（基于 master `20a764f`；不 push、不合并，合并由主控会话统一做）
- 任务卡：[tasks/2026-11-18-platform-vpn-gateway/card.md](../../tasks/2026-11-18-platform-vpn-gateway/card.md)
- 上游设计：[平台适配层框架](2026-11-16-platform-adapter-framework.md)（已落地）、[AgentPlatformHub](2026-11-15-agent-platform-hub.md)（已落地）
- 拍板记录：见 §10（AskUserQuestion 回填）

## 1. 目标与非目标

### 目标

现有平台网关（适配层 + AgentPlatformHub）只覆盖 **HTTP 直接可达**的 CTF 平台。不少赛事平台
（内网靶场、专有赛事系统）只在 **VPN 之后**可达（WireGuard / OpenVPN / 赛事专有客户端）。
本设计给网关补一层 **VPN 连接能力**，使「拉题 / 题目详情 / 附件 / 交 flag / 探针验证 / agent
解题流量」能覆盖 VPN-only 平台，且：

1. **VPN 只是路径，不是许可**：不得成为绕过 ScopeGuard 的通道；`probe.AllowedTarget` 与
   traffic 出站白名单的判定逻辑一行不改。
2. **默认路由不被污染**：宿主机与 app 容器的默认路由、LLM 出站、非 VPN 平台流量保持原样。
3. **凭据正文零泄漏**：VPN 配置/密钥放 `secrets/`（gitignored），DB 只存引用，不进文档/日志/截图/API 响应。
4. **多赛事可并存**：网段重叠时有确定性的仲裁规则，不产生静默错路由。

### 非目标

- 不做 VPN 服务端；不逆向赛事专有客户端协议；不自动下载/安装赛事客户端。
- 不对任何真实赛事资产做主动测试；**全部验收在本机 docker 靶场完成**（自建 wg server + 靶机容器）。
- 不改变 pentest 模式边界（仅本地隔离环境，不放行）。
- 不让 LLM API 流量走 VPN（LLM 走 Magpie/直连，与靶机流量分离；`notify/http.go:99` 已有同思路先例）。
- 本轮不写实现代码；实施阶段另开任务卡，向主控申请端口段（建议 9817/9818/5196，用前 netstat 确认）与独立测试库。

## 2. 现状事实与接入点（问题⑥）

只读调研结论，全部附 `文件:行号`。行号基于 master `20a764f`。

### 2.1 合规闸门（三处，全部不动）

| 闸门 | 位置 | 现状语义 |
|---|---|---|
| 探针白名单内核 | `probe/probe.go:413-452` | `AllowedTarget(host, allow)`：回环恒放行；allow 支持精确 IP / 域名后缀 / CIDR；扁平列表，无层级列 |
| 探针 scope 注入 | `server/challenge_api.go:212-239` | `setProbeScope` 每次执行前用本任务 `task_scope` **覆盖** `spec["scope"]`；DB 读失败 → 空列表（fail-closed，只剩回环） |
| traffic 出站闸门 | `server/challenge_api.go:795-824` + `traffic/traffic.go:232-235` | `installTrafficScopeGuard` 把所有 CTF 任务（mode≠pentest）的 `task_scope` 并集注入录制代理 `scopeAddon`，与探针共用 `AllowedTarget` 语义 |

派发闸门 `ensureChallengeScope`（`server/challenge_dispatch.go:44-80`）：回环豁免；远程靶机必须
`target_authorized=true` 人工确认，否则 409；**只登记精确 host，不写 CIDR/通配**（`AddAgentScope(..., "manual")`）。
`task_scope` 表（`db/schema.sql:738-761`）：`kind IN ('company','root_domain','subdomain','ip','cidr','icp','keyword')`，
`net CIDR`，`source IN ('auto','agent','manual')`；**无 sandbox/declared 层级列**——三级划界是语义约定，不是表结构。
AGENTS.md 反模式警告：「不要为某个题方便而把整个网段加进 task_scope」。

> **张力点**：任务书建议「VPN 网段按 sandbox 级 CIDR 登记进 task_scope」，与现行「远程靶机只登记精确 host」
> 纪律及反模式警告冲突；且 VPN-only 靶机是**远程资产**，语义上属 declared（人工确认）而非 sandbox（本地 docker 网段）。
> 解决方案见 §4 与拍板问题 Q2。

### 2.2 出站点与注入点（改动面）

| 出站点 | 位置 | 现状 | VPN 改动预估 |
|---|---|---|---|
| 平台 spec 客户端构造 | `server/platform_adapter_client.go:50-68` | `spec.New(sp, creds, gw, accountID, nil)`，**hc=nil → 默认直连** | 账号有活跃 VPN 连接时注入 SOCKS5 `http.Client`（天然注入点） |
| spec 客户端内核 | `platform/spec/client.go:57-69,138,187,501` | `New` 在 hc=nil 时设 60s 超时 + `CheckRedirect: ErrUseLastResponse`（反 SSRF）；`doOpRaw` 唯一出站点；附件 `OpenAttachment` 复用 `c.hc` | hc 已可注入；**注入的 client 必须复刻同一超时/redirect 策略**；附件自动覆盖 |
| ctf2 旧路径 | `platform/ctf2/client.go:28-30` + `server/platform_api.go:155-175` | `ctf2.New(baseURL, token, nil)`，hc 可注入 | 同样注入 per-account SOCKS client |
| 网络探针 | `probe/probe.go:378-408` | 五种 kind 中**只有 `port_open` 触网**：`net.Dialer{}.DialContext`（:397-398）直连；scope 判定在 dial 之前 | 给 probe 引擎加可选 dialer 注入；**AllowedTarget 判定位置与逻辑不动** |
| predicate 探针 | `probe/probe.go:276-293` | 在 workdir 跑 `cmd`；若命令含网络访问，当前无代理环境 | 实施时盘点：含网络命令的 predicate 需同样注入代理环境（P2） |
| agent 工具流量 | `agent/worker.go:205-243` | `SetProxy` + `proxyEnv`：WebFetch/Bash 子进程全部走录制代理（HTTP(S)_PROXY/ALL_PROXY + CA 信任） | **不动**——只要录制代理的上游选路改对，agent 流量自动进 VPN |
| 录制代理上游 | `traffic/traffic.go:170-174,223,318-334` | 已有**全局出口代理** `SetUpstreamProxy(raw)`：http/https/**socks5**，热切换，拦截与透明转发两条路径都遵守；回调签名 `func(*http.Request) (*url.URL, error)` | 回调按 `req.Host` 选路：命中 VPN 登记网段 → 该连接 SOCKS5；否则回落全局代理/直连。**回调已收 request，按 host 选路是小改** |
| 全局代理设置 | `server/manager.go:243-262,434-439,776-795` | `global_proxy` setting（`SetGlobalProxy` 校验+持久化+热应用） | 保留为非 VPN 流量兜底，语义不变 |
| worker 内探针工具 | `server/run_probe.go:29-67` | `runProbeTool` → `runCheckpoint` → 同一 `setProbeScope` 路径 | 随探针 dialer 注入自动覆盖 |

### 2.3 凭据与部署事实

- 凭据引用模式：`server/platform_api.go:106-135`（`platformToken`）——`credential_enc` 优先，
  否则 `credential_ref` 支持 `env:NAME` / `file:/abs`；`db/platform.go:17-28` `CredentialEnc/CredentialRef` 均 `json:"-"`。
  `platform_accounts` **无 base_url 列**（base_url 来自适配器 spec/override）。VPN 配置引用复用同一模式。
- 加密箱：`platform/credential/credential.go`（`LoadOrCreateBox:27`、`Encrypt:72`、`Decrypt:85`、`FlagHMAC:104`），AES-256-GCM，master.key 在 `data/`。
- `.gitignore`：`/secrets/`（:21）、`/data/`（:20）、`*.key`/`*.pem`（:27-28）；`docs/` 白名单（:43-49，`!/docs/plans/` 放行）。
- 部署两套栈：**dev**（`dev.sh`：后端跑宿主，air 热重载，`-proxy 127.0.0.1:$PROXY_PORT`，端口 9787/9788/5174 可经 `CTF_DEV_*` 换段）；
  **Docker 验收**（`scripts/start.sh`：`docker run` 起 app 容器 + pg，网络 `ctftutor-net`，非 compose）；
  另有 `docker-compose.yml`（postgres + artex 镜像，9787:8787 / 127.0.0.1:9788:8788，挂 `./data` `./skills`）。
  sidecar 需在两套栈分别接线（§4.1）。
- 录制代理即流量证据链：`traffic/` 包（SQLite 索引 + blob），VPN 流量经它转发即自动留痕，无需新审计通道。

## 3. 候选方案与推荐（问题①：连接层级）

| 候选 | 形态 | 隔离 | 默认路由 | 并发重叠 | 专有客户端 | 结论 |
|---|---|---|---|---|---|---|
| **A 宿主级系统 VPN** | 宿主机装 wg/ovpn 客户端，全局路由 | 无：所有进程共享路由表 | **易污染**（redirect-gateway / AllowedIPs=0.0.0.0/0） | 不可：重叠网段互相覆盖 | 可 | 弃选主路线 |
| **B 容器 sidecar（每平台账号）** | 独立 netns 跑 VPN + SOCKS5 出口，app/后端经 SOCKS 进隧道 | **netns 级**：路由表互不可见 | 不碰宿主与 app 容器路由 | **天然隔离**，仲裁在选路层 | 不可（专有客户端多为 Windows GUI/TAP 驱动） | **推荐** |
| C 共享 netns | 一个 sidecar 装多条 VPN | 单 netns 内路由仍冲突 | 不污染宿主 | 不可：同 A 的路由问题 | 不可 | 弃选 |
| **D 宿主连接器（兜底）** | kind='host'：用户手动起专有客户端，后端只登记网段+验证可达性 | 无（宿主路由） | 需 split-tunnel 约束+显式确认 | 与任何连接重叠即拒绝 | **唯一可行** | P3 兜底，本轮留钩子 |

**推荐 B 的理由（Q1 已拍板：选 B）**：

1. **合规可证明**：WireGuard `AllowedIPs` 只装登记网段——cryptokey routing 本身就是隧道级白名单，
   隧道内不存在「默认路由」概念；OpenVPN 用 `route-nopull` + 显式 `route` 达到同效。宿主 `route print` 前后不变可实测。
2. **隔离可证明**：每连接一个 netns，重叠网段在各自路由表里互不干扰；错路由不可能静默发生（仲裁规则见 §7）。
3. **注入点现成**：§2.2 的 hc=nil、`SetUpstreamProxy` 回调、probe dialer 三处都是小改；agent 工具链零改动。
4. **回滚干净**：无 VPN 连接时所有路径与现状逐字节一致；sidecar `docker rm` 即净。

**弃选理由（存档）**：A/C 把路由冲突引入共享路由表，违背「默认路由不被污染」硬约束，且无法支撑多赛事并发；
D 无隔离，只能作为专有客户端的受控兜底，不能当主路线。

**专有客户端只能宿主级时怎么办（①的后半问）**：走 D——`kind='host'` 连接是「外部管理」对象：
用户手动启动客户端；登记 VPN 分配的网段/路由；后端只做可达性探针与状态读取，不控制启停；
要求 split-tunnel 配置，强制全局路由的客户端必须显式确认才允许登记，且激活期间禁止其他 VPN 连接同时活跃。
不逆向客户端协议、不自动安装。**Q4 已拍板：本轮只留钩子，P3 实现**（kind 枚举与接口预留 host 模式位置）。

## 4. 路由与合规（问题②）

### 4.1 双层白名单：连接级 CIDR + 任务级精确 host

**核心原则：VPN 改变的是「怎么到达」，不改变「是否允许」。**

| 层 | 登记处 | 粒度 | 确认方式 | 作用 |
|---|---|---|---|---|
| 连接级 | 新表 `vpn_connections.allowed_cidrs` | CIDR（赛事 VPN 网段） | 创建连接时人工确认 | 决定隧道可承载范围；sidecar 路由/AllowedIPs **只装这些网段** |
| 任务级 | `task_scope`（现有表，不加列） | **精确 host**（现行纪律不动） | `target_authorized=true` 人工确认（现有 409 闸门） | 决定本任务可触达的目标；探针与 traffic 闸门照旧判定 |

判定顺序（探针与 agent 流量一致）：

```
目标 host → probe.AllowedTarget(task_scope) / traffic scopeAddon   ← 许可闸门，不动
        → 命中 VPN 连接登记网段？ → 该连接 SOCKS5 → 隧道（AllowedIPs 再限一层）
        → 未命中 → 全局代理 / 直连（现状）
```

- VPN 连接**不会自动把网段写进 task_scope**；拉题派发仍走 `ensureChallengeScope` 的精确 host 登记 + 人工确认。
- 未登记 host 即使隧道可达，探针/traffic 闸门也先拒绝——VPN 不是旁路。
- 空 `task_scope` 仍 fail-closed 只放行回环（`setProbeScope` 现状）。
- pentest 模式任务不享受任何 VPN 放行（闸门按 mode 过滤的现状不动）。

**与任务书「sandbox 级 CIDR」建议的关系（Q2 已拍板：选双层白名单）**：网段登记的职责由**连接级** `allowed_cidrs` 承担（满足「VPN 网段要登记」的意图），
任务级保持精确 host，三处闸门代码一行不动。理由：VPN-only 靶机是远程资产，属 declared 语义；sandbox 现行语义是「本地 docker 网段内的靶机」，
把远程 VPN 网段塞进 sandbox 会混淆三级划界，且需改派发闸门与 AGENTS.md 反模式解释。
弃选存档：「扩展 sandbox 语义」（VPN CIDR 进 task_scope + 改派发闸门）与「任务级 CIDR 可选」（每题显式确认）均被否，理由即上述纪律与语义冲突。

### 4.2 默认路由防污染（三重保障）

1. **WireGuard**：`AllowedIPs = allowed_cidrs`（绝不写 0.0.0.0/0）；sidecar 内无默认路由变更，宿主路由表零接触。
2. **OpenVPN**：`route-nopull` + `pull-filter reject "redirect-gateway"` + 逐条 `route <net> <mask>`（只装登记网段）。
3. **宿主模式（D）**：登记时校验客户端路由意图；强制全局路由 → 警告 + 显式确认 + 独占激活。验收命令含宿主路由前后对比（§8）。

### 4.3 sidecar 拓扑

```
[app 容器 / 宿主后端] --SOCKS5--> [vpn-sidecar-<conn>] --wg/ovpn 隧道--> [赛事 VPN 网关] --> 靶机
        │                                netns 独立；AllowedIPs/route 只装登记网段
        └── 录制代理（traffic）按 host 选路上游；scopeAddon 闸门不变
```

- sidecar 镜像：`wireguard-tools` + `openvpn` + 轻量 SOCKS5 server（如 microsocks，实施时选型定稿）。
  `cap_add: NET_ADMIN`、`/dev/net/tun`；配置目录**只读**挂载；不发布宿主端口（Docker 栈内经容器网络 DNS 直达）。
- **dev 栈差异**：后端跑宿主，需要 sidecar SOCKS 可达宿主 → 每连接发布 `127.0.0.1:<port>:1080`；
  端口实施时向主控申请段并 netstat 确认（Hyper-V 排除段会随重启移动，必要时 `netsh` 永久保留——用户级操作，先确认）。
- 连接与平台账号 **1:1**（`account_id UNIQUE`）：同平台多账号各自独立隧道；任务→账号绑定已存在（`platform_challenges.account_id`），平台 API 选路无歧义。

## 5. 生命周期（问题③）

**粒度：按平台账号 + 引用计数 + idle 回收（Q3 已拍板）**。状态机：

```
stopped → starting → running ⇄ degraded → error
             ↑________手动 start/stop________|
```

- **启动**：手动 API，或首个绑定该账号的活跃任务派发时自动 start（refcount 0→1）。
- **引用计数**：refcount = 绑定该账号 challenge 的活跃任务数；任务结束递减，**不立即停**。
- **空闲回收**：refcount=0 且空闲超过阈值（建议 10min，可配）→ 自动 stop，避免频繁启停。
- **健康判定**：WireGuard 最近握手时间 < 3min + 经 SOCKS 对登记 host 的 TCP 探活；OpenVPN 看进程状态 + 同款 TCP 探活。
- **断线重连**：指数退避（上限 5min）；连续失败 → `error` + 写账号 `last_error_code`；重连事件进 `platform_runs`
  （复用现有账本：`account_id` + `operation='vpn_connect'/'vpn_stop'/'vpn_health'`，**不新增审计表**；该表无 URL 列的脱敏纪律沿用）。
- **状态可见性**：账号详情 API 返回连接状态/最近握手/错误码（不含配置正文）；前端账号卡片状态点；
  任务派发时若连接 error → 明确报错「VPN 连接不可用」，不静默直连（直连会撞 ScopeGuard 或超时，错误语义更差）。
- **停止语义**：stop 只拆隧道与 sidecar，不删连接登记；正在跑的任务流量立即失去 VPN 路径 → 任务侧报错可见，不静默换路。

## 6. 凭据治理（问题④）

| 项 | 规则 |
|---|---|
| 存放 | `secrets/vpn/<connection_id>/`（`wg0.conf` / `client.ovpn` + `auth.txt`）；`/secrets/` 已 gitignored（`.gitignore:21`） |
| DB | 只存 `config_ref`（`file:` 引用，复用 `platformToken` 模式）；`config_ref`/密钥字段一律 `json:"-"`（对齐 `db/platform.go:17-28`） |
| 挂载 | sidecar **只读**挂载该目录；app 容器不挂 VPN 配置（后端只读引用路径，不读正文进日志） |
| 日志 | 只记状态/握手时间/endpoint/错误码；`wg show` 输出含公钥/私钥字段——**禁止整段入日志**，需要时只取 handshake 时间戳 |
| API | 创建/更新连接收配置正文一次（写入 secrets 文件），响应不回显；列表/详情只返回 ref 的存在性与状态 |
| 文档/截图 | 正文不进任何文档、checkpoint、截图；靶场验收用**临时生成的测试密钥**（lab 目录，用后即删，不入 secrets/ 不入库） |
| 加密 | 可选：配置正文经 `credential.Box` 加密后落盘（复用 `platform/credential`），实施时定稿；最低要求是 gitignored + 只读挂载 + json:"-" |

## 7. 并发与网段重叠仲裁（问题⑤）

- **隧道层**：每连接独立 netns，重叠网段在各自路由表内互不干扰——重叠本身无害。
- **选路层（仲裁点）**：agent 流量按 `req.Host` 匹配连接，要求 **host→连接映射唯一**。
  规则：**激活时冲突检查**——新连接 `allowed_cidrs` 与任一已激活连接重叠 → 拒绝激活
  （`vpn_cidr_conflict`，提示停掉冲突连接或修正登记）。由此保证任意时刻活跃连接的网段两两不交，按 host 选路无歧义。
- **平台 API 层**：任务→账号绑定决定 SOCKS 端点，与网段无关，重叠也不影响（但激活冲突检查仍统一执行，避免 agent 流量歧义）。
- **宿主模式（D）**：无 netns 隔离，与任何活跃连接网段重叠即拒绝；且宿主路由表是共享的，D 激活期间禁止其他连接激活（独占）。
- **域名目标**：VPN 内 DNS 解析可能返回重叠网段 IP——登记以 CIDR 为准；域名 host 先经 VPN DNS 解析再匹配（实施时盘点解析路径，P2）。

## 8. 分阶段任务与验收命令

> 全部验收在**本机 docker 靶场**：自建 WireGuard server 容器 + 靶机 HTTP 容器（测试网段如 `10.99.0.0/24`，
> 密钥临时生成、用后即删）。**不接真实赛事平台、不消耗真实凭据/额度、不对第三方资产主动测试。**
> 实施阶段先向主控申请端口段（建议 9817/9818/5196）与独立测试库（库名含 `test`，否则整体 skip 的假绿陷阱见 architecture.md）。

### P1 WireGuard 最小闭环（手动启停 + 平台 API 走 VPN）

1. `vpn_connections` schema（additive，`IF NOT EXISTS`；`account_id UNIQUE`、`kind`、`config_ref`、`allowed_cidrs`、`status`、时间戳）。
2. sidecar 镜像 + 两套栈接线（compose 服务 / `start.sh` docker run / dev 宿主端口发布）。
3. 连接 CRUD + start/stop API（owner-only，复用 `platform_api.go` 归属过滤纪律；凭据按 §6）。
4. `specClientForAdapter` / `platformClient` 注入 per-account SOCKS client（复刻 60s 超时 + 反 SSRF redirect 策略）。
5. 靶场验收：经 VPN 完成 list_challenges / challenge_detail / submit_flag 全链路（靶场平台可用本地 CTFd 容器）。

**验收命令（P1）**：

```bash
# 靶场（lab 目录实施时建，密钥临时生成）
docker compose -f lab/vpn/compose.yml up -d        # wg-server + 靶机 + 本地 CTFd
# 出口证明：靶机侧访问日志来源 IP ∈ wg 网段；宿主路由前后对比
route print > before.txt   # 启动 sidecar 后 diff，默认路由必须不变
# 合规负例：未登记 host 经 VPN 探针 → 拒绝；task_scope 空 → 只放行回环
go test ./platform/... ./probe/ ./server/          # ARTEX_PG_DSN 指向独立测试库
node scripts/check-docs.mjs
```

### P2 探针 + agent 流量 + 生命周期自动化 + OpenVPN

1. probe 引擎 dialer 注入（`port_open`；盘点 predicate 网络命令的代理环境）。
2. `traffic.SetUpstreamProxy` 回调按 host 选路（命中登记网段→连接 SOCKS；否则全局/直连）；scopeAddon 不动。
3. refcount / idle 回收 / 健康检查 / 退避重连 / `platform_runs` 事件。
4. OpenVPN 支持（`route-nopull` + 显式 route）；重叠仲裁激活检查 + 负例测试。

**验收命令（P2）**：

```bash
go test ./probe/ ./traffic/ ./server/              # 独立测试库；含重叠拒绝、未登记拒绝负例
# agent 流量证据：录制代理留痕中 VPN 目标请求的上游 = 连接 SOCKS；非 VPN 目标上游不变
# 断线演练：靶场 wg server 重启 → 状态 degraded → 自动重连 running；事件进 platform_runs
```

### P3 宿主兜底 + 状态 UI

1. `kind='host'` 登记流程（网段/路由登记、split-tunnel 校验、独占激活、显式确认）。
2. 前端连接状态卡片与启停按钮；专有客户端操作手册（只写登记与验证步骤，不逆向）。

**验收（P3）**：宿主模式登记→可达性探针→独占冲突负例；UI 状态与 API 一致；手册按「目的/操作/预期/判据/兜底」五段式。

## 9. 风险与回滚

| 风险 | 等级 | 缓解 |
|---|---|---|
| 默认路由污染（宿主/app 容器/LLM 流量被带进隧道） | 高 | §4.2 三重保障；验收含路由前后对比；LLM 出站与靶机流量分离（现状即分离） |
| VPN 成为 ScopeGuard 旁路 | 高 | 双层白名单，许可判定在 dial 之前；三处闸门代码不动；负例测试覆盖 |
| 凭据泄漏（日志/API/文档/镜像层） | 高 | §6 全套；sidecar 只读挂载；`wg show` 禁整段入日志；靶场密钥用后即删 |
| Docker Desktop/WSL2 `/dev/net/tun` 不可用 | 中 | P1 第一步先验证 tun 设备；不可用则记录已知限制并评估宿主 wg（隔离性下降，需重新拍板） |
| Hyper-V 排除段圈住 dev 栈 sidecar 宿主端口 | 中 | 用前 netstat 检查；必要时 `netsh` 永久保留（用户级操作，先确认） |
| 网段重叠静默错路由 | 中 | 激活期冲突检查拒绝重叠；D 独占；负例测试 |
| 与去上游轮（主控 `wip/deupstream-p0`）合并冲突 | 低 | 本设计以新增文件为主；compose/Dockerfile 改动面小；合并由主控统一做 |
| sidecar 引入新依赖（SOCKS server/wg 工具） | 低 | 实施时选型定稿（优先 Alpine 官方包）；镜像独立，不进 app 镜像 |

**回滚**：功能默认关——无 `vpn_connections` 行时，hc=nil、probe 直连、traffic 全局上游三条路径与现状逐字节一致；
schema 全部 additive（`IF NOT EXISTS`），回滚无需降级迁移；sidecar 容器 `docker rm` 即净；
secrets/vpn 目录手动删除（不可逆操作，先确认）。

## 10. 拍板记录（2026-11-18，AskUserQuestion）

| # | 问题 | 选项与推荐 | 拍板结果 |
|---|---|---|---|
| Q1 | 连接层级主路线 | **B 容器 sidecar（推荐）** / A 宿主级优先 / B+D 并行推进 | **选 B**：每平台账号独立 netns sidecar；专有客户端走 P3 宿主兜底 |
| Q2 | VPN 网段登记语义 | **双层：连接级 CIDR + 任务级精确 host（推荐，闸门不动）** / 扩展 sandbox：VPN CIDR 进 task_scope（需改派发闸门+表语义）/ 任务级 CIDR 可选（每题显式确认） | **选双层白名单**：`vpn_connections.allowed_cidrs` 承担网段登记；task_scope 精确 host 纪律与三处闸门不动 |
| Q3 | 生命周期粒度 | **按平台账号 + refcount + idle 回收（推荐）** / 按任务启停 / 纯手动 | **选按平台账号**：refcount + 10min idle 回收 + 健康检查 + 退避重连；手动启停始终可用 |
| Q4 | 专有客户端兜底范围 | **本轮留 kind='host' 钩子，P3 实现（推荐）** / P1 就实现宿主连接器 / 明确不做（dropped） | **选留钩子 P3 实现**：外部管理登记流程，不逆向协议、不自动安装 |

四问均选推荐项，§3/§4/§5 结论即拍板后定稿。实施阶段另开任务卡与实现计划（本文件是设计 owner，实现计划链接回本文件）；
实施前先向主控申请端口段（建议 9817/9818/5196，用前 netstat 确认）与独立测试库。