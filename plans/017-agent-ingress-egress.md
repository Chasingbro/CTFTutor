# Plan 017 — Agent 接入面补全：入站写通道 + 出站平台预设

> 交接计划（`/improve` 风格）。基线提交 `58dac74`（2026-12-08 核对）。
> 设计文档仍在 `docs/plans/`；本文件只给执行者可直接落地的最小任务与验收。

## 0. 现状核对（已读真实代码，勿凭记忆）

仓库有**两个**入站 MCP 端点，能力差异是本次计划的核心：

| 端点 | 实现 | 令牌 | 工具 | 写操作 |
|---|---|---|---|---|
| `POST /mcp` | `server/mcp_agent.go:179` `agentMCP` | 会话令牌（内存，绑定 session→task） | `get_task_brief`/`list_scope`/`probe`/`submit_flag`/`report_progress`/`extend_env`/`get_attachment`/`intel_graph_summary`/`kb_search`/`kb_node_neighbors` | **已有** `submit_flag`→`judgeFlagCandidate`→`registerFlagCandidate`（`server/mcp_agent.go:445`） |
| `POST /api/platform/mcp` | `server/mcp_server.go:25` `pgPlatformMCP` | 静态 grant `ctfg_…`（`server/mcp_grant.go`） | `ctftutor_whoami`/`list_tasks`/`get_challenge`/`get_probe_status`/`export_writeup` | **全只读**（`server/mcp_server.go:107`） |

`/mcp` 的 `submit_flag` 已是合规样板：本地探针裁决 + 无论命中都登记待人工平台验证（`server/mcp_agent.go:467-479`）。**缺口在 grant 通道**——对外可发放、可吊销的 `ctfg_` 令牌目前只能读，不能交 flag/取提示/控容器。

出站平台预设能力（`platform/spec/presets/*.json`，启动期 `Presets()` 强校验，见 `platform/spec/presets.go`）：

| 预设 | 拉题 | 题面 | 附件 | 交 flag | 说明 |
|---|---|---|---|---|---|
| ctfd | ✅ | ✅ | ✅ | ✅ | 完整，作为 spec 格式范本 |
| nssctf-arena | ✅(current) | ✅ | ✅ | ✅ | 官方 agent 通道 |
| nssctf-balderich | ✅ | ✅ | ❌ | ✅ | 无 list_collections |
| gzctf | ❌ | ❌ | ❌ | ❌ | 仅 `list_collections`；其余 unsupported（`gzctf.json:40`） |
| ctf2 | ❌ | ❌ | ❌ | ❌ | 全 unsupported；typed client 在 `platform/ctf2/` 另有实现 |

裁决链：`proposePlatformIntent`（`server/platform_submit.go:28`）→ `state=intent` 候选 → 人工 `POST /api/platform/submissions/{id}/approve`（`server/platform_review.go:69`）→ reconcile；纯函数 `probe.EvaluatePlatformSubmission`（`probe/platform_submission.go`）只在 `submitted` 时计通过。

## 1. 目标 / 不做什么

**目标**
- 让对外 grant 通道（`ctfg_`）具备"读 + 交 flag 候选 + 取提示 + 受控容器"能力，闭环对齐浑象 / NSSCTF Agent Arena。
- 把 `gzctf`、`rCTF` 出站预设接通到"可拉题 + 可交 flag"，`ctf2` 明确去留。
- 对外提供一份"接入说明 + dialog-prompt 模板"，使不支持 MCP native 的智能体也能走对话接入。

**不做（合规红线，来自 AGENTS.md）**
- grant 通道的 `submit_flag` **只能造 `state=intent` 候选**，绝不由 MCP 直接判 correct、绝不直接打平台提交 API。
- `start_challenge/stop_challenge` 只允许对**本任务已登记 scope** 的本地/沙箱容器操作；**禁止**为此自动登记远程 host（参见 `server/platform_commit.go:344` 自动登记 scope 的既有行为，MCP 不得复用）。
- 不为题库型平台（攻防世界/BUUCTF/CTFHub）做后端拉取通道——仍仅限本人账号+浏览器自动化。

## 2. 任务

