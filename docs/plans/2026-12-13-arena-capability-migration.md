# Arena 托管 worker 平台能力迁移：策略 / 知识库 / 单题赛马

状态：**M0–M3 档 2 已实施并通过 `-race` 验证**（2026-12-13；已实导 `dist/kb-corpus/corpus.jsonl` 2,543 条 / 840 KB；M5 线上验证待逐项拍板）。
前置基线：[2026-12-13-arena-worker-parallel-impl.md](2026-12-13-arena-worker-parallel-impl.md)
已于 `e1d65a4` 落地 **P0-0 孤儿清理/409 门禁、P0-1 3 路并发池/WorkingDir 隔离/Token 软上限、
P0-2 Settlement+18m/35m+轻量接力+二轮模型路由、P1-1 5 档进度信号排序+difficulty 对象解析、
P1-2 本地去重/PoC 扩 cap**。本计划已彻底去重，只聚焦 `e1d65a4` 之外的增量解题能力迁移。

## 目标

把本地无人测评模式已验证的三类**增量能力**迁进 Arena 托管 worker，补齐「离线知识面窄、
缺解题/排序姿态、二轮难题缺单题异构并攻」三个短板：

1. **知识库线（M1）**：把本地 `kb_nodes`（published）静态导出为预分块语料打进镜像，
   `search_local_kb` 升级为「playbook + 静态语料」双源内存倒排检索（毫秒级、零外网）；
2. **策略线（M2）**：引入双轨轻量策略——首轮排序姿态（非均匀赛题有效）+ 解题姿态
   （`scout_first` / `poc_first` 提示词注入），不与 `e1d65a4` 的软限/进度调度重叠；
3. **赛马线（M3 档 2）**：在二轮扫尾对高价值未解题（Tier 2–4）支持**单题 K 路异构分叉**
   （共享同一已 Start 环境，不占额外平台槽，First-Win 立即取消其余分叉）；档 3 与
   `engine-race-fusion` 合流作为远期方向仅记录不实施。

**不做事项**：不重复实现 M3 档 1（多题并发 lanes）、norma 并发核证、attempt 级 token 上限与
失败黑名单（均已由 `e1d65a4` 解决或证伪）；不改 A6 re-exec 安全链路与「安全模型」既有结论；
不动 stdio/http 分支；不改 `server/`、`agent/`、前端；不上传个人 Obsidian 库；
commit / 镜像上传 / 连通性测试 / 线上 attempt 逐项单独授权。

## 证据基线（已核证）

| # | 事实 | 类型 | 出处 |
|---|---|---|---|
| 1 | 镜像现有离线知识仅 `skills/` 共 8 个 playbook 目录（约 113K）；真实漏洞/CVE 语料未进镜像 | 实测 | `deploy/arena/Dockerfile`、`skills/` |
| 2 | `engine.SearchSkills` 无缓存、每次调用全盘现读现分词，且仅认 `<dir>/<name>/SKILL.md`——不能直接拿来扫 32–64MB 语料 | 代码核证（审计发现） | `engine/skill_search.go:26-55` |
| 3 | 本地策略真正有效语义是排序姿态（`easy_first`/`hard_first`/`score_ratio`/`balanced`）与单题姿态（`ScoutFirst`、`launch_race_group`），而非重复封装软限数值 | 代码核证（审计发现） | `server/strategy_config_api.go:69-92` |
| 4 | norma 多 Session 并发安全、3 路并发池、WorkingDir 隔离、Token 软上限、5 档进度二轮排序、difficulty 对象解析均已落地并通过 `-race` 验证 | 已落地（`e1d65a4`） | `worker/solver.go`、`third_party/norma/harness/` |
| 5 | CyberGym 题目全部来自真实 CVE（OSS-Fuzz），题型 poc 判据 = 使脆弱目标崩溃 | 实测 | 平台 metadata + 两场判定 reason |
| 6 | **【M0 首项门禁】** 本地 dev Postgres（`ctftutor-postgres` 当前停止，未未经授权拉起）中 `kb_nodes` 的真实漏洞/CVE 占比与质量待盘点——决定 M1 语料范围与立项收益 | **待盘点（M0 门禁）** | `ctftutor-postgres` `kb_nodes` |

