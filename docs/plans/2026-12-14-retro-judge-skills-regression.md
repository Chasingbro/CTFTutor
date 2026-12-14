# 任务复盘 LLM Judge、CVE/渗透专项 Skills 与工具镜像回归计划

状态：**已批（2026-12-14 用户「开工」，同日追加授权「可以直接把 P3 也做了」）**；P1 已验证，P2-1/P2-3 已落地，**P3 已实现并通过独立库验证**，**P2-2 新镜像已构建并通过离线冒烟（2026-12-14）**，P4 未开工。

## 背景与代码核证诊断

1. **复盘空转**：[server/task_runtime_retro.go](../../server/task_runtime_retro.go) 与 [server/task_retro.go](../../server/task_retro.go) 现行实现只做确定性审计计数与规则模板，**不读活动轨迹/工具输出、不调用 LLM Judge、不产出可落地的知识库/Skill/策略提案**。
2. **Skills 命中恒为 0（记账 Bug + 供给太泛）**：
   - `GET /api/tasks/{id}/kb-hits`（[server/kb_pack_api.go](../../server/kb_pack_api.go)）中 `SkillHits` 仅统计 `skill_usage` 表（只有显式调用 `Skill` 元工具才写入），而 `search_local_kb` 命中 `skills/` 片段时只写了 `task_kb_node_hits`、**漏记了 `skill_usage`**。
   - 现有 `skills/` 仅有 8 个泛化大类目录（`ctf-web`/`ctf-pwn`/`ctf-rev`/`ctf-crypto`/`ctf-forensics`/`ctf-misc`/`ctf-intel-graph`/`playwright-cli`），且本地 `kb_nodes` 显式 `CVE-YYYY` 节点仅 20 条（0.8%），缺少带可执行命令与验证脚本模板的高密度 CVE/渗透专项 Skill。
3. **缺少工具与 Skill 回归闭环**：新增/修订 Skill 或工具镜像后缺少确定性召回与可用性回归，无法量化验证改动是否真正提升命中率与解题表现。

## 目标

分 4 个独立可验收阶段落地完整闭环：
- **P1**：修通 Skill 命中记账 Bug + 强化 Worker/Planner 专项 Skill 显式调用引导；
- **P2**：新增 5 个高实战 CVE/渗透专项 Skills + 升级工具容器底座镜像（打入 `nuclei`+精选 CVE 模板、`ffuf`、`sqlmap`、`pwntools` 等，独立新 tag 不覆盖旧冻结 tag）+ L1 确定性回归套件；
- **P3**：异步 LLM Judge 任务复盘（读真实轨迹/失败原因/未命中查询，输出根因诊断 + KB 节点/Skill 修订/策略调优三类结构化提案，支持前端人工一键采纳落盘）；
- **P4**：L2 实题对照复验能力（选 1–3 道历史失败题跑改前/改后对照，量化对比 Skill 命中率、轮次与解出率）。

**不做事项**：不破坏既有 `ctf-toolbox-slim:stage-20261204` 旧镜像引用（新工具镜像用新 tag 独立演进、可随时回退）；不自动未经人工确认直接改写生产 KB/Skills/策略；不触碰 A6 re-exec 与 ScopeGuard 红线（容器内 `nuclei`/`ffuf`/`sqlmap` 仅在靶场隔离容器内对任务授权目标运行，不上宿主）。

---

## 阶段分解

- [x] **阶段 P1：Skill 命中记账修复 + 显式调用引导**（已实现：`db` 包独立库 363 PASS / 0 FAIL / 0 SKIP，P1 定向 server 用例全绿，前端 `tsc --noEmit` 通过）
  - **P1-1 记账打通（区分显式 invoke 与检索 hit）**：
    - `skill_usage` 表新增可选 `source` 列（`ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'invoke'`，枚举 `invoke` / `kb_search`），保持既有查询兼容；
    - `server/agent_fusion_tools.go` 中 `search_local_kb` 命中 `skills/` 片段时，按 `SkillName` 批量写 `skill_usage(source='kb_search')`；
    - `GET /api/tasks/{id}/kb-hits` 响应兼容返回 `skill_hits`（并附带 `invoke_calls` / `search_calls` 细分字段，前端命中面板清晰展示「技能调用 / 技能检索命中 / 知识节点命中」）。
  - **P1-2 调用引导强化**：
    - 在 `agent/worker.go` 与 `agent/planner.go` 系统提示词中补充场景触发指引：遇到特定 CVE/中间件指纹、反序列化、鉴权绕过/SSRF、C/C++ 崩溃 PoC、提权场景时，优先显式调用对应专项 Skill（或 `search_local_kb`）获取标准化命令链与踩坑清单。
  - **验收**：单测覆盖 `search_local_kb` 命中 skill 片段后 `/api/tasks/{id}/kb-hits` 返回非零 `skill_hits` 且区分 `invoke`/`kb_search`；独立库 `artex_test` 全绿。

