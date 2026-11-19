# 决策反馈问卷：平台 VPN 网关收工体验（2026-11-19）

- 状态：已处理（2026-11-19 用户回传，Q1=已使用/Q2=达到预期，R1–R3 全答，复盘门禁关闭）   <!-- 待填写 → 已反馈 → 已处理 → 已关闭 -->
- 关联计划：[docs/plans/2026-11-18-platform-vpn-gateway.md](../docs/plans/2026-11-18-platform-vpn-gateway.md)
- 任务卡：[tasks/2026-11-18-platform-vpn-gateway/card.md](../tasks/2026-11-18-platform-vpn-gateway/card.md)
- 同名填写页：`2026-11-19-vpn-gateway.html`

## 背景

上一份问卷（Task13 最终验收）你的 R3 是「将 CTF 平台扩展网关连接的能力，做平台的 VPN 连接层」——
本轮就是它的落地：P1–P3 全部实施完成，四项拍板决策（Q1=B 容器 sidecar / Q2=双层白名单 /
Q3=按平台账号生命周期 / Q4=host 兜底）均按推荐项实现。

agent 已验证（自动化证据，不等于你的验收）：

- 本机 docker 靶场五条证据 ALL PASS（出口源 IP ∈ 登记网段、AllowedIPs 强制覆盖、围栏负例、握手、宿主路由零接触）。
- `TestVPNLifecycleLab` / `TestVPNOpenVPNLab` 真容器靶场 PASS（自动重连、refcount 启停、idle 回收、route-nopull 剥离）。
- 全量回归 probe/score/coach/report/traffic/db/server 在全新独立库全 ok；biome/tsc/静态导出全绿；check-docs 0 errors。
- headless Edge CDP UI 实测 10/10 ALL PASS + 表格截图视觉验收；期间揪出并修复一个真 bug（操作失败不刷新列表）。

只有你能拍板：收工体验的实际点击感受、host 兜底流程是否顺手、UI 信息密度与手册可读性。

## 决策卡

| 决策 | 做了什么 | 入口 |
|---|---|---|
| Q1=B 容器 sidecar | WireGuard/OpenVPN 每平台账号一个 netns sidecar + SOCKS5 出口，配置只写 `secrets/vpn/<id>/`（0600，不回显） | API `/api/platform/vpn/connections`；UI「CTF 平台 → VPN 连接」卡片 |
| Q2=双层白名单 | 连接级 `allowed_cidrs` + 任务级精确 host；ScopeGuard 三处闸门不动，VPN 只是路径 | `probe.AllowedTarget` / traffic scopeAddon（代码强制） |
| Q3=账号级生命周期 | refcount 派生、自动启停、握手健康、指数退避、idle 10min 回收，事件进 `platform_runs` | `server/vpn_lifecycle.go`；`GET .../health` |
| Q4=host 兜底（P3） | 专有客户端只登记网段 + 可达性探针 + split-tunnel 确认；独占激活、不自动启停重连 | UI 类型选「宿主客户端」；手册 [deploy.md「宿主兜底」](../docs/deploy.md) |

## 最短试用步骤（收工体验）

前置：`ctftutor-postgres` 容器若在机器休眠后停了，先 `docker start ctftutor-postgres`。
本轮临时库已全部删除，请用你自己的开发库。

**路径 A：host 兜底（最轻，无需 sidecar 镜像）**

1. 起 dev 栈：`CTF_DEV_HTTP_PORT=9817 CTF_DEV_PROXY_PORT=9818 CTF_DEV_WEB_PORT=5196 ARTEX_PG_DSN='<你的开发库 DSN>' ./dev.sh`
2. 浏览器开 `http://127.0.0.1:5196/ctf/platform` → 「VPN 连接」卡片。
3. 有真实专有客户端：先手动启动它，类型选「宿主客户端」，填它分配的网段 + 网段内探针 `IP:port`，登记 → 启动 → 应显示「运行中」。
   没有客户端也可用回环演示：另开终端跑一个监听（如 `node -e "require('net').createServer(s=>s.end()).listen(18888,'127.0.0.1')"`），网段填 `127.0.0.0/8`、探针填 `127.0.0.1:18888`。
4. 点「停止」→「已停止」；关掉监听再点「启动」→ 应显示「异常」+ `host_probe_failed`。
5. 细节与判据见 [deploy.md「宿主兜底」五段式](../docs/deploy.md)。

**路径 B：sidecar 全量（本机靶场，临时密钥用后即删）**

- `bash scripts/vpn-lab.sh`（自动起靶场、跑五条证据、清理）；或按 [deploy.md「收工体验步骤」](../docs/deploy.md) 1–5 手动走 API + 平台拉题。

## 待确认（默认三题快评）

**Q1 你实际体验了吗？**
- A. 已使用（按上面步骤实际点过）
- B. 只看过（代码/截图/文档，未动手）
- C. 尚未体验

**用户选择：A 已使用**（2026-11-19 回传）。

**Q2 结果和你预期一致吗？**（仅 Q1=A/B 时显示；B 的答案只算初印象，不据此验收）
- A. 达到预期
- B. 部分达到
- C. 未达到

**用户选择：A 达到预期**（验收通过，任务卡可置 accepted）。

**Q2N 卡在哪一步、影响多大？**（仅 Q2=B/C 时展开）
- 卡点：自由填写（哪一步、什么现象）
- 影响：无法使用 / 需要绕路 / 轻微不便

**Q3 如果只能先改一件事，你选什么？**
- A. 保持现状
- B. VPN 卡片 UI（表单字段/状态展示/信息密度）
- C. host 探针与错误提示（失败原因更好懂）
- D. 生命周期节奏（探活频率/idle 回收时长）
- E. 手册与收工体验步骤
- F. 其他（自由填写）

