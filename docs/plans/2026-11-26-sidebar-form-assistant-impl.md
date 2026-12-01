# 全局侧边栏 AI 填表副驾实施计划

> **For agentic workers:** 在 Antigravity 中由 Gemini 规划派遣，commandcode/DeepSeek 与 zcode/GLM5.3-flash 实现，GPT 独立审计；遵循本文件逐阶段检查点。有对应技能时可用 superpowers:subagent-driven-development 或 executing-plans，但不得替代下述角色分离与 GPT 门禁。复选框表示实施步骤，不表示已完成。

**Goal:** 迁移全部现有一句话帮填到理解当前表单的侧边栏，实现公开资料整理、审核后回填，业务执行权保留给用户。

**Architecture:** 页面注册受控 Form Adapter；主布局承载跨页 Sidebar 会话。后端只维护会话、run、来源和提案及受限工具，不写业务表单、不暴露平台凭据；前端审核后原子回填本地输入。

**Tech Stack:** Go 1.26.3、PostgreSQL 幂等迁移、Next.js 16/React 19 静态导出、现有 shadcn/Radix/Tailwind、react-resizable-panels、Node 内置测试、现有模型 provider 与 SSE 基础。

**Spec:** [已确认设计](2026-11-26-sidebar-form-assistant-design.md)是产品与边界唯一 owner；本文件拥有任务拆分、接口接线与派遣协议。用户于 2026-11-26 确认设计稿，要求先写计划，不在本会话实施。

## Global Constraints

- 这是 UI 主导、后端局部扩展，不重构解题 planner/worker、平台网关、执行器账本或通用 ChatAgent。
- 字段先审核再回填；不自动保存、提交、查询题库、测试连接、派题或启动；原页面显式业务操作保留。
- 公开搜索/fetch/识图/隔离 Python 可按需自动调用；不带平台账号、Cookie、token，不接宿主文件工具/MCP/Shell。
- 后端不新增任意 URL 直抓接口；资料读取走独立受控工具出口。记录代理不是访问控制，AllowedTarget 不自动保护聊天工具。
- Python 必须 OS 级隔离且无网络/秘密挂载，不把“会话子目录”或禁用工具名字当沙箱。
- 每条消息、run、提案绑定发送时 target；字段有白名单与类型检查；秘密不出 Adapter、不进草稿缓存。
- 不改既有表/Go 包名；新增 schema 幂等；不存在与跨 owner 统一 404；原权限及功能开关不放宽。
- 当前主树有平台账号、VPN 等未提交改动；只读盘点，不 reset/stash/覆盖/顺手提交这些改动。需要这些改动时先与用户协调基线。
- 不自动安装/更换包管理器、改锁文件、重启、commit、push、开 PR、发布、用真实凭据/付费模型。用户后续单独授权才执行。
- 文档事实单一 owner，热状态≤4096B；本文件不是实现完成证明。

## 0. 文档地图与执行准备

| 类型 | 本项目位置 | Owner / 本轮处理 |
|---|---|---|
| 契约 | 根 AGENTS.md、web/AGENTS.md | 保持不改，执行前读取 |
| 产品决策 | 同目录 sidebar-form-assistant-design | 已确认设计，避免在其他文件复制 |
| 实施任务 | 本文件 | Gemini 更新步骤和阶段证据，不另建多本进度账 |
| 当前状态 | .context/PROJECT_STATE.md | 只留本计划链接与当前阶段 |
| 当前实现 | docs/architecture.md | 最终阶段按真实实现更新 |
| 验证证据 | docs/checkpoints/sidebar-form-assistant.md（P6 新建） | GPT 实机结果与限制 |
| 入库边界 | .gitignore、docs/index.md | 已放行 docs/plans；新文件检查跟踪状态，禁止秘密入库 |

### P0：Gemini 开工盘点，不写产品代码

- [ ] 读取根契约、web 指令、热状态、设计与本计划；相关 Next guide 从 web/node_modules/next/dist/docs 按需读，不全量读历史。
- [ ] 记录源码 SHA、工作区 diff 文件列表、运行服务归属；不输出环境变量或凭据正文。
- [ ] 全仓按 API 调用盘点帮填，而非只搜“一句话”。至少覆盖题目、AgentHub 连接、平台适配器、平台候选找题；记录旧副作用。
- [ ] 检查并行账号改动是否已落定。无冲突时选独立任务分支/工作树；工作树不包含原树未提交改动，不假装已包含。需要同一新 UI 时暂停相关迁移单元并请求基线交接，不复制整棵脏树。
- [ ] 核对现有 provider/SSE/图片/隔离工具接口。首选现有能力，不引入新 Agent 框架、任务队列或通用插件系统。
- [ ] 核对 web/package.json 和锁文件来源：同时有 npm/pnpm 锁时先确认仓库真实约定，不自行删锁或换包管理器。
- [ ] GPT 审查盘点、文件权属、出站/Python 方案可行性；不通过则修计划，不能直接派实现。

