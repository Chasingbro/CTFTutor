---
status: done
acceptance_source: null
---

# 任务卡：线上 Agent 平台接入枢纽（AgentPlatformHub）

- 日期：2026-11-15
- 状态：**已完成（P0–P4）**（2026-11-15 实现，设计稿 §9 全阶段落地；真实外部平台在线闭环与回合 SSE 留待后续）
- 设计稿：[docs/plans/2026-11-15-agent-platform-hub.md](../../docs/plans/2026-11-15-agent-platform-hub.md)
- 上游依据：CTF-Tutor-计划书（术语与安全哲学沿用）；与 [CTF2 双向接入](../../docs/plans/2026-11-14-ctf2-agent-integration.md) 成对偶能力

## 一句话说清

把「外部线上 agent 平台」（OpenAI 兼容 API、Anthropic、任意 HTTP agent 服务）做成**抽屉里的卡片**：
每张卡片配好凭据后可以 ①开自由会话 ②从题库指派解题（flag 由本地探针裁决）③LLM 一句话辅助生成接入配置草稿。凭据统一走 credential Box 加密存储。

## 可行性结论（先答）

**可行，且复用率极高。** 加密（`platform/credential`）、熔断+调用流水（`platform/gateway`）、账号 CRUD+探活+脱敏（`server/platform_api.go`）、抽屉/卡片/分步选择器（`ui/sheet` + `import-platform-dialog`）全部有现成模式；新工作集中在 adapter 抽象、dispatcher 状态机、4 张新表与抽屉 UI。预估 P0–P4 共 5–8 个工作日。风险与对策见设计稿 §10。

## 历史设计快照：原开工问题 Q1–Q6

以下保留 2026-11-15 设计时的问题与倾向，不是当前开工门禁。已实施部分不重复请求开工授权；实现事实不等于用户拍板，未发现用户确认来源，仍保持 `status: done`、`acceptance_source: null`。实现与未决取舍见[当前未决项对账](#当前未决项对账)。

| # | 原问题（历史） | 当时选项与倾向（非用户确认） |
|---|---|---|
| Q1 | 卡片载体：全局右侧抽屉（任意页面唤出）还是平台页内改卡片网格？ | **倾向全局抽屉**（派题不跳页），平台页保留管理视图 |
| Q2 | 可见性：trainee/coach 能否看到卡片与派题？ | **倾向 owner-only 起步**（与 platform accounts 一致），coach 派题留 P4 |
| Q3 | base_url 是否允许内网/回环（本地 Ollama、自建网关）？ | **倾向允许但需显式勾选「本地端点」**（llm_profiles 现状允许，保持一致） |
| Q4 | 派题会话模型：一次派题=独立会话，还是可在既有会话追加？ | **倾向独立会话**（状态机简单，轨迹干净），追加留 P4 |
| Q5 | 首批 adapter 范围：openai-chat + anthropic 够不够？ | **倾向第一版就带 http-template**（规则适配兜底，否则「规则适配」承诺落空） |
| Q6 | LLM suggest 用哪个 LLM profile？ | **倾向**：`agents` 表 role='assistant' 绑定的 profile → 全局 default，失败回 503 不降级硬编码 |

## 阶段概览（详细 Task 与验收见设计稿 §9）

| 阶段 | 内容 | 验收门 |
|---|---|---|
| P0 | 4 张新表 + adapter 接口 + openai-chat/anthropic 适配器 + 连接 CRUD/探活 | go test（mock server）全绿；凭据往返加密/脱敏用例 |
| P1 | 会话 API + 全局抽屉 UI（卡片网格/会话面板） | 浏览器实测：建卡→开会话→多轮往返；headless Edge 截图 |
| P2 | 派题 Dispatcher + flag 本地探针裁决 + 指定题入口（抽屉内选题 + 题目详情按钮） | e2e（mock agent server）：派题→轨迹回收→flag 验证→task done |
| P3 | LLM 一句话构建接入（suggest API + 草稿回填表单）+ http-template 适配器 | suggest 输出仅草稿不落库；模板适配器单测 |
| P4 | 轨迹时间线进任务详情、审计、开关默认值、coach 可见性 | 泄漏扫描 0 命中；视觉验收 |

## 硬边界（摘要，全文见设计稿 §8）

1. 外部凭据只在服务端 adapter 内解密使用，**绝不进入 worker 工具上下文**。
2. flag 判定唯一走 `flag_match` 探针（哈希比对），外部 agent 的自述不自证。
3. LLM suggest 产物是**草稿**，必须人工点确认才建卡；请求/响应不落库不进日志。
4. 所有出站调用过 gateway 熔断并落 runs 流水。
5. 卡片管理 owner-only；功能开关 `agent_platforms.enabled` 默认关。
6. base_url 强制 URL 解析校验；http 明文端点需显式勾选并标记。

## 回滚

- 新表全部 `IF NOT EXISTS`，功能由开关控制，关闭开关即回滚到无此能力的状态。
- 不改任何现有表结构（不动 platform_accounts 的 CHECK，走独立新表），无存量迁移风险。
- 前端抽屉为增量入口，不改动既有页面导航。

## 当前未决项对账

技术交付不代表用户 accepted；验收来源尚无，本轮不补造。当前导航/建题入口以[统一工作区设计 §3](../../docs/plans/2026-11-16-unified-challenge-workspace.md#3-信息架构)与[实施计划 Task 12](../../docs/plans/2026-11-16-unified-challenge-workspace-impl.md#task-12智能体管理与导航收口)为准，本卡原入口说明仅是交付快照。

| 原问题 | 已实施事实 / 证据 | 仍未决的产品取舍 |
|---|---|---|
| Q1 | 曾交付全局抽屉与管理页，见[交付历史快照](../../changelog/2026-11-16-project-state-snapshot.md)；入口后由统一工作区设计接替 | 历史二选一不再作为开工门禁；无用户偏好确认依据 |
| Q2 | owner-only 已实施，见 `server/agenthub_api.go` 的 `requireOwner` | 是否开放 coach 派题/可见性仍未决，不因 P4 完成记录视为已开放 |
| Q3 | `validateAgentHubBaseURL` 对 HTTP/本地/内网端点要求显式标记 | 已实施边界不重复请求授权；无用户拍板记录，不在本轮放宽 |
| Q4 | `server/agenthub_dispatch.go` 每次派题调用 `CreateAgentSession` 新建会话 | 是否支持向既有会话追加派题仍未决，原“留 P4”不是已完成承诺 |
| Q5 | 三种 API adapter 已交付，见交付历史快照及设计稿 §3.2 | 不再请求首批范围开工确认；未来协议扩展另行定范围 |
| Q6 | `server/agenthub_suggest.go` 实际调用 `globalProvider()`，未配置回 503；`server/task_llm.go` 对应函数只取全局 provider | 原 assistant profile 优先方案不等于已实现或已确认；是否采用该优先级仍未决 |

真实外部 API 账号闭环仍未实测；回合 SSE 仍未实现。以上未决项只保留边界，不扩本轮范围。
