# 统一题库工作区与填题助手 Implementation Plan

> 实施状态（2026-11-17）：Task 1–12 已实现并提交于 `feat/unified-challenge-workspace`；Task 13 验收部分完成。
> 已完成证据：server 全量 279s 0 FAIL（隔离库 artex_test_ws13）；db/草稿/助手/图片定向用例 PASS；tsc、biome（改动文件）、`NEXT_EXPORT=1 next build` 通过；Webpack 开发服务器浏览器实测：侧栏收敛（题库/填题助手/智能体/知识库 + 设置）、单一“新建题目”入口、`/ctf/challenges/new` 三来源页签、下一步进入智能体步、`/ctf/assistant` 可打开。
> 本轮反馈修复验收（2026-11-17）：原故障截图已真实发送、生成提案、应用并回填表单；新对话、默认连接预选与“不指派”往返保持已实测。用户确认粘贴计数/发送、平台凭据保存及三档控件可操作；截图工具返回空文件，未将其算作视觉证据。三轮 Webpack 冷启五页登录态均 HTTP 200，后端单实例，无 bind/FATAL/Turbopack 子进程错误；退出清理、Go 热重载和 HMR 已实测。暂停 localhost 翻译/注入扩展后，新页面不再带扩展浮层且未新增 hydration 警告，旧 metadata 差异归于扩展注入，不修改产品代码压制。
> 自动验证：分库串行 db 305 PASS/0 SKIP、server 579 PASS/4 SKIP；助手定向 19 PASS/0 SKIP；前端 SSE 7 PASS、状态测试和 TypeScript 通过。4 项 SKIP 不算通过；共享测试库并行曾死锁，不能复用该失败运行作通过证据。启动说明唯一 owner 为 [部署手册](../deploy.md)。本轮代码未提交或合并。
> **Task 13 状态：accepted（2026-11-18，用户确认接受）**。Q1 接受、Q2 E04 保持“不落终态”、Q3 允许平台路径；补充说明：无。证据见 [验收记录](../checkpoints/2026-11-17-unified-workspace-acceptance.md)、[问卷](../../feedback/2026-11-18-task13-final-acceptance.md)。早前“未完整关闭”只描述当时证据边界；C04/C05、D、S01/S02 的 UI 级点击与 E04 实机收尾、E07 双运行仍列后续，不影响本轮 accepted 口径。

> **For agentic workers:** 按任务实施并分别审查需求与代码质量。使用 superpowers:subagent-driven-development 或 superpowers:executing-plans；不得将本计划文件的存在视为执行、提交或发布授权。

**Goal:** 将手填、文字/图片会话草稿、平台拉题接入同一个建题流程，题目详情统一展示执行记录；智能体页只管理连接，隐藏无关渗透导航。

**Architecture:** 沿用 tasks、agent_connections、agent_sessions 与平台账本；增加有归属和版本的题目草稿及填题对话。草稿先预览，再幂等创建任务，最后显式指派；填题对话无执行工具，solver 日志只属于任务详情。

**Tech Stack:** Go 1.26.3、PostgreSQL、Next.js 16、React 19、现有 UI 组件与 norma v0.4.3。图片通道单独实现，不改第三方依赖缓存。

**Spec:** [统一题库工作区与会话辅助填题计划](2026-11-16-unified-challenge-workspace.md)。

## Global Constraints

