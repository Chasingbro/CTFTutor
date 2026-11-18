---
status: active
acceptance_source: null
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