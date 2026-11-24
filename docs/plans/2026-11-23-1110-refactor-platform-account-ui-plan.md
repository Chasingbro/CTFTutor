---
title: "CTF 平台账号与凭据精简 - Plan"
type: refactor
date: 2026-11-23
artifact_contract: ce-unified-plan/v1
product_contract_source: ce-plan-bootstrap
execution: code
---

# CTF 平台账号与凭据精简 - Plan

## Goal Capsule

- **Objective:** 用户不必理解适配协议，就能快速接入平台、找到对应账号并更新凭据。
- **Means:** 平台分组账号、账号内管理凭据、低频配置渐进展开（R1–R4）。
- **Authority:** 根 AGENTS.md 的安全和运行契约优先；本计划拥有此次 UI 改版设计，原适配层设计继续拥有协议模型与证据要求。
- **Execution profile:** 一个功能批次，U1→U2→U3→U4→U5；默认一份变更，不自动提交、合并、推送或发布。
- **Stop conditions:** 遇到需要回显秘密、修改共享模板来适配单账号地址、放宽出站边界或覆盖并行改动时停止；真实平台测试、凭据轮换和重启另行授权。
- **Ownership:** 实现者交验证者，单一收尾者维护文档；用户实际体验后才能标 accepted。本文件只定义计划，不表示实现完成。

---

## Product Contract

### Summary

平台接入页以账号管理为主，按平台分组，凭据入口放在每个账号条目内。
添加账号只显示必要输入，平台协议、接口映射、VPN 和入站 MCP 从高级设置进入。

### Problem Frame

现有页面同时铺开适配器、VPN、新建账号和 MCP grant，用户需要先辨别多个技术概念。
账号表格未呈现平台归属，也没有凭据编辑入口，常用管理反而不突出。

### Key Decisions

- **重组管理层级，不只折叠旧表单。** Governs R1, R2, R4。（session-settled: user-approved — chosen over 仅压缩现有表单: 减少日常管理时需要理解的概念。）
- **一账号一套有效凭据。** Governs R3。（session-settled: user-approved — chosen over 多密钥池与自动轮换: 第一版聚焦少填少点。）
- **必填信息不因技术性强而隐藏。** Governs R2, R4。（session-settled: user-approved — chosen over 将全部认证相关输入藏进高级设置: 默认流程必须能够走通。）

### Requirements

**日常管理**

- R1. 主页面仅突出已接入的平台与账号；账号行显示名称、地址摘要（适用时）、连接状态，提供管理凭据、测试连接和更多操作；没有账号时展示清楚的添加入口。
- R2. 添加账号采用一个对话框，选择平台后动态显示该平台必要凭据与必要地址，提供可编辑的账号名称默认值；保存不会隐式测试，旁边提供明确的“保存并测试”，测试只执行只读请求。
- R3. 每个账号管理一套有效凭据；编辑默认不发送凭据，选择“替换凭据”后必须提供完整必填集合；取消或关闭时清空新输入，不回填已有秘密，也不承诺不存在的尾号信息。
- R4. 平台请求头、认证协议、能力路径、提取映射与证据进入“高级设置→平台接口与认证”；VPN 和入站 MCP 各有独立标题，默认不展开，不能与平台登录凭据混称。

**行为与安全**

- R5. 自建平台地址是账号级非秘密设置，存量账号未配置时沿用现有地址来源；改变某账号地址不得改变同平台其他账号或预设。地址不得含用户信息、查询参数、fragment 或秘密，允许有效路径前缀。
- R6. 保存成功与连接可用分别反馈；测试更新的是当前账号状态，失败保留已保存账号及可操作错误信息；无只读测试能力时明确显示“无法验证”，不能标为可用；一个账号的进行中操作不锁住其他账号。
- R7. 秘密、凭据引用正文与凭据文件内容不进入读取接口、日志或浏览器持久存储；保持现有 owner 检查、开关 404、网关、VPN 出口与 ScopeGuard。测试接口不能通过临时传入地址把已保存凭据发往任意目标。
- R8. 基础流程支持粘贴、清晰标签、字段级错误、键盘与窄屏操作；高级区域含错误时自动展开并聚焦，未保存草稿切换平台时清空不兼容凭据，异步加载失败不能退化成空表单并假装可保存。
- R9. 保留现有禁用与删除约束，不新增重新启用能力；禁用账号明确显示禁用结果，编辑或换凭据不能偷偷启用。

### Key Flows

- F1. 首次接入：添加账号→选择平台→填写必要地址/凭据→保存或保存并测试→在对应平台下看到结果。Covers R1, R2, R5, R6。
- F2. 日常更新：账号条目→管理凭据→默认只编辑非秘密信息，或显式替换凭据→保存→按需测试。Covers R3, R6, R7。
- F3. 非标准接入：高级设置→平台接口与认证→从预设或粘贴文档正文生成配置→校验并保存→返回添加账号。Covers R4, R8；不自动抓取文档 URL。

### Acceptance Examples

- AE1. CTF2 默认 Agent token：只选平台并粘贴 token 即可保存，名称有默认值；PAT 在账号高级选项中显式选择，不依据 token 猜测身份。Covers R2。
- AE2. 两个 CTFd 实例分别保存地址与 token，测试和拉题各用对应地址，修改一个不影响另一个。Covers R5, R6。
- AE3. 只改名称不触碰凭据；进入替换模式后漏填 Cookie/CSRF 或签名字段应阻止提交，旧凭据仍有效。Covers R3, R8。
- AE4. 保存成功后测试遇到 401，账号仍存在，条目展示凭据失效及更新入口，不重复创建账号。Covers R6。
- AE5. VPN 已绑定但不运行时测试失败，不悄悄直连；基础表单未展开 VPN 设置不改变其运行状态。Covers R4, R7。

### Scope Boundaries

- 不改协议类型、适配器能力集合、flag 审批、拉题主流程或智能体运行架构；不新增浏览器抓取凭据、自动识别身份、平台推荐或自动发现。
- 不做多密钥池、负载均衡、优先级、自动轮换、自动重试与后台定时探活；这些不能直接减少当前操作步骤。
- 不做全站换肤；沿用现有 shadcn 组件、语义主题色与 lucide 图标，只调整本页面布局、密度和文案。
- 凭据引用不扩展成通用密钥中心。仅保留现有可工作的 CTF2 引用来源；非 CTF2 引用解析作为后续独立工作，不在 UI 中承诺支持。
- 重新启用账号、逐字段合并秘密、通用条件表达式求值器不在本轮；没有清晰需求时不为其增加接口或框架。

---

## Planning Contract

### Sources and Behavior Trace

- `web/src/app/(main)/ctf/platform/page.tsx`：页面并列四类配置，账号创建区特判 CTF2，列表未使用后端已有的 platform；目前没有账号编辑入口。
- `credential-fields.tsx`（同目录）：注释描述“留空不变”，但页面没有对应编辑请求语义；后端 credentials 更新是整体重加密，不能直接照该提示实现。
- `server/platform_api.go`：列表已有 platform；更新混合 token/credentials/ref 且 credentials 分支提前改状态；测试先构造 CTF2 客户端，非 CTF2 返回不支持；CTF2 identity switch 缺 default 会假成功。
- `db/platform.go`、`db/schema.sql`：账号有 adapter_id、platform、加密凭据和 ref，没有账号地址；`UpdatePlatformAccount` 目前只更新名称、身份与凭据。
- `server/platform_adapter_client.go`、`server/platform_dispatch.go`：spec 出站地址从模板取值，支持构造时覆盖，但账号派发传空串；非 CTF2 凭据路径未解析 ref。
- `server/platform_adapter_api.go`：已有 account_id 体检禁止请求时覆盖 base_url，防止向调用方指定目标发送旧 token；新设计必须保留这一约束。
- `platform/spec/client.go` 的 DryRun：优先读集合，再读题目；无只读能力时 OK=false；结果包含脱敏片段，基础账号测试不需要把整个报告回传。
- `vpn-section.tsx`（页面同目录）、`db/platform_vpn.go`：VPN 属于账号，组件仅挂载/操作后加载，无轮询；折叠不应改生命周期。
- 原协议设计 owner：`docs/plans/2026-11-16-platform-adapter-framework.md`；命令与数据库安全 owner：`docs/architecture.md`。

以上是单次静态行为追踪，不是运行验证。未重新调研 Magpie 的实际实现；仅采用用户给出的管理层级类比，不复制其协议或密钥调度机制。现有本地组件与 API 足够支持设计，不引入新 UI 依赖。

### Key Technical Decisions

- KTD1. **新增账号级 base_url 覆盖列。** 在 `platform_accounts` 幂等增加非秘密地址列，默认空；有效地址优先级为账号覆盖→现有模板地址（CTF2 保持既有服务配置/默认来源）。列表返回账号覆盖地址与经过校验的有效地址，不回传解密凭据。该选择服务 R5，而不是为每个赛事复制适配器。
- KTD2. **地址与凭据绑定变更。** 旧账号改变有效地址时必须显式确认并同时重新输入完整凭据；仅改名称不触碰凭据；清除覆盖使用显式空值，字段缺省表示不变。CTF2 暂不开放账号地址覆盖，避免专用客户端与通用客户端使用不同地址。新账号只保存已校验的非秘密地址。预设保持不可修改，按现有规则复制为自定义适配器；自定义模板已有账号时，后端拒绝改变有效目标的配置更新，包括 base_url 或能力绝对地址/路径的目标变化，前端提示不作为安全保障。需迁移目标时创建新模板/账号并重新提供凭据，不建立额外凭据绑定状态机。服务 R5, R7。
- KTD3. **显式整套替换、单一凭据来源。** 复用 PUT 账号接口；一次请求只接收 token、credentials、credential_ref 中的一种非空来源，冲突返回字段错误。替换为密文时清空旧 ref；更换 ref 时清空旧密文；任何凭据或身份/地址变更与状态重置同一次数据库更新完成，失败不部分写入。保留 CTF2 旧单 token 解码，避免存量账号迁移。服务 R3, R6, R7。
- KTD4. **账号测试统一入口。** 保留 `/platform/accounts/{id}/test`，CTF2 保留 Agent/PAT 专用只读检查并拒绝不支持身份；其他平台经 `platformClientFor` 与 DryRun，地址只能取已保存账号及模板。只回传状态、稳定错误码和脱敏摘要，持久化账号检查结果，不把 adapter 总状态当账号状态。只读列表声明若使用写方法则不执行并报无法验证。服务 R6, R7。
- KTD5. **不回读秘密来便利编辑。** 凭据读取只返回 configured/source-kind 等必要状态，不返回 ref 字符串、秘密尾号或解密后的非秘密混合字段；替换多字段凭据时由用户补齐整套字段。已有 CTF2 引用账号能改名称或替换 token，非 CTF2 ref 账号明确提示暂不支持，不能静默改来源。服务 R3, R7。
- KTD6. **页面职责按使用频率拆分。** `page.tsx` 负责加载与账号分组；新增账号对话框负责创建/编辑；入站 MCP 抽出独立组件；原工作台复用为高级入口，不重写 spec 表单。沿用现有 Dialog/Collapsible，保持非秘密草稿在折叠时不丢失，关闭对话框则清空秘密。服务 R1, R4, R8。

### Field Placement

| 层级 | 展示内容 | 默认行为 |
|---|---|---|
| 主页面 | 平台分组、账号名、状态、必要地址摘要、操作 | 不展示空平台的大量卡片或永久展开的新建表单 |
| 添加/编辑基础区 | 平台选择（创建时）、账号名、必填凭据、必需地址 | 平台确定后填入协议默认值；账号名可改，冲突在原表单提示 |
| 账号高级区 | CTF2 Agent/PAT、适用的只写凭据引用入口、非必要地址覆盖 | 引用不回显，仅允许显式换来源；改变地址遵循 KTD2 |
| 平台高级区 | auth.mode/header/prefix、能力 URL、映射、证据、草稿生成 | 标明是共享模板；显示受影响账号，保存前确认 |
| 连接与访问高级区 | VPN、外部智能体只读 MCP 授权 | 保留现有权限与操作，区分出站平台凭据和入站 grant |

### System-Wide Impact and Dependencies

- 一个可幂等执行的新增列，不改表名、Go 包名或既有账号 ID；测试库验证迁移，开发栈不自动重启。
- 平台选题仍按 account ID；新增元数据不能破坏既有读取调用方。
- 工作区有其他会话持续提交，实施前重新确认分支/工作树归属；本轮不触碰 executor、已有 ctfd 预设修改、锁文件及隔离执行计划。
- 本计划落盘仅新增设计文档与导航，不改变架构文档对“当前实现”的描述；实现结束由单一收尾者刷新当前实现与热状态。

---

## Implementation Units

### U1. Account Address and Credential Update Contract

**Goal:** 为快速接入和安全编辑提供一致的账号保存语义。

**Requirements:** R3, R5, R7；KTD1, KTD2, KTD3, KTD5。

**Dependencies:** 无。

**Files:** 修改 `db/schema.sql`、`db/platform.go`、`server/platform_api.go`、`server/platform_adapter_client.go`、`server/platform_dispatch.go`；扩展 `server/platform_api_test.go`、`server/platform_adapter_client_test.go`、`server/platform_leak_test.go`；新增 `server/platform_account_settings_test.go`。

**Approach:**
1. 增加账号地址及必要非秘密读取元数据，接入有效地址解析与原 URL 校验，不解析或回传凭据中的地址。
2. 在既有创建/更新路径实施 KTD2–KTD3；完整必填集合由 spec 的无条件字段与对应认证器实际要求共同校验，不只检查 secret=true，不能把 required_when 当“永远可省略”。
3. 保留来源可用范围，确保错误发生在持久化前；禁用状态按 R9 保持。

**Execution note:** 先为旧 ref 切密文、凭据整体替换及地址隔离补失败测试，再改处理器。

**Patterns:** 现有 token 解码、spec.ValidateBaseURL 与 schema 幂等迁移。

**Test scenarios:**
- AE2：同一适配器两个账号的有效地址和出站目标隔离，存量空覆盖沿用原来源。
- AE3：只改名称不写凭据；缺一个非秘密必填签名 key 或 CSRF 字段时拒绝，旧数据未变。
- 同时提供 ref 与密文来源返回 422；合法替换清空旧来源；验证失败不提前清状态。
- 改有效地址但不重新输入凭据被拒；普通测试不接受临时地址覆盖；CTF2 账号覆盖被拒。
- 非法地址、含 userinfo/query/fragment 的地址被拒；开发回环地址仍由原开关控制。
- JSON 响应不含秘密、ref 或密文；开关/owner 权限不放宽；禁用账号保持 disabled。

**Verification:** 独立库中的真实持久化与 httptest 出站证据覆盖上述契约；迁移可重复执行。测试接缝覆盖 API/数据库，不证明浏览器表单行为。

### U2. Unified Account Connection Test

**Goal:** 每个支持只读验证的平台账号都有可相信的连接状态。

**Requirements:** R6, R7, R9；KTD4。

**Dependencies:** U1。

**Files:** 修改 `server/platform_api.go`，必要时调整 `platform/spec/client.go`；扩展 `server/platform_api_test.go`、`server/platform_adapter_client_test.go`、`server/platform_leak_test.go`、`platform/spec/probe_test.go`；新增 `server/platform_account_test_test.go`。

**Approach:** 分派账号测试并保存该账号检查结果；复用网关与 VPN 客户端，不复用会改变模板状态的体检处理器；基础摘要不带原始报告。

**Test scenarios:**
- CTF2 Agent/PAT 实际触发各自预期只读请求，非法 identity 不可假成功。
- 通用 token、Cookie/CSRF、签名认证使用本机假服务，401、映射失败与超时产生脱敏失败结果。
- 无只读能力或列表声明写方法时不发送请求，不标 ok；不会提交 flag。
- AE4：失败仅影响目标账号；AE5：绑定 VPN 不运行不会直连；disabled 不能测试或被启用。
- 测试输入不能跨账号/适配器借用凭据，响应与持久日志无原始 URL 查询串或秘密。

**Verification:** 测试调用产生可核对的假服务请求及对应账号状态，不能只断言 HTTP 200。测试接缝覆盖认证/网关调用，不替代真实平台授权验收。

### U3. Account-Centered Basic UI

**Goal:** 把添加与更新账号变成默认可完成的短流程。

**Requirements:** R1, R2, R3, R6, R8；KTD5, KTD6。

**Dependencies:** U1, U2。

**Files:** 修改 `web/src/app/(main)/ctf/platform/page.tsx`、`credential-fields.tsx`；同目录新增 `account-dialog.tsx`；新增 `scripts/platform-account-ui-smoke.mjs`，作为 U3/U4 共用的浏览器验收脚本，不新增前端测试框架。

**Approach:**
1. 用已有 platform 字段分组账号，展示平台名称而不是原始身份代码；未知或不可加载的适配器仍保留账号可见并给出解释。
2. 单对话框支持创建/编辑与显式凭据替换；账号名默认由平台展示名生成，重复可编辑；选中不同平台后阻止旧异步响应覆盖新字段。
3. 保存与保存并测试为独立意图，保存后测试失败仍进入已创建账号，不重试 POST；行级 pending 状态与持久错误区域替代全页 busy。
4. 给动态字段加 label、必要性、输入用途及错误，保留粘贴；元数据缺失/加载失败时禁止提交，不回退成无凭据表单。

**Test scenarios:**
- AE1：CTF2 默认路径无需展开高级区，PAT 显式切换；AE3：编辑名称与替换凭据区别可见。
- AE2/AE4：自建地址填写、账号分组、保存后测试失败以及再次测试不重复创建。
- 快速切换平台与字段加载失败，无错配字段、秘密串用或“空表单保存”。
- 对话框关闭再开不残留新秘密；替换模式取消不影响旧来源；两个账号操作互不锁定。
- 空列表、重复名称、禁用行与未知适配器均有可操作反馈。

**Verification:** 浏览器脚本使用本机假数据/隔离测试栈和合成凭据，断言 DOM、请求计数与结果状态；截图不含真实凭据。脚本覆盖可见流程，不证明真实第三方协议。

### U4. Advanced Settings and Shared-Template Boundaries

**Goal:** 低频技术配置可找到，但不干扰日常账号操作。

**Requirements:** R4, R7, R8, R9；KTD6。

**Dependencies:** U3。

**Files:** 修改同目录 `page.tsx`、`adapter-workbench.tsx`、`vpn-section.tsx`，以及 `server/platform_adapter_api.go`；新增 `mcp-grants-section.tsx`；扩展 `scripts/platform-account-ui-smoke.mjs`、`server/platform_adapter_api_test.go`。

**Approach:**
1. 高级入口承载平台接口、VPN、外部智能体访问授权；入站 MCP 从主页面抽出，协议和 grant 行为不改。
2. 模板配置基础信息与认证/能力分组，保留完整未知 spec 往返与证据校验；保存影响已有账号前显示平台及账号范围。
3. 已保存凭据体检不接受临时地址；只在明确测试操作后发送请求，不因展开设置自动探活。
4. 保留 VPN 生命周期与账号关联，避免折叠卸载导致非秘密草稿丢失；秘密输入在关闭管理界面时清空。

**Test scenarios:**
- 默认页无展开的协议字段/MCP 新建表单，展开后所有原能力可达。
- 模板改动影响提示准确，未提交的高级字段错误自动定位；未知 spec 字段保存往返不丢失。
- 预设编辑保持 409；绕过 UI 直接更新已绑定账号的自定义模板目标被后端拒绝，旧凭据不会发送到新目标；仅名称/无目标变化的合法映射调整仍可保存。
- 展开、折叠不触发测试/授权生成/VPN 启停，保存过的绑定不变。
- MCP token 仍仅显示一次，不与平台 token 混淆，关闭结果区域后不残留秘密。
- 删除仍受账本约束；禁用反馈明确，不出现不能工作的重新启用按钮。

**Verification:** 浏览器脚本与现有后端适配器/VPN/MCP 回归各负责一层；不能仅凭折叠截图宣称原能力保留。

### U5. Browser Acceptance and Single-Owner Closeout

**Goal:** 证明精简既减少默认输入，又没有牺牲配置能力或安全边界。

**Requirements:** R1–R9，AE1–AE5。

**Dependencies:** U1–U4。

**Files:** 完善 `scripts/platform-account-ui-smoke.mjs`；实现后按差异更新 `docs/architecture.md`、`docs/playbooks/operations.md`、`.context/PROJECT_STATE.md`，验收摘要写入既有任务卡或 `docs/checkpoints/platform-account-ui.md`（新增）；导航仅链接结果。

**Approach:** 在独立测试栈运行浏览器黄金路径和边界用例；分别记录程序检查、真实交互、镜像适用性及未授权的真实平台测试。用户体验评价由阶段末单份反馈承载，不为每个单元新建问卷。

**Test scenarios:**
- AE1–AE5 在浏览器路径重现，对接请求由本机假平台接收，不访问未授权第三方。
- 1440px 与 375px、浅/深主题、Tab/Enter/Escape、错误聚焦、对话框滚动与 reduced-motion 检查。
- 平台选题仍可读取原账号；VPN、MCP 授权与模板配置入口不回归。

**Verification:** 每个需求有可判定证据或明确未验证原因；禁止把全 SKIP、只登录成功或截图存在当作验收通过。

---

## Verification Contract

本计划阶段不执行以下业务验证；命令在实施时使用，DSN 必须私下指向独立 test/e2e 库。

| 层级 | 入口 | 通过判据 |
|---|---|---|
| 协议与数据 | `go test ./platform/... ./db/` | 新增地址/认证用例真实执行；数据库 SKIP 单独报告 |
| 服务契约 | `go test -json -count=1 ./server/` | 新增平台账号测试 pass，有实际请求和数据库断言；检查事件不能只看进程退出码 |
| 后端回归 | `go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/` | ScopeGuard 与已有接口行为未退化，独立库不被替换为开发库 |
| 前端静态 | `npm --prefix web run check`；`node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false` | Biome 与类型检查分别通过；遵循当前仓库锁文件/包管理器，不顺手迁移 |
| 静态导出 | `npm --prefix web run build:static` | 页面可静态导出，不新增仅服务端运行依赖 |
| 浏览器 | 实施后 `node scripts/platform-account-ui-smoke.mjs`，并用浏览器连接器检查真实开发页 | 黄金路径及负向路径均有行为断言，无含密截图、console 或网络错误；若无法浏览器验证必须明确未完成 |
| 文档 | `node scripts/check-docs.mjs` 与 doc-keeper lint | 新增错误为零，链接/预算有效 |

脚本最终连接参数在实现时确定，必须使用现有浏览器工具或已安装运行时，不为计划默认增加 Playwright 依赖。
前后端改动生效所需启动按项目授权规则处理；不默认重启共享服务。
阶段验收前至少一次镜像构建/验收，使用现有部署流程，记源码版本、未提交差异及镜像 ID；未授权构建/启动时单独列为未完成，不冒充镜像通过。

---

## Definition of Done

- U1–U5 的需求、测试和浏览器证据闭合，必要字段不藏错位置，默认路径不要求理解协议配置。
- 旧账号可继续使用，账号地址互相隔离，凭据不回显且更新失败不破坏旧凭据或状态。
- 高级能力仍可达，无静默测试、凭据外发、VPN 直连降级或开关/owner 绕过。
- 已有并行修改原样保留，没有无关格式化、依赖迁移、实验遗留或真实凭据进入交付物。
- 当前实现文档与热状态由单一收尾者更新；实现完成记 done，只有用户实测确认后可记 accepted。
- 未授权的真实平台、镜像和重启操作如实列明；本计划自身不构成真实外部测试授权。