- 表名与 Go 包名不改，tasks.mode 默认 pentest 不变；隐藏页面不等于删除历史数据或绕过 API 权限。
- flag/checkpoint 只由确定性验证判定；LLM 自述和进程退出码均不是成功证据。
- 保持 ScopeGuard：未明确确认的远程目标不得登记 scope、启动环境或执行；草稿和预览阶段无执行副作用。
- 凭据不进入助手上下文、草稿、图片响应、日志或工具事件；图片只读取当前用户拥有的上传记录。
- 沿用 owner-only 智能体管理；草稿读写、附件下载、助手对话逐接口校验归属，越权 404。
- 静态导出兼容：新增详情沿用固定路由 + 查询参数，不引入依赖服务端渲染的动态路由。
- 不新增工作流框架；不修改 upstream/artex 或第三方 module cache；图片实现复用现有 HTTP/provider 配置，不另存明文 API key。
- 测试使用独立 test/e2e 库，包间串行；SKIP 不是通过。浏览器覆盖 1440/1024/390 三档、键盘和失败路径。
- 不自动 commit/push/merge、重启既有服务或操作真实平台；执行阶段按用户明确授权处理。

## 0. 基线与已完成项

当前工作区有上一轮尚未提交的修复：`reconcileCLISessionCompletion`、`CancelAgentSessionUnlessDone`、Claude 多内容块、逐条 turns、拉题响应式宽度及紧凑连接卡。**先保全、审查并验证，禁止重复实现或覆盖。**

真实案例的提交账本 submitted 与 accepted/is_solved 不是同一个字段语义，不能凭后两者为 false 推翻已确认状态；测试须模拟人工确认和对账路径。已有最新案例只读作为证据，不回填成成功。

已核对的复用面：

| 当前实现 | 用途与限制 |
|---|---|
| server/chatupload.go:46 chatUpload | 已有文件暂存；仅把路径给 agent，不是视觉 API，不能直接承诺识图 |
| server/server.go:1564 createTask | 支持 defer_start；当前创建请求没有服务端幂等标识 |
| server/platform_commit.go:34 pgPlatformPullCommit | 有 remote_key 复用，但检查与创建不是完整草稿事务，不能等同并发幂等 |
| server/task_llm.go:510 globalProvider | 可复用纯文字调用；norma v0.4.3 ContentBlock 无 image 字段 |
| server/agenthub_dispatch.go | 已有 CLI 指派与安全结束判定；不要重新造进程驱动 |
| web/src/app/(main)/ctf/challenges/detail/page.tsx | 固定详情路由；承接执行标签页 |
| web/src/app/(main)/function/tasks/detail/_tabs/ | 借用展示逻辑，不能把整个渗透任务页嵌进题目详情 |

## 1. 固定接口与文件边界

新增文件分别承载数据、草稿 API、纯填题对话、图片转换与提交，不继续扩大 agenthub_dispatch.go。

```ts
export type DraftSource = "manual" | "assistant" | "platform";
export type FieldOrigin = "user" | "image" | "platform" | "unknown";
export interface ChallengeDraftInput {
  name: string;
  description: string;
  goal: string;
  mode: "solve" | "coach";
  category: string;
  difficulty: string;
  connection_info: string;
  verify_mode: "manual" | "auto";
  attachment_ids: string[];
  checkpoints: { id: string; title: string; probe: Record<string, unknown> }[];
  source: DraftSource;
  platform_remote_key?: string;
  origins: Record<string, FieldOrigin>;
}
export interface ChallengeDraft {
  id: string;
  revision: number;
  input: ChallengeDraftInput;
  connection_id: number | null;
  task_id: string | null;
}
```

草稿不保存预期 flag 明文。若用户需手设预期 flag，使用单独密码输入和写入边界，转为 hash 后不回显；助手不得要求用户提供真实账号凭据。

| 接口 | 返回/语义 |
|---|---|
| POST /api/ctf/drafts | 201，创建当前用户草稿 |
| GET /api/ctf/drafts/{id} | 200，归属校验后的草稿 |
| PUT /api/ctf/drafts/{id} | 携 revision 更新；版本冲突 409，revision+1 |
| POST /api/ctf/drafts/{id}/preview | 返回 revision、blocking_errors、warnings、字段来源与执行目标；不创建任务 |
| POST /api/ctf/drafts/{id}/commit | 携 revision，仅建题并返回稳定 task_id；重复提交返回同一 task_id |
| POST /api/ctf/drafts/{id}/messages | 纯填题对话，返回 assistant_text、proposed_patch、questions；不自动覆盖草稿 |
| POST /api/ctf/drafts/{id}/images | multipart file，返回不含磁盘路径的 attachment_id |
| GET/DELETE /api/ctf/drafts/{id}/images/{image_id} | 当前用户的图片预览/删除 |

