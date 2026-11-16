# 设计稿：智能体编排与拉题主流程化（AgentOrchestration）

- 日期：2026-11-16
- 状态：设计已按用户三项拍板成稿，待整体确认后出实现计划
- 上游依据：CTF-Tutor-计划书；复用 [AgentPlatformHub](2026-11-15-agent-platform-hub.md) 的连接/会话/turns 骨架与 [PlatformAdapterFramework](2026-11-16-platform-adapter-framework.md) 的平台适配层，二者语义域在本设计中合并升级

---

## 1. 定位与术语

把「谁解题」从内置引擎单一形态升级为**智能体统一模型**，同时把「拉题」从平台接入页的深水区入口迁到题库页主按钮旁。两条主线共享同一个枢纽：**指派（dispatch）**。

**术语**：

- **智能体（Agent）**= agenthub 连接表中的一行。分两型：
  - **API 型**：现有 `openai-chat` / `anthropic` / `http-template` 连接——远端 LLM 端点，解题由内置引擎执行，连接充当该任务的大脑；
  - **CLI 型**：本机命令行智能体（claude / pi 形态）——外部进程当 solver，CTFTutor 降为 harness（题卡 / scope / 裁决 / 轨迹）。
- **主体智能体（Executor）**= 任务卡上指定的智能体。CLI 型自带 subagent 机制时，子 agent 的派发由智能体自身完成，CTFTutor 不自建编排器。
- **MCP 通道**= CTFTutor 内建的 MCP server，CLI 型智能体通过它拉题卡、查 scope、跑探针、提交 flag、报进度。
- **拉题主流程**= 题库页「新建题目」拆分按钮展开的「从 CTF 平台拉题」弹窗：内嵌账号选择 → 人工选定或 LLM 找题 → 对齐预览 → 指派。

**裁决哲学不变**：flag 正确性唯一由 `submit_flag` → `probe.platform_submission` + `flag_match` 判定，CLI 智能体与 LLM 一概不得自证。

## 2. 用户拍板决策（2026-11-16）

| # | 问题 | 拍板 |
|---|---|---|
| D1 | 主体智能体运行形态 | **混合列表**：CLI 型与 API 型并存，按型驱动。CLI 型=外部智能体解题；API 型=内置引擎用它当大脑 |
| D2 | CLI 智能体如何连接 CTFTutor | **MCP 工具**：CTFTutor 内建 MCP server；子 agent 用智能体自身机制，不自建编排器 |
| D3 | 拉题入口形态 | **拆分按钮 + 内嵌弹窗**：题库页主按钮悬停展开；平台接入页保留为账号/适配器管理后台 |

两条解释性假设（用户未逐字确认，错了即纠正）：

- A1：**「不需要平台接入页的 CTF2 账号」理解为「拉题流程内嵌账号选择、不再跳转平台接入页配置」**，账号体系本身保留（无凭据拉不了题）。
- A2：**「指派」的目标 = 主体智能体列表（含 CLI 型与 API 型）+ 「内置引擎（默认 llm_profiles）」兜底项**；coach 教学模式不受本次改动影响。

## 3. 现状盘点

| 现状 | 位置 | 本设计的关系 |
|---|---|---|
| agenthub 连接（API 型） | `agent_connections` + `agenthub.ForKind` 三 adapter（openai-chat/anthropic/http-template），AES-GCM 凭据加密、尾 4 位 hint、独立 gateway 熔断 | 扩展为统一智能体表，API 型原样保留 |
| 会话/轮次 | `agent_sessions(connection_id, task_id, kind, title, external_key, status, flag_candidate, flag_probe_id)` + `agent_session_turns(session_id, role, content, tool_events, elapsed_ms)` | 结构复用：CLI 进程的流式输出写 turns，`tool_events` 存 MCP 工具调用 |
| 派发 | `server/agenthub_dispatch.go`（`POST /api/agenthub/dispatch`） | 改造：按 `kind` 分流（API 型→引擎路径，CLI 型→spawn） |
| suggest | `server/agenthub_suggest.go`（LLM 草稿生成，SanitizeDraft 防泄漏） | 复用骨架做「LLM 找题」 |
| 内置引擎 | `agent/worker.go` 本地 LLM 循环，LLM 配置走 llm_profiles | API 型接入点：任务级覆盖 LLM 选择（改造量待 P3 前置调研） |
| 拉题入口 | 题库页 `import-platform-dialog.tsx`（账号/集合深藏平台接入页） | 迁移到拆分按钮新弹窗，旧按钮删除 |
| 平台接入页 | `ctf/platform/page.tsx` + adapter-workbench | 保留为管理后台，不改 |
| agenthub 前端 | `/ctf/agent-hub` 管理页 + 全局抽屉（`AgentHubPanel`：连接卡网格/添加表单/会话面板 `SessionView`/派题选择器 `DispatchPicker`）+ 详情页 `AgentHubDispatchCard` | **改造而非新建**：CLI 型注册表单与测试、型别徽标、文案改「智能体」 |

