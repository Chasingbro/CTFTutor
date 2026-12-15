# 架构与实现落点

> 状态型文档：写「现在是什么」。能力 → 文件的对照表由 [../AGENTS.md](../AGENTS.md) 下沉至此，
> 每次实现收尾同步刷新。设计依据仍是 [CTF-Tutor-计划书](../CTF-Tutor-计划书.md) 与 [plans/](plans/) 各设计稿。
>
> 最后更新：2026-12-12

## 包职责速览

| 包 | 职责 | 关键约束 |
|---|---|---|
| `db/` | 持久化、账本、幂等与状态迁移 | 启动幂等重跑 `schema.sql`；改 CHECK 走 `DO $$` 条件重建 |
| `server/` | HTTP 路由、业务编排、权限与脱敏 | 写路由 owner-only；越权一律 404 |
| `agent/` | worker / planner 循环、prompt 目录 | `mode='coach'` 时执行类工具转 dry-run |
| `probe/` | 确定性裁决（五类探针 + `AllowedTarget`） | 唯一裁决入口，LLM 不得自证 |
| `score/` | CCI 评分 | 纯函数，同输入必同输出 |
| `coach/` | 卡点诊断 + SM-2 | 规则先行；LLM 只复核措辞且必须引用 `activity.id` |
| `report/` | writeup / 复盘 | 复盘严格一页四格 |
| `platform/` | 出站 CTF 平台（D2）+ 凭据加密 + 网关 + 对齐 + VPN 出口（`vpn/`）+ Arena attempt/solver 面（`arena/`、`solver/`） | 凭据字段 `json:"-"`；出站全过 `gateway` |
| `agenthub/` | 出站线上 agent 平台（会话/派题/模板适配） | flag 只由本地 `flag_match` 裁决 |
| `web/` | Next.js 16 前端，静态导出 | `_next/` 靠 `go:embed all:` 前缀内嵌 |
| `skills/` | 六个赛道 playbook | 绑定 worker/planner/coach |

## 能力 → 落点对照

| 能力 | 落点 | 说明 |
|---|---|---|
| 多用户 + 三角色 | `db/users.go`、`server/auth.go`、`server/users.go` | JWT subject=userID + role claim；旧单管理员自动迁移为 id=1 的 owner |
| 数据归属过滤 | `server/users.go` 的 `scopeOwnerIDs` / `canAccessTask` | 越权一律 404，避免探测任务是否存在 |
| 确定性探针 | `probe/`（五类探针 + `AllowedTarget`） | 唯一裁决入口；`flag_match` 比哈希不比明文 |
| 评分 CCI | `score/` | 纯函数，同输入必然同输出 |
| 卡点诊断 + SM-2 | `coach/` | 规则先行；LLM 只复核措辞且必须引用 `activity.id` |
| hint ladder 闸门 | `server/hint_gate.go` | 跳级 / 预算耗尽 / L4 未确认均回 409 |
| dry-run | `agent/dryrun.go` + `agent/worker.go` | `mode='coach'` 时执行类工具转模拟，读类与写图类照常 |
| 教练 agent | `db/db.go` 种子 + `agent/promptcatalog.go` | role=`coach`，只绑 `add_hint` / `graph_overview` |
| CTF 运行纪律与反向证伪 | `agent/critic.go`、`agent/worker.go` | 仅内置 worker / solve 模式；3 次连续失败触发一次提醒；设置键 `ctf_critic_enabled` 默认开，单次运行最多 2 次 |
| 知识节点与复习 | `db/kb.go`、`db/kb_seed.go`、`server/review_api.go` | 40 个内置节点、17 条前置边 |
| 知识包管线 | `server/kb_extract.go`、`server/kb_api.go`、`server/kb_export.go`、`scripts/kb_metrics.mjs` | 轨迹→提取→审阅发布→Obsidian/HTML 导出；指标门槛见计划书 §14.2；本机发布记录见历史快照 |
| writeup / 复盘 | `report/ctf.go` | 复盘严格一页四格 |
| 两段式导入 | `server/challenge_import.go` | preview 只解析，commit 才写库 |
| 统一题库workspace与填题助手 | `db/challenge_drafts.go`、`server/challenge_draft*.go`、`server/draft_vision.go`、`web/src/components/ctf/` | 手动/平台来源共用版本化草稿；文字/图片提案经确认应用；无副作用预览、原子建题冻结、显式指派与题目执行区 |
| 赛道 playbook | `skills/ctf-*/SKILL.md` | 六个赛道，绑定 worker/planner/coach |
| 前端入口 | `web/src/app/(main)/ctf/` | 题库（表格/筛选/排序/删除/导入弹窗）/ 题目详情；复习与选手页已移除，后端 API 保留 |
| 题目设置页 | `web/.../ctf/challenges/detail/page.tsx` | 详情页「题目设置」tab（仅管理者）：元数据、重设 flag（自动同步 `flag_match`）、checkpoint 列表与删除、验证方式；任意任务状态可用 |
| 题目录入与派发 | `server/challenge_card_api.go`、`server/challenge_dispatch.go` | `defer_start` + `POST /tasks/{id}/start`；远程靶机必须 `target_authorized` 并登记精确 host |
| 教练提示生成 | `server/hint_generate.go` | 教练 agent 生成 + hint gate 闸门；输出含 flag 直接拒绝 |
| CTF 权限脱敏 | `server/challenge_redact.go` | 学员看不到 probe 原文 / flag 哈希 / 探针 observed；scope 与附件写操作仅管理者 |
| checkpoint 验证方式 | `server/challenge_card_api.go`、`server/submit_flag.go` | `verify_mode=manual/auto`（仅 solve 允许 auto）；派发或首跑后冻结；auto 给 worker 注入 `submit_flag`，人工提交走 `POST /probes/{id}/run {value}` |
| checkpoint 单条删除 | `server/challenge_api.go` 的 `deleteCheckpoint`、`db/challenges.go` | `DELETE /api/tasks/{id}/checkpoints/{cp}`；同时清该探针历史并回写 `checkpoint_total` |
| 进程内探针工具 | `server/run_probe.go`、`server/task_llm.go` | CTF 任务的 worker 直接调用 `run_probe`（复用 `runCheckpoint`）；指导模式不回显 observed；solver 不再需要读 `jwt.key` |
| LLM 复核通道 | `server/diagnosis_review.go`、`server/users.go` | `POST /api/tasks/{id}/diagnosis/review`；仅 `unknown` 可调用，citation 必须命中轨迹活动 id，输出不落库、不进 CCI |
| CTF2 双向接入 | `platform/`、`server/platform_api.go`、`server/mcp_server.go`、`db/platform*.go` | D2 spec：账号/凭据（PG 密文+主密钥）、7 表对齐账本、提交状态机（人工确认）、入站 5 只读 MCP 工具；开关 `platform.enabled` 等 4 键（settings 直读） |
| 线上 agent 平台枢纽 | `agenthub/`、`server/agenthub_*.go`、`db/agenthub.go` | 4 张表（连接/会话/回合/流水）+ 三种 API adapter（openai-chat / anthropic / http-template）+ LLM 一句话 suggest；全局抽屉与 `/ctf/agent-hub` 管理页 |
| CLI 智能体（claude/pi/custom） | `agenthub/cli/`、`server/agenthub_spawn.go`、`server/agenthub_dispatch.go` | 六值 adapter_kind（含 `pi-cli`）；argv 直构 spawn（Windows taskkill `/T` 杀进程树）；Claude stream-json / pi JSONL 分流解析进 `agent_session_turns`；pi 用运行专属 `PI_CODING_AGENT_DIR` 与工作目录 `.pi/mcp.json`，stderr 独立限量脱敏；workdir 默认 `data/agent-work/sess-*`（不得等于 taskProbeDir） |
| CLI 进程树终止 | `server/agenthub_process_unix.go`、`server/agenthub_process_windows.go`、`server/agenthub_spawn.go` | unix 每次 CLI 独立进程组并补杀脱组后代；Windows 保留 `taskkill /T` 整棵树语义；父进程退出、取消、超时与服务关闭都走同一收尾，Wait/OnExit 幂等 |
| 评测挂接顺序 | `server/evaluation.go`、`db/evaluation.go` | 先登记可追踪运行再 spawn，取消/批次截止后不再启动新运行；挂接零行或启动前检查失败即完整结算，重启回收旧租约（未过期与已过期都归 interrupted） |
| 运行租约与统一启动闸门 | `db/agent_lease.go`、`server/agenthub_dispatch.go`、`server/challenge_dispatch.go` | 一次 CLI 执行 = 一个 session；`AdmitCLIRun` 锁任务行并检查内置/CLI 互斥；owner+epoch 守卫终态/续租/证据写入；`submit_flag` 命中已 done 的会话可继续任务结算；启动即回收过期租约为 interrupted |
| 历史任务永久退役 | `db/schema.sql`、`db/task_archives_restore.go`、`db/tasks.go`、`server/manager.go` | 退役模式迁移与旧快照恢复写入 `tasks.execution_retired_at`；统一任务准入与持久队列/Manager 入队均拒绝已标记任务，恢复存档时保留标记；普通 solve/coach 不受影响 |
| 隔离执行环境账本（U1） | `db/execution_environments.go`、`server/execution_backend.go` | session+epoch 幂等环境预留、manager owner fencing、用户归属隐藏、资源预算与策略摘要；cleanup_failed 按 backend 熔断；仅合同与账本，尚无真实后端或派发接线，见[任务卡](../tasks/2026-11-20-isolated-execution/card.md) |
| 隔离执行器（U2–U6a） | `cmd/ctftutor-executor/`、`executor/`、策略文件 `deploy/executor/`、平台端点 `server/isolated_run_*.go` | 受信管理器是唯一持有 Docker/Hyper-V 权限的进程；每运行一容器或一台临时 Hyper-V VM；Worker 只拿单运行能力，不拿设备 token/DSN/宿主路径；平台只登记 session+环境+一次性授权，未登记后端一律拒绝且不回退宿主；cleanup 证据前不得 closed。**可信宿主边界之外的结论仅适用于 container/linux_vm**，Windows 连接器仍是可信模式。容器客户端路径：`executor/container_worker.go` 按受信配置选 `deploy/executor/client-wrapper.mjs`（缺省仍 fixture），`executor/client_runtime.go` 固定配置目录/共享网络/模型端点；wrapper 只经回环中继转发五个固定工具；VM 客户端路径：`executor/vm_client_runtime.go` 与 `executor/vm_ssh.go` 在 U10 VM 上把受信 bundle 上传到 `/usr/local/lib/ctftutor/client.tar.gz` 并以固定 wrapper 命令运行，网络只额外放行 guest→宿主 TCP/3425（`set-run-vm-network.ps1 -ModelForwardPort 3425`），上传/解包失败即整轮销毁 |
| 统一解题协作（planner_worker，U1–U7） | `db/collaborative_runs.go`、`db/exploration.go`、`db/worker_assignments.go`、`db/worker_records.go`、`db/run_model_calls.go`、`server/solve_run_admission.go`、`server/worker_collaboration.go`、`server/mcp_worker.go`、`server/worker_model_relay.go`、`server/collaborative_engine.go`、`server/remote_work_control.go`、`server/planner_budget.go`、`server/collaborative_run_api.go`、`worker/`、`cmd/ctftutor-worker/`、`executor/worker_transport.go`、`executor/builtin_worker_runtime.go`、`web/src/components/ctf/solve-*.tsx` | 两策略共享运行服务：`planner_worker`（平台 planner-only + 隔离 guest 完整 LLM worker）与 `direct_cli`。平台 DB 权威，guest 经 aud=mcp_worker MCP 九工具领取/回写、aud=worker_model 中继调模型（原始 key 留平台）；每次协作 planner 运行派生固定绑定 `(sessionID, planningOwner, epoch)` 不可变身份的私有 `ExplorationStore`/`Planner`/`RemoteWorkControl` 句柄，图/证据/范围写入与远程控制同事务校验发起运行规划租约（不污染共享 `Task.Store`）；领取行锁+代次+operation 幂等+取消收敛 fencing；flag/checkpoint 由外部确定性探针裁决；逐 attempt 预算预留/结算/宽限回收；guest 经 KTD6 stdio 帧管道（控制帧优先车道）无 HTTP 出站、db-free；协作 planner 禁宿主执行工具（KTD8）。验收见 [checkpoint](checkpoints/unified-planner-worker-acceptance.md) |
| 固定评测集 | `db/evaluation.go`、`server/evaluation.go`、`web/.../ctf/evaluations/page.tsx` | `evaluation_batches/items/attempts` 三表；创建即冻结模板快照；每次尝试原子 claim 后另建 task/session，不复制历史证据；批次/单题时限、并发 1–3、尝试上限 1–2；启动/取消/继续显式操作；隔离运行取消/超时经 requestExecutorRunStop 交执行器停 guest；批次的 `strategy/role_snapshot/budget/worker_limit` 在建批时冻结，planner_worker 尝试经公共启动段进协作环境并激活 planner |
| 题目统计与个人复盘资料 | `db/study_stats.go`、`db/schema.sql`、`server/study.go`、`web/src/components/ctf/study-panel.tsx` | 逐题计时、未归属记录单列、本人 90 天历史与逐条审核保存。无人评测窗口和档案共用 `study-board-field.tsx`。跨平台题单归类复用 study_records.settings.board，由 `server/benchmark_profile_api.go` 在创建事务中写入。总览通过 `GET /api/study-records?task={id}` 仅读取当前任务，和题目统计共用冻结确认。题目档案和问题记录由 `db/study_records.go`、`server/study_records.go`、`web/src/components/ctf/study-history.tsx` 提供。复用报告和任务归属、提案决策，资料仅保存为个人文本。详见[统计与审核](plans/2026-12-15-study-stats-review.md)。 |
| 运行质量复盘 | `db/runtime_quality.go`、`server/task_runtime_retro.go`、`web/src/components/ctf/retro-quality.tsx` | GET /api/runtime-retros/{id}/quality 同时校验报告与当前任务归属。只读角色事件元数据，前端与离线报告复用 `runtime-quality.mjs` 和 `quality-report.mjs`。范围及验证见[运行质量计划](plans/2026-12-14-runtime-quality-s1-s6.md)。 |
| 评测观测与版本记录 | `scripts/eval-observation.mjs`、`scripts/eval-bench.mjs`、`server/budget_provider.go`、`server/worker_model_relay.go`、`db/evaluation_metrics.go` | 沿用评测批次、结算账本与指标卡。CLI 和网页共用 `web/src/lib/evaluation-review.mjs`，`evaluation-review.tsx` 在浏览器本地完成文件对比与独立标注。内置 Norma 压缩器传递本地摘要计数，跨进程不推断。范围与只读检查见[测前计划](plans/2026-12-14-tsecbench-v1-readiness.md)。 |
| Benchmark 与技能沉淀 | `db/evaluation_metrics.go`、`db/skill_proposals.go`、`server/evaluation_metrics_api.go`、`server/evaluation_retro.go`、`server/retro*.go`、`scripts/eval-corpus.mjs`、`scripts/eval-bench.mjs`、`scripts/skill-apply.mjs`、`web/src/components/ctf/evaluation-*.tsx` | 指标（解题率/耗时/token，direct_cli 显式 n/a）、preflight 模板校验、两组批次对齐对比；retro 用独立 reviewer profile（与解题 profile 相同或缺配置即拒）产出结构化 finding，确定性门禁（证据≥2/skill 存在/追加≤20 行/脱敏/越权/去重）通过后由宿主脚本备份并追加 `skills/`，自动跑「失败子集+holdout」验证，不达标回滚；提案账本 `skill_proposals` owner 404；`auto_skill_apply` 默认关 |
| 建题字段约束 | `server/challenge_drafts.go`、`web/src/components/ctf/challenge-form-fields.tsx` | `GET /api/ctf/drafts/field-rules` 单一来源；必填标记与本地前置校验复用同一规则；未解析成功的 probe 编辑阻止预览/提交 |
| 隔离 runner | `deploy/runner/`、`scripts/build-runner-release.sh`、`scripts/check-runner-release.mjs`、`scripts/verify-runner-release.mjs` | 单一构建入口按源码 SHA 出四镜像并写清单（源码提交、镜像 ID/标签、CLI 版本、编排摘要）；独立 compose project（internal 网络 + 精确 `host:port` 允许列表 + 单端口模型转发）；入口只复制四个声明文件，pi 登录态由 `CTF_PI_CONFIG_SEED` 显式播种。用法见 `deploy/runner/README.md` |
| 入站 MCP server | `server/mcp_agent.go` | `POST /mcp` 手写 JSON-RPC 子集；会话级令牌（内存、24h、绑 session→task、连接禁用/会话终态即失效）；七工具：brief/scope/probe/submit_flag/report_progress/extend_env/get_attachment |
| LLM 一句话找题 | `server/platform_suggest_challenge.go` | 真实题库清单（≤500）喂 LLM → `FilterSuggestCandidates` 白名单防幻觉 → 空结果合法；`POST /api/platform/challenges/suggest` |
| 平台适配层框架 | `platform/tpl`、`platform/spec`、`platform/ctf2adapt`、`db/platform_adapter.go`、`server/platform_adapter_{api,client,suggest}.go`、`web/.../ctf/platform/adapter-workbench.tsx` | 数据驱动 spec + 五预设 + 证据闸门 + 生成式接入；开关 `platform.adapters_enabled`（关闭时整组路由 404） |
| VPN 连接层 | `platform/vpn/`、`server/vpn.go`、`server/vpn_host.go`、`server/vpn_lifecycle.go`、`server/platform_vpn_api.go`、`db/platform_vpn.go`、`deploy/vpn-sidecar/` | 每账号独立 netns sidecar（wg/openvpn + SOCKS5）；host 兜底外部管理、独占激活；双层白名单、三闸门不动；refcount/idle/退避重连，事件进 `platform_runs`；接线与靶场见 deploy.md |
| 探针与出站代理 | `probe/netinject.go`、`server/challenge_api.go`、`traffic/traffic.go` | 保留 VPN 选路和范围裁决；代理不再录制请求或响应。不把代理选路视为任务授权 |
| 工具调用安全 | `intercept/`、`guard/`、`server/intercept.go`、`db/intercept.go` | 保留危险命令规则与人工审批；全局/任务级资产拦截及模板规则快照已拆除 |
| 任务内发现 | `server/server.go`、`db/findings.go` | 列表要求任务上下文；详情、溯源和修改按来源任务校验权限。保留观察与历史报告读取，不提供全局检索、报告写入或旧导出 |
| 知识复习提醒 | `server/review_notify.go`、`server/notify_api.go` | 复习提醒使用独立渠道配置；旧漏洞通知队列已移除 |
| Windows 连接器配对与发现 | `cmd/ctftutor-connector/`、`connector/`（client/protocol/identity/discovery）、`db/agent_connectors.go`、`server/agenthub_connectors.go`、`server/agenthub_connector_quicksetup.go` | 设备主动长轮询；短时单次配对 + 本机指纹确认，token 只存 DPAPI；发现只读 PATH/npm 元数据、不执行 cmd 包装器；`/api/agenthub/connectors/*` 走 JWT owner-only，`/api/agenthub/connector/*` 只认设备 token |
| 连接器配置绑定与运行 | `connector/config*.go`、`connector/runner_windows.go`、`connector/mcp_relay.go`、`server/agenthub_connector_runs.go`、`db/agent_connectors.go` | profile→客户端临时副本按能力矩阵裁决；每次运行 `CREATE_SUSPENDED` 先入 Job（kill-on-close、禁 breakaway）再恢复；执行身份用连接器设备，平台按心跳续租、失联 20s 停树；输出 seq 去重、session+epoch 归属；回环 MCP 中继每运行随机密钥；**serve 领取与 `runs/*` 路由接线未完成** |
| 连接器打包与手册 | `scripts/build-windows-connector.sh`、`docs/windows-connector.md` | `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` 交叉编译，清单记源码提交/客户端版本/exe SHA256，不含配置与凭据；操作与故障分类细节归该手册 |
| Arena participant 能力接口与客户端 | `platform/optional.go`、`platform/arena/`、`server/arena_attempt_api.go`、`server/arena_gateway_client.go` | 四个可选能力接口（AttemptClient/EnvironmentClient/AccessProvider/ReportReader）由 server 类型断言启用，不动 `PlatformClient`；typed client wire 全 camelCase，`running` 归一为 active、其余透传；出站整体经 arenaGatewayClient 装饰入网关（op=`arena_*`，`PlatformError` 归类 StatusError、熔断不清零）；create 200 无 id 时按 createdAt 窗口唯一认领，零/多候选报错不猜 |
| Arena attempt 账本与绑定 | `db/arena.go`、`db/schema.sql`（arena_attempts/arena_channels/vpn_connections.arena_attempt_id）、`server/challenge_draft*.go`（来源段） | `ApplyArenaBindings` 单事务原子绑定（`FOR NO KEY UPDATE` 任务行锁）；题卡来源段 `{competition_id, challenge_id, unique_code, attempt_db_id}` 事务内三重身份核验；attempt 窗口按库内时钟判定；平台下发靶场地址自动入 `task_scope`（source=arena-attempt、UI 可见），close 自动收回，空白名单仍只放行回环 |
| Arena attempt API 与 interactive | `server/arena_attempt_api.go`、`server/arena_interactive.go` | attempts CRUD/environment/close/scope-revoke/evaluations/interactive start\|stop 全 owner-only（越权 404/409/422）；interactive stop 锁内绑定校验 + 容器双标签四态探测（Absent 幂等不删 / Match 唯一放行 / Mismatch+Unverifiable 409 拒删）；`DryRunProbe` 保留结构化错误供网关归类；start/close 经 DB advisory lock 串行化 |
| Arena 评测批次融合 | `server/evaluation.go`、`db/evaluation.go` | 批次幂等加 `arena_attempt_id`+`arena_report` 列；入批判据 solve+自动验证+全 checkpoint 已判+已绑 attempt+arena-attempt 范围行；窗口不足/手动 close → blocked；本地撤权失败持久化 cleanup 意图（marker CAS 认领、后登记意图优先、独立于租约存亡），普通批次语义零变化 |
| Arena hosted worker 与 solver 面 | `worker/solver_env.go`、`worker/`（SolverSupervisor、kb_tool.go）、`platform/solver/` | worker 三分支（stdio→arena solver→http，stdio 优先零变化）；solver 环境按平台 bootstrap 校准（`ARENA_SOLVER_BASE_URL` + `BENCHMARK_TOKEN`，题目可选，一容器处理整个 attempt 题单）缺项 exit 2 零出站；逐题 start → files 材料（statement 截断 + handout 落盘，404 容忍） → 解 → submit → close，收尾 finish；多 flag 槽（`matched_flag_index` 宽容解析、`SubmitKind` kind 通道、partial 收尾区分）；镜像内嵌 `skills/` 注册只读 `search_local_kb`（`CoreConfig.ExtraTools`）；model-proxy 优先不回退；solver 面接 `benchmark_scheduler` 三调用点（TSecBench 与 Arena 同接口）；hardening（2026-12-13）：`platform/solver/preset.go` 双预设（cyber-arena/generic）+ `CTF_WORKER_*` 覆盖且不进分流、`ScrubSolverEnv` 启动净化、`submit_flag` 工具与收尾共用 `SubmissionBudget`（409 duplicate 不占也不退额度）、Arena 自有 Start 长超时 + 幂等重试 + 孤儿 reap、boot 有界重试、单题软/硬限与 attempt 总预算、二轮扫尾、判定 reason 四字段容错回灌；A6 `/proc` 残留修复：读配置前 re-exec 自身，敏感变量经 0600 handoff 文件（`CTF_WORKER_ENV_FILE`，读后即删）交接，新进程环境只留非敏感变量（`cmd/ctftutor-worker/solver_reexec_{unix,windows}.go` 按构建标签分流，Windows 退回进程内净化）；剩余残留见契约「安全模型」；第三轮收尾（A7/A8/A9/C5）：`SolverSupervisorConfig` 新增 `BootRetriesSet`（显式 0 不被缺省覆盖）与 `Preset`（零值兜底按实际预设）、`SubmissionBudget.Rollback` 删除、`RunIntent` 抽出 `drainPrompt`（流错误路径保留已产出文本） |
| Arena 网络双通道与前端 | `server/vpn_lifecycle.go`（WG 复用）、`db/arena.go`（arena_channels）、`web/src/app/(main)/ctf/platform/`（arena 面板） | SOCKS5 直连无 sidecar；WireGuard 复用 `vpnSupervisor` 且连接行带 `arena_attempt_id` 部分唯一索引；频道凭据只存 secret_ref（裸文件名 CHECK，无明文）；前端 attempt 面板经 20 步 e2e（含建 attempt/环境启停/评测/scope 收回/重载终态） |

## 构建与检查命令

以下命令从仓库根执行；先确认依赖已安装，不自动安装。开发启动见
[../AGENTS.md](../AGENTS.md)，部署命令须另获执行授权。

```bash
npm --prefix web run check  # 仅 biome，不含类型检查
node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false
node scripts/check-docs.mjs  # 纯读；时效比较可追加 --base SHA

# runner 发布：清单静态门禁 → 清单对实物 → 隔离网络 → 配置复制
node scripts/check-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
node scripts/verify-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
node scripts/verify-runner-network.mjs      # 加 --live 才起本机监听器
node scripts/verify-runner-credentials.mjs  # 只用替身配置与 node:22-bookworm

# Windows 连接器：交叉编译 + 清单（产物在 dist/windows-connector/，不含配置与凭据）
scripts/build-windows-connector.sh
```

TypeScript CLI 不存在时记 `blocked`（依赖前置条件缺失），不能用 biome 替代类型门。

```bash
# 知识包质量对账（pack JSON vs gold；阈值见计划书 §14.2）
node scripts/kb_metrics.mjs --pack <pack.json> --gold <gold.json>

# 前端静态导出（内嵌进二进制用）
cd web && NEXT_EXPORT=1 npm run build:static

# 单二进制编译（必须先导出前端并拷入 server/webui/dist）
CGO_ENABLED=0 go build -tags embedui -o ctftutor ./cmd/ctftutor

# Docker 部署
docker compose up -d
```

Docker 验收/演示另有 `./scripts/start.sh` 一套栈，见 [deploy.md](deploy.md)。

## 验证命令

先在本机私下配置 `CTF_PG_DSN` 指向独立 test/e2e 库；不要打印连接串，不启用开发库强制放行。
测试 Manager 会认领真实任务，禁连开发库。含数据库的包串行执行，或每包独立库。
下面每次只运行一个包；依次对 probe、score、coach、report、db、server 复验，不能用包级 PASS 冒充用例计数。

```bash
# 从仓库根的专用子 shell 执行；日志仅存系统临时目录
(
umask 077
log=$(mktemp "${TMPDIR:-/tmp}/ctftutor-server-test.XXXXXX") || exit 1
trap 'rm -f -- "$log"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
go test -json -count=1 ./server/ > "$log" 2>&1
rc=$?
node -e 'const fs=require("node:fs");const n={pass:0,fail:0,skip:0};let bad=0;for(const l of fs.readFileSync(process.argv[1],"utf8").split(/\r?\n/)){if(!l)continue;try{const e=JSON.parse(l);if(e.Test && e.Action in n)n[e.Action]++}catch{bad++}}console.log({PASS:n.pass,FAIL:n.fail,SKIP:n.skip,nonJsonLines:bad,exit:Number(process.argv[2])})' "$log" "$rc"
# rc 非零即失败；退出子 shell 时删除日志，不能由摘要覆盖原退出码
exit "$rc"
)
```

结束时必须删除临时日志，不展示原始日志；只发布脱敏摘要，不提交日志。必须记录测试退出码和实际 PASS/FAIL/SKIP；PASS=0 或全 SKIP 不算通过。
不可达、认证错误或库名不含 test/e2e 均可能触发 skip，这是已知假绿陷阱。失败需保留对应 commit、平台、
复现条件；新独立库复跑只能作为对照，不能抹去旧失败或把 flaky 写成 passed。
门状态分 `passed/failed/skipped/not_run/blocked`；必需门缺证据仍未完成，替代验证须写清理由。

## 变更历史

- 2026-12-13：hardening 第三轮收尾——A7 显式 `CTF_WORKER_BOOT_RETRIES=0` 不再被兜底补回 3、A8 零值兜底按 `CTF_WORKER_PRESET` 实际预设、A9 删除无人调用的 `SubmissionBudget.Rollback`、C5 `RunIntent` 流错误路径保留已产出文本（`drainPrompt`）；4 条新单测 + 变异验证，三包全绿、`go vet` 无输出。

- 2026-12-13：solver 补 files 读取（宽容解析+落盘）、多 flag 槽（matched_flag_index/kind/partial）、离线知识库（search_local_kb + 镜像嵌 skills/）；详见 docs/arena-image-contract.md「线上实测」。
- 2026-12-13：hardening 收口——双预设 + `CTF_WORKER_*` 覆盖、env 净化、`submit_flag` 工具与共享提交预算、Start 长超时/重试/reap、boot 重试、单题软硬限与 attempt 预算、二轮扫尾、判定 reason 容错；本轮补差集（A3 额度回退缺陷、B1 tsecbench 常量引用、D1 reason 字段容错）与 9 条单测，镜像 `stage-hardening` 本地构建 + 容器冒烟 PASS；契约见 [arena-image-contract.md](arena-image-contract.md)「失控面防护」「安全模型」。
- 2026-12-13：hardening A6——`/proc/<pid>/environ` 泄露修复（re-exec + handoff 文件），容器内实测 token/key 命中数 1 → 0，全链路仍 exit 0；镜像 `stage-hardening` 已按修复重建（未上传）。
- 2026-12-12：Arena solver 模式按平台 agent bootstrap 校准——变量名改为 `ARENA_SOLVER_BASE_URL` / `BENCHMARK_TOKEN`，一容器处理整个 attempt 题单（start → submit → close → finish），补多 flag 槽与环境额度跳过；真实 hosted 运行未验证，契约见 [arena-image-contract.md](arena-image-contract.md)。
- 2026-12-12：Arena participant 接入收尾——新增「Arena participant 能力接口与客户端 / attempt 账本与绑定 / attempt API 与 interactive / 评测批次融合 / hosted worker 与 solver 面 / 网络双通道与前端」六行，`platform/` 包职责补 `arena/`、`solver/` 子包；改动当前都在隔离树 `feat/arena-participant`，未合并主树。
- 2026-12-04：同步渗透遗产拆除后的当前边界：代理只保留受 ScopeGuard 约束的转发，任务内发现按来源任务鉴权，命令拦截与审批保留，全局/任务资产拦截及流量证据入口已移除；历史 `pentest` 任务永久退役。
- 2026-11-20：新增「Windows 连接器配对与发现」「连接器配置绑定与运行」「连接器打包与手册」三行；
  标注运行领取与 `runs/*` 路由接线未完成。操作步骤归 `docs/windows-connector.md`。
- 2026-11-19：隔离 runner 行改按发布清单描述（单一构建入口 + 清单身份 + 独立 compose project）；
  新增「CLI 进程树终止」「评测挂接顺序」两行；补发布清单校验命令。部署细节仍归 `deploy/runner/README.md`。

- 2026-11-18：新增「VPN 连接层」与「探针/traffic VPN 选路」两行；`platform/` 包补 `vpn/` 子包（SOCKS 出口 + 网段工具）。接线与靶场验收步骤归 deploy.md。

- 2026-11-16 从 `AGENTS.md` 的「实现进度与关键落点」下沉建立；补包职责速览、AgentPlatformHub 与
  平台适配层框架两行、假绿陷阱说明；同日再承接 `AGENTS.md` 压缩搬出的构建与检查命令集。