指派继续使用既有 POST /api/agenthub/dispatch。前端在 commit 成功后持有 task_id，指派失败只重试指派，不再次 commit 创建。

## Task 1：接住现有修复并补运行归属测试

**Files:** Modify `server/agenthub_dispatch_test.go`、`server/agenthub_sessions.go`（仅测试暴露的新问题）；Test `agenthub/cli/claude_stream_test.go`。

**Interfaces:** 消费现有 reconcileCLISessionCompletion；产出稳定的完成/取消判据，不新增另一套 completion API。

- [ ] 先执行现有 `TestCLIExitCheckpointCompletion`、`TestAgentSessionCancelDoesNotOverwriteDone`、`TestCLIStreamPublishesBeforeExit` 和 Claude 多块测试，记录基线。
- [ ] 补测试：同题两次运行，旧运行结束不覆盖较新运行的 running；会话取消后平台事实变化不能被旧回调改回 done。并发测试用 channel 控制交错，不用长 sleep。
- [ ] 仅修新测试暴露的归属问题；任务级完成必须检查当前运行身份，保留历史会话结果。
- [ ] 验证：`go test ./server -run 'TestCLIExit|TestAgentSessionCancel|TestCLIStream' -count=1`，随后跑 `go test ./agenthub/cli -count=1`。

## Task 2：定义草稿 schema、版本与归属

**Files:** Create `db/challenge_drafts.go`、`db/challenge_drafts_test.go`；Modify `db/schema.sql`。

**Interfaces:** `CreateChallengeDraft(ownerID int64, input json.RawMessage) (ChallengeDraft,error)`；`ChallengeDraftForOwner(id string, ownerID int64) (ChallengeDraft,error)`；`UpdateChallengeDraft(id string, ownerID int64, revision int64, input json.RawMessage, connectionID *int64) (ChallengeDraft,error)`。

- [ ] 先写数据库行为测试：两个用户不能互读、同 revision 的第二次更新冲突、更新使旧预览失效、重复打开保留输入。
- [ ] 增加 `challenge_drafts`：UUID 文本主键（crypto/rand 生成）、owner_id、input JSONB、revision 默认 1、connection_id 可空、task_id 可空、created_at/updated_at。增加 `challenge_draft_messages`：draft_id、role、content、created_at；所有读取先校验草稿归属。
- [ ] 更新使用单条条件 SQL，不先读再写：

```sql
UPDATE challenge_drafts SET input=$4, connection_id=$5, revision=revision+1, updated_at=now()
WHERE id=$1 AND owner_id=$2 AND revision=$3 AND task_id IS NULL
RETURNING id, revision;
```

- [ ] 冲突区分为不存在/越权 404 与当前 revision 不匹配 409，不泄露其他用户草稿存在性。
- [ ] 验证 `go test ./db -run TestChallengeDraft -count=1`；升级已有测试库两次，确认 schema 幂等。

## Task 3：草稿 CRUD 与无副作用预览

**Files:** Create `server/challenge_drafts.go`、`server/challenge_drafts_test.go`；Modify `server/server.go` 注册路由；Modify `web/src/lib/types.ts`、`web/src/lib/api.ts`。

**Interfaces:** 实现上文 drafts CRUD/preview；`validateChallengeDraft(input) []DraftIssue` 返回字段路径、code、message。

