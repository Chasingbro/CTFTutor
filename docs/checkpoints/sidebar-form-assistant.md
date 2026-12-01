# 侧栏填表副驾 P6 独立实机验收

- 验证日期：2026-12-01。
- 最新 Verdict：**本轮指定失败点重跑 PASS，SFA-P6-01/02/03 均关闭；P6 全量仍 BLOCKED，不能宣称完整交付通过**（详见 §9）。
- 首轮 Verdict（历史保留）：**CHANGES_REQUIRED；P6 未通过，不满足交付收尾条件**。
- 角色：独立验证者；未修产品代码，失败交原作者处理。
- 范围：实施计划第 8 节及本轮用户清单。仅新增本报告和 `scripts/sidebar-assistant-smoke.mjs`；未更新计划、热状态、索引或问卷。
- 状态含义：passed=本项目标有实测证据；failed=预期与实际不符；blocked=依赖不足；not_run=尚未执行；skipped=测试主动跳过。本轮指定单测没有 SKIP。

## 1. 文档地图与源码身份

| 类型 | 本项目位置 / owner | 本轮动作 |
|---|---|---|
| 契约 | 根 AGENTS.md、web/AGENTS.md | 只读 |
| 产品设计 | docs/plans/2026-11-26-sidebar-form-assistant-design.md | 不改 |
| 任务 | docs/plans/2026-11-26-sidebar-form-assistant-impl.md | 只读 P6 与接口合同 |
| 热状态 | .context/PROJECT_STATE.md | 只读，发现既有超预算 |
| 实机证据 | 本文件 | 本轮唯一证据 owner |
| 验证脚本 | scripts/sidebar-assistant-smoke.mjs | 本轮独立驱动 |
| 入库边界 | .gitignore、git status | 未改规则；两产物均为未跟踪文件，未 stage/commit |

`git rev-parse --short HEAD`：**bc8efa4**。这不是干净发布版：有 35 个已跟踪修改路径，`git diff --stat` 汇总 33 个有文本差异文件、2201 insertions / 1147 deletions；另外有未跟踪侧栏实现和并行平台文件。未跟踪文件不计入 diff stat。本轮未 reset/stash/覆盖这些改动。

已跟踪差异分布：`.context/PROJECT_STATE.md`、`docs/index.md`、`db/{platform*,schema.sql}`、`platform/spec/{client.go,probe_test.go}`、`server/{platform*,vpn*,challenge_draft_commit_test.go,server.go,testmain_test.go}`，以及 `web/src` 下 layout、ctf/assistant、ctf/platform、connection-form-dialog、challenge-form-fields、challenge-platform-source、draft-assistant。未跟踪侧栏实现位于 `agent/sidebar_*`、`executor/sidebar_python*`、`db/sidebar_assistant*`、`server/sidebar_assistant*`、`web/src/components/assistant/`、`web/src/lib/sidebar-assistant*`。

运行期间记录候选内容指纹：`578ae59a0a7ff5df1d65dc5142149cc1abac5ce0d333c425110045ae12c60b06`（SHA256；排序 git cached/others/exclude-standard 路径中 agent、executor、db、server、web/src、web/out 的存在文件，逐个拼接路径与实际字节）。后端由此工作区 `go build ./cmd/ctftutor` 新编译，不使用旧应用镜像。

**前端身份限制**：浏览器使用现有 `web/out`，题目页导出 mtime 为 `2026-11-26T09:18:51.056Z`；本轮未重建静态导出，不能证明该导出逐字对应当前全部前端源码。故浏览器结果只认被测产物；两项 finding 均有当前源码交叉印证。没有以旧镜像作为新功能证明。

## 2. 环境与隔离

| 项目 | 实际 | 状态 |
|---|---|---|
| Docker | daemon 29.8.2 | passed |
| PG | postgres:16-alpine，本机镜像 721873c34ceb；临时容器 ctf-sidebar-p6-pg；独立 artex_test；127.0.0.1:55436 | passed |
| 服务 | 当前脏树新编译二进制；临时目录；复制既有 start.bat 启动；127.0.0.1:18787；proxy 禁用 | passed |
| 数据/JWT/配置/skills | 全部临时运行目录，CTF_CONFIG 指向不存在的临时配置；不读取开发 config/JWT | passed |
| 浏览器 | Windows Edge headless + CDP，1440×1000；同源静态/反代入口 127.0.0.1:18789，API 转独立后端 | passed |
| 开发栈 | 未请求 9787/9788，未重启任何既有服务，未连接开发库 | passed |
| LLM | artex_test 的 llm_profiles 数量 0；CTF_LLM_PROVIDER/MODEL/BASE_URL、OPENAI_API_KEY、ANTHROPIC_API_KEY 均 unset；服务 engine idle | blocked |