**P0 产出记录（2026-11-26 已实测闭合）**：
- **源码身份与工作区基线**：`master @ bc8efa44bd7abe8da979f5f5cb87b988750332a1`。主树存在平台账号/VPN 未提交改动（含 `db/schema.sql`、`adapter-workbench.tsx` 等 27 个已跟踪修改文件与 12 个未跟踪文件）。P1 白名单文件与脏树零交集，P1 在当前主树严格按白名单执行、绝不触碰并行脏文件；进入 P2（`db/schema.sql`）与 P4（`adapter-workbench.tsx`）前与用户协调基线合入或切独立 worktree。
- **运行服务归属**：Docker `ctftutor-ctftutor-1`（`ctftutor:cdec49081bff`，9787/9788）与 `ctftutor-postgres-1`（`postgres:16-alpine`），本轮不重启不覆盖。
- **帮填入口清单（4 组，无第五组）**：① 题目草稿助手 `POST /api/ctf/drafts/{id}/messages` & `/images`（`draft-assistant.tsx` / `challenge_drafts.go`，旧副作用：applyPatch 会 PUT 保存并跳页）；② 平台连接帮填 `POST /api/agenthub/suggest`（`connection-form-dialog.tsx` / `agenthub_suggest.go`）；③ 平台适配生成 `POST /api/platform/adapters/suggest`（`adapter-workbench.tsx` / `platform_adapter_api.go`）；④ AI 找题 `POST /api/platform/challenges/suggest`（`challenge-platform-source.tsx` / `platform_api.go`，旧副作用：服务端带凭据拉取真实题库）。
- **包管理器与测试导入裁决**：仓库跟踪锁文件为 `web/package-lock.json`（npm），忽略未跟踪的 `web/pnpm-lock.yaml`；静态导出用 `npm --prefix web run build:static`。Node TS 单测沿用仓库既有 `createRequire(import.meta.url)` 加载 `.ts` + 无扩展名 `import type` 模式（参考 `web/src/components/ctf/challenge-create-state.test.ts:5-16`），不改 `web/tsconfig.json`（闭环 SFA-P0-03）。
- **真实 CLI / 模型路由实测（qodercli v1.1.96，无凭据输出）**：
  - DeepSeek（后端/校验/工具）：`qodercli -p` 默认路由（`magpie/opencode-go/deepseek-v4.1-flash`），实测 `OK`（exit 0）。
  - GLM（前端/Adapter/UI）：`qodercli -p -m "magpie/zcode/GLM-5.3-Flash"`，实测 `OK`（exit 0）。
  - GPT（独立审计/P6 实机）：`qodercli -p -m "magpie/passion8/gpt-6.1-sol"`，实测完成 P0 只读审计（exit 0）。
- **P3 可信工具接线方案（闭环 SFA-P0-01）**：
  - **独立 Python 沙箱**：在 `executor/sidebar_python.go` 新增一次性无网络容器执行函数，**不复用 `DockerBackend` 解题会话协议、不改 `executor/run_protocol.go`、不放宽现有解题后端限制**。由服务端可信进程直接调用 Docker 运行一次性容器：`--network=none --read-only --cap-drop=ALL --security-opt=no-new-privileges --pids-limit=64 --memory=256m --cpus=1 --user=65534:65534 --tmpfs /work:rw,noexec,nosuid,size=64m`，固定镜像（P3 实机核对本机可用 python 镜像），显式 `python3 -I` argv，stdout/stderr 截断 ≤64KiB，context 取消或超时（≤10s）时 `docker rm -f` 强制回收。
  - **独立公开 Fetch 出口**：在 `agent/sidebar_tools.go` 新增独立 `http.Client`，**不复用 `third_party/norma/tool/webfetch.go`**；自定义 `DialContext` 在实际 TCP 建连前校验解析 IP（拒绝回环/私网/链路本地/元数据/IPv6 特殊地址/DNS 重绑定），自定义 `CheckRedirect` 最多 3 跳且每跳重检 URL 与 IP，保持 TLS 校验开启，禁止代理失败后直连回退，单次 ≤15s、响应 ≤2MiB。
- **P1 派遣文件白名单**：GLM 负责 `web/src/components/assistant/{form-contract.ts,form-state.ts,form-state.test.ts,assistant-provider.tsx,assistant-sidebar.tsx,proposal-card.tsx}` 及 `web/src/app/(main)/layout.tsx`；DeepSeek 负责 `server/sidebar_assistant_api.go`（仅 P1 合同 DTO 与字段白名单校验纯函数）及 `server/sidebar_assistant_test.go`。
- **任务卡计数**：读取文档 5 份（约 28KB）、改动文档 1 份、纠正过期指令 0 次、用户行动 1 次。

## 1. 文件与角色边界

以下新路径为拟建文件，P0 如发现已有同职责实现，优先复用并在本计划记路径变更；不能静默扩大范围。

| 单元 | 拟新增/修改位置 | 职责 / 默认实现者 |
|---|---|---|
| 前端纯协议 | web/src/components/assistant/form-contract.ts、form-state.ts、form-state.test.ts | 身份/字段/冲突/原子 patch/撤销，GLM |
| 前端容器与 UI | 同目录 assistant-provider.tsx、assistant-sidebar.tsx、proposal-card.tsx | 注册、跨页目标、可访问侧栏与审核，GLM |
| 页面适配 | 同目录 adapters/ 下 challenge、connection、platform-spec、catalog 的 .ts/.tsx 文件 | 各页面快照和回填，按阶段分配单写者 |
| 前端 API/事件 | web/src/lib/sidebar-assistant.ts、sidebar-assistant.test.ts；web/src/lib/types.ts 按需 | owner 会话 API、流事件解析，GLM |
| 数据 | db/sidebar_assistant.go、sidebar_assistant_test.go；db/schema.sql | 会话/消息/run/来源/提案 owner 与幂等，DeepSeek |
| 路由 | server/sidebar_assistant_api.go、sidebar_assistant_test.go；server/server.go 中实际注册点 | 薄接口、运行/取消/事件/附件归属，DeepSeek |
| 受限运行 | agent/sidebar_assistant.go、sidebar_assistant_test.go | 显式工具集合/循环/预算，不沿用 DefaultTools，DeepSeek |
| 受限工具 | agent/sidebar_tools.go、sidebar_tools_test.go；executor/sidebar_python.go、sidebar_python_test.go | 出站校验与无网络 Python 接线，DeepSeek；不重构执行器 |
| 跨层验收 | scripts/sidebar-assistant-smoke.mjs；docs/checkpoints/sidebar-form-assistant.md | GPT 编写/执行独立验证，若脚本需修实现交原作者 |