- [ ] 先测非法 mode/category、空名称、非本用户 attachment_id、禁用 connection、旧 revision、未授权远程地址。
- [ ] 预览复用现有题卡校验与 connectionTarget；返回缺失项与需确认的 scope，**不写 task_scope、不启动容器、不发 CLI、不调用平台 submit**。
- [ ] 用计数与 fake transport 断言副作用为零：预览前后 tasks/agent_sessions 数量相同、平台调用次数为 0。
- [ ] 前端 API 类型严格对应 snake_case；GET 请求只使用 draft id，不把描述、图片或 token 放 URL。
- [ ] 验证 `go test ./server -run TestChallengeDraft -count=1` 与 TypeScript 检查。

## Task 4：原子建题与请求重放

**Files:** Modify `db/tasks.go`、`db/challenge_drafts.go`、`server/manager.go`；Create `server/challenge_draft_commit.go`、`server/challenge_draft_commit_test.go`。

**Interfaces:** `CommitChallengeDraft(ctx, draftID, ownerID, revision) (taskID int64, replay bool, err error)`；返回 `{task_id, replay, status:"saved"}`，不自动指派。

- [ ] 先写 8 个并发相同 commit 请求的测试：均返回同一 task_id，tasks/explorations 只增加一行；模拟事务回滚后无半成品。
- [ ] 抽取 `db/tasks.go` 现有 CreateTaskWithOptions 中事务内创建逻辑为包内 helper，普通创建仍经原接口；草稿 commit 在同一事务 `SELECT ... FOR UPDATE`、校验 revision、创建任务/题卡/checkpoint、写 draft.task_id 后提交。
- [ ] 复用 Manager 现有加载注册逻辑，为新任务添加单任务注册入口；不得每次 commit 调 LoadExisting 重载所有正在跑的任务。
- [ ] 平台来源草稿先校验对应账本归属和对齐状态，同一事务锁定平台记录并关联 task_id；附件失败须回滚或保留明确失败阶段，不隐瞒缺附件。
- [ ] 无任务 ID 时禁用指派；已有 task_id 的重放返回 saved，不再次创建或再次启动。
- [ ] 验证 `go test ./db -run 'TestChallengeDraft|TestCreateTask'`，再 `go test ./server -run TestChallengeDraftCommit`，逐包执行。

## Task 5：平台选题变成可嵌入输入组件

**Files:** Modify `web/src/app/(main)/ctf/challenges/import-agent-dialog.tsx`；Create `web/src/components/ctf/challenge-platform-source.tsx`。

**Interfaces:** `ChallengePlatformSource({onSelected(items: PlatformDraftItem[])})`，返回平台 remote_key 和已对齐字段，不直接 commit/dispatch。

- [ ] 提取现有账号/集合/分页/人工选题/AI 找题/override；保留现有后端拉题与 suggest API。
- [ ] 选题后只调用 preview 和转换草稿；禁止组件内部调用 `/platform/pull/commit` 或 `/agenthub/dispatch`。
- [ ] 勾选跨分页保留；切账号/集合清旧选项、候选和错误；请求返回时检查当前账号/集合，丢弃旧请求结果。
- [ ] 测试：旧账号慢响应不能覆盖新账号；全 pending 显示排除/返回修改；单项不支持不阻塞其他 aligned 项。
- [ ] 浏览器实点分页、长题名和窄屏；本任务不删除旧 Dialog，等 Task 7 替换入口。

## Task 6：统一四步前端状态与预览失效

**Files:** Create `web/src/components/ctf/challenge-create-state.ts`、`challenge-create-state.test.ts`、`challenge-create-wizard.tsx`、`challenge-form-fields.tsx`；Modify `web/src/lib/api.ts`。

**Interfaces:** `ChallengeCreateWizard({draftId?: string,onSaved,onDispatched})`；纯 reducer 管理 input、revision、step、previewRevision、taskId、connectionId。