## 4. 智能体统一模型（数据层）

`agent_connections` 增列（重启即迁移，全部 `ADD COLUMN IF NOT EXISTS`）：

| 列 | 类型 | 说明 |
|---|---|---|
| `command` | TEXT，默认 `''` | CLI 型命令模板，如 `claude -p --output-format stream-json` |
| `workdir` | TEXT，默认 `''` | spawn 工作目录（空 = 服务 data 目录） |
| `env_json` | JSONB，默认 `'{}'` | 注入子进程的环境变量（值同表加密纪律，见 §10） |
| `timeout_ms` | INT，默认 0 | 会话硬超时（0 = 不限时，仅人工取消） |
| `bypass_perms` | BOOLEAN，默认 true | CLI 型 headless 是否放开工具权限（claude `--dangerously-skip-permissions`；关掉则失败即停） |
| `mcp_token_enc` | TEXT，默认 `''` | 回连令牌密文（用于签发会话级令牌，见 §5.2） |

**实现计划期收敛（2026-11-16）**：不新增大类 `kind` 列——型别直接由 `adapter_kind` 区分（唯一真值来源），CHECK 扩展为五值 `openai-chat / anthropic / http-template / claude-cli / custom-cli`（照抄 upstream `db/schema.sql:204` 的 `DO $$` 条件重建模式），`agenthub/cli.IsCLIKind(adapter_kind)` 辅助判定。pi 不做专属 kind（headless 未实测，先走 `custom-cli` 自配，实测后再评估，见 §12 R1）。CLI 型的 `base_url/model/credential_*` 留空；既有凭据 CHECK（`credential_enc <> '' OR credential_ref <> ''`）对 CLI 两值豁免；CLI 型通常不需要 CTFTutor 注入凭据（claude/pi 用本机自己的登录态）。

**预设**：seed 一个 `claude-cli` 预设行（命令模板 `claude -p --output-format stream-json`），用户复制改参；`custom-cli` 兜底任意命令。

**校验**：CLI 型 `command` 必须可解析为非空 argv 且 `exec.LookPath` 可定位（不做 shell 解释，直接 `exec.Command(argv[0], argv[1:]...)`，天然规避 shell 注入；命令模板不支持带引号参数，空格分词）。

## 5. MCP server

### 5.1 Transport 与挂载

- Streamable HTTP，挂主 server mux `POST /mcp`（同端口 9787，无新端口）。
- 实现方式（计划期已定，§12 R3 就此关闭）：**复用 [server/mcp_server.go](../../server/mcp_server.go) 的手写 JSON-RPC 子集模式**（D2 先例：`initialize` / `ping` / `tools/list` / `tools/call` + `notifications/initialized`，协议版本 2025-06-18），零新依赖、与既有实现同构。若 claude 客户端实连时强制要求 GET SSE 流，按需补 405/SSE（P2/P5 验收步骤覆盖）。
- 客户端连接：claude 经 `--mcp-config` 内联或临时文件 JSON（`{"mcpServers":{"ctftutor":{"type":"http","url":"http://127.0.0.1:9787/mcp","headers":{...}}}}`，参数形态待实测）；pi 的 MCP 配置方式待实测。

### 5.2 认证与会话绑定

- **会话级令牌**：dispatch 时为该会话生成随机 32B 令牌，绑定 `session_id`，注入 spawn 的 mcp-config；会话结束即废。长期 `mcp_token_enc` 只用于用户在管理页手动调试连接。
- MCP 请求 `Authorization: Bearer <会话令牌>` → 服务端解析出 session → task → owner，越权一律 404（与现有 HTTP API 同纪律）。

### 5.3 工具集 v1

| 工具 | 入参 | 行为 |
|---|---|---|
| `get_task_brief` | — | 返回题卡：标题/描述/分类/分值/平台连接地址/scope 摘要/附件清单/提交说明 |
| `list_scope` | — | 本任务 `task_scope` 全量（AllowedTarget 同源数据） |
| `probe` | 探针 spec | 走 `server.runProbe` 同一注入路径：`task_scope` 注入 + `AllowedTarget` 裁决，越界拒绝 |
| `submit_flag` | flag 串 | **唯一合法提交通道**：`probe.platform_submission` + `flag_match` 裁决；correct → 会话 done + 任务完成流 |
| `report_progress` | phase, note | 写 turns（role=system，tool_events 记阶段） |
| `extend_env` | — | 平台题环境续期（复用 `pgPlatformEnvExtend` 逻辑） |
| `get_attachment` | 文件名 | 按题卡附件清单下发内容（附件白名单内才可取） |

### 5.4 派生端点（非 MCP）

拉题弹窗与 LLM 找题走既有 HTTP API 扩展，不经 MCP（见 §8）。

## 6. CLI 驱动链

### 6.1 spawn 与注入

- `exec.Command` 直接构造 argv（不经 shell）；prompt 走 stdin（长文本、避开 Windows 命令行长度限制）。
- prompt 结构：任务说明（题卡摘要 + 提交规则「flag 必须经 submit_flag 工具提交」+ scope 声明）+ MCP 连接指引（内联 mcp-config 由命令行参数注入，不进 prompt 正文）。
- claude：`claude -p --output-format stream-json`；headless 权限模式默认 bypass（`--dangerously-skip-permissions`）——这是本机用户显式指派的信任进程，风险声明见 §10，管理页可按连接关掉 bypass 换成失败即停。
- pi：headless 用法待实测（§12）。

### 6.2 流解析与轨迹

- claude `stream-json`：`system/init`（连接确认）、`stream_event`（增量）、`result`（终态）三类事件 → assistant turns（`tool_events` 记 MCP 调用与工具结果摘要）；解析器按 adapter_kind 分支，claude 与 pi 各一个 parser。
- turns 落 `agent_session_turns`，任务详情页会话视图直接消费（§9）。

### 6.3 生命周期（supervisor）

- 服务内进程表：`session_id → {cmd, stdin, stdout pipe, cancel func}`；超时 `timeout_ms` 触发 kill；用户取消（现有 `ahCancelSession`）→ kill + session status `cancelled`。
- 孤儿进程：服务重启扫描 `running` 会话标 `interrupted`，不自动重启（用户手动重派）。
- Windows 坑区（已知）：Git Bash 环境传参、进程树终止用 `taskkill /T`、stdout 编码。

## 7. 指派与执行流

```
拉题弹窗 / 任务页指派
        │  选定智能体（或「内置引擎」兜底）
        ▼
POST /api/agenthub/dispatch {task_id, agent_id}
        │
        ├─ 兜底「内置引擎」→ 现状路径（llm_profiles），零改动
        ├─ kind=api → 引擎路径 + 该任务 LLM 指向此连接（改造点，见下）
        └─ kind=cli → 平台题先 ensure 环境启动+scope 登记（复用 applyPlatformConnection）
                     → 建 session + 签发会话令牌
                     → spawn（§6）→ 流式写 turns
                     → 智能体经 MCP 自主解题 → submit_flag 裁决
                     → done / 超时 / 取消
```

**API 型接引擎（计划期已裁定：v1 走 fallback）**：任务级覆盖引擎 LLM 的两条路径各有一道硬墙——把 agenthub 连接转写为 `llm_profiles` 行会让**加密凭据落明文列 `api_key`**（违反 §9 凭据纪律）；引擎侧 per-task provider 注入则要深改 worker 装配链（`server.go:360 loadLLMConfig` 是全局单点）。v1 因此：API 型 dispatch 维持现有会话式（`ahTurn` 循环 + flag 提取裁决），指派下拉标注「会话式解题」；「内置引擎解题」继续走全局 llm_profiles。引擎 per-task 注入将来若立项另开设计。

**会话令牌撤销**：任务完成、软删、取消时令牌即废。

## 8. 拉题主流程化（前端）

### 8.1 拆分按钮

题库页「新建题目」改 split button：主区点击 = 原新建弹窗；chevron 区**悬停或点击**展开菜单，含「从 CTF 平台拉题」（批量导入保持原位不动）。旧「从 CTF2 拉题」按钮删除，`import-platform-dialog.tsx` 重构为 `import-agent-dialog.tsx`（对齐/override 子组件复用）。

### 8.2 弹窗四步（wizard）

1. **账号 + 范围**：内嵌下拉（启用的平台账号 + 练习场/集合），无账号时内联引导去平台接入页新建（不再强制跳转后才可拉题）。
2. **选题**二选一：
   - **人工选定**：题库列表（分页/搜索/分类筛选），勾选；
   - **LLM 找题**：一句话输入（如「来一道简单的 web 题」）→ 后端**先真实拉取该账号题库**（标题/分类/分值清单，限量）→ 喂给全局 LLM 配置（`globalProvider`，与 ahSuggest 同路径，不新增连接选择交互）→ 返回候选与理由 → 前端高亮候选，**用户确认后**进下一步。防幻觉三措施：只喂真实清单、返回 id 白名单服务端校验、空结果合法（明说没找到）。
3. **对齐预览**：现有 pending/override 流程原样嵌入。
4. **指派**：复用现有 `DispatchPicker`（补 CLI/API 型徽标 +「内置引擎（默认）」兜底项）；确认即 commit 建题 + dispatch，弹窗展示派发结果与会话入口。

### 8.3 智能体管理页（改造现有 `/ctf/agent-hub`）

沿用现有页与抽屉（`AgentHubPanel` / `ConnectionCardGrid` / `ConnectionFormDialog`）；路由与组件名不动（改名是纯 churn），只改：

- 用户可见文案「Agent 平台」→「智能体」；
- `ConnectionFormDialog` 增 CLI 型表单（预设下拉 claude-cli / pi-cli / custom-cli + command/workdir/timeout/bypass 开关）；
- `ConnectionCardGrid` 加型别徽标与 CLI 测试入口（干跑一条只读 probe 命令，验证 spawn 与流解析）。

### 8.4 任务详情：会话视图

会话面板已有 `SessionView`（turns 流，抽屉与页面共用）：增强 progress 阶段与 MCP `tool_events` 徽标渲染；详情页 `AgentHubDispatchCard` 补会话入口与取消按钮。数据直接消费现有 sessions/turns API。

## 9. 合规边界与知情确认（需用户签字认可）

| 边界 | 现状 | 本设计后 |
|---|---|---|
| flag 裁决 | 探针唯一裁决 | **不变**：`submit_flag` 是唯一提交通道，探针裁决 |
| 平台出站（拉题/提交/附件） | 平台适配层网关 + AllowedTarget + DNS 私网拒绝 | **不变**：走既有 `platform/spec` client 路径 |
| MCP 内探针 | — | 与 HTTP API 同一 `runProbe` 注入路径，scope 越界拒绝 |
| **CLI 智能体自身出站** | 不存在此路径 | **软化（知情项）**：CLI 进程跑 shell/网络不经 CTFTutor，其直接 curl/nmap 靶机**不受代码强制**。缓解：题卡明示 scope 与「工具优先」引导、提交必须过 `submit_flag`、靶机地址来自已登记的平台环境。它是跑在用户本机、由用户显式指派的进程，与用户手敲 claude 同级 |
| claude bypass 权限 | — | headless 默认 `--dangerously-skip-permissions`（本机信任进程，显式指派），可按连接关闭 |
| 凭据纪律 | `credential_enc` 加密、明文 `json:"-"`、runs 不记 URL | **不变**：`mcp_token_enc` 同加密；会话令牌只进进程 argv/stdin，不落 turns、不落日志 |
| 越权 | owner/coach 过滤 + 404 | **不变**：MCP 工具按会话令牌→session→task→owner 校验 |
| ScopeGuard 反模式警告 | 不绕过 AllowedTarget、不整网段进 scope | **不变**：本设计不新增任何绕过面 |

## 10. 非目标（v1 明确不做）

智能体沙箱/容器化；远程 CLI 调度（仅本机进程）；多智能体并行编排（子 agent 归智能体自身）；coach 模式改造；题库离线缓存；GZCTF 全量能力（受商业许可阻塞，另案）。

## 11. 分阶段落地与验收

| 阶段 | 内容 | 验收 |
|---|---|---|
| P1 | 数据模型 + 智能体管理页 | 全新库迁移幂等；管理页 CRUD/测试/禁用实点通过；API 型现状回归零变化 |
| P2 | MCP server + 工具集 + 会话令牌 | SDK 定型；MCP inspector / mcpl 手动全工具调通（含越权 404、submit_flag 裁决单测） |
| P3 | CLI 驱动 + dispatch 分流（含 API 型接引擎或 fallback 裁定） | claude 真机 spawn → 流进 turns → MCP 解题 → 提交裁决闭环；取消/超时/孤儿进程处置有测试 |
| P4 | 拉题弹窗重构 + LLM 找题 | 拆分按钮悬停展开；四步弹窗实点；LLM 找题在真实 CTFd/NSSCTF 账号上出候选且无幻觉 id |
| P5 | 会话视图 + 端到端 | 任务页 turns 流渲染；claude/pi 真机各跑通一道平台题（NSSCTF 或 CTF2）全程无人工干预 |

每阶段独立可回退；P3 前置调研结论回写 §7。

## 12. 待实测项与风险

| # | 项 | 风险/动作 |
|---|---|---|
| R1 | pi headless 模式与 MCP 配置方式 | **保持开放**：v1 无 pi 专属 kind（走 custom-cli 自配）；真机实测需用户提供 pi 的 headless 参数形态，未实测前不改 parser |
| R2 | claude `stream-json` 事件格式与 `--mcp-config` 传参形态 | **部分关闭（2026-11-16 实现）**：argv 拼接改为「模板命令 + 缺失参数补齐」（`--mcp-config <path>`、按需 `--dangerously-skip-permissions`）；parser 按公开文档样例实现并有单测。真机校准仍需重启 dev 后端并消耗 claude 订阅额度，待用户确认（见 §14）。 |
| R3 | ~~MCP Go SDK 选型~~ **已关闭** | 计划期裁定：复用手写 JSON-RPC 子集（§5.1），零新依赖 |
| R4 | 引擎 API 型接入改造量 | P3 前置调研，决定走接入还是 fallback |
| R5 | Windows spawn 细节 | argv 直构已规避注入；进程树 kill、stdin 长文本、编码坑进 P3 测试清单 |
| R6 | CLI 出站不受控（§9 知情项） | 已由 D1/D2 拍板接受；prompt 引导 + 唯一提交通道兜底 |

## 13. 开放问题

- 附件下发：`get_attachment` 工具 vs 短期 URL（倾向工具，鉴权统一走会话令牌；P2 定）。
- claude headless 权限默认 bypass 是否需要按任务二次确认（管理页开关已设计，默认值 P3 实测后定）。
- LLM 找题喂给模型的题库规模上限（首版限单账号全量标题 + 分值，超 500 条截断提示缩小范围）。

## 14. 实现回写（2026-11-16）

实现计划 15 个 Task 全部落地（分支 `feat/agent-orchestration`），与设计稿的差异与新增裁定：

| 项 | 计划原文 | 实际实现 | 原因 |
|---|---|---|---|
| adapter_kind | 五值 | 五值（`claude-cli`/`custom-cli` 常量在 `agenthub` 包，`agenthub/cli` 引用） | 避免过渡期两处各写字符串 |
| `BuildClaudeArgs` | 带 prompt 参数 | 改为 `BuildClaudeArgs(mcpConfigPath, bypass)`，prompt 走 stdin | 规避 Windows argv 长度上限与引号转义面 |
| CLI argv | 模板 + 固定追加 | 模板命令 + 「缺失才补齐」`--mcp-config` / `--dangerously-skip-permissions` | 用户模板可自带 flags，重复 flag 会让 claude 报错 |
| MCP `probe` 工具 | `{kind,target,port}` | `{probe_id,value}`，且**拒绝 flag_match**（指向 submit_flag） | 真实探针是 checkpoint 驱动（与 in-process `run_probe` 一致）；保证「submit_flag 唯一写 done 的通道」在账本层成立 |
| CLI 退出语义 | OnExit 落 done/error | 非零退出或未裁决 → `failed`，`done` 只由探针裁决写 | 「退出码 0 = 解出」会造成假绿 |
| 会话枚举 | kind/status 未列 cli/interrupted | Task 1 一并扩：`kind` 加 `cli`、`status` 加 `interrupted`（`failed`/`canceled` 沿用既有拼写） | Task 10 依赖，原计划遗漏 |
| 第 4 步指派 | 复用 `DispatchPicker` | 弹窗内联连接下拉（含「不指派」） | DispatchPicker 是「选题→派给固定连接」的反向选择器 |
| 认证/禁用旁路 | 未提 | `/mcp` 受 `agent_platforms.enabled` 总开关约束；连接 disabled 时令牌即废；签发前撤销同会话旧令牌并清扫过期条目 | 独立安全审查的 Important 项（I2/I3/I5） |
| 附件工具 | 直接读 StoredPath | 与 HTTP 附件下载同源：相对路径以 `<data>/files` 为根、绝对路径必须仍在根内（`filepath.Rel` 校验）；>64MB 直接报错 | 上传附件存相对路径，原实现只对平台导入生效 |
| spawn 工作目录 | 未约束 | 默认 `<data>/agent-work/sess-<id>`，禁止等于 `taskProbeDir` | 否则 agent 写文件即可让 file_exists/output_matches 类 checkpoint 变绿 |
| MCP 回连地址 | 未提 | `mcpBaseURL()`：`ARTEX_MCP_BASE_URL` 仅接受回环地址，否则由监听地址归一（`:8787`/`0.0.0.0`/`[::]` → 127.0.0.1）；`main` 把 `-addr` 写入 `ARTEX_HTTP_ADDR` 供推导 | 硬编码 9787 会让非 9787 实例的 CLI 全程连错端口 |
| CLI 收尾 | OnExit 由 Wait 驱动 | 用 `os.Pipe`（不用 `StdoutPipe`）：Wait 只管父进程退出并触发 OnExit；读端独立 drain，不依赖 EOF | agent 留下 `nc -l` 等孙进程继承 stdout 时，EOF 永不出现会让会话/令牌/进程永久悬空 |
| 工具事件脱敏 | 未提 | 落库前 `redactToolEvents`：`submit_flag`/`probe` 入参替换为「已脱敏」、Output 清空；chat 与 cli 两条落库路径同用 | 否则候选 flag 会以工具入参形式长期留在 `agent_session_turns` |
| CLI 与进程收容 | matched 仅落库 | matched 后 Cancel 进程树；禁用连接先取消该连接全部活跃 CLI 会话；OnExit 收尾用条件 UPDATE，不覆盖 canceled | 「禁用智能体」必须同时停掉在跑的进程，否则只废令牌停不住它 |
| 孤儿清理 | 启动横扫 | 只清扫 12h 未更新的 cli 会话 | 多实例共享 PG 时，横扫会打断另一实例正在跑的题 |
| custom-cli 通道 | 未提 | 注入 `CTFTUTOR_MCP_URL` / `CTFTUTOR_MCP_TOKEN` 环境变量（不进 argv/日志/turns） | 否则 pi 类自定义命令拿不到 MCP 工具，注定 failed |

| stream-json 解析 | 仅 `stream_event` 增量（计划样例） | 补 `assistant` 整条消息形态（claude 2.1.218 无 `--include-partial-messages` 时的默认输出）；两种形态都有测试 | 真机 Turns 为空的原因 |
| 工具入参脱敏 | 仅按工具名（submit_flag/probe） | 兜底按内容打码：`Bearer <32+hex>` 与 `flag{...}` 在任意工具入参里都会被替换；chat 与 cli 两条落库路径共用 | 真机里 claude 用 PowerShell 直调 `/mcp`，命令文本含令牌与 flag |

**真机 e2e（2026-11-16 完成）**：重启 dev 后端后：
- `claude -p` 探活 6.4s 通过；真实派发通过 `POST /mcp` 完成 `initialize → tools/list → tools/call`，
  `submit_flag` 探针裁决 matched、会话 `done`、进程退出后 `sess-<id>.json` 被清理。
- 真机校准出两处差异（已修复并回写上表）：① 2.1.218 默认输出 `assistant` 消息而非 `stream_event`；
  ② agent 会用 PowerShell 直调 MCP，命令里出现令牌/flag 明文，必须按内容兜底脱敏。
- 已把 dev 库中两次真机会话的 turns 做了一次性打码（令牌与 smoke flag 不留明文）；冒烟题已删除。
- 仍待实测：pi headless（R1）、拉题真链路（dev 平台账号 token 过期）。