共享文件每阶段仅一个 writer：db/schema.sql、server/server.go/API 注册点、web 主 layout、api/types 与导航不能并发写。Gemini 负责派遣和集成顺序，不默认写产品代码；GPT 只读审计，不自己修自己审。

## 2. 共同接口合同（P1 冻结，后续不得各自改名）

### 前端

```ts
export type FieldValue = string | number | boolean | null | FieldValue[] | { [key: string]: FieldValue };
export type FormTarget = {
  pageKey: string; formKey: string; instanceId: string;
  recordId?: string; label: string; route: string;
};
export type FormField = {
  fieldId: string; label: string;
  type: "string" | "number" | "boolean" | "enum" | "array" | "object";
  value: FieldValue; required: boolean; options?: FieldValue[];
};
export type ProposedField = {
  fieldId: string; originalValue: FieldValue; suggestedValue: FieldValue;
  sourceIds: string[]; basis: "extracted" | "transformed" | "inferred" | "user_edited";
};
export type FormProposal = {
  id: string; runId: string; target: FormTarget; baseRevision: string;
  fields: ProposedField[]; status: "pending" | "applied" | "stale" | "discarded";
};
export type ApprovedPatch = {
  proposalId: string; target: FormTarget; expectedRevision: string;
  fields: { fieldId: string; expectedValue: FieldValue; value: FieldValue }[];
};
export type ApplyResult = { ok: true; revision: string } |
  { ok: false; reason: "wrong_target" | "conflict" | "invalid" | "closed" };
export interface FormAdapter {
  target: FormTarget;
  getContext(): Record<string, FieldValue>;
  getFields(): FormField[];
  getRevision(): string;
  applyPatch(patch: ApprovedPatch): ApplyResult;
}
```

applyPatch 是同步本地原子状态操作；expectedValue 是每个选中字段的审核基线，revision 是快速变更信号，不因无关字段变动一概拒绝。复杂 spec 的 fieldId 采用服务端登记的稳定叶子/对象路径，不支持任意 JSON Pointer 写入。状态 helper 导出 checkPatch(adapter, patch)、selectTarget(registrations)、buildUndo(previous, patch)，adapter 必须在最终 setState 前再次检查全部受影响字段。

Provider 对外提供 register(adapter, layer)、unregister(instanceId)、focusTarget(instanceId)、openAssistant(instanceId?)、endInstance(instanceId)、clearUserState()；layer 表示页面或真实模态栈层，不依赖 DOM 焦点猜测。草稿恢复仅存同用户内存，硬刷新旧 instanceId 不自动激活。

### API 与运行

前缀 `/api/sidebar-assistant`，实际注册保持仓库风格：

- POST/GET `/conversations`；GET/DELETE `/conversations/{id}`。
- POST `/conversations/{id}/messages`：clientMessageId、target、baseRevision、fields、context、text、imageIds、llm_profile_id；返回 messageId/runId，异步运行。
- GET `/conversations/{id}/messages`；GET `/runs/{id}`；GET `/runs/{id}/events?after=序号`（SSE）；POST `/runs/{id}/cancel`。
- POST `/conversations/{id}/images`；GET/DELETE `/conversations/{id}/images/{imageId}`。
- PATCH `/proposals/{id}`：仅用户应用/丢弃状态回执；不接收业务保存指令，不作为业务数据源。

服务端 session user 决定 owner；target/schema 按注册表单白名单验证，不能相信客户端自行宣布“可写凭据”。同会话最多一个 running，clientMessageId 幂等；run 状态 queued/running/completed/failed/cancelled，终态不能复活。重启把未终结 run 收敛为 failed/interrupted 原因，不自动重跑。取消是独立服务端动作；SSE 订阅结束不取消。

事件统一 `{ eventId, seq, runId, type, payload }`，type 为 run_started/text/tool_started/tool_finished/proposal/error/run_finished；seq 由服务端递增持久化，有序回放不重复调用工具。不能输出隐藏思维或原始秘密日志。

来源由工具登记，不采纳模型虚构 ID；proposal.target/runId/原值从服务端请求快照构建。模型仅建议 allowlisted fieldId/value/sourceIds/basis；后端验证未知字段、类型、枚举、尺寸和来源归属。

## 3. P1：协议、目标状态与侧栏壳

**派遣**：GLM 实现前端纯状态与布局；DeepSeek 同步实现 Go DTO/字段注册验证纯函数及其测试，不修改 UI。共享协议先由 Gemini 发同一版本。

**Files**：表中前端纯协议/容器 UI；修改 web/src/app/(main)/layout.tsx；server/sidebar_assistant_api.go 先仅合同校验 helper。测试 form-state.test.ts、server/sidebar_assistant_test.go。

**Steps**

- [ ] GLM 先写 Node 测试再最小实现，例：

```ts
import assert from "node:assert/strict";
import test from "node:test";
import { checkPatch } from "./form-state.ts";
test("closed or different form cannot accept a proposal", () => {
  const adapter = {
    target: {pageKey:"p",formKey:"f",instanceId:"new",label:"form",route:"/p"},
    getContext:()=>({}), getFields:()=>[], getRevision:()=>"1",
    applyPatch:()=>({ok:true as const, revision:"2"})
  };
  const result = checkPatch(adapter, {
    proposalId:"p1",target:{...adapter.target,instanceId:"old"},
    expectedRevision:"1",fields:[]
  });
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "wrong_target");
});
```

- [ ] 跑单测观察实现缺失的红灯，再实现 target 选择、字段比较、类型检查、undo 计算。补模态优先、聊天焦点不丢、无关字段变化不冲突、相关字段变化冲突、非法字段整批拒绝测试。
- [ ] DeepSeek 写字段注册 validator 的测试，覆盖 unknown form、token/credential_ref/command/workdir/bypass_perms 禁止导出或回填、复杂 spec 只能写声明结构。禁止业务角色授权由 UI 自报。
- [ ] 复用现有组件实现右侧壳、拖宽、窄屏抽屉，先使用显式测试 fixture，不接 mock 为“已连后端”。注册/卸载/实例终结/用户清理链路就位。
- [ ] GLM 在实际 dev UI 演示页面、弹窗与助手同时可操作，不能让 Radix inert 把助手禁用，不能破坏 Escape/Tab 焦点。
- [ ] GPT 审计协议对齐、秘密字段、跨实例、模态可达性；作者修正，GPT 复审放行 P2。

**验证**：`node --experimental-strip-types --test web/src/components/assistant/form-state.test.ts`；`go test -count=1 ./server/ -run '^TestSidebar.*Schema'`；tsc 及 scoped biome。Node TS helper 使用可直接运行语法/相对 .ts 导入，类型检查按项目支持配置实现，不另引测试框架。

**完成门**：注册和回填纯状态可判定，真实壳无布局/焦点阻塞；不宣称 Agent 已工作。

## 4. P2：后端会话/事件与题目表单纵向闭环

**派遣**：DeepSeek 拥有 db/schema、db/sidebar_assistant.go、server 新路由、agent/sidebar_assistant.go；GLM 拥有 sidebar API client、proposal UI、challenge Adapter 和原题目页。先冻结 P1 DTO，再并行。

**修改既有**：db/schema.sql；server/server.go 实际路由挂载；web/src/components/ctf/draft-assistant.tsx、challenge-form-fields.tsx、challenge-create-state.ts 及实际新建路由；web/src/app/(main)/ctf/assistant/page.tsx。既有助手 GET 历史保留，新页面只提供历史访问/进入原草稿编辑，不保留第二套新聊天入口。

**Steps**

- [ ] DeepSeek 为新账本写独立库测试：A owner 建会话，B 列表不见、按 ID 读/图/提案/取消/订阅/删除均 404；重复 clientMessageId 返回原 run；并发第二轮冲突；终态拒绝覆盖。
- [ ] 新迁移仅增加必要 sidebar_* 表与 owner/外键/索引，重复启动迁移成功。run/event/来源生命周期使用现有 PG，不加队列服务。
- [ ] 用可控 fake provider 跑真实 HTTP/SSE 集成：用户消息先存，模型失败仍可读；仅白名单 JSON 成提案；字段原值、target 和来源由后端构建。初期无外部工具，禁止调通用 ChatAgent。
- [ ] GLM 实现事件增量解析、去重、重连和取消 UI；独立 Node fixture 覆盖分块 UTF-8、CRLF、error、缺 run_finished、重复 seq 与晚到旧 run。
- [ ] 图片复用现有视觉处理底层，但新的图片句柄必须属于当前会话和用户；复用验证/限额，不把 draft ID 当 conversation ID。图片识别失败仍保留素材。
- [ ] 接题目 Adapter，替换现有输入入口；回填只改本地草稿，去除现有 applyPatch 中 PUT 持久化/跳页语义。后续原保存/预览仍由按钮显式发起；回填相关 effect 必须审计。
- [ ] 逐字段勾选、建议编辑、依据/来源、冲突三方比较、原子 apply 与一次 undo；有冲突时不部分回填。应用回执失败不反向破坏本地输入或重复 apply。
- [ ] GPT 独立审计后端/前端 diff 和网络副作用，作者修正、复审再进入 P3。

**测试模型断言示例**：

```text
POST message(target=T, clientMessageId=K) -> run=R
POST same payload/K -> same R, no second provider call
switch UI to target U; complete R -> proposal.target remains T
click apply in U -> wrong_target, zero form changes
return T; edit proposed field; apply -> conflict, zero form changes
review new baseline; apply -> local values change, zero business PUT/POST
```

**验证**：Node 状态/事件测试，`go test -json -count=1 ./db/ -run Sidebar` 与 server 对应用例串行，独立库非全 SKIP；浏览器题目闭环，记录零业务写请求。假 provider 只证明接线，不冒充真实模型验收。

## 5. P3：受限资料工具与可取消运行

**派遣**：DeepSeek 做 agent 工具/出站/沙箱；GLM 做活动流、来源、错误/停止。GPT 优先审网络与权限，再审体验。此阶段是后端扩展的风险集中点，不扩大到解题运行框架重构。

**Files**：agent/sidebar_assistant.go、sidebar_tools.go 及 tests；executor/sidebar_python.go 及 tests；server 新 API 的 run 管理；proposal/sidebar UI。

**冻结默认预算**：每轮工具≤12次、总时长≤120s；单次 fetch≤15s、响应≤2MiB、最多3跳；Python≤10s、1CPU/256MiB/64进程、输出≤64KiB；图片≤4张、单张≤8MiB且解码尺寸设上限。均由服务端执行，不信任模型参数；若运行环境无法满足，报告 blocked，不退回宿主。

**Steps**

- [ ] DeepSeek 先写 URL 策略测试：协议、userinfo、回环/私网/IPv6/映射 IPv4/链路本地/元数据、重定向入内网、解析后地址切换。用注入 resolver/dialer 测实际连接校验，不向真实第三方测试。
- [ ] 复用已有搜索后端 provider，查询只含用户明确检索内容，不自动拼私密表单上下文；无搜索配置时报告不可用，仍支持明确链接/截图，不假造结果。
- [ ] fetch 在受控工具进程/服务内访问公开网络，应用 API 只接对话，不提供任意代理；TLS 验证不关闭，代理出口必须执行相同目标限制。搜索/抓取实际结果注册来源与摘录。
- [ ] Python 独立临时无网络容器，显式 Python argv，不给 agent Shell；可信执行器负责 Docker 生命周期。无 socket/宿主目录/秘密挂载、非 root、只读根、tmpfs 工作区、cap-drop、no-new-privileges 与资源限制。不得把主应用容器直接当沙箱。
- [ ] 若现有 executor 仅接受 task/session 模型，不伪造解题 task 以接沙箱；以局部受限工具接口接入可信 executor。若需修改核心执行协议/权限模型，Gemini 提交范围偏差请用户批准后再做，不能悄然升级为后端大改。
- [ ] GPT 审查运行策略与 fail-closed 后，DeepSeek 补取消/超时/服务重启清理测试：停止后子进程无残留、不产生可应用提案；清理失败显示失败状态而非假成功。
- [ ] GLM 接真实事件活动卡，不显示 chain-of-thought；工具日志限长脱敏；用户能停止，侧栏关闭后可重开查看服务端结果，SSE 断线不会重跑工具。
- [ ] 处理登录墙：不继承平台凭据，401/403/登录页提示正文/截图，不反复尝试认证。网页内提示注入仅为资料，不扩大工具集合。
- [ ] GPT 审计→作者修正→GPT 复审，记录 mock 与真实沙箱证据的区别，才放行 P4。

**验证**：`go test -count=1 ./agent/ ./executor/ -run Sidebar`（无 DB 部分）；浏览器可控公开资料 fixture + 可控 DNS 单测；Python 实机正向数据整理及网络/宿主路径/资源负向验证。本地 fixture 只通过测试构造器注入 transport，生产无 localhost 例外/调试开关；不能为了测试放宽公网工具策略。

## 6. P4：迁移所有其他帮填与旧能力收口

**派遣**：基线无冲突后，GLM 做连接 Adapter；DeepSeek 做复杂 spec/candidate validator 和对应 Adapter（该阶段可写前端，但文件白名单独立）。Gemini 单独串行集成共享入口/导航。

**Files**：connection-form-dialog.tsx、adapter-workbench.tsx、challenge-platform-source.tsx；assistant/adapters 对应文件；server/sidebar_assistant_api.go 字段 schema；保留旧后端 suggest 接口兼容已有显式调用，不新增旧 UI，不盲删未知消费者。

**Steps**

- [ ] 连接表单：非秘密 label/type/baseURL/model/template 可建议；token/credential_ref/CLI command/workdir/bypass_perms 不出上下文、不让 AI 写入。手动保存和测试行为不改。
- [ ] 适配 spec：复用 sanitize 与 evidence 原文门禁，按稳定路径审核复杂差异。声明“所需凭据字段”的 schema 可以生成，但具体凭据值严禁进入 spec 提案；不得一刀切禁止 auth schema。
- [ ] 找题：只传页面已主动加载候选的 ID/标题/赛道/难度与覆盖范围；建议 ID 必须是该快照成员。显示“只在当前已加载 N 题中匹配”，不调用会带凭据拉题的旧 suggestChallenges。
- [ ] 查询条件回填后不自动刷新；若现有 effect 监听输入自动请求，拆分 staged filters 与用户确认的 query，而非删除业务查询能力。候选勾选仅改变本地选择，不导入/预览/建题。
- [ ] 原内嵌输入/生成按钮改成“让 AI 帮填”；点击按钮聚焦明确实例。旧历史保持可读，导航不留第二套新建聊天流程。
- [ ] 对照 P0 清单逐入口测试：空值、有值覆盖、编辑旧记录、取消后重新打开、账号或平台切换、异步候选过期、不同用户。
- [ ] GPT 审计完整迁移与秘密/业务副作用，作者修改后复审；发现遗漏回到清单，不以“主要入口完成”结束。

**验证**：所有 Adapter 的 Node 状态测试；受影响 Go validator 测试；浏览器每入口黄金路径与边界，网络记录不出现新平台凭据请求或隐式业务执行。

## 7. P5：集成回归、体验与审计闭环

**派遣**：Gemini 先按已通过 P1–P4 接线梳理剩余项，DeepSeek/GLM 各自修所持文件；GPT 做全差异审计，不只看最后一轮 diff。

- [ ] TypeScript 检查、对改动文件 scoped biome，再做现有全量检查并区分基线失败；不全仓格式化。
- [ ] 静态导出验证，不引 Server Actions/SSR 依赖；测试图片 blob、Markdown 链接与无模型提示，禁止不可信 HTML 执行。
- [ ] 回归跨页会话、刷新历史、删除、登出、换用户、关闭侧栏持续运行、取消、重连、重复发送；失败不丢发言，不重复计费/执行。
- [ ] 真实桌面/平板/窄屏 UI：长提案/长 URL/复杂 spec、缩放、拖宽、多个 Drawer、模态层、Tab/Escape/焦点恢复。GPT 抽查，不接受纯截图或类型检查代替操作。
- [ ] 双 owner 全资源访问审计；模型输出不能修改 target/owner/角色/功能开关；相同 URL 与素材跨用户不得共享未授权内容。
- [ ] GPT 输出 P0/P1/P2 findings 与 verdict；作者逐条 disposition，阻断项全部关闭、非阻断风险显式记录后进入最终验证。

**根目录验证基线**：

```bash
node --experimental-strip-types --test web/src/components/assistant/form-state.test.ts web/src/lib/sidebar-assistant.test.ts
node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false
node web/node_modules/@biomejs/biome/bin/biome check web/src/components/assistant web/src/lib/sidebar-assistant.ts
# 静态导出：按 P0 确认的包管理器执行 web 的 build:static，不改变锁文件。
# 现仓库命令为 npm --prefix web run build:static，NEXT_EXPORT=1 由脚本设置。
go test -count=1 ./agent/ ./executor/ -run Sidebar
node scripts/check-docs.mjs
```

数据库相关测试按 architecture.md 用临时受保护日志收集 `go test -json -count=1`，每包串行执行 probe/score/coach/report/db/server；记录真实 PASS/FAIL/SKIP 和退出码，PASS=0 或全 SKIP 不通过。不在计划里写 DSN，不把日志原文或秘密发给其他模型。

## 8. P6：GPT 独立实机验证与交付

**职责**：GPT 是最后一轮实机验证者，不由实现者提供“已经通过”的结论替代。可编写独立 smoke 脚本和证据，但发现代码问题交原作者修；修后 GPT 从失败点重新运行并回归受影响路径。

- [ ] Gemini 交付候选版本 SHA+未提交 diff 清单、已启动服务及端口归属、已通过阶段、已知限制、测试环境标识，不含秘密。
- [ ] GPT 先只读确认服务/镜像与源码一致。没有独立验收服务时使用经批准的独立端口和 test/e2e 库启动，不重启用户正在用的服务，不连开发库跑测试。
- [ ] 真实工具正向：一份公开网页+一张图片+一次 Python 数据整理→带可核对来源提案→审核编辑→本地回填→用户业务操作仍未触发。真实联网仅普通公开阅读，不扫描/利用；真实模型需既有明确付费授权。
- [ ] 每个迁移入口实操一次；跨页发送/返回、相关字段冲突/撤销、弹窗取消新开同名、窄屏操作、停止及事件重连均验证。
- [ ] 隔离负向：Python 无网络/宿主文件，fetch 拒绝私网与重定向绕过；受控 fixture 不等于真实公网验证，分别标记。
- [ ] 双 owner 验证会话/图片/来源/提案/产物/取消/事件；记录请求状态码与脱敏结果，不展示认证头。
- [ ] 若本轮修改容器工具配置，按契约执行一次实际镜像构建和运行对账；记录源码 SHA/脏树身份/镜像 ID，不能拿旧镜像证明新功能。部署/重启另行授权。
- [ ] GPT 在 docs/checkpoints/sidebar-form-assistant.md 写每项目标、环境、操作、预期/实际、passed/failed/skipped/not_run/blocked、证据位置；保留失败历史与重跑结果。
- [ ] Gemini 单一收尾：更新 architecture 当前落点、docs/index 与热状态，标 done 等待用户体验；只有用户验收才能 accepted。依仓库要求处理反馈门禁，不因本次纯计划创建问卷。

**终止判据**：全部必需门有真实证据、P0/P1 findings 归零、无漏迁移/隐式执行/秘密泄漏/越权；浏览器与工具隔离缺证据时只能报未完成。需要付费、凭据、管理员权限或重启授权而未获准时，准确列阻塞，不伪造验证、不自动减范围。

## 9. 每阶段协作协议

固定循环：**Gemini 规划派遣 → 两个实现者提交局部代码设计及测试 → 实现 → GPT 独立审计 → 原实现者修改 → GPT 复审 → Gemini 才能规划下一轮**。代码设计是每阶段的小范围文件/接口/测试说明，不重新发明已确认产品方案。

- 每个实现 agent 任务书必须含阶段、目标、设计约束、文件白名单、输入/输出接口、禁止项、测试、停止条件。
- 两实现者仅在文件无交集、接口已冻结时并行；有依赖则先产接口/纯 helper，再派消费者。不能为了“多 agent”并行写 schema/layout/shared API。
- 代码交付：目标→实际文件→红/绿测试→已跑/未跑验证→风险。GPT 直接读实际 diff 与调用链，不仅相信作者摘要。
- GPT finding：ID/严重性/可复现条件/文件行号/后果/建议/verdict。P0=秘密泄漏、越权、未经授权执行或隔离绕过；P1=错填、丢数据、取消失效、核心流程不可用；P2=非阻断体验/维护问题。
- 作者逐项回复 accepted+fix+测试 或 disputed+证据；由 GPT 判定关闭，Gemini 不能无证据豁免阻断项。
- 同一问题两轮未收敛，停止重复派遣，Gemini 重现并缩小任务；需要产品取舍才问用户。模型不可用不静默换角色，报告具体能力缺口。
- 阶段记录写在本文件末尾，每阶段一条摘要+证据链接；不创建多本进度日志。审计通过≠实机通过≠用户 accepted。

## 10. 可直接复制到 Antigravity 的总控 Prompt

```text
你是本次任务的 Gemini 规划/协调者。目标是在 CTFTutor 中交付全局右侧 AI 填表副驾，以 UI 迁移为主，后端只做会话、提案、事件与受限工具接线。不在开始时重构解题引擎或另起 Agent 平台。

工作区：D:/_Project/CTFTutor。先读 AGENTS.md、web/AGENTS.md、.context/PROJECT_STATE.md，然后读：
1. docs/plans/2026-11-26-sidebar-form-assistant-design.md
2. docs/plans/2026-11-26-sidebar-form-assistant-impl.md
这是已确认设计与实施基线；先执行 P0 盘点，再按 P1→P6 推进，不重新询问已经确认的交互。

角色路由：
- Gemini：规划、任务分解、接口冻结、文件归属、协调与阶段集成，不默认承包产品编码。
- commandcode / DeepSeek：默认后端、协议验证、持久化、受限工具、隔离接线及相应测试。
- zcode / GLM5.3-flash：默认前端、页面 Adapter、侧栏交互、状态测试与浏览器自测。
- GPT：每阶段独立审计、复审，最后一轮独立实机验证；不让实现者审自己的变更。
以上是角色到实际工具的映射要求，不是已配置客户端的事实。先核对 Antigravity 能调用的真实客户端/模型。commandcode 名称、deepseeek 拼写及模型 ID 以用户可用配置为准；不要猜 CLI 命令，不读取/粘贴 API key。任一角色不可用先报告，不能静默以 Gemini 兼任 GPT。

每阶段固定流程：
1. 你基于当前通过门禁的版本发布本轮任务书：目标、非目标、依赖、文件白名单、接口、验证及停止条件。
2. 两实现者先给局部代码设计与红灯测试，再实现最小改动；只有文件无交集才并行。
3. 收齐交付，核对实际 diff，交 GPT 审计全阶段变更及相关调用链。
4. 把 findings 按文件所有权交原作者修，GPT 复审。未关闭阻断项不得进入下一阶段。
5. 更新本计划阶段记录，再规划下一轮。P6 必须由 GPT 亲自操作浏览器/HTTP/受限运行环境做实机验证，不把单测、mock、作者截图当最终验收。

产品硬边界按已确认设计执行：自动聚焦、跨页保留但目标不可串用；公开资料工具可自主调用；逐字段审核后只回填本地输入。不得自动保存/提交/业务查询/测试/派题，不用平台凭据，不把通用 ChatAgent 权限带入助手。

执行纪律按本计划 Global Constraints：保护脏树与并行工作，共享文件一个 writer，test/e2e 独立库，保持静态导出与 owner 404；无授权不安装/重启/付费/提交/发布。Python/网络隔离若需改核心执行协议或部署权限，报告范围偏差请用户批准，不退回宿主运行。

中文短报当前阶段、实际验证、未关 findings 和下一步；最终给源码身份、实机证据、待授权项。只有用户能标 accepted。

现在只从 P0 开始，先返回真实工具/模型可用性、基线/并行改动情况、入口盘点和首轮派遣表，再按门禁推进整体目标。
```

### 实现者任务书模板

```text
你是本轮 DeepSeek 或 GLM 实现者，以 Gemini 明确给出的真实模型、阶段、文件白名单、接口和测试为准。缺少任务书要素先补齐，不自行猜接口。
先报局部设计和失败测试，再最小实现、自测；保护其他 agent 文件，不提交/重启/外发。交付实际 diff、测试退出码/计数、浏览器证据和未跑原因。
凭据、基线冲突、范围扩大或隔离不足立即报告；GPT findings 由你修并给回归证据，不能自行宣布审计通过。
```

### GPT 阶段审计 / 最终实机 Prompt

```text
你是独立 GPT 审计者。读取根契约、已确认设计、本实施计划当前阶段和实际 diff，按第9节审计协议检查覆盖/权限/秘密/错填/副作用/出站隔离/事件生命周期/UI 可达性，不只相信作者摘要。
输出 PASS/CHANGES_REQUIRED/BLOCKED，以及带 ID、P0/P1/P2、实际文件行号、复现、后果和建议的 findings。只读产品代码，修复交原作者；你复审关闭 ID，阻断项未闭不放行。
若为 P6，逐项执行第8节实机清单并回填 checkpoint：亲自操作全部入口和边界、双 owner、工具正负向，记录源码/环境/操作/预期/实际/门状态/脱敏证据。遵守独立库与授权边界；mock、全 SKIP、只编译或作者截图不能替代实机。产品 bug 交作者修、你复跑；缺授权标 blocked，用户才可 accepted。
```

## 11. 计划覆盖自检

| 设计章节 | 实施覆盖 |
|---|---|
| 目标/迁移现状 | P0 盘点、P4 完整迁移与凭据副作用移除 |
| Adapter/协议/数据流 | P1 冻结、P2 本地回填/服务端 owner 与幂等 |
| 生命周期与交互 | P1 目标管理、P2 草稿恢复/审核撤销、P5 实机交互 |
| 工具与出站 | P3 独立边界、P6 OS/网络实机正负向 |
| 存储/来源/事件 | P2 持久化与回放、P3 真实工具来源、P5 重连回归 |
| 停止/验收 | 每阶段 GPT 门禁、P6 独立实机/单一文档收尾 |

本计划编写完成不表示 P0 已执行，也不表示客户端/模型、沙箱或运行授权已可用。

## 12. 阶段执行记录

- **P0（2026-11-26，GPT 复审 PASS）**：完成源码/脏树/4 组帮填入口/锁文件盘点与三条 `qodercli` 路由实测（DeepSeek 默认 / `magpie/zcode/GLM-5.3-Flash` / `magpie/passion8/gpt-6.1-sol`）；关闭 `SFA-P0-01..03`。
- **P1（2026-11-26，GPT 复审 PASS，放行 P2）**：
  - 后端（DeepSeek）：新增 `server/sidebar_assistant_api.go`、`server/sidebar_assistant_test.go`（DTO + 4 组表单注册表 + 硬禁止字段 + 复杂 spec 稳定路径/凭据值拦截），`go test -count=1 ./server/ -run '^TestSidebar.*Schema'` 11/11 PASS，GPT 首审 0 findings。
  - 前端（GLM）：新增 `web/src/components/assistant/{form-contract.ts,form-state.ts,form-state.test.ts,assistant-provider.tsx,assistant-sidebar.tsx,proposal-card.tsx}`，修改 `web/src/app/(main)/layout.tsx`；关闭 GPT 全部 5 项 findings（`SFA-P1-01..05`），`form-state.test.ts` 24/24 PASS、`tsc --noEmit` exit 0、`biome check`（`web/` 内）exit 0。模态与侧栏实机交互留待 P5/P6 浏览器验证。
- **P2（2026-11-26，GPT 复审 PASS，放行 P3）**：
  - 后端（DeepSeek）：`db/schema.sql` 末尾追加 8 张幂等 `sidebar_*` 表（净增 126 行 / 0 删除，保留既有协作与平台账号改动）；新增 `db/sidebar_assistant.go`、`agent/sidebar_assistant.go` 与 `/api/sidebar-assistant/*` 全套路由、双 owner 404 隔离、幂等/并发/取消/图片归属；关闭 `SFA-P2-01/03`，隔离 `artex_test` 库测试全绿（`agent` 8 PASS / `db` 7 PASS / `server` 全部 PASS）。
  - 前端（GLM）：新增 `web/src/lib/sidebar-assistant.ts`（SSE Bearer 鉴权 + 增量解析/去重/重连）、`challenge-adapter.ts`，改造 `draft-assistant.tsx`/`challenge-form-fields.tsx`/`ctf/assistant/page.tsx`（去除 PUT 保存与跳页副作用）；关闭 `SFA-P2-02/04/05`，Node 单测 46/46 PASS、`tsc --noEmit` 与 `biome check` 均 exit 0。
- **P3（2026-11-26，GPT 复审 PASS，放行 P4）**：
  - 后端（DeepSeek）：新增 `agent/sidebar_tools.go`（独立 Fetch `DialContext` IP 校验 + `CheckRedirect` + 登录墙 + URL/续轮 `ToolUse.Input` 脱敏）、`executor/sidebar_python.go`（一次性无网络 `--pull=never` 容器 + 启动遗留回收 + 清理失败致命中止 + 5 项实机 Docker 隔离验证）；关闭 `SFA-P3-01/02/03/04/06/07`，`agent`/`executor`/`server`（隔离库）全绿。
  - 前端（GLM）：工具活动流卡片、登录墙引导、来源链展示、运行中提案禁用与取消/失败即时失效状态流；关闭 `SFA-P3-05/06`，Node 单测 62/62 PASS、`tsc --noEmit` 与 `biome check` 均 exit 0。
- **P4（2026-11-26，GPT 复审 PASS，放行 P5）**：
  - 全量完成 4 组帮填入口迁移：`connection-adapter` + `connection-form-dialog.tsx`、`catalog-adapter` + `challenge-platform-source.tsx`、`platform-spec-adapter` + `adapter-workbench.tsx`（完整保留并行未提交改动），后端补齐候选快照成员 fail-closed 校验；关闭 `SFA-P4-01..04`，Node 单测 108/108 PASS、Go 隔离库 `^TestSidebar` 全部 PASS、`tsc` 与 `biome check` 均 exit 0。
- **P5（2026-11-26，回归与静态导出全绿）**：
  - 前端：`node --experimental-strip-types --test`（5 套件）**108/108 PASS**；`tsc --noEmit` exit 0；`NEXT_EXPORT=1 npm --prefix web run build` **40/40 静态页面导出成功**（exit 0）；`node scripts/check-docs.mjs` **PASS errors=0**。
  - 后端：`go test -count=1 ./agent/ ./executor/ -run Sidebar`（含 5 项实机 Docker Python 隔离验证）、隔离 `artex_test` 库 `./db/ -run Sidebar` 与 `./server/ -run '^TestSidebar'`、`go vet ./agent/ ./executor/ ./db/ ./server/` 均 exit 0。
  - 阻塞进入 P6：需用户授权在独立端口 + `artex_test` 库启动验收服务、授权真实浏览器与（如需）真实付费模型实机验证，并由 GPT 填写 `docs/checkpoints/sidebar-form-assistant.md`。
- **P6（2026-12-01，GPT 独立实机验收，重跑 35 passed / 0 failed / 1 blocked）**：
  - 首轮实机发现 `SFA-P6-01`（新会话响应未解包）、`SFA-P6-02`（连接模态焦点陷阱）、`SFA-P6-03`（热状态超 4096B）；均已由 GLM/收尾者修复并重编 `web/out`（Node 单测 117/117 PASS）。
  - GPT 独立重跑：`SFA-P6-01/02/03` 全部关闭；浏览器新会话发送（201/202）、模态打开时侧栏键盘输入、本地回填（业务写=0）、一次撤销、双 owner 11 项 404、5 项实机 Docker Python 隔离全部 PASS，临时容器与进程 0 残留；仅真实付费模型闭环因独立 `artex_test` 库 `llm_profiles=0` 诚实标 `blocked`。详见 `docs/checkpoints/sidebar-form-assistant.md`。