- [ ] 先测 reducer 的真实状态迁移：字段/附件/智能体变化清 preview；back 不清表单；commit 成功固定 taskId；dispatch 失败保留 taskId。
- [ ] 四步固定为表单、选智能体、对齐预览、指派。首步三来源页签，平台组件使用 Task 5；允许仅保存草稿。
- [ ] 第四步拆为 commit 和 dispatch 两个可见阶段；dispatch 失败显示“已保存题目 #ID，仅重试指派”。按钮忙态与关闭行为一致。
- [ ] 用既有 Node/TypeScript 工具运行纯状态测试，不为 reducer 引入前端测试框架。
- [ ] 浏览器验证返回修改、刷新恢复、双击提交、失败重试，确认草稿/任务数量与预期一致。

## Task 7：替换新建入口与成功跳转

**Files:** Modify `web/src/app/(main)/ctf/challenges/page.tsx`、`new-challenge-dialog.tsx`、`import-agent-dialog.tsx`；Create `web/src/app/(main)/ctf/challenges/new/page.tsx`。

**Interfaces:** `/ctf/challenges/new?draft=<id>` 固定路由；成功跳转 `/ctf/challenges/detail?id=<task_id>&tab=execution`。

- [ ] “新建题目”统一进入新路由；平台来源作为第一步页签。删除旧顶层 split button 及旧 Dialog 自己的提交流程，保留可复用字段组件。
- [ ] 旧组件迁移前全仓查引用；无引用后才能移除，不能留下两个会创建任务的入口。
- [ ] 只读显示错误阶段与 task_id；URL 不传完整草稿 JSON。
- [ ] 验证三个来源都抵达相同的第二至第四步；新建页面可刷新、可静态导出。

## Task 8：文字填题助手，模型只有提案权限

**Files:** Create `server/challenge_draft_assistant.go`、`server/challenge_draft_assistant_test.go`；Create `web/src/components/ctf/draft-assistant.tsx`、`web/src/app/(main)/ctf/assistant/page.tsx`。

**Interfaces:** messages 请求 `{text, revision, image_ids:[]}`；响应 `{assistant_text, questions:[], proposed_patch:{}, revision}`。提案不自动保存到 draft.input。

- [ ] 先测“描述不全时提问”“模型伪造地址不自动落库”“无 LLM 503”“旧 revision 409”“其他用户 404”。
- [ ] 使用 globalProvider().Complete，纯文本多轮历史；System 要求只提取用户信息并指出缺失，拒绝执行任务/读任意路径/访问平台凭据；不给 agent tools。
- [ ] 模型 JSON 解析与 schema 校验；允许字段白名单 name/description/category/difficulty/goal/connection_info，拒绝 task_id、owner_id、凭据和任意 probe script。
- [ ] 用户点击“应用到草稿”才走 PUT drafts；“打开题目表单”导航到 Task 7，携 draft id。
- [ ] 助手对话持久化并有归属，图片和文字来源标注；不使用 solver 会话接口，不在管理页自动开自由会话。

## Task 9：图片上传与归属，不把路径当识图

**Files:** Create `server/challenge_draft_images.go`、`server/challenge_draft_images_test.go`；Modify `db/challenge_drafts.go`、`db/schema.sql`、`web/src/components/ctf/draft-assistant.tsx`。

**Interfaces:** drafts/{id}/images 上传及 GET/DELETE；元数据 image_id、mime、size、width、height，路径仅服务端保存。

- [ ] 测试 PNG/JPEG/WebP 允许、伪造 MIME 拒绝、SVG/GIF 拒绝、单图超过 8MiB 拒绝、最多 4 图、总像素超过 2000 万拒绝、跨用户 404。
- [ ] 必须检查文件签名及解码尺寸，不能只信 Content-Type；如当前 image 解码器不支持 WebP，返回明确 unsupported 并将 WebP 列为未支持，不静默传给模型。
- [ ] 使用服务端生成 image_id 构造路径，filepath.Rel 与真实路径边界检查，拒绝符号链接逃逸；不接受客户端 abs/path 字段。
- [ ] 删除图片使草稿 revision 递增、旧预览失效；删除后的 image_id 不能再发模型。
- [ ] 上传返回不含磁盘路径，浏览器仅通过受保护的图片接口预览。