**用户选择：B VPN 卡片 UI**。细节随后指明：解释说明改为鼠标悬浮提示（5–10 字短语 + 例子），
适用于整页 UI。**已整改**（2026-11-19）：新增共享 `Hint` 组件（Radix Tooltip），五处文件
（vpn-section / page / adapter-workbench / credential-fields / hint.tsx）的行内长解释全部收进悬浮；
CDP 真实鼠标悬浮 15/15 PASS + 截图视觉验收；**用户点击验收通过（2026-11-19）**，随整改提交落地。

## 复盘门禁 R1–R3（必答，含出口选项）

### agent 自复盘（R1 底稿，供校对）

| 项 | 评 | 说明 |
|---|---|---|
| 靶场证据先行、不碰真实平台 | ✓ | 全部验收走本机 docker/回环，临时密钥用后即删 |
| UI 实测揪出真 bug | ✓ | 失败不刷新列表 → load 移入 finally，复测 10/10 |
| npm shim 假绿 | ⚠ | 管道吞退出码曾致「假通过」；已改用 PIPESTATUS，教训入 memory |
| postgres 休眠掉线 | ⚠ | restart=no，机器休眠后容器停；恢复步骤已写进本问卷前置 |
| worktree CRLF 格式错 | ⚠ | autocrlf 致 biome 报错；LF 归一后修复 |
| 端口排除段踩坑 | → | 19999 落在 Hyper-V 排除段；选端口前先查 netsh 排除表 |
| 共享库假失败 | → | 测试必须全新独立库；vpn4 残留态曾造成 4 个假失败 |

**R1 这次哪里卡了？**（多选）
- a. 起 dev 栈验收（端口段/数据库配置要自己拼）
- b. host 客户端启停与网段确认要手动做
- c. 配置/密钥放 secrets 目录的操作
- d. postgres 容器休眠后停了，不知道怎么恢复
- e. 没卡
- f. 其他（自由填写）

**R2 哪个概念还没懂？**（多选）
- a. 双层白名单（连接级网段 vs 任务级精确 host）
- b. refcount 派生与 idle 回收
- c. sidecar netns / SOCKS5 出口是怎么隔离的
- d. split-tunnel 与全局路由确认为什么要显式勾
- e. host 探针的语义（TCP 可达 ≠ 全平台可用）
- f. 都懂了
- g. 其他（自由填写）

**R3 下次想多接哪一步？**（多选）
- a. 自己起 dev 栈走完收工体验
- b. 自己登记 host 连接并启停客户端
- c. 自己跑 `scripts/vpn-lab.sh` 靶场
- d. 自己看 `platform_runs` 事件流核对生命周期
- e. 都先不用
- f. 其他（自由填写）

## 深入反馈（可选，折叠区）

**Q4 这轮 agent 工作打几分？** 1–5 + 一句话。

**Q5 画像校准**：我的判断是「你希望最终验收的点击体验亲自做，agent 负责把证据和步骤备齐陪跑」——符合你的自我认知吗？是/否（否请纠正）。

**Q6 后续期望**（多选）：真实赛事平台的 VPN 接入实测 / 任务级精确 host 的 UI 入口 / VPN 状态进任务执行视图 / 其他。

## 对应规划文档待办

- 任务卡「收尾」：用户收工体验实测 → 本问卷 Q1/Q2；复盘门禁 → R1–R3；`accepted` 与提交 → 用户反馈后执行。
- 设计稿 §10 四决策已拍板落地，无未决项；P4（任务级 host UI 等）不在本轮范围。

## 填写方式

打开同名 HTML 勾选填写，点「复制反馈结果」粘贴回对话；或直接编辑本文件、口头告诉 agent 代填。
问卷不收任何密码/token/凭据。

## 回答记录（2026-11-19 用户回传）

- Q1=已使用；Q2=达到预期；Q3=VPN卡片UI；Q4=未填；Q5=是；Q6=真实平台VPN实测、任务级host的UI、VPN状态进执行视图。
- R1=起dev栈验收；R2=refcount与idle回收、sidecar隔离、split-tunnel确认、host探针语义；
  R3=真实靶场的 VPN 连接实验——靶场 MCP 与 agent 中间的网关层能否切换对接：已有 ctf2 token、
  可接对方平台 MCP 服务器，但没有网关连接，进不了真实线上比赛环境。
- 复盘门禁：R1–R3 全答，**关闭**。

### 处置清单

| 反馈 | 处置 | 去向 |
|---|---|---|
| Q1/Q2 验收通过 | 立即 | 任务卡 `accepted`（acceptance_source=本问卷回传） |
| Q3 VPN 卡片 UI 优先 | 已整改 | 细节=悬浮解释（5–10 字+例子，整页适用）；Hint 组件落地，CDP 15/15 + 截图验收；用户验收通过（2026-11-19），已提交 |
| R1 起 dev 栈卡点 | 立即整改 | deploy.md「收工体验步骤」补可照抄命令（端口段 + DSN + postgres 恢复）；该步骤记 `[S]` 候选 |
| R2 四个概念 | 学习任务 | 记入任务卡「后续」，由主控收尾时并入热状态；下次手册写成可执行步骤 |
| R3 网关层切换对接真实赛事 | 仅记录 | 需求登记（P4+ 方向），不是执行授权；涉及真实平台凭据与第三方资产，执行前须逐次确认 |
| Q5 画像确认 | 立即 | 强化 project memory「用户亲自做最终点击验收、agent 备证据陪跑」 |
| Q6 三项期望 | 仅记录 | 任务卡「后续」需求清单 |