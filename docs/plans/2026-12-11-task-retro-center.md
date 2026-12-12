# 任务复盘入口、中心与建议治理计划

> 实施者：按下列任务先写失败用例再实现；由主会话收集两轮审查证据并统一提交。

状态：已实施并本地提交 `a4b53b6`（2026-12-12），用户已复验。先接[任务只读审计](2026-12-11-task-audit-agent.md)；没有可验证条目时显示证据不足，不从原始轨迹补齐。下列勾选项未在收口轮逐项回填。

**架构与栈**：Go + PostgreSQL 用独立 API 和不可变事务快照承接三个 Next.js/React 入口；人工采纳和验证写独立状态，不改原报告，不接任何执行入口。

**目标**：暂停或终止后稳定地由人发起复盘，从证据快照走到建议、人工采纳和验证。

- 保留 `server/task_retro.go` 的已结束文档质检复盘，以及 `server/evaluation_retro.go` 的评测批次复盘；新入口不扩大旧证据权限。暂停和终止仅冻结事务内可见的已提交证据，不声称收尾已完全结束。
- [ ] 第二轮：确认入口。任务暂停或终止时，总览给「复盘」按钮，进入与「审计」并列的复盘页签；全部题库表格的赛马快捷按钮换为「复盘」，保留其它赛马入口，支持勾选后预览逐题资格并批量发起；侧栏系统设置新增与知识库并列的「复盘中心」。三处入口共用报告身份。不能复盘时明确原因，不自动恢复任务、不自动触发评测或重跑。
- [ ] 第三轮：确认报告模板与采纳权限。知识库支持概念、经典题面特征、风险面、修复和验证经验的创建与增量修订草稿；Skills 与工具可提出防御性工具脚本集成模板、来源与准入建议。Worker 全程轨迹、具体工具链可靠性、重复上下文/思考步骤、可复用的验证或审计逻辑以及最高层的项目功能优化都只产出建议。对原始意见里的可利用点和路径只记录高层风险及修复方向；不生成可直接用于漏洞利用的路径、脚本或自治执行逻辑，不自动落库或执行建议。
- [ ] 验收：暂停、终止、证据不足、越权、批量部分失败都有确定结果；重复发起同一快照不会生成重复报告；证据、建议、采纳、验证状态分别展示；浏览器核对三入口。任何正式发布、技能写盘、重新运行或模型数据外发单独授权。失败应可重试并明确状态，不承诺模型一定生成有效建议。

## 实施与验收

### 6A：复盘 API 与不可变快照

- [ ] 在 `db/task_runtime_retro*.go`、`server/task_runtime_retro*.go` 和 `db/schema.sql` 新增独立实现，在 `server/server.go` 注册。精确任务 owner（历史未设归属沿用现有约定）；越权与缺失统一 404。只接受持久化已暂停或生命周期终态，不把单个 Work 停止当作任务停止。
- [ ] `GET /api/tasks/{id}/runtime-retro/eligibility` 返回资格和原因；`POST /api/runtime-retros` 接收有界任务 ID 列表，从服务端权限、状态和安全证据组成冻结快照，返回逐项状态与报告 ID。预览不占资格；提交重查。快照以版本、状态及有序证据内容摘要唯一，重复或并发创建得到同一报告，证据变化生成新版本；批量互不回滚。
- [ ] `GET /api/runtime-retros` 只列当前人的报告；`GET /api/runtime-retros/{id}` 读快照与标注；`PATCH /api/runtime-retros/{id}/recommendations/{key}` 只允许人工更新该建议的采纳/验证状态。无证据可冻结为证据不足，不能产生确定诊断。不调用运行器、发布或执行建议；旧文档和评测复盘保持原资格与接口。
- [ ] 测试并发幂等、跨用户、暂停后迟到活动（不改旧报告）、无证据、任务恢复后的提交拒绝、部分失败、非法状态转换。执行 `go test ./db ./server -run 'Test.*RuntimeRetro' -count=1 -v`，核对测试库用例未跳过。

跨端契约：ID 采用十进制字符串。资格为 `{task_id,eligible,reason}`，原因取 `paused|terminal|running|not_found`；批量请求为 `{task_ids:[...]}`（1–25 项），响应 `{results:[{task_id,status,report_id?}]}`，状态取 `created|existing|ineligible|not_found|failed`。列表为 `{reports:[{id,task_id,created_at,evidence_state}]}`。详情在相同基础字段上返回 `task_status`、`evidence:[{evidence_id,event_id,category,count}]`，其中 `event_id` 为任务内事件编号（无对应原始事件时为 `null`），`evidence_id` 为任务内分类标识，`count` 仅统计冻结的观察窗口、`recommendations:[{key,title,action,verification,adoption_state,verification_state}]`；`evidence_state=available|insufficient`。单建议 PATCH 传 `adoption_state` 或 `verification_state`（每次一项）：`pending|adopted|rejected`、`unverified|verified|failed`，必须先采纳才能验证；取消采纳时重置验证，不接受自由文本或执行请求。证据来源以任务内事件编号标识，不读取原始命令。

### 6B：三个入口

- [ ] `web/src/app/(main)/ctf/challenges/detail/page.tsx` 在总览放入口，执行子页签在「审计」旁加「复盘」；`web/src/app/(main)/ctf/challenges/page.tsx` 只替换行内赛马快捷入口，并复用现有勾选。先预览逐题资格，再人工批量发起。保留其他原入口。
- [ ] `web/src/app/(main)/_components/sidebar/app-sidebar.tsx` 在知识库旁挂载 `/system/runtime-retros`；`main-content.tsx` 注册标题。新页和详情共用复盘视图、API 客户端和报告 ID。切换任务时丢弃过期响应，查看和预览不创建报告。
- [ ] 浏览器逐一验证任务已暂停、任务已结束、运行中、缺证据、批量部分成功、旧报告读回、采纳与验证分离。前端从 `web/` 运行 `npx tsc --noEmit` 及对应纯逻辑测试。只用合成案例；如没有安全浏览器验收环境，记录未验证，不以类型检查代替。

### 6C：审计与交付

- [ ] 首轮独立审计权限、契约与回归风险，然后修正；二轮复审修正与异常路径，再补测。独立验证者验收，主会话复核实际 diff、运行文档门禁后只提交本任务，保留并行改动。未授权 push、发布、重启或运行任务。

## 新会话 Prompt

> 在 CTFTutor 读取 `docs/plans/2026-12-11-task-retro-center.md`。先分轮核对任务复盘与评测复盘的既有边界，拍板证据资格、三个入口、报告模板和采纳权限，再按获批范围实现。暂停快照与批量复盘都由人工明确触发；输出仅沉淀防御性知识、工具规范和可验证的改进建议。不生成利用脚本或自治攻击流程，不自动写技能、发起任务或重跑评测。用合成数据验证幂等、越权、部分失败与页面入口；未经明确授权不提交推送、不重启服务。