## Task 10：视觉适配与降级

**Files:** Create `server/draft_vision.go`、`server/draft_vision_test.go`；Modify `server/challenge_draft_assistant.go`。

**Interfaces:** `DescribeDraftImages(ctx, profileID, imageRecords) (text string, err error)`，只接受已校验当前用户图片的服务端记录。设置里显式选择视觉 profile；未配置时返回 `vision_unavailable`。

- [ ] 先测真实 HTTP 请求负载：OpenAI image_url 的 data URL 与 Anthropic base64 image source；不用 fake 返回值代替 payload 断言。
- [ ] norma v0.4.3 无 image ContentBlock，新增仅服务此边界的窄适配器；复用现有 profile 加载、代理、超时和错误脱敏，不修改 module cache，不将 key 写到草稿。
- [ ] 图片说明与原图证据分别保存：OCR/视觉结果是提案，低确定字段保持 unknown；视觉结果不得成为 scope 自动授权。
- [ ] 未配置视觉或 provider 不支持时显示“无法自动读取图片，请手动补充”，仍可保留图片、继续文字建题；不能用文件名推测出一份假表单。
- [ ] 限制单次图片数量/请求大小，日志不记录 data URL、原图、Authorization；4xx 不无限重试。

## Task 11：题目详情统一执行区

**Files:** Create `web/src/components/ctf/task-execution-panel.tsx`；Modify `web/src/app/(main)/ctf/challenges/detail/page.tsx`、`detail/agent-hub-dispatch-card.tsx`、`web/src/components/ctf/agent-hub/session-view.tsx`。

**Interfaces:** `TaskExecutionPanel({taskId})` 读取 `/tasks/{id}/agenthub` 和所选 session turns；URL tab=execution 自动选执行标签。

- [ ] 分离 SessionView 的只读 turns 展示与连接管理导航，只借用展示组件；不要复制整份渗透详情页。
- [ ] 显示运行开始/结束、进程状态、验证结果及其依据；明确区分本地 flag、平台 submitted、LLM 文本。
- [ ] 历史运行由用户选择，不自动把旧失败当当前任务状态；取消只作用于所选活跃运行。
- [ ] CLI/平台调用失败可重试指派同一任务，保留旧 session；刷新后仍定位相同 task/session。
- [ ] 使用最新案例同结构的 fixture 验证平台通过后任务/会话都 done；其他案例验证取消/失败/无 checkpoint。

## Task 12：智能体管理与导航收口

**Files:** Modify `web/src/components/ctf/agent-hub/agent-hub-panel.tsx`、`connection-card-grid.tsx`、`agent-hub-drawer.tsx`、`web/src/navigation/sidebar/sidebar-items.ts`、`web/src/app/(main)/_components/sidebar/app-sidebar.tsx`、`web/src/app/(main)/function/tasks/page.tsx`。

- [ ] 移除管理卡片的 onDispatch 和 onOpenSessions 主操作；保留编辑、测试、停用图标，测试只探活不创建 solver 任务。
- [ ] 将填题会话入口迁到 Task 8 助手页；历史 solver 会话在 Task 11 按任务查看。
- [ ] 导航只保留题库、填题助手、智能体、知识库和设置；平台账号/适配器放设置组。
- [ ] 隐藏发现/流量/资产/同步/工作空间等全局渗透导航，但不删除路由/API；旧任务列表入口引导题库，旧 pentest 详情链接仍能访问。
- [ ] 标题/Logo 默认跳题库，删除“已改名但按钮仍旧路由”的残留；图标 aria-label、tooltip、键盘 focus 均有实测。

## Task 13：完整验收与交付

**Files:** 更新本设计与实现计划、`docs/architecture.md`、`.context/PROJECT_STATE.md`、`docs/index.md`；复用现有 feedback 协议记录验收。

- [ ] 在隔离库完成纯手填、文字会话、图片会话、平台选题四条路径；包括无视觉、空题库、所有项 pending、无可用智能体、创建成功/指派失败、取消后重试。
- [ ] 浏览器用 1440/1024/390 viewport 实测每一步；断言无页面水平溢出、长标题可展开、主要按钮可达、选中状态不丢。
- [ ] 运行数据库包、server 包、agenthub/cli 包（串行）；TypeScript、改动文件 Biome、静态导出构建、文档 lint。记录 PASS/SKIP 和用例数量，不用 exit 0 掩盖跳过。
- [ ] 不以模型总结替代验证结果，不把人工确认等同平台 HTTP accepted；真实平台测试由用户另行授权。
- [ ] 最终逐项对照本计划和设计稿，列清已完成/未支持/已知限制，用户反馈前不得把验收状态置 accepted。

## 2. 依赖图与交付节奏

```text
基线修复 → 1
2 → 3 → 4 → 6 → 7 → 11
3 → 8 → 9 → 10 → 7
5 → 6
7 + 8 + 11 → 12 → 13
```

建议三个可验收批次：A（1–7，统一建题与幂等提交）、B（8–10，文字/图片助手）、C（11–13，执行区与导航收口）。批次 B 未完成之前保留手填/平台流程可用，不展示无能力的图片“已识别”按钮。

## 3. 关键验收样例

Task 6 的纯 reducer 测试输入与断言固定如下（reducer 随 Task 6 实现并导出）：

```ts
const initial = {
  step: 2, revision: 4, previewRevision: 4,
  input: { name: "示例题" }, taskId: null, connectionId: 3,
};
const edited = challengeCreateReducer(initial, {
  type: "edit", patch: { name: "修改后" },
});
assert.equal(edited.previewRevision, null);
assert.equal(edited.input.name, "修改后");
const saved = challengeCreateReducer(edited, { type: "saved", taskId: "42" });
const failed = challengeCreateReducer(saved, { type: "dispatchFailed", error: "unavailable" });
assert.equal(failed.taskId, "42");
assert.equal(failed.step, 3);
```

Task 4 的 HTTP 验收必须对真实数据库计数，不能只断言 mock 被调用：

```text
given: 同一用户、同一 draft_id、revision=3，完整有效表单
when: 8 个并发 POST /api/ctf/drafts/{id}/commit {revision:3}
then: 所有成功响应 task_id 相同；tasks/explorations 各增 1；agent_sessions 增 0
when: 随后指派失败，再次 commit 相同请求
then: 返回同一 task_id，replay=true，不增加任务
when: 修改已提交草稿或提交过期 revision
then: 409，不修改已创建任务
```

Task 8 的模型桩必须模拟以下三种结构化回复，而非只返回成功：

```json
{"assistant_text":"请补充连接地址","questions":["靶机地址是什么？"],"proposed_patch":{}}
```

```json
{"assistant_text":"已整理题目信息","questions":[],"proposed_patch":{"name":"示例题","category":"web"}}
```

```json
{"assistant_text":"非法扩权回复","questions":[],"proposed_patch":{"owner_id":99,"task_id":"42"}}
```

第三种回复必须被服务端拒绝；前两种不改变草稿，只有用户点击应用后才写入。所有场景同时断言无新任务、无平台请求、无 CLI 子进程。

## 4. 自审与未决边界

- 本计划没有重新实施上一轮已完成的修复；Task 1 只接管验证与当前运行归属。
- 图片能力不能从“上传文件”推导出来；norma image 支持缺失已在 Task 10 独立解决。
- 幂等创建不能只靠按钮 disabled：Task 4 使用事务和草稿锁保证重放结果。
- 历史渗透功能只隐藏入口，不删除数据；既有 API 鉴权继续生效。
- schema/接口字段在各任务保持一致；草稿 revision 与预览 revision 必须同值才能提交。
- 如下一轮仅实施批次 A，必须明确 B/C 仍未交付，不能宣称本产品改造全部完成。
