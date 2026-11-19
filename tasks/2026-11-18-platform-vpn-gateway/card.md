---
status: accepted
acceptance_source: feedback/2026-11-19-vpn-gateway.md
plan: docs/plans/2026-11-18-platform-vpn-gateway.md
---

# 任务卡：CTF 平台网关 VPN 连接层（PlatformVPNGateway，设计轮）

- 日期：2026-11-18
- 分支 / 工作树：`feat/platform-vpn-gateway` / `D:/_Project/CTFTutor-vpn`（基于 master `20a764f`）
- 依据：用户任务书（VPN-only 平台接入设计）；上游设计 [平台适配层框架](../../docs/plans/2026-11-16-platform-adapter-framework.md)（已落地）

## 一句话

给平台网关补 VPN 连接层的设计稿：让拉题/交 flag/探针/agent 流量覆盖 VPN-only 赛事平台，且 VPN 只是路径不是许可——ScopeGuard 三处闸门不动、默认路由不污染、凭据正文零泄漏、多赛事网段重叠有仲裁。

## 任务（本轮只设计，不动代码）

1. 只读调研接入点，附 `文件:行号` 证据（已完成，见设计稿 §2）。
2. 产出 [设计稿](../../docs/plans/2026-11-18-platform-vpn-gateway.md)：目标/非目标、现状事实、候选 A/B/C/D 与推荐 B（容器 sidecar）、六问回答、P1–P3 分阶段任务与验收命令、风险与回滚。
3. 用 AskUserQuestion 向用户拍板 4 问（连接层级 / 网段登记语义 / 生命周期粒度 / 专有客户端兜底），回填设计稿 §10。
4. `docs/index.md` 登记；`node scripts/check-docs.mjs` 0 errors；提交本分支。

## 边界

- **不动任何代码、不起 dev 栈、不装依赖**；主仓库 `D:/_Project/CTFTutor` 不碰（主控去上游轮进行中）。
- 不 push、不合并 master（合并由主控统一做）；不改 `.context/PROJECT_STATE.md`（主控统一收尾）。
- 不消耗真实平台凭据/额度；不对第三方资产主动测试；不读取/展示凭据正文；验收设计全部指向本机 docker 靶场。
- 实施阶段另开任务卡，先向主控申请端口段（建议 9817/9818/5196，用前 netstat 确认）与独立测试库。

## 验证

- 本轮纯文档：`node scripts/check-docs.mjs` 无新增 error（在工作树内跑）。
- 未跑 Go/前端测试（无代码改动）；设计稿中的验收命令属实施阶段，本轮不执行。
- 拍板 4 问以用户回答为准，回填后复跑 check-docs。

## 本轮记录（AGENTS 协作试行，收尾填写）

| 启动读取文档数/字节 | 实际改动文档数 | 纠正过期指令次数 | 用户必须行动次数 |
|---|---|---|---|
| 9 份 / 252,359 字节（impl 计划 3678 行只读前 2000 行）；另只读调研代码约 20 文件 | 3（设计稿新建、本卡新建、docs/index.md 登记） | 0（任务书 sandbox-CIDR 建议与现行精确 host 纪律的张力按拍板问题处理，非过期指令） | 1（AskUserQuestion 四问一次作答） |

## 拍板结果（2026-11-18）

四问全选推荐项：**Q1=B 容器 sidecar**；**Q2=双层白名单**（连接级 `allowed_cidrs` + 任务级精确 host，三处闸门不动）；
**Q3=按平台账号 + refcount + idle 回收**；**Q4=专有客户端留 kind='host' 钩子、P3 实现**。
详见 [设计稿 §10](../../docs/plans/2026-11-18-platform-vpn-gateway.md)。

## 收尾

- 提交到本分支，汇报证据摘要与未决项；`accepted` 只能由用户给出。
- 合并由主控会话执行；热状态由主控统一刷新。
- 本轮验证：`node scripts/check-docs.mjs` PASS errors=0（工作树内实跑）；纯文档轮，未跑 Go/前端测试（无代码改动）。
- 实施阶段未决项：端口段与独立测试库向主控申请；sidecar SOCKS 选型与 `/dev/net/tun` 可用性 P1 首步验证；配置正文是否经 credential.Box 加密落盘实施时定稿。