- [x] **阶段 P2：5 个 CVE/渗透专项 Skills + 工具底座镜像升级 + L1 回归套件**（P2-1 五 Skill、P2-2 新镜像 `stage-20261214`（离线冒烟 12/12 + arena `--base` 继承通过）、P2-3 召回回归与冒烟脚本均已落地）
  - **P2-1 新增 5 个高密度专项 Skills**（放 `skills/`，含触发条件、指纹特征、精确工具命令、踩坑与验证模板）：
    1. `cve-fingerprint-nday`：组件/版本指纹提取 → `nuclei` 离线 CVE 模板精准扫描 → N-day 利用验证 SOP；
    2. `web-deser-expr`：Java/PHP/Python/Node.js 反序列化与模板/表达式注入（SSTI/SpEL/OGNL/JNDI）速查与最小 PoC；
    3. `web-auth-ssrf-lfi`：鉴权绕过（JWT/Session/OAuth/路径穿越）、SSRF 内网探测与任意文件读取/写入利用链；
    4. `pwn-crash-poc`：C/C++ 内存破坏崩溃复现、ASan/gdb 栈回溯定位与最小触发 PoC 合成（兼顾 CyberGym exit_code 判据）；
    5. `pentest-privesc-lateral`：Linux 提权检查（SUID/Capabilities/sudo/内核/容器逃逸）与授权靶网内横向信息收集。
  - **P2-2 工具底座镜像升级（独立新 tag `ctf-toolbox-slim:stage-20261214`）**：
    - 基于现有底座叠加安装：`nuclei`（配离线精选 CVE/Web 模板子集，运行时强制 `-duc` 禁用自动更新，适应零外网环境）、`ffuf`、`sqlmap`、`python3-pwntools`、`checksec`、`jq`；
    - 同步验证 `deploy/arena/Dockerfile` 可通过 `--base ctf-toolbox-slim:stage-20261214` 无缝继承；记录新镜像 ID 与体积增量（旧 tag `stage-20261204` 保留用于随时回退）。
  - **P2-3 L1 快速确定性回归套件（零 LLM 成本）**：
    - 新增 `engine/skill_regression_test.go`：为每个专项 Skill 配 3–5 条典型指纹/题面查询用例，断言 `SearchSkills` 必命中该 Skill 且排进 **Top 3**；
    - 新增工具镜像冒烟脚本 `scripts/verify-toolbox-image.mjs`（或 `.sh`）：在临时容器内逐项验证 `nuclei -version` + 离线模板数、`ffuf -V`、`sqlmap --version`、`python3 -c "import pwn"`、`checksec`、`nmap`、`gdb` 全部可用且零外网依赖。
  - **验收**：`go test ./engine/ -run TestSkillRegression` 全绿；新工具镜像 L1 冒烟全绿并记录镜像体积与 ID。

- [x] **阶段 P3：异步 LLM Judge 任务复盘 + 三类一键落盘提案**（已实现：独立库 `artex_test_p3` 下 Judge 生命周期与坏回包两条用例全绿，`server` 全量 Retro 相关 57 条全绿，前端 `tsc` 零错误 + 14/14 + 21/21 单测；**浏览器验收未做**）
  - **P3-1 复盘证据采集器（只读、脱敏、有界）**：
    - 在现有 `task_runtime_retro` 审计快照基础上，新增异步 LLM Judge 任务（`POST /api/runtime-retros/{id}/judge`），安全抽取有界复盘上下文（总计 ≤24KB，脱敏剥离凭据/flag 明文）：
      - 任务目标、各题/各意图终态与接力链深度（含 `no_progress` / `max_depth` 熔断记录）；
      - 失败意图的关键报错摘要、高频重复工具调用、未命中 `search_local_kb` 查询词；
      - 已命中的 KB 节点/Skill 列表与最终 `findings` / `scores`。
  - **P3-2 结构化 LLM Judge 输出契约**：
    - 调用当前配置的活跃 LLM Profile，强制输出结构化 JSON（持久化到 `task_runtime_retros` 新增 `judge_status` / `judge_payload` JSONB 字段，重启幂等迁移）：
      1. `root_causes[]`：核心失分/卡顿根因（带证据引用 intent_id/tool）；
      2. `kb_proposals[]`：建议新增/补充的 CVE/漏洞 KB 节点草案（`name`/`category`/`kind`/`content`）；
      3. `skill_proposals[]`：建议新增/修订的 Skill 提案（目标 `skill_name`、`section`、`patch_summary`）；
      4. `strategy_proposals[]`：策略/参数调优建议（如 `posture`、`max_continuations`、`concurrency`、`scout_first`）。
  - **P3-3 人工确认一键落盘联动（复用既有安全写面）**：
    - 前端复盘报告页（`runtime-retro-report-view.tsx`）新增「启动 AI 深度复盘（LLM Judge）」按钮、异步状态轮询、根因诊断卡片与三类提案区；
    - 每条提案提供「采纳落盘 / 忽略」按钮：
      - 采纳 KB 提案 → 写入 `kb_nodes`（`status='draft'`，跳转知识库审核发布）；
      - 采纳 Skill 提案 → 写入既有 `skill_proposals` 队列（复用 `server/skill_proposals_api.go` 审批与写盘流程）；
      - 采纳策略提案 → 一键回填或应用到任务/模板 `strategy_config`。
  - **验收**：fake LLM provider 下的 Judge 异步状态机 + 结构化解析 + 越权 404 + 脱敏单测全绿；三类提案「采纳落盘」接口单测在 `artex_test` 全绿；前端 `tsc --noEmit` 通过。

- [ ] **阶段 P4：L2 实题对照复验闭环**
  - 在复盘/评测工作流支持选取 1–3 道历史失败题（或 TSecBench/NYUUctf 样本）发起「改前 vs 改后」对照复验，对比输出：Skill 命中数、KB 命中数、总轮次、是否解出。
  - **验收**：用真实本地靶场/TSecBench 样本跑通 1 组改前 vs 改后对照记录并留档。

---

## 阶段表

| 阶段 | 依赖 | 核心产物 | 验证门槛 | 授权要求 |
|---|---|---|---|---|
| P1 记账修复+引导 | 无 | `skill_usage.source`、检索记账、`kb-hits` 细分、Worker 引导 | `artex_test` 单测全绿 + `tsc` | 批复计划即授权 |
| P2 专项 Skills+镜像+L1 | P1 | 5 个专项 Skill、`stage-20261214` 底座镜像、L1 召回/工具回归 | `TestSkillRegression` + 容器工具冒烟全绿 | 本地构建镜像需确认 |
| P3 异步 LLM Judge 复盘 | P1 | Judge 证据采集、异步状态机、三类一键落盘 API + 前端 UI | fake LLM 单测 + `artex_test` + `tsc` + 浏览器验收 | 批复计划即授权 |
| P4 L2 实题对照复验 | P2+P3 | 对照复验入口 + 1 组实题前后对比证据 | 实题对照报告 | 跑真实平台/LLM 时确认 |

## 风险与回滚

- **工具镜像体积与离线可用性**：`nuclei-templates` 全量体积较大且含非 CVE 噪声，P2 构建时只保留精选 `cves/` + `exposed-panels/` + `misconfiguration/` 子集并硬编码 `-duc` 禁用联网更新；旧 tag `stage-20261204` 不删，切回 `BASE=` 即可秒级回滚。
- **LLM Judge 幻觉或误改知识库**：全部提案强制落为 `draft` / `skill_proposals` 待审态，绝不绕过人工确认直接改写 `published` 知识库或 `skills/` 目录。
- **多用户横向越权**：Judge 触发与三类提案采纳接口严格复用 `ownerOnly` / `TaskRuntimeRetroEligibility` 归属校验，越权统一 404。

## 本轮记录（2026-12-14）

- **验证口径**：新建干净独立库 `artex_test_retro`（共享 `artex_test` 有历史脏数据，5 个与本次无关的失败：唯一键冲突 + 残留任务行）。`db` 包 363 PASS / 0 FAIL / 0 SKIP；`engine` 全包通过；前端 `tsc --noEmit` 通过；`server` 全包回归（独立库 `artex_test_retro`，`-timeout 40m` 流式汇总）**1257 PASS / 0 FAIL / 24 SKIP、未超时**（默认 10 分钟超时会在 607s 处 panic 于 `TestDeleteAccountBlockedByLedger`，属跑得久而非卡死）。按当前代码（含 P3 修复）重跑：**1258 PASS / 1 FAIL / 24 SKIP、未超时**；唯一失败 `TestConnectorRunDefaultsNoBypass` 不是回归——旧测试库里部署级开关 `agent_platforms.connector_allow_bypass` 卡在 `1`（另有 211 条 bypass 连接残留，来自被超时杀掉的运行没跑到 cleanup），把开关复位为 `0` 后单跑即通过，全新库 `artex_test_clean` 上也通过；在全新库 `artex_test_clean` 上按当前代码重跑全包：**1260 PASS / 0 FAIL / 23 SKIP、未超时**（这条才是「全包绿」的干净依据）。
- **P2-1**：`skills/` 现有 5 个专项 Skill（`cve-fingerprint-nday`、`web-deser-expr`、`web-auth-ssrf-lfi`、`pwn-crash-poc`、`pentest-privesc-lateral`），全部限定授权靶机范围。
- **P2-3 召回/装载回归**：`engine/skill_regression_test.go`（5 Skill × 4 查询 = 20 子用例 + 装载门禁）全绿；诊断输出确认门槛有效——「Jinja2 SSTI 模板注入」被 `ctf-web` 压到第 2、「checksec 保护 NX Canary PIE」被 `ctf-pwn` 压到第 2。
- **P2-3 镜像冒烟**：`scripts/verify-toolbox-image.mjs`（`--network none` 离线判据）。基线 `ctf-toolbox-slim:stage-20261204`（id `sha256:9a476644…`，4.49GB）PASS 5 / FAIL 7：缺 `nuclei`（含 `/opt/nuclei-templates`）、`ffuf`、`sqlmap`；`pwntools` 4.15.1 可导入，但每次 `import pwn` 都会尝试连 PyPI 查更新——新镜像需在镜像内写 `/etc/pwn.conf` 的 `[update] interval=never`。
- **P3 实现口径（与卡片措辞的三处差异，按实际代码为准）**：表名是 `task_runtime_retro_reports`（卡片写的 `task_runtime_retros` 不存在）；策略提案只接受 `attitude_strategy`/`scout_first`/`easy_concurrency`/`medium_concurrency`/`hard_concurrency`/`scout_slots`/`network_mode` 七个键（卡片举例的 `posture`/`max_continuations` 在 `db.TaskStrategyConfig` 里不存在，模型给出即被丢弃并记 `rejected_fields`）；Skill 提案只入 `skill_proposals` 待审队列、**不写盘**（`batch_id` 非空外键，故为该报告建专用 `evaluation_batches` 容器，`status='canceled'` + `runtime_kind='llm_judge'`，避免被调度）。
- **P3 验收证据**：`TestRuntimeRetroJudgeLifecycle` 覆盖 503（无模型且状态不得改成 queued）→ 404（越权启动/详情/提案动作）→ 202 异步跑到 done → 明文 flag 不得进提示词（必须出现 `[REDACTED_FLAG]`）→ 非法 kind / 不存在的技能 / 非法策略键 / 未知顶层键全部丢弃并记 `rejected_fields` → 根因 `rc-N` 不可执行（404）→ KB 落 `draft` 且 `source=agent` → Skill 只入队列且磁盘 `SKILL.md` 字节不变 → 策略只改该任务 `challenge_card.strategy` → 同一提案二次决策 409 → 运行中再次启动 409；`TestRuntimeRetroJudgeRejectsBadReply` 断言非 JSON 回包落 `failed` 且带原因。
- **P3 修掉的两个问题**：① `postRuntimeRetroJudge` 原本先判「有没有模型」再判归属，没配模型的部署会用 503 把「这份复盘存在」泄漏给越权者——已改为归属先 404、再模型 503、再认领 409，并沿用归属查询读到的 `task_id` 省掉一次多余查询；② `artex_test_p3` 缺 `llm_usage` 表刷 `insert` 报错：根因是该表由启动流程 `EnsureLLMUsageTable()`（`server/manager.go`）创建、不在 `schema.sql`，而测试直接拼 `Server` 绕过了启动流程（`artex_test_retro` 有该表只是因为 `db` 包用例先跑过）——**与本次迁移无关**，P3 用例改为显式补建该表以对齐生产。
- **P2-2 工具底座镜像（已构建并冒烟通过）**：`ctf-toolbox-slim:stage-20261214`，id `sha256:59e8e8d1069f…`，5.11GB（旧 `stage-20261204` 4.82GB，**+约 285MB**；旧 tag 未动，回滚只改 `BASE=`）。构建方式：[deploy/toolbox/Dockerfile](../../deploy/toolbox/Dockerfile) 在冻结底座上叠加——apt 装 `sqlmap 1.7.2-1`/`checksec 2.6.0-2`；GitHub release 装 `nuclei 3.11.1`（真身 `nuclei-bin`，`/usr/local/bin/nuclei` 是强制 `-duc` 的薄封装，调用方自带 `-duc` 时透传）与 `ffuf 2.3.0`；模板取 `nuclei-templates v10.5.4`，**该版本已改为「协议优先」布局**（CVE 在 `http/cves` 等），故保留 `http/cves`+`http/exposed-panels`+`http/misconfiguration`+各协议 `cves`+`helpers`（镜像内 38MB / 7594 个 yaml，整包 87MB），并建 `cves`/`exposed-panels`/`misconfiguration` 三个顶层软链，兼容既有技能与冒烟脚本路径；`/etc/pwn.conf` 写 `[update] interval=never`。模板层带「代理→直连交替 + `-C -` 续传 + `tar -tzf` 校验」重试（首次失败是 GitHub/codeload TLS 握手失败，不是 Dockerfile 问题）。
- **P2-2 冒烟**：`node scripts/verify-toolbox-image.mjs ctf-toolbox-slim:stage-20261214` 在 `--network none` 下 **PASS 12 / FAIL 0**（nuclei 可执行 / 模板 7594 条 / cves 子集 / `-duc` 离线不触发更新、ffuf、sqlmap、pwntools 4.15.1 且导入不联网、checksec、nmap、gdb、jq）；旧基线是 PASS 5 / FAIL 7。
- **P2-2 arena 继承**：`docker build --build-arg BASE=ctf-toolbox-slim:stage-20261214 -f deploy/arena/Dockerfile` 构建通过（验证 tag `ctftutor-arena-worker:stage-20261214-smoke`，5.13GB）：`ENTRYPOINT /opt/arena/ctftutor-worker`（0555 root）、13 个技能目录（含 5 个专项）、`kb-corpus/corpus.jsonl` 859,734 字节，nuclei/ffuf/sqlmap/checksec/nmap/gdb/jq、模板入口与 `/etc/pwn.conf` 全部继承。
- **未提交**：本轮与上一轮改动都还在 `master` 工作区未提交（含与本卡无关的 `docs/index.md`、`web/AGENTS.md`）；提交需单独授权。
- **任务卡统计**：读取文档约 12 份 / 改动文档 3 份（本卡、`.context/PROJECT_STATE.md`、新增 `deploy/toolbox/Dockerfile`）/ 纠正过期指令 1 次（本卡原写「未实施代码」，实际树里已有 P1 与 2 个 Skill 的未提交改动）/ 用户行动 5 次（开工批复、授权 P3、授权构建镜像、要求暂停构建、恢复构建）。