### T1（P0）grant 通道增加写工具
- 文件：`server/mcp_server.go`（`mcpToolDefs` + `callMCPTool`）、`server/mcp_grant.go:47`（`validGrantScopes`）。
- 新增 scope：`flags:write`、`hints:read`、`containers:write`（`containers:write` 可先声明但工具延后到 T1b）。
- 新增工具：
  - `ctftutor_submit_flag{task_id, flag}`（scope `flags:write`）：**复用** `proposePlatformIntent(task, flag, sub_flag_id, "worker", viewerID)`（更正：`db/schema.sql:1614` `platform_submissions.source` CHECK 约束仅允许 `'worker'|'human'`，以代码为准用 `"worker"`），返回 `{intent_id, state, message}`；**不返回** approved/correct。task 不存在或越权一律 `任务不存在`（沿用 `callMCPTool` 现有 404 语义）。
  - `ctftutor_get_hint{task_id}`（scope `hints:read`）：只读返回当前档位与已释放提示（复用 `hintGateForTask`，`server/hint_gate.go:108`）；**不触发**扣分/生成。
- 关键约束：每个工具入口先 `s.grantHasScope`，再 `s.canAccessTask(r, taskID)`（`server/users.go:56`），越权按不存在处理。
- T1b（同任务，可独立验收）：`ctftutor_start_challenge/stop_challenge`（scope `containers:write`）——仅当 `PlatformChallengeByTask` 存在且 `task_scope` 已登记时才动作；**拒绝**触发 `pgPlatformEnvStart` 里自动登记 scope 的分支。

### T2（P0）全路径脱敏补齐
- 文件：`server/platform_submit.go:78`。现有仅在 `created==true` 时调用 `redactTranscriptValue`；**重复候选/失败路径也脱敏**。
- 验收：构造"同 flag 二次提交"用例，断言第二次 transcript 也不含明文。

### T3（P1）GZCTF 出站预设 —— 已实证：选手端不可交 flag，维持只读
> 2026-12-08 源码实证（GZTimeWalker/GZCTF@develop）：结论是**选手态无法用 api_token 交 flag**，本轮不接通写能力，只保留只读并在 terms_note 固化证据。
- **认证实证**：`AccountController.LogIn`（POST /api/account/login）走 `SignInManager.PasswordSignInAsync` → **Cookie 会话**，返回空体；`ApiTokenController`（`Route("api/tokens")`）带 `[RequireAdmin]`，选手无法自签。token 生成见 `Services/Token/TokenService.cs`：payload 仅 `jti/iat/exp` + 对称签名，`ValidateToken` 靠 DB 反查，**无角色 claim**。
- **关键门控**：`Middlewares/PrivilegeAuthentication.cs` 中 `RequireUserAttribute = RequirePrivilegeAttribute(Role.User)`（`allowToken=false`）；只有 `RequireAdminOrTokenAttribute` 才 `allowToken=true`。提交用的 `GameController.Submit` 是 `[RequireUser]` → **不接受 api_token**，只接受 Cookie 会话。
- **结论**：现有 `auth.mode` 五种（bearer/token-prefix/custom-header/cookie-csrf/signed-query）都不是"Cookie 会话登录后取 cookie"的完整流程；`cookie-csrf` 需 `cookie`+`csrf_token` 两字段手填，理论可用但需人先手动登录导出 Cookie，且 GZCTF 提交还绑定"入赛 + 组队"（`POST /api/game/{id}` = JoinGame 需 team/division）。因此 `submit_flag` 维持 `null`/unsupported。
- **可保留的只读**：`list_collections`（`GET /api/game?count=&skip=`，已实测匿名 200）保持现状。
- `terms_note` 必须写明：GZCTF ApiToken 仅 admin（RequireAdminOrToken）；选手提交需 Cookie + JoinGame，spec v1 不映射。

### T4（P1）rCTF 新预设 —— 已实证：Bearer + REST，可接通
> 2026-12-08 源码实证（redpwn/rctf@master）：rCTF 天然契合 spec v1，**可接通**。
- **认证**：`server/api/index.js:70-76` —— `requireAuth` 读 `req.headers.authorization`，必须是 `Bearer <token>`，`auth.token.getData(tokenKinds.auth, …)` 解密校验。可直接用 spec 的 `auth.mode=bearer`（credential 字段 `api_token`，用户手填登录后从 `POST /api/v1/auth/login` 响应拿到的 authToken）。
- **提交**：`server/api/challs/submit.js` —— `POST /api/v1/challs/:id/submit`，body `{ "flag": string }`，`requireAuth: true`；内建 3 次/10s 限流。
- **列表**：`server/api/challs/get.js` —— `GET /api/v1/challs`，`requireAuth: true`（需在 `config.startTime` 之后才返回）。
- **登录取 token**：`server/api/auth/login.js` —— `POST /api/v1/auth/login`，返回 `authToken`（`getToken(tokenKinds.auth, user.id)`）。
- 落地：新增 `platform/spec/presets/rctf.json`，照 `ctfd.json`；`auth.mode=bearer`；`submit_flag` body `{"flag": {{flag_json}}}`，`extract.accepted` 按响应体判定；`limits.min_interval_ms` 不低于 10000/3≈3400ms 以尊重其限流。
- `evidence` 写上述文件:行 作为实证锚点。无需再实测线上实例（未找到稳定公开 demo），以源码为准，并在 `provenance` 标 `opensource`。

### T5（P1）ctf2 预设去留
- 文件：`platform/spec/presets/ctf2.json` + `platform/ctf2/`。二选一：补齐 spec（若 typed client 已有能力可映射），或标注"由 typed client 专线处理，spec 不映射"并从 `Presets()` 屏蔽——**不要**两套并存造成重复建设。

### T6（P2）对外接入说明 + 对话模板
- 文件：新增 `docs/playbooks/agent-ingress.md`（grant 申请→scope→工具清单→示例 curl/JSON-RPC）+ 一段 dialog-prompt 模板。
- 只读文档，不改运行时。

### T7（P2，可 deferred）评测契约
- 若要对外榜单：对齐 NSSCTF Ratio/正确率/用时三指标，数据来自现有 probe/flag-review，不新增自证通道。默认 deferred，除非用户明确要榜单。

## 3. 验收命令（独立库，防测试 Manager 接管开发库）
```
go build ./...
go vet ./...
# CTF_PG_DSN 指向独立库（库名含 test/e2e），否则包级 SKIP 不算通过
CTF_PG_DSN='postgres://…/ctftutor_017_test' go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/ ./platform/...
node scripts/check-docs.mjs
```
新增单测：T1 越权 404 + scope 不足 `-32003` + intent 只落候选；T2 重复路径脱敏；T3/T4 预设 `Presets()` 解析通过 + mock 服务端交 flag。

## 4. 子 gpt-sol 审计 gate（执行者在每阶段插桩）
每完成 T1/T2（P0）后、T3–T5 前各跑一次独立审计（只读，不改代码）：
- **A. 合规闸门审查员**：确认 grant 写工具不绕过 `proposePlatformIntent`、逐任务 `canAccessTask`、`containers:write` 不触发自动登记 scope、凭据不进返回值/日志。
- **B. 验证官**：按 §3 真跑，独立库，识别假绿（全 SKIP 不算通过）。
- **C. 平台实证**：GZCTF/rCTF 的 JWT/端点必须 `curl` 实测 200 后再填 spec；无实证则保持 unsupported。
任一 gate FAIL → 先修当前 Task，不带病进入下一阶段。

## 5. 回滚
- 预设与 MCP 工具均为纯增量；回滚 = revert 对应 JSON/函数。grant scope 新增不影响既有令牌（旧令牌无新 scope 即无新权限）。
- 不触碰 `platform_commit.go` 自动登记逻辑；不重启已冻结镜像（`tool-image-freeze`）。收尾用 `./dev.sh`。

## 6. 未决问题（本轮已实证两项）
- ~~GZCTF 选手 JWT 能否用于交 flag~~ → **已实证：不能**。ApiToken 仅 admin；提交需 Cookie+JoinGame。T3 定格为只读（见 T3）。
- ~~rCTF 是否值得投入~~ → **已实证：值得**。Bearer+REST 天然契合，T4 直接接通（见 T4）。
- `containers:write` 是否纳入首轮 —— 若与本轮 scope 治理冲突，可整体 deferred 到 018。
- GZCTF 若将来要支持写，需要新增 `cookie-csrf` 之外的一条"会话登录换取 cookie"的能力，属 spec v2 范畴，不在 017 内。