PG 使用仅回环发布和临时 trust 认证，没有 DSN 密码；未复制开发库任何模型配置。临时测试用户密码随机生成，只驻留内存；JWT/认证头未打印。脚本会删除自己的临时 PG（含匿名卷），重新运行前必须按同名专用容器启动，不得将名称指向用户既有库。测试先串行完成，再在该临时库重建 public schema，供首用户 HTTP 初始化；从未对开发库执行此操作。

## 3. 指定测试与实际结果

| 目标 | 操作 | 预期 / 实际 | 门状态 |
|---|---|---|---|
| Agent / executor | `go test -count=1 -v ./agent/ ./executor/ -run Sidebar` | exit 0；46 个顶层测试 PASS，0 FAIL / 0 SKIP | passed |
| DB | 独立库执行 `go test -count=1 -v ./db/ -run Sidebar` | 7 顶层 PASS；21.408s；非全 SKIP | passed |
| Server | 同库串行 `go test -count=1 -v ./server/ -run '^TestSidebar'` | 28 顶层 PASS，0 FAIL / 0 SKIP | passed |
| 前端 5 套文件 | Node strip-types 运行 form-state、sidebar-assistant、connection/catalog/platform-spec-adapter | 108 PASS / 0 FAIL / 0 SKIP | passed |
| 类型检查 | `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false` | exit 0，未写 tsbuildinfo | passed |
| 文档门禁 | `node scripts/check-docs.mjs` | FAIL：热状态 4298 bytes > 4096；本轮读取时已存在，未越界修复 | failed |
| 通用文档 lint | `node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root .` | 0 error / 0 warning | passed |
| 脚本语法 | `node --check scripts/sidebar-assistant-smoke.mjs` | exit 0 | passed |

前端命令：

```sh
node --experimental-strip-types --test web/src/components/assistant/form-state.test.ts web/src/lib/sidebar-assistant.test.ts web/src/components/assistant/adapters/connection-adapter.test.ts web/src/components/assistant/adapters/catalog-adapter.test.ts web/src/components/assistant/adapters/platform-spec-adapter.test.ts
```

Server 测试退出阶段有 `sql: database is closed` 的后台日志；测试本身 PASS，不能将其描述为“无日志异常”。该信号未在独立运行服务中认定为产品失败。

### Docker Python：5 项真实执行，不是 mock

`executor/sidebar_python_test.go:323–388` 的 DockerRealSandbox 全部 PASS：

| 子项 | 预期 / 实际 | 状态 |
|---|---|---|
| 正向整理 | sum(range(6)) 输出 15；实跑 0.73s | passed |
| 无网络 | socket 外连得到 NETWORK_BLOCKED；0.68s | passed |
| 宿主路径 | 指定宿主 AGENTS.md 路径不可见；0.70s | passed |
| 超时回收 | 2 秒预算返回 timeout，容器回收；2.32s | passed |
| 非 root | os.getuid() 输出 65534；0.75s | passed |

限制：宿主路径项只证明该指定路径不可见，不宣称扫描过所有宿主路径。Fetch 私网/IP/重定向/DNS 与脱敏负向测试在 agent 套件通过；它们是可控 resolver/transport 验证，**不是公开网页实读**。

## 4. 独立服务 HTTP 双 owner

使用实际监听服务，经 `/api/auth/init` 建 A，A 经 `/api/users` 建 B（两个账号 role 都是 owner），B 真正登录获取独立 token；A 创建会话、上传 1×1 PNG（HTTP 200）、发消息获得 run。无模型 run 实际 failed，随后仅在临时库插入标明 synthetic 的来源/提案/事件用于权限实测，**不冒充真实模型生成结果**。

以下为 B 使用 A 真实资源 ID 的实际状态码：

| 请求 | 预期 | 实际 | 状态 |
|---|---|---|---|
| GET /conversations/:id | 404 | 404 | passed |
| DELETE /conversations/:id | 404 | 404 | passed |
| GET /conversations/:id/messages | 404 | 404 | passed |
| POST /conversations/:id/messages | 404 | 404 | passed |
| GET /runs/:id | 404 | 404 | passed |
| GET /runs/:id/events | 404 | 404 | passed |
| POST /runs/:id/cancel | 404 | 404 | passed |
| PATCH /proposals/:id（discarded） | 404 | 404 | passed |
| POST /conversations/:id/images | 404 | 404 | passed |
| GET /conversations/:id/images/:imageId | 404 | 404 | passed |
| DELETE /conversations/:id/images/:imageId | 404 | 404 | passed |

