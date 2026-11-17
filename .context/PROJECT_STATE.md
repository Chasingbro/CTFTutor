# 项目热状态

> 每轮实现收尾刷新。只放「现在在哪、卡在哪、下一步」，设计细节见计划书。

## 当前阶段

**2026-11-17 统一建题/填题助手：Task 1–12 已实现，Task 13 部分验收**（分支 `feat/unified-challenge-workspace`，未合并）。
- 已交付：草稿表/版本与归属、无副作用预览、原子建题与并发重放、平台题原子认领；平台来源组件、四步向导、单入口 `/ctf/challenges/new`；文字填题助手（提案制）与图片上传/视觉降级；题目详情执行区；导航收敛为题库/填题助手/智能体/知识库+设置；管理页只保留连接管理。
- 验证：server 全量 279s 0 FAIL（隔离库）；草稿/助手/图片定向用例通过；tsc/biome/静态导出通过；Webpack 浏览器实测入口/向导/助手页。
- 待完成：图片与平台真实链路（无视觉 LLM 与有效平台账号）、三档浏览器完整回归；Turbopack 本机 CSS 子进程崩溃（0xc0000142），开发验收改用 `next dev --webpack`。
- 问卷与验收反馈仍待用户填写后再把任务卡置 accepted。
**最新案例修复与产品收口计划**：[设计稿](../docs/plans/2026-11-16-unified-challenge-workspace.md)与[13 任务实施计划](../docs/plans/2026-11-16-unified-challenge-workspace-impl.md)已出，尚未开始实施产品流程改造。
- 修复 CLI 收尾忽略 platform_submission 的问题：仅重验安全本地 checkpoint，全部通过才同步会话与任务完成；不改写历史案例。
- 补取消/完成条件更新、多内容块解析、逐条消息落库；拉题弹窗改响应式宽度，智能体卡片压为图标操作。
- 浏览器隔离数据验证：桌面对话框宽 1024px、无水平溢出；智能体卡片高 56px、图标有可访问名称和提示。
- 下一轮：统一新建四步、文字/图片填题助手、题库/执行合并、移除独立派题入口、隐藏渗透导航；本轮未实现这些产品改造。

**2026-11-16 智能体编排 + 平台适配层：已合入 master（merge 38f3f8e）**
- 分支 `feat/agent-orchestration`（含 `feat/platform-adapter-framework` 全部历史）已 `--no-ff` 合并 master；
  未 push、未删除特性分支。
- 验证：`db`/`server`/`agenthub/...` 独立库全绿；前端 tsc + biome 0 新增；headless Edge 实点通过；
  claude 真机派发闭环（`POST /mcp` initialize→tools/list→tools/call→submit_flag matched→done）。
- 真机校准：stream-json `assistant` 消息形态、工具入参通用脱敏（Bearer/flag{...}）；dev 库历史 turns 已打码。
- 仍待实测：pi headless（R1）、拉题真链路（平台账号 token 过期）。问卷：
  `feedback/2026-11-16-agent-orchestration.{md,html}`、`feedback/2026-11-16-platform-adapter-framework.{md,html}`。

**2026-11-16 平台适配层框架：P0–P2 交付，NSSCTF 与真实 CTFd 均已实测**（[设计稿](../docs/plans/2026-11-16-platform-adapter-framework.md) +
[实现计划](../docs/plans/2026-11-16-platform-adapter-framework-impl.md) + [实测记录](../docs/checkpoints/2026-11-16-nssctf-probe.md)）。
- 交付：`platform/tpl`、`platform/spec`（Parse/Validate 证据闸门、四型认证器、Op 解释器、附件两模式、DryRun）、
  `platform/ctf2adapt`、`platform_adapters` 表 + 五预设、适配器 CRUD/validate/probe/suggest、账号多字段凭据
  （创建/轮换/删除）、前端适配器工作台（预设卡/分节表单/校验/体检对照/复制为自定义）与导入弹窗按适配器跳过集合步。
- 实测：NSSCTF Arena 官方 agent 协议探活通过（只读，未领题）；本机真实 CTFd 跑通
  体检 → 拉题 → 建题 → 提交正负例 → 附件 sha256 一致。
- 质量：合规审查 3 轮（BLOCK→FIX→FIX）全部闭环；`go test ./server ./db ./platform/...` 在全新库真绿
  （`TestActivityPageSessions` 在全量并行下偶发死锁，单跑稳定，属既有 flaky）；`tsc --noEmit` 干净。
- 待办：合并到 master（待确认）；NSSCTF 领题→提交全链路（会动 rating，待授权）；GZCTF 未实测（无实例）；
  `npm run check` 因 biome schema 2.5.1 vs CLI 2.6.7 不可用（既有环境问题）。

**2026-11-15 AgentPlatformHub P0–P4 全部完成**：线上 agent 平台接入枢纽（设计稿
[docs/plans/2026-11-15-agent-platform-hub.md](../docs/plans/2026-11-15-agent-platform-hub.md)）。
- 后端：4 张新表 + `agenthub/` 适配器包（openai-chat / anthropic / http-template 规则模板，
  含极简 JSONPath 与轮询）+ `server/agenthub_{api,sessions,dispatch,suggest}.go`（连接 CRUD/探活/
  会话/派题/LLM suggest）；`platform/gateway` 加 `StatusError` 让非 CTF2 5xx 入熔断；
  `platform_audit` CHECK 经 DO $$ 条件重建新增 agenthub 事件。派题 flag 唯一由本地 flag_match
  探针裁决（`agenthub_dispatch.go`），候选明文不进结构化响应。
- 前端：全局抽屉（zustand `agent-hub-store` + `AgentHubDrawer` 挂 (main)/layout，题库页按钮唤出）
  + `/ctf/agent-hub` 管理页（卡片网格/添加连接含「一句话让 AI 帮我填」/会话面板/派题选择器）
  + 题目详情「Agent 平台」卡 + 侧栏入口；`proxy.ts` matcher 豁免 `.html`（与静态导出同口径）。
- **验证（重要教训）**：2026-11-15 发现 ARTEX_PG_DSN 密码写错时 db/server 测试会**静默 SKIP**
  （`openTestDB` PG 不可达即 skip），此前一轮「绿」是假绿；改用正确密码 `ctftutor` 重跑，
  `agenthub`/`gateway`/`db`/`server` 全部用例真绿（含派题 e2e 正负例、chat 历史重建 bug 修复、
  脱敏断言）。`TestGrantViewerScoping` 全批次失败在 pristine 上同样复现（既有污染）。
  视觉验收：临时库 + next dev + CDP 驱动 Edge 七屏截图
  （`docs/research/2026-11-15-agent-platform-hub/visual/`），hydration 报错在未改动页同样出现，
  与本功能无关。临时服务已停、临时库已清。
- **未做**：真实外部平台（DeepSeek 等）的在线闭环（需用户 token）；回合 SSE（现为 3s 轮询）；
  coach 可见性（按 Q2 保持 owner-only）。

**2026-11-15 安全修复轮（plans 005–007 / 011 已落地，commit `ff6e94e`，原分支 `wip/scope-authz-plans`，2026-11-16 合入 master）**：
任务归属（路径 ID / `?task=` / 批量 / 删除 / 归档）全部校验，越权 404；管理面 52 条写路由改为 owner-only
（读接口保持开放，教练访问管理页现在 403 属预期）；`task_scope` 的 `ip` 行改读 `Net`，scope 注入失败
收紧为仅回环；前端详情页刷新失败不再白屏、导入预览随编辑作废、建题部分失败不再静默关窗、设置页
只提交改动字段。验证：`go build ./...`、`go vet ./server/`、`tsc --noEmit` 通过；一次性库
`artex_test_verify_20261115` 上新增 3 组 DB 测试 + 10 个回归用例通过；浏览器未实测。
计划 008（checkpoint 历史/fact）、009（鉴权加固）、010（KB PATCH）仍 TODO；未计划项见 `plans/README.md`。

**2026-11-15 端口隔离**：本机 ARTEX 容器占 8787/8788/5173，Next dev 默认 `/api` 反代到 8787
会把 CTFTutor 请求打到旧镜像；开发链路整体改为 9787/9788/5174，前端 `/api` 与 SSE 默认同步，
Docker 宿主映射改为 9787/9788（容器内仍 8787/8788），PG 保持 5433。同机第二份副本用
`CTF_DEV_*` 换段。

**2026-11-15 验收反馈（Q2 未达到 → 环境根因）**：用户添加 CTF2 账号 404。根因是 **8787 被 docker compose 容器 `artex-artex-1` 占用**，其镜像内二进制是旧构建（无 `api/platform/*` 路由），而 5173 Next dev 的 `/api` 代理指向 8787。代码本身在测试与独立实例实测正常。已起隔离联调环境：后端 `127.0.0.1:8797`（开发库 artex）+ 静态 UI `127.0.0.1:5274`（当前构建）。**长期注意**：本地联调前先 `docker compose stop artex`（或确认 compose 镜像内的 `dist/amd64/artex` 已用当前代码重建），再用 `./dev.sh`。学习任务（用户点名）：入站 grant scope 与 viewer 合成、Agent 身份与 PAT 的区别。

**2026-11-14 CTF2 双向接入（D2，M0–M3 代码落地）**：按 [实施计划](../docs/plans/2026-11-14-ctf2-agent-integration.md) 完成 17 个 Task。新增 `platform/` 四包（credential/ctf2/gateway/align）、7 张平台表、`server/platform_api.go`（账号/拉题/建题/环境/提交编排）、`server/mcp_server.go`（入站只读 MCP 5 工具）；`probe` 新增 `platform_submission`；`startTask` 新增平台容器题前置 409；transcript 工具入参脱敏；精确路径豁免 `/api/platform/mcp`。前端新增平台设置页与题目详情平台提交卡。验收：平台定向测试全绿（全新库 `artex_test2`），泄漏扫描 0 命中，`go vet` 与 `tsc --noEmit` 通过；`server` 包既有 6 个 Windows/证据文件用例失败（`Access is denied`、`TestSkillRelPath`），与本次改动无关。视觉验收已完成：静态导出 + 无头 Edge（1440×1000）实测平台设置页/详情平台卡/题库拉取按钮/拉题弹窗四屏，截图存 `docs/research/2026-11-14-ctf2-agent-integration/visual/`。**未做**：真实 CTF2 线上闭环（需用户 token 与人工确认）、独立 reviewer 复核（无可用 subagent）。下一步：用户按 spec §14 做 M0 真实性验证。

**阶段 A–E 已实现**（计划书 §10）。代码在仓库根，`upstream/artex/` 保持只读快照。

**2026-11-12 前端整改**：题库页改为表格（筛选/表头排序/单条删除/导入弹窗）；
移除复习页与选手页及其导航，后端 kb/SM-2/review 与用户进度 API 保留。

**2026-11-12 checkpoint 验证方式**：新增 `verify_mode`（manual 默认 / auto 仅 solve）。人工提交在题目详情页输入 flag 走探针接口；自动模式给 worker 注入 `submit_flag`，先验证 flag 再确定性跑其余 checkpoint。派发或首跑后冻结，前端建题/编辑与详情页均已实测。

**2026-11-12 题目设置页**：详情页新增「题目设置」tab（仅管理者，任意任务状态可见）：元数据、
重设 flag（自动新增/同步 `flag_match`）、checkpoint 列表与单条删除、验证方式（派发后冻结）。
删除走 `DELETE /api/tasks/{id}/checkpoints/{cp}`，同时清理该探针历史并回写 `checkpoint_total`。
原「仅派发前可用的编辑弹窗」已由该页取代。2739 验收：设置页补 flag → 人工提交 `flag_match`
通过（1/1）→ 知识包 #10 提取为 `review`（9 步），**待用户决定是否发布**。

**2026-11-12 CTF 教学模式**：P0–P4 已实现并验收（[计划书](../docs/plans/2026-11-12-ctf-teaching-mode.md)）。
数据层（`kb_nodes`/`kb_edges`/`kb_packs`/`kb_steps`/`kb_pack_nodes`）、轨迹提取与审阅 API、
题目详情 4 tab、知识库图与节点详情、Obsidian 导出（`obsidian-note/`，gitignored）与离线
`graph.html` 均已实测。P4 完成 3 道 DVWA Web 题（#2382–2384，探针 9/9 通过）与 3 个已发布
pack（5–7）；节点 P/R 1.0、边 P 0.857–0.889、证据 100%。导出 69 Markdown + 1 HTML，
0 断链/0 硬秘密；离线图节点点击展开与 kind 过滤已浏览器实测。

**2026-11-13 知识包 v2 writeup 模板**：`kb_packs.report` 与 `kb_steps` 的
goal/command/log_full/log_truncated/log_findings/decision 已落地；Pass A 升级为
`kb-extract-v2`，命令与日志由 `activity` 原文快照，findings 行做确定性校验，发布闸门
逐字段扫描；前端实验报告概览 + 步骤 writeup 卡、Obsidian v2 导出与 v1 旧包回退均已实现。
E2E（隔离库 `artex_e2e`）：DVWA #2384 生成 v4（12 步）并发布；导出 70 文件，真实 flag 与
拆分 flag 扫描 0 命中，v1 旧格式保留；`db` 全量（全新库 `artex_test_t9`）与目标 `server`
测试、`tsc --noEmit` 通过。后续可复验：v2 bundle 的移动端布局、v3 prompt 版本升级时的闸门 key。

**2026-11-13 周改进执行**（plans 001–004）：

- 测试库隔离：新增 `db.TestDSN()`，所有测试入口改走它；库名不含 `test`/`e2e` 时整体跳过
  （`ARTEX_ALLOW_DEV_DB_TESTS=1` 可强制放行）。`db` 全量在全新临时库通过（跑完即删）。
- 发布闸门版本键：`kbWriteupGateRequired()` 让 v2+ 都受 writeup 闸门约束，未知版本 fail-closed；
  v3 与自定义版本新增回归测试。
- 进程内探针：`server/run_probe.go` 注入 CTF worker，复用 `runCheckpoint`；指导模式不回显
  observed；6 个定向用例通过（含 flag 哈希不泄漏）。solver 不再需要 `jwt.key` 换 token。
- LLM 复核通道：`POST /api/tasks/{id}/diagnosis/review` 仅处理 `unknown`，citation 必须命中
  轨迹活动 id，输出不落库、不进 CCI；详情页 `unknown` 时显示复核按钮。
- 验证：`go test ./db/`（全新库）通过；`go test ./agent/` 仅剩上游遗留失败
  `TestGraphOverviewExpandsAssociatedCompanyScope`；`go test ./server/` 定向用例全绿，
  全量仍有 6 个 Windows 环境相关失败（`TestSkillRelPath` 路径分隔符、evidence 临时目录
  `Access denied` 等），与四个改动无关；`tsc --noEmit` 通过；biome 仅剩仓库既有的 CRLF
  格式基线与既有 lint 警告。

## 本地开发环境（2026-11-10）

- Go 1.26.3 安装在 `C:\Tools\go`，用户 PATH 已加入 `C:\Tools\go\bin`；`go env GOPROXY=https://goproxy.cn,direct`。
- 日常启动：`./dev.sh` → 后端 `:9787`、流量代理 `:9788`、前端 `http://localhost:5174`。
- 后端热重载用 air v1.67.4（`C:\Users\MECHREVO\go\bin\air.exe`，配置 `.air.toml`）：保存 `.go` 自动重编译并重启；air 缺失时 dev.sh 退回 `go run`。
- 前端 `next dev` 保存即 HMR。
- 数据库：`ctftutor-postgres` 容器（`127.0.0.1:5433`）；本地 `config.json`（gitignored）指向它。
- 应用容器 `ctftutor` 已停止封存（原 9000）；验收/演示时用 `scripts/start.sh` 重新拉起。
- 数据库历史已备份到 `data/pg-backup-2026-11-10.sql`（pg_dump 纯 SQL）。
- 2026-11-10 实测后端热重载：`touch cmd/artex/main.go` 后 3s 内后端 PID 变化，`/api/health` 仍 200。

## 已完成

| 阶段 | 内容 | 验证 |
|---|---|---|
| A | tasks 三列 / assets 枚举扩 / challenge_files / users + 迁移 / JWT 多用户 / owner 过滤 / 前端题目视图与 CTF 导航 | `go test ./db/ ./server/` 绿；旧库 CHECK 由 `DO $$` 重建成功 |
| B | `probe/` 五类探针 + `AllowedTarget` / probe_results / checkpoint 落 fact / flag 必须过探针 | `go test ./probe/` 全绿；空操作全红、`touch` 空文件仍红、同状态三次一致 |
| C | coach agent（role+提示词+工具）/ hint gate（跳级 409、预算耗尽、L4 需确认）/ dry-run | `go test ./agent/ ./server/` 绿；执行类被模拟、读类与写图类照常 |
| D | `score/` CCI / `coach/` 四分类 + SM-2 / kb 40 节点 17 前置 / 复盘一页四格 / notify 提醒 / shortest_path 推导 | 单测覆盖单调性、两次分数差 0、顺序错乱判 R |
| E | 两段式导入（CTFd + ChallengeCard）/ 三角色选手管理 / 6 赛道 playbook / 批次导出 | 导入解析与赛道归一化单测绿 |
| 补充 | `traffic/` 接入出站 `ScopeGuard`（§9.2 第二半） | `TestScopeGuardDefaultAllows` 绿；默认 nil 不改变渗透行为 |
| 补充 | B5 flag 类 finding 强制引用探针（solve/coach 均生效） | `TestFlagFindingRequiresProbeEvidence` 绿 |
| 补充 | D2 校准接口 `POST /api/score/calibrate`、D6 复习题推荐 `GET /api/review/recommend` | `TestRecommendExcludesJustDone` 绿 |
| 前端 | 题库表格化：搜索/赛道/难度/模式/状态筛选，7 列表头排序（localStorage 记忆），单条删除（复用清理选项），批量导入改弹窗；列表 DTO 补 `challenge_difficulty` | `tsc --noEmit`、`biome check` 改动文件 0 错误；浏览器实测排序/筛选/刷新记忆/导入预览/建题→删除闭环 |
| CTF 教学 P0–P3 | `db/kb*.go` 数据层；`server/kb_api.go` 审阅/发布；`server/kb_export.go` 导出与 zip；`web/.../ctf/knowledge` 图与详情、详情页解题演示/知识图 tab | `go test ./server/` 导出用例绿、`go vet` 干净；真实库 2 published pack/49 节点/19 边；导出 55 文件 0 秘密残留；五页 headless Edge 渲染通过 |
| CTF 教学 P4 | 3 道 DVWA 题（#2382–2384）、gold 标注、`scripts/kb_metrics.mjs`、导出交互补强 | 9/9 探针 `pass=true`；pack 5–7 已发布，节点 P/R 1.0、边 P 0.857–0.889、证据 100%；导出 69 Markdown + 1 HTML、0 断链/0 硬秘密；浏览器实测点击展开/kind 过滤、无 console error |
| checkpoint 验证方式 | `db.ChallengeCard.VerifyMode` + `server/submit_flag.go`；建题/编辑选择器与详情页人工提交框；新增 8 个 Go 测试 | `go test ./server/ -run 'VerifyMode\|SubmitFlag\|ManualFlag'` 绿（人工请求体场景先 RED 后 GREEN）；`tsc --noEmit` 通过；浏览器实测 manual 默认、coach 隐藏、auto 注入提示、编辑弹窗回显与人工提交框渲染 |
| 题目设置页 | `web/.../detail/page.tsx` 的 `ChallengeSettingsPanel`；`server/challenge_api.go` 的 `deleteCheckpoint` + `db.DeleteCheckpoint/DeleteProbeResults`；`TestDeleteCheckpointHTTP` | `go test ./server/ -run 'TestDeleteCheckpointHTTP'` 先 RED 后 GREEN（独立库）；`tsc --noEmit`、biome 0 错误；浏览器实测 2739 设置页保存 flag、`flag_match` 提交通过、删除入口渲染 |

## 验证基线

- 构建：`golang:1.26` 容器内 `go build ./...` 通过；`-tags embedui` 单二进制 51.8 MB。
- 纯逻辑包（无外部依赖）全绿：`probe` `score` `coach` `report` `traffic`。
- Windows 本机（2026-11-10）：`go build ./...` 通过；`probe.TestProbeRejectsPathTraversal` 失败（`/etc/passwd` 在 Windows 下 `filepath.IsAbs` 为 false，未记录 error；实际路径未越界），其余纯逻辑包绿。Linux/Docker 基线不受影响。
- `./server/` **单包**在全新库上 `exit=0`（已修 TestMain 的 schema 引导顺序）。
- 已知限制：多个含库的包**并行**跑（`go test ./server/ ./db/ ./agent/`）会互相污染共享
  测试库，导致个别用例失败。**pristine 上游同样复现**（实测 `server`/`agent` 各一例），
  不是本次改造引入。要得到可信结论：一次跑一个包，或每次都换新库。
- 上游遗留失败：`agent.TestGraphOverviewExpandsAssociatedCompanyScope` 在 pristine 上游
  同样失败。

## 已完成的前端与实机验收（本轮补做）

- `tsc --noEmit` 通过；`biome check` 对新增文件零错误零警告。
- `NEXT_EXPORT=1 next build` 成功，`out/ctf/{challenges,challenges/detail,review,students}` 全部生成。
- 单二进制（`-tags embedui`，51.8 MB）启动真实服务，跑通：登录 → `/api/auth/me` →
  题库导入 preview/commit → checkpoint 列表 → 探针（先红后绿）→ CCI 评分 → 卡点诊断 →
  复盘报告 → `auth/me` → 用户概览。指导模式下探针 observed 确认被替换为占位文案。
- 静态导出不支持动态路由，题目详情改用 `?id=`（与 findings 详情一致）。

## 未完成 / 已知边界

- 2026-11-12 事故：用开发库跑完整 `./server/` 套件时，`chat_llm_resolve_test` 的旧逻辑会
  清空 `llm_profiles`（OpenCode 配置被删）。已改为「表非空则跳过」，并修正 `m.Close()`
  早于 `t.Cleanup` 导致测试 profile 残留。
- 测试库隔离：测试入口已统一走 `db.TestDSN()`，库名不含 `test`/`e2e` 时整体跳过；仍需把
  `ARTEX_PG_DSN` 指向独立库（如 `artex_test`）。开发库仍残留测试 companies / pack 2/3 待清理。
- `shortest_path` 自动推导目前按「checkpoint 数」给下界，不是真正的最短路径求解；
  人工确认流程已留字段 `shortest_path_source=derived`。
- 全量 `go test ./...` 仍有一个上游遗留失败（`agent.TestGraphOverviewExpandsAssociatedCompanyScope`，
  在 pristine 上游同样失败）与一个跨包 `TempDir` 清理竞态（`./server/` 单包运行 exit=0）。
- Windows 本机全量 `./server/` 另有 6 个环境相关失败：`TestSkillRelPath`（路径分隔符期望 `/`）
  与 evidence 临时目录 `Access denied`（文件复制被占用/权限），与周改进改动无关。
- G1/G2 通用三题（web/crypto/rev）的端到端仍未造；P4 的三道 Web 题已用 DVWA 包装完成。
- 开发库残留测试 pack 2/3 与测试节点，会被导出到 `obsidian-note/`；应隔离测试库或清理。
- pack 6 有 1 条已知误报边（`ctf-artifact-persistence→command-injection prereq`）；边 P 仍达标。
- 安全边界：solver 已可用进程内 `run_probe`，不必再读 `jwt.key`；但 SDK `Read`/`Bash` 仍能
  访问 `data/`、`config.json`、`.env`，凭证文件读取限制仍待做。

## 下一步建议

1. 清理开发库残留的测试 pack/节点与测试 companies，避免污染导出。
2. 收紧 solver 凭证边界：禁止 worker 的 `Read`/`Bash` 访问 `jwt.key`/`.env`/`config.json`；
   探针已走进程内 `run_probe`，具备收紧前提。
3. 前端交互细节复验：复盘导出下载、题目设置页删除 checkpoint（真实点击一次）；
   以及 `unknown` 卡点的 LLM 复核按钮真实点击。
4. 继续执行 `plans/008`（checkpoint 历史一致性）与 `plans/010`（KB PATCH 数据丢失），
   再按策略决定 `plans/009`（鉴权/密码规则）；未计划的高危项与前端剩余项见 `plans/README.md`。

## 实跑验收记录（2026-11-09，真实二进制 + 真实 PG）

环境：`golang:1.26` 容器内 `-tags embedui` 单二进制，端口 18792，PG 16 实例，全新库。

### 造出的三道真题（均可被参考答案解出）

| 题 | 赛道 | checkpoint | 参考解 |
|---|---|---|---|
| web-nested-b64 | misc | file_exists + output_matches + flag_match | 三层 Base64 解码 |
| crypto-rsa-low | crypto | output_matches + flag_match | 整数开立方（e=3, m³<n） |
| rev-checkflag | reverse | predicate + flag_match | `in[i]^0x5A^((i*7)&0xFF)` 逆变换 |

### 验收结论（每条都有实际输出佐证）

- **P2 探针**：空操作 7 个 checkpoint 全红；`touch` 0 字节文件仍红；flag 形态正确但值错仍红；参考答案三题全绿；同状态跑 3 次结果完全一致；`port_open` 对 `8.8.8.8` 拒绝、对回环放行。
- **P1 指导模式**：跳级 409 且 `missing` 精确；未绑 unlocks 400；L4 未确认 409；预算用尽后 409；CCI 封顶 40 生效；coach 模式探针 `observed` 被替换为占位。
- **P3/P4 评分诊断**：同轨迹两次 CCI 差 = 0；有命中 C 上升；hint 用满封顶；三锚点 18.33 < 62.67 < 100 单调；诊断与复盘均含「依据：轨迹第 N 行」；复盘一页四格齐全；薄弱点 `rsa-common-modulus 1/1 refs=2:c2` 可追溯。
- **多用户隔离**：trainee 访问他人 task 的 4 个接口全 404，任务列表为空；coach 只见被指派学员；trainee 建用户/改角色 403；`solve_script` 附件对 trainee 不可见不可下载，owner 可见。
- **前端**：浏览器真实登录（trainee 与 owner 均可）、题库页显示 `mode · 赛道`、详情页点「跑探针」出现「✓ c1 已通过」、点 L1 出现「已释放 L1」且 L1 转禁用/L2 转可用、复习页薄弱点、选手页进度表（平均 CCI 92）。

### 实跑中发现并修复的 5 个真实缺陷

1. `commitChallengeImport` 用 `CreateTaskWithOptions(ch.Name, ...)` 把题名塞进 description，且失败留孤儿任务 → 改用 `Name` 选项 + 失败回滚。
2. 登录页硬编码 `api.login("ARTEX", ...)` 且用户名框 readonly → 多用户无法登录，改为可编辑输入。
3. `/setup` 无用户名字段 → 首个 owner 永远叫 ARTEX，补输入框。
4. `weaknessTop` owner 视角只查自己名下任务 → 改用全量列表（含代建/指派给学员的题）。
5. 题库页赛道显示「未分类」→ DTO 未暴露 `challenge_card.category`，新增 `challenge_category` 字段。
6. 详情页 hint 按钮在 checkpoint 全绿时不绑 unlocks → 后端 400，改为回退绑 flag。