## 实施进度（2026-11-18/19，实施轮在本卡续记）

- **P1 完成**：schema + db CRUD + supervisor（wg sidecar）+ owner-only API + 出站注入 +
  `scripts/vpn-lab.sh` 五条证据 ALL PASS（出口源 IP、AllowedIPs 强制、围栏负例、握手、宿主路由零接触）。
- **P2 完成**：probe dialer / traffic 按 host 选路 / predicate 代理 env（无 VPN 逐字节回退）；
  生命周期循环（refcount 派生、自动启停、握手健康、指数退避、idle 回收，事件进 `platform_runs`）；
  OpenVPN（route-nopull + 剥离 + 显式路由）。证据：`TestVPNLifecycleLab` / `TestVPNOpenVPNLab`
  真 docker 靶场 PASS；全量回归 probe/traffic/server ok，db 在全新独立库 `artex_test_vpn5` ok
  （vpn4 上的 4 个失败为共享库残留态，非代码回归）。修复两个真 bug：重连传过期 running、busybox sed I 标志。
- **P3 完成**：host 兜底（登记/split-tunnel 显式确认/独占激活/可达性探针/不自动启停重连）
  后端 + 测试 PASS；前端 `vpn-section.tsx` 状态卡片已挂载；手册见 deploy.md「宿主兜底」五段式。
  证据（2026-11-19）：`go test ./server/ -run TestVPN` ok 28.4s（vpn5）；全量回归
  probe/score/coach/report/traffic/db/server 在全新库 vpn6 全 ok（db 99.7s / server 241s）；
  biome/tsc/`NEXT_EXPORT=1 next build` 全绿；headless Edge CDP UI 实测 10/10 ALL PASS
  （登记行渲染、host 表单显隐、启动/停止与 API 状态一致、运行中启动按钮禁用、
  死探针→异常+host_probe_failed 上屏）+ 表格截图视觉验收。UI 实测揪出并修复真 bug：
  操作失败不刷新列表致状态列停留旧值（action 的 load 移入 finally）。
  另更新 P1 遗留断言：vpnStartCheck 显式拒绝 host（走 startHostLocked）。
- 测试库：`artex_test_vpn5`/`vpn6`（ctftutor-postgres:5433，口令经 docker printenv 注入，不回显）；
  UI 实测用一次性库 `artex_vpn_ui` + dev 栈 9817/9818/5196，收尾已清理。
- 收工体验交接（2026-11-19）：问卷 [feedback/2026-11-19-vpn-gateway.md](../../feedback/2026-11-19-vpn-gateway.md)
  （同名 HTML 填写页，三路径冒烟 15/15 PASS）；试用步骤见问卷与 deploy.md「宿主兜底」「收工体验步骤」。
  待用户：收工体验实测 → 填问卷（含 R1–R3 门禁）→ 之后才提交改动；`accepted` 只能由用户给出。
- **用户验收通过（2026-11-19）**：Q1=已使用、Q2=达到预期；R1–R3 全答，复盘门禁关闭。
  R1 卡点（起 dev 栈）已整改：deploy.md 收工体验步骤补可照抄命令。

## 后续（问卷回传登记，非本轮范围）

- **第一优先（Q3）已整改（2026-11-19）**：整页解释说明改悬浮提示（Hint 组件，5–10 字+例子）；
  CDP 悬浮 15/15 + 截图视觉验收 + 静态导出通过；用户点击验收通过（2026-11-19），随整改提交落地。
- **学习任务（R2，主控收尾时并入热状态）**：refcount 派生与 idle 回收、sidecar netns/SOCKS5 隔离、
  split-tunnel 显式确认、host 探针语义（TCP 可达 ≠ 全平台可用）。
- **需求登记（R3/Q6，不是执行授权）**：真实靶场 VPN 连接实验——靶场 MCP 与 agent 之间的网关层
  切换对接（已有 ctf2 token 与平台 MCP，缺网关连接进真实线上比赛环境）；真实平台 VPN 实测、
  任务级精确 host 的 UI 入口、VPN 状态进任务执行视图。涉及真实凭据/第三方资产，执行前逐次确认。