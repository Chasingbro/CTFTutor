# 项目热状态

> 每轮实现收尾刷新。只放「现在在哪、卡在哪、下一步」，设计细节见计划书。

## 当前阶段

**阶段 A–E 已实现**（计划书 §10）。代码在仓库根，`upstream/artex/` 保持只读快照。

## 本地开发环境（2026-11-10）

- Go 1.26.3 安装在 `C:\Tools\go`，用户 PATH 已加入 `C:\Tools\go\bin`；`go env GOPROXY=https://goproxy.cn,direct`。
- 日常启动：`./dev.sh` → 后端 `:8787`、流量代理 `:8788`、前端 `http://localhost:5173`。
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

- `shortest_path` 自动推导目前按「checkpoint 数」给下界，不是真正的最短路径求解；
  人工确认流程已留字段 `shortest_path_source=derived`。
- 卡点诊断的 LLM 复核通道未接（规则四分类已完整）；按计划书，LLM 输出不进 CCI。
- 全量 `go test ./...` 仍有一个上游遗留失败（`agent.TestGraphOverviewExpandsAssociatedCompanyScope`，
  在 pristine 上游同样失败）与一个跨包 `TempDir` 清理竞态（`./server/` 单包运行 exit=0）。
- 三道真实题目（web / crypto / rev）的端到端仍未造；G1/G2 验收判据待实测。

## 下一步建议

1. 造三道真实题目跑通端到端，校验 G1（flag 硬校验 ≥2/3）与 G2（全程不含 flag 形态）。
2. 前端交互细节复验：题库筛选、复盘导出下载、选手进度切换。
3. LLM 复核通道接在 `coach.Classify` 的 `TypeUnknown` 分支，强制引用 `activity.id`。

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