列表对照：B GET /conversations 为 200 且不含 A 会话。来源无单独 HTTP route；A SSE 为 200，能读取 synthetic 来源 ID/内容；B 同一 SSE 为 404。此证据覆盖来源事件入口隔离，不将不存在的 `/sources` 路由返回 404 当权限证明。新上传图片由 A 实际上传，非只测不存在 ID。

## 5. Edge 浏览器实机结果

使用真实 CDP 鼠标点击与 Input.insertText，不修改产品状态实现。没有安装浏览器依赖。仅页面基础 API 走独立后端，无平台凭据、无外部平台请求。

| 目标 / 操作 | 预期 | 实际 | 状态 |
|---|---|---|---|
| 题目新建入口 | “让 AI 帮填”打开右侧栏 | `/ctf/challenges/new` 点击成功，目标“新建题目表单” | passed |
| 连接入口 | 添加连接→让 AI 帮填 | `/ctf/agent-hub` 同时存在 dialog 与 sidebar，目标“添加平台连接表单” | passed（仅显示/打开） |
| 连接模态键盘共存 | 侧栏能输入 | focus 侧栏说明框→Input.insertText；value 仍空，active aria-label=null | failed：SFA-P6-02 |
| 适配器入口 | 高级设置→新建→让 AI 帮填 | `/ctf/platform` 点击成功，dialog+sidebar，目标“新建适配器” | passed（仅显示/打开） |
| 平台候选入口 | 实操已加载候选帮填 | 独立库无平台账号/候选，本轮未造平台业务依赖或接真实平台 | not_run |
| 旧内嵌入口 | 四组均无旧聊天输入框 | 题目/连接/适配器 DOM 检查见新按钮；连接无 textarea，题目仅描述 textarea；候选组未实操 | not_run（全量门未通过） |
| 真正发送 | 新会话后 POST message 成功 | 输入说明、点发送；实际 message HTTP 404；UI 显示“资源不存在”与运行失败 | failed：SFA-P6-01 |
| 提案本地回填零业务写 | 点应用，本地变更且业务写=0 | 原计划用临时 PG synthetic 提案隔离验证；上游会话 ID 错误阻断，未到应用 | blocked |
| 撤销 / 字段冲突 | 实机恢复/整批拒绝 | 没有可应用提案，未运行 | blocked |
| 窄屏 | 390px drawer 可见无横向溢出 | 首轮在 390×844 有 dialog；scrollWidth=390、innerWidth=390 | passed（仅抽屉渲染/宽度） |
| 跨页发送返回、弹窗取消同名重开、停止/重连、Tab/Escape、拖宽 | 实操生命周期 | 未补齐，不能由单测代替 | not_run |
| 真实网页+图片+Python→来源提案→审核回填 | 一条完整实机正向 | 无可用模型；未进行真实模型调用与公网抓取；图片上传、Python 独立项通过不替代完整链 | blocked |

**浏览器证据限制**：本轮严格只写两产物，没有另存截图/视频；没有视觉截图复核，不能声称视觉验收完成。现有导出与当前源码未重新构建对账。浏览器用例不因“DOM 存在”而推定可交互；键盘测试正是推翻了先前显示成功的充分性。

## 6. Findings（交原作者）

### SFA-P6-01 / P1 / failed：新会话响应合同不一致，发送核心路径 404

- Symptom：真实题目页打开助手，输入 `P6 synthetic local fill`，点发送；代理真实转发 message 返回 404、无 run；界面保留用户发言但显示“资源不存在”与失败。
- Source：`server/sidebar_assistant_api.go:1294` 返回 `{conversation: conv}`；`web/src/lib/sidebar-assistant.ts:155–156` 直接声明/返回裸 SidebarConversation，没有解包；`assistant-provider.tsx:367–369,569–572` 使用 `created.id`。
- Consequence：实际会话 ID 为 undefined，发送、后续提案和回填链路不可用；没有模型也能复现，不能归因于模型缺失。
- Remedy：由原作者对齐实际 HTTP 响应与前端消费，补真实响应 fixture 的跨层合同测试；独立验证者修后从新会话发送重跑。不在验证代理中解包绕过此 bug。
- Verdict：CHANGES_REQUIRED，未修未关闭。

### SFA-P6-02 / P1 / failed：连接模态打开时，侧栏键盘不可达

- Symptom：添加连接 dialog 打开，点“让 AI 帮填”，sidebar 和 dialog 同时可见；调用侧栏 textarea.focus 后用 CDP Input.insertText，textarea value 仍为空，焦点不在该 textarea。
- Source：`connection-form-dialog.tsx:233` 使用默认 modal DialogContent；`ui/dialog.tsx:62–75` 仍为 Radix 模态内容及外部交互限制。`assistant-sidebar.tsx:84–99` 只剥离 aria-hidden/inert，未解除/协调 modal focus trap。
- Consequence：显示共存不等于交互共存；用户不能在保持表单打开的情况下向副驾输入说明。
- Remedy：原作者解决真实模态焦点域与侧栏共存，并回归键盘、鼠标、Tab/Escape 与焦点恢复；不能只提高 z-index 或去 aria-hidden。
- 根因置信度：高（实机焦点失败 + 当前源码吻合），但未修改 Radix 配置做反证实验。
- Verdict：CHANGES_REQUIRED，未修未关闭。

### SFA-P6-03 / 既有文档门禁 / failed

`node scripts/check-docs.mjs`：`.context/PROJECT_STATE.md` 4298 bytes > 4096；不在本轮写入白名单，交单一收尾者修。通用 lint PASS 不抵消项目门禁 FAIL。

## 7. 失败历史与重跑

1. 第一轮 driver：Windows cmd 包装器引用问题，启动等待 timeout；不是产品失败；清理成功。
2. 修正验证脚本 Windows argv 后：独立服务/双 owner/图片/来源权限通过；平台适配器因高级折叠未打开而未操作。
3. 打开高级设置后：适配器按钮与模态/侧栏显示通过；synthetic 提案等待超时。
4. 使用真实键盘输入并补 HTTP 诊断：定位会话发送 404，发现模态焦点失败。失败未通过产品补丁重跑，仍保留 failed。
5. 最后只增强验证脚本记录 undefined conversation 的诊断字段，运行 `node --check` 通过；此最后日志增强未再跑完整 E2E，以上结论取自第 4 轮真实输出。

本轮没有静默将退出 0 视为全部门绿：第 2 轮脚本可 exit 0，但明确包含 blocked/not_run。第 4 轮脚本 exit 1；报告为未通过。

## 8. 清理与收尾条件

每轮 finally 清理自己的 cmd/服务进程树、Edge 进程树、静态反代和临时运行目录；`docker rm -f -v ctf-sidebar-p6-pg` 成功。由于 Windows 无进程组优雅信号，本轮由任务树强制回收临时服务，**不将此作为产品优雅停止 PASS**。

最终独立复核：

- `docker ps -a --filter name=ctf-sidebar`：空。
- `docker ps -a --filter name=ctf-sidebar-py-`：0 残留。
- 回环端口 18787 / 18789 / 55436 均重新绑定成功（free）。
- 9787/9788 和既有 PG/worker/靶场容器未操作。
- 产品改动文件列表与开工一致，只有本轮两份授权产物新增；未 stage/commit/push。
- feedback 扫描没有匹配“状态: 待填写”；本轮不新增问卷。

**首轮不满足收尾（历史结论）**：2 项 P1 未关闭；真实模型闭环 blocked；第四迁移入口与生命周期未跑齐；静态产物身份及视觉截图未复核；项目文档门禁既有 FAIL。下一步由原作者先修 SFA-P6-01/02，再由独立验证者重跑失败点与影响路径；模型接入必须使用明确授权的验收配置，不借开发库秘密。

## 9. 修复后独立实机重跑（2026-12-01）

### 范围与身份

原作者修复后，从失败点重跑；§1–8 为首轮历史，不代表最新状态。本轮仅修改 `scripts/sidebar-assistant-smoke.mjs` 与本文件；未修改产品代码、热状态、计划或问卷，未 stage/commit。脚本现自建临时 PG，只按自己创建的容器 ID 清理；同名容器或占用端口存在即拒绝复用，不再 DROP schema。真实鼠标点击说明框后以 CDP `Input.insertText` 输入；撤销按钮匹配当前带字段数文案。

HEAD 仍为 `bc8efa44bd7abe8da979f5f5cb87b988750332a1`，含既有未提交产品改动。后端当前树新编译，经临时 `start.bat` 启动；浏览器直接使用最新现有 `web/out`，题目页导出 mtime 为 `2026-12-01T07:18:17.083Z`。本轮未重建导出，不把 mtime/指纹当成源码与导出逐字对应证明。

| 身份 | SHA256 |
|---|---|
| 源码（脚本 identity 的 agent/executor/db/server/web/src 路径及字节） | `294dc144c44311d1dea306c8f0fd9b56d7b64e05234dba57e8898329f628d4a8` |
| web/out 全目录（相对路径及字节） | `983a8ad16ef948b8c78c8cd4f60c7aedecd777700db5022e2ea8dd268cb1f6a1` |
| 新编译后端二进制 | `de63476c3b41b33456ba2f4503f25a25210481892c8d3bf570d3575e1ae92a58` |

运行前后源码与导出指纹一致。隔离环境为 `postgres:16-alpine`、独立 `artex_test`、回环端口 55436；后端 18787，静态/反代 18789，Edge headless 1440×1000。未请求 9787/9788，未使用开发库/config/JWT/模型凭据。

### 命令与判据

```sh
node scripts/check-docs.mjs
node --check scripts/sidebar-assistant-smoke.mjs
MSYS_NO_PATHCONV=1 node scripts/sidebar-assistant-smoke.mjs
```

脚本内部再次运行文档门禁。最终主会话完整实跑输出：`SUMMARY {"passed":35,"failed":0,"blocked":1,"not_run":0}`；exit **1**，原因是保留真实模型 blocked，不将其伪装成全绿。子验证者先行跑过同一失败点；曾因脚本旧撤销文案匹配阻断，修正脚本后完成重跑，不计产品缺陷。最终主会话使用用户指定的精确库名 `artex_test` 再跑一遍，以下资源 ID 与证据取自该次运行。

| 目标 | 本轮实测证据 | 状态 |
|---|---|---|
| SFA-P6-03 热状态预算 | 3326 bytes；项目门禁 `硬检查: PASS errors=0` | passed，关闭 |
| SFA-P6-01 新会话解包 | 题目新建页实际点击发送；创建会话恰好一次 HTTP 201；消息 HTTP 202；真实 run 与 conversation 在 PG 匹配，URL 无 undefined | passed，关闭 |
| SFA-P6-02 模态焦点共存 | 添加连接→让 AI 帮填；鼠标点击 textarea、`Input.insertText`；`active=true,value="P6 modal focus",dialog=true` | passed，关闭 |
| synthetic 本地回填 | 真实 run 终止后，仅临时 PG 注入 completed run/proposal/SSE；点应用后 input 含 `P6 local fill`；业务写请求 0，全部写请求 1（助手 API） | passed |
| 一次撤销 | 真实点击一次撤销；所有 input 值与应用前精确一致；应用及撤销合计业务写请求 0 | passed |
| 双 owner 回归 | B 对 A 会话/消息/run/SSE/cancel/proposal/image 共 11 条请求均 404；B 列表不含 A；A SSE 200 | passed |
| 图片上传 | 独立服务接收 PNG，HTTP 200 | passed |
| 真实付费模型网页+图片+Python闭环 | `llm_profiles=0`；继承模型/key 环境为空；真实 run 实际 failed；未复制开发凭据或访问公网作为模型证明 | blocked |

最终浏览器会话 ID：`9b4f0878c6baa4e6c5e6554c6c2559e2`；run ID：`bb7da85ae31046c1911151c98b7451fc`。创建会话响应由代理原样转发，未在验证层解包或修补产品；synthetic 提案只证明浏览器回填/撤销，不证明模型生成。

### 清理与最终 Verdict

- finally 对本轮 Edge 和启动器/服务进程树执行回收，两次 taskkill exit=0；不据此声称产品优雅停止通过。
- 仅删除本轮创建的 PG 容器 ID及匿名卷；临时运行目录删除成功，静态反代关闭。
- 最终 `docker ps -a --filter name=ctf-sidebar` 为空，覆盖 `ctf-sidebar-py-*`，残留数 0。
- 18787 / 18789 / 55436 清理后重新绑定检查均 passed；未重启或清理开发栈。
- 首轮全部单测/类型检查、平台候选入口、其他生命周期和视觉截图验收本轮未重跑；该脚本的 not_run=0 只指本轮脚本内判据，不覆盖这些未纳入用例。

**最终 Verdict：本次要求的失败点重跑已完成，SFA-P6-01/02/03 关闭，本地回填与一次撤销通过；P6 全量仍 BLOCKED。** 真实模型完整闭环缺少独立验收配置，其他首轮未跑项不因本轮通过自动关闭。后续仅使用明确授权的验收模型配置，不借用开发库秘密。