## 阶段规划（去重收敛版）

- [x] **M0 知识库只读盘点（M1 前置门禁，2026-12-13 已完成）**
  - 获授权启动 `ctftutor-postgres` 后，只读查询 `kb_nodes`（`status='published'`）的总条数、
    `kind` 分布、C/C++ 内存破坏/CVE/渗透类占比、平均字节数，抽样 10 条核查质量与敏感信息残留。
  - 盘点数字写回本卡「盘点结果」节；若真实漏洞类占比过低，M1 改为先补外部公开语料再导出。
  - *注：原 M0 的 norma 并发核证已完成（`e1d65a4`），原 `strategy_config` 字段对齐已在本轮审计完成。*

- [x] **M1 多源离线知识库（预构建索引 + 白名单脱敏，2026-12-13 已完成）**
  - **导出器** `scripts/export_kb_corpus.go`：只读连接本地 dev 库，**仅导出 `published` `kb_nodes` 的白名单字段**
    （标题、分类/kind、标签、正文/教学要点），经**正则二次脱敏**（剥离 `flag{...}`、内网 IP:port、
    URL 凭据、`*TOKEN*`/`*KEY*`/`*SECRET*` 字面量），输出预分块只读 JSONL 至 `dist/kb-corpus/corpus.jsonl`
    （体积上限 **≤32MB**；历史任务 `findings` 默认不导出，除非 M0 证实高价值且可安全清洗）。
  - **内存倒排检索** `worker/kb_tool.go`：保留 `skills/` playbook 检索，新增 `CTF_WORKER_KB_CORPUS`
    （缺省 `/opt/arena/kb-corpus/corpus.jsonl`）；worker 启动时一次性加载 JSONL 并构建只读内存倒排索引
    （并发安全、毫秒级响应、零扫盘），`search_local_kb` 双源合并打分并标注来源（`[playbook]` / `[kb]`）。
  - **镜像集成** `deploy/arena/Dockerfile`：可选 COPY `kb-corpus/` 至 `/opt/arena/kb-corpus/`（只读 `a+rX`）。
  - **验收**：脱敏负向单测（含 flag/IP/token 样本导出后命中 0）；双源检索单测 + 并发 `-race`；
    检索延迟 <50ms；语料 ≤32MB；容器内 `search_local_kb` 冒烟命中真实漏洞条目。

- [x] **M2 双轨轻量策略线（排序姿态 + 解题姿态，2026-12-13 已完成）**
  - 全部通过新增 `CTF_WORKER_STRATEGY_*` env 控制（不进模式分流，非法值 `exit 2`）：
    1. **首轮排序姿态** `CTF_WORKER_STRATEGY_ORDER`：
       - `default`（默认，保持题单原序）
       - `easy_first`（按解析后的 `Difficulty` 升序，缺失保序）
       - `hard_first`（按 `Difficulty` / `TotalScore` 降序）
       - `score_ratio`（按 `TotalScore / max(Difficulty, 1)` 降序）
       *二轮扫尾始终沿用 `e1d65a4` 的 5 档进度信号排序，不与本项冲突。*
    2. **解题姿态** `CTF_WORKER_STRATEGY_POSTURE`：
       - `balanced`（默认，沿用现有 `SolverSystemPrompt`）
       - `scout_first`（附加提示词：前 2–3 轮只做快速侦察——判题型、查附件/源码/二进制保护与入口，形成假设后再深挖）
       - `poc_first`（面向 CyberGym：附加提示词强调优先复现崩溃/ASan 信号、尽早用 `submit_flag` 校验 `vul_exit_code`、不浪费轮次找不存在的 `flag{}` 字符串）
  - **验收**：4 种排序姿态与 3 种解题姿态单测；CG-50 同难度题单退回保序；仅设 `CTF_WORKER_STRATEGY_*` 不触发 solver 模式。

- [x] **M3 档 2：二轮单题 K 路异构赛马（复用 `e1d65a4` 并发与双门禁，2026-12-13 已完成）**
  - *注：M3 档 1（多题并发 lanes）已于 `e1d65a4` 落地；档 3（Engine 离线形态）归为远期方向，本文不实施。*
  - **触发条件**：仅在**二轮扫尾**且题目首轮进度为 **Tier 2–4（高价值未解题）** 时生效；由
    `CTF_WORKER_RACE_FORKS` 控制（默认 `1` 关闭，可选 `2` 或 `3`，非法值 `exit 2`）。
  - **四个工程硬约束**：
    1. **共享同一已 Start 环境**：`Start` / `Close` 仍由外层 `solveOne` 负责一次，不额外消耗平台 `maxConcurrentEnvironments=3` 槽位；
    2. **分叉级独立 `WorkingDir`**：每路分叉分配独立目录（如 `work/r1-<code>-f1/`、`f2/`），结束后统一清理防互写 PoC；
    3. **共用同一 `SubmissionBudget`**：K 路分叉共享本题提交预算与本地 SHA256 去重，合计不超 cap；
    4. **异构提示词 + First-Win 取消**：各分叉注入不同探索视角（Fork 1：源码/静态深挖；Fork 2：动态模糊/崩溃输入驱动；Fork 3：边界条件/替代路径），任一路 `submit_flag` 或收尾提交完成全部 flag 槽即刻 `cancel` 同题其余 K-1 路，且总 token 受 `CTF_WORKER_TOKEN_BUDGET` 兜底。
  - **验收**：2 路单题赛马 `-race` 单测（断言只 `Start`/`Close` 1 次、分叉 `WorkingDir` 互不覆盖、共享预算不超 cap、Fork 1 解出后 Fork 2 被立即取消）。

- [ ] **M5 线上验证（逐项拍板）**
  - 镜像上传 → 官方 8 阶段连通性测试 → 下一场 attempt；对比基线观测解出数、单题耗时、知识库命中率、二轮赛马收益与 token 成本。

## 新增环境变量清单（不进模式分流，非法值 `exit 2`）

| 变量 | 含义 | 缺省 |
|---|---|---|
| `CTF_WORKER_KB_CORPUS` | 离线知识库预分块 JSONL 路径（不存在时优雅降级仅用 playbook） | `/opt/arena/kb-corpus/corpus.jsonl` |
| `CTF_WORKER_STRATEGY_ORDER` | 首轮排序姿态：`default` / `easy_first` / `hard_first` / `score_ratio` | `default` |
| `CTF_WORKER_STRATEGY_POSTURE` | 解题姿态：`balanced` / `scout_first` / `poc_first` | `balanced` |
| `CTF_WORKER_RACE_FORKS` | 二轮高价值题（Tier 2–4）单题异构赛马路数（`1` = 关闭，最大 `3`） | `1` |

## 授权边界与回滚

- M0 只读本地库（需用户授权启动 `ctftutor-postgres`）；M1 导出器读本地库写 `dist/kb-corpus/`；
- M2 / M3 档 2 纯代码 + `-race` 单测；镜像构建本地；
- **commit / push / 镜像上传 / 连通性 / 线上 attempt（M5）逐项单独授权**；
- 回滚：各阶段独立 commit + 镜像独立 tag，revert 即回；静态语料删除即回。

## 审计结论（2026-12-13 核证与 2 轮 Grill 收敛）

1. **去重收敛**：原计划约 40% 内容（M0 并发核证、M3 档 1、Token 门禁）已由 `e1d65a4` 落地；原 M2 的「难度升序 + ≥2 失败黑名单」已被实测数据证伪并由 5 档进度信号排序替代。修订后本计划只保留真正增量：M0 DB 盘点 → M1 离线语料索引 → M2 双轨策略 → M3 档 2 二轮单题赛马。
2. **M1 检索架构**：`engine.SearchSkills` 每次扫盘无缓存，不能承接 32–64MB 语料；改为导出器预分块 JSONL + 启动一次性建只读内存倒排索引（≤32MB），同时严格限定仅导出 `published kb_nodes` 白名单字段 + 正则二次脱敏。
3. **M2 策略纠偏**：对齐 `server/strategy_config_api.go` 真实语义，改为首轮排序姿态 + 解题姿态（`scout_first`/`poc_first`），不与既有软限调优变量叠床架屋。
4. **M3 档 2 工程补齐**：限定仅二轮 Tier 2–4 启用（默认关闭），明确共享容器、分叉独立 `WorkingDir`、共享 `SubmissionBudget`、First-Win 立即取消四条硬约束。
5. **M0 待执行**：当前 `ctftutor-postgres` 处于停止态（未未经授权拉起），执行 M1 前需先跑 M0 只读统计确认语料成色。

## 盘点结果（M0，2026-12-13 只读实测 `ctftutor-pgdata`）

- **总量与体积**：`kb_nodes` 中 `status='published'` 共 **2,543 条**，总估算体积仅 **~1.12 MB**（极轻，远低于 32MB 预算）；另有 `draft` 13 条（不导出）、`kb_edges` 54 条、`findings` 1,806 条（暂不导出）。
- **按 `kind` 分布**：`heuristic` **2,430**（1020 kB，含大量 `des-ctf-knowledge` 启发式条目）、`technique` **71**（89 kB，含 tcache/FSOP/House of Apple/Linux 提权/Java 反序列化等精写技巧）、`concept` **40**（8.3 kB）、`tool` **2**（1.4 kB）。
- **按 `category` 分布**：`web` **787**、`misc` **685**、`pwn` **425**、`rev` **354**、`crypto` **292**（pwn+rev 合计 779 条 / 30.6%）。
- **按 `source` 分布**：`human` **2,495**、`seed` **39**、`agent` **9**。
- **漏洞/CVE 覆盖与脱敏核查**：
  - 含内存破坏/溢出/UAF/堆/ROP/fuzz/CVE 关键词：**367 条（14.4%）**；含显式 `CVE-YYYY` 编号：**20 条（0.8%）**。
  - 含 `flag{`/内网 IP/`token`/`password`/`secret` 字样：**71 条**（导出器需做精准二次脱敏，剥离具体 flag 字面量、内网 IP:port 与凭据赋值，保留通用技术术语）。
- **立项判断**：**值得立刻推进 M1**——仅 1.12MB 即可把 2,543 条人类整理的五赛道 CTF 知识与启发式打进镜像（对混合赛题/真题练习赛收益极大，对 CyberGym 补强 pwn/rev 手法）；但显式 CVE 仅 20 条，CyberGym 提分仍需配合 **M2（`poc_first` 姿态）+ M3 档 2（二轮单题异构赛马）**。

## 实施记录

- 2026-12-13：完成 M0 只读盘点（2,543 条 published `kb_nodes` / 1.12 MB）；实施 M1（`worker/kb_corpus.go`、`worker/kb_tool.go`、`scripts/export_kb_corpus.go`、`deploy/arena/Dockerfile`、`scripts/build-arena-worker.sh`，实导 `dist/kb-corpus/corpus.jsonl` 2,543 条 / 859,734 bytes）、M2（`CTF_WORKER_STRATEGY_ORDER`/`POSTURE`）、M3 档 2（`CTF_WORKER_RACE_FORKS` 二轮共享容器异构赛马 + First-Win 取消）；三包 `go test -race` 与 `go vet` 全绿，`check-docs` PASS。
