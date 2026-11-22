---
status: done
acceptance_source: null
---

# 任务卡：CTF 平台适配层框架（PlatformAdapterFramework）

- 日期：2026-11-16
- 状态：done（实现完成，等待用户验收；计划见 docs/plans/2026-11-16-platform-adapter-framework-impl.md）
- 设计稿：[docs/plans/2026-11-16-platform-adapter-framework.md](../../docs/plans/2026-11-16-platform-adapter-framework.md)
- 上游依据：CTF-Tutor-计划书；是 [CTF2 双向接入](../../docs/plans/2026-11-14-ctf2-agent-integration.md)（D2）的泛化，复用 [AgentPlatformHub](../../docs/plans/2026-11-15-agent-platform-hub.md) 的模板引擎与 suggest 机制

## 一句话说清

把 D2 的「一个平台手写 Go 客户端」泛化成「N 个平台的数据驱动 spec」：用户选内置预设、或粘贴平台文档正文让 AI 生成适配器草稿，人工确认后连同凭据一起存进平台页的抽屉里，之后拉题与交 flag 走同一条账本与状态机。

## 可行性结论（先答）

**可行，复用率高。** 凭据加密（`platform/credential`）、熔断+流水（`platform/gateway`）、提交状态机与幂等（`db/platform_submission.go`）、checkpoint 裁决（`probe/platform_submission.go`）、模板渲染与极简 JSONPath（`agenthub/http_template.go`）、LLM 草稿纪律（`server/agenthub_suggest.go`）全部现成。ctf2 硬编码耦合点只有 16 处，集中在 5 个 server 文件。净新增预估 2500–3500 行，P0 是重构（行数大致守恒）。

调研结论：国内平台接口生态分三层（官方开放层 = NSSCTF Arena + Balderich；开源底座层 = GZCTF + CTFd/BUUCTF；逆向内部 API 层 = adworld + CTFHub），无行业标准、学术界 agent 框架根本不接平台，属公开工作里的空白点。五个接口案例与来源见设计稿 §2、§14。

## 已拍板项（2026-11-16 用户确认）

| # | 问题 | 结论 |
|---|---|---|
| Q1 | 适配器产物形态 | **全数据驱动 spec**（JSONB，运行时解释；接新平台不重编译、不发版） |
| Q2 | v1 能力面 | **拉题 + 交 flag**（列表/详情/附件/提交）；靶机生命周期与榜单显式标 `unsupported` |
| Q3 | 文档入口 | **粘贴文档正文 + 一句话**，且**内置预设库优先**；后端不 fetch URL（规避 SSRF 与语雀/飞书抓不到正文） |
| Q4 | 凭据边界 | **手输/粘贴 + AES-256-GCM 加密存库**，只展示尾 4 位；不做浏览器自动抓取 |
| Q5 | 是否先做中立化重构 | **做**（P0）：抽 `PlatformClient` 接口 + 中立 DTO，否则每个新平台都要复制 599 行 API 层 |
| Q6 | 防幻觉闸门严格度 | **「无证据即 unsupported」**：suggest 输出的每个 capability 必须带用户文档原文摘录，缺证据强制降级 |
| Q7 | 逆向端点是否内置预设 | **CTFd/BUUCTF 内置**（底座开源）；**adworld / CTFHub 不内置**（有验证码与参数加密，超出授权边界） |

## 阶段概览（详细验收门见设计稿 §10）

| 阶段 | 内容 | 验收门 |
|---|---|---|
| P0 | 中立化重构：接口 + 中立 DTO + `platform/tpl` 共享包 + `ctf2adapt` 包装 + align 解耦 + schema CHECK 放宽 | 现有 D2 全套测试真绿（警惕 `ARTEX_PG_DSN` 密码错导致**静默 SKIP** 的假绿）；`go vet` 通过 |
| P1 | spec 引擎（四型认证器 + envelope + extract + 分页 + 限频）+ 五个预设 + DryRun + 适配器 CRUD API + 账号动态凭据字段 | 认证器与白名单单测；本机 docker CTFd 跑通「探活→拉题→建题→交 flag」正负例 |
| P2 | suggest（文档粘贴 + 一句话）+ 证据字段降级 + 适配器工作台 UI + probe 对照视图 | 喂 GZCTF `/openapi/v1.json` 正文生成 spec 并 probe 通过；负例：无端点宣传文案必须全部 unsupported；泄漏扫描 |
| P3 | NSSCTF Arena 真实接入实测（需用户 agent token）+ 审计限额 + 文档落点更新 + 视觉验收 | 真实平台拉题与提交闭环；headless Edge 截图；`lint_docs.mjs` 无新增错误 |

## 硬边界（摘要，全文见设计稿 §9）

1. 凭据只在适配器执行路径解密；`json:"-"`；不进 worker 工具上下文；suggest 输入不落库、LLM 输出里的 key 一律丢弃。
2. 出站全过 `platform/gateway`；runs 流水只记 `request_sha`，不记 URL 明文（防签名参数入库）。
3. 模板变量白名单封闭；`secret` 不在表内，签名只在认证器内部求值。
4. flag 正确性唯一由本地 `probe.platform_submission` + `flag_match` 判定，平台 `accepted` 只驱动状态机。
5. 不做登录自动化、不绕验证码、不批量注册；`provenance: reverse-engineered` 适配器 UI 黄色警示。
6. 开关 `platform.adapters_enabled` 默认关，关闭时整组路由 404。

## 落地前需实测的未验证项

- NSSCTF key/agent token 的自助生成入口（文档页需登录，未实测）
- GZCTF `POST /api/tokens` 的 `[RequireAdmin]` 对选手态自动化的实际影响（建议本机 docker 起一个实例验证）
- BUUCTF 登录验证码形态；ctfshow.com（本机网络不可达）

## 当前未决项对账

技术交付不代表用户 accepted；验收来源尚无，本轮不补造。当前导航/建题入口以统一工作区后续设计与实现为准，本卡原入口说明仅是交付快照。
- 真实外部 API 账号闭环仍需有效凭据；不得读凭据配置或替用户授权。
- 平台适配层：NSSCTF 领题/提交（影响统计）待独立授权，GZCTF 无实例未测。

## 用户反馈与后续（2026-11-22）

问卷已回填：`feedback/2026-11-16-platform-adapter-framework.md`（R1–R3 已答，复盘门禁关闭）。

- **Q4 已修**：`web/biome.json` 的 `$schema` 从 2.6.7 对齐到 2.5.1，与锁文件、本地 CLI 一致。
- **Q5 接受**：`platform/spec/client.go:363` 已按 `total = len(items)` 实现，无需改动。
- **Q3 验收开放**：用户按清单自测点击级流程；在用户回执前不把本任务标为 accepted（`acceptance_source` 保持 null）。
- **Q2 已授权、未执行**：可跑一次 NSSCTF「领题 → 详情 → 提交假 flag 验证 `correct:false` → abandon」；会真实创建 attempt 并计入平台统计，执行前需用户在场且有可领 active 题。
- **R1 后续项**：增加适配器动作的调试级控制台日志（默认关闭、开启时脱敏，凭据正文不入日志）；未实现，另立任务。
- **R3 下一阶段方向**：继续 CTF 平台智能体适配与官方测试集验证环境接入；先出方案再实施。
