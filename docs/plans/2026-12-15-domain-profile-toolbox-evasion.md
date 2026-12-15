# 综合攻防能力域路由、分层专精镜像与对抗规避实施计划（D1–D5）

状态：**D1–D5 全部落地并通过分层验收（`ctf-toolbox-pentest:local` 22/22 PASS、`ctf-toolbox-binary:local` 12/12 PASS、`artex_test` 集成测试 PASS、`tsc --noEmit` 0 错误、58 张种子卡校验通过）**（2026-12-15）。
前置基线：`2b828cd`（K1–K5 程序性实战卡 + RRF 混合检索 + Planner 5 护栏）与 `1df34c7`（`rc-6` 崩溃信号标注 + `rc-7` 已解阻断与发现收敛）。

## 目标与范围（Grill 收敛结论）

围绕 **① 二进制漏洞挖掘与利用（Pwn / Rev / Fuzzing A+B 兼顾）**、**② 多阶段内网渗透**、**③ 应用层/网络层对抗规避（WAF / 限速 / TLS 指纹）** 三个方向，将系统从「全赛道共用单一工具镜像 + 2 分钟同步 Bash」升级为 **能力域 Profile（Domain Profile）驱动的联动架构**：

1. **方案 A：Docker 分层专精镜像 + 不断隧道的跨阶段热切**（BuildKit 共享基础层，落在 E 盘 `E:\DockerData`）。
2. **四维联动 Profile**：一次题型识别同时联动 `工具镜像` + `模型/思考档位` + `同步/后台异步执行范式` + `K3 专属推卡与 Skill 白名单`。
3. **两级容器回收**：主容器（`-pentest`）随评测任务存活保隧道；按需热切容器（`-binary` / 未来 `-cloud`）采用 **引用计数 + 10 分钟空闲 TTL + 评测任务终结兜底清理**，绝不因单子意图退出而误杀并发题或接力后台作业。
4. **合规边界（硬规则）**：全部工具、WAF 规避与异步作业严格受 `probe.AllowedTarget` / `task_scope` 与 OpenVPN L3 路由约束，仅面向已授权靶场目标；不做主机侧免杀/恶意持久化。

---

## 架构总览

### 1. 分层工具镜像树（`deploy/toolbox/`）

| 镜像 Tag | 基座 | 核心增量工具链 | 预计增量 |
|---|---|---|---|
| `ctf-toolbox-base:local` | 现有 slim 底座 | Python 3.12、`curl`/`jq`/`nmap`/`socat`/`proxychains4`/`git`/`tmux` | 共享底座（~2.2GB） |
| `ctf-toolbox-pentest:local` | `FROM ctf-toolbox-base:local` | 现有 `Dockerfile.lateral`（`fscan`/`chisel`/`gost`/`hydra`/`impacket`）+ 应用层规避与 Web 利器（`ffuf`/`sqlmap`/`httpx`/`curl_cffi` 浏览器 TLS 指纹 + 精简 WAF/路径字典） | +~2.5GB |
| `ctf-toolbox-binary:local` | `FROM ctf-toolbox-base:local` | **A 利用**：`gdb` + `pwndbg`、`pwntools`、`ROPgadget`/`ropper`、`one_gadget`、`patchelf`、`checksec`、`radare2`、`qemu-user`、`z3-solver`；**B 挖掘**：`clang`/`ASan`/`UBSan`、`afl++` | +~2.5GB |
| `ctf-toolbox-cloud:local` | 预留（本轮不建） | 未来补 `kubectl`/`cdk`/`trivy`/`awscli` | — |

> 说明：默认 `defaultBenchmarkToolImage` 保持兼容（可将 `ctf-toolbox-pentest:local` 同时打 `ctf-toolbox-slim:local` 别名，保证未启用多 Profile 的旧路径零回归）。

### 2. 跨阶段热切与生命周期（零断隧道、零并发冲突）

- **容器命名**：`ctftutor-bench-worker-<taskID>-<profile>`（`<profile>` ∈ `pentest | binary`）。
- **共享资源**：同一评测任务下的所有 Profile 容器共享同一个 OpenVPN 网络命名空间（`--network container:ctftutor-vpn-<taskID>`）与同一个宿主机共享工作卷（`CTF_WORK_ROOT`，默认 `data/tasks/<taskID>`，已通过 NTFS Junction 落盘 `E:\CTFTutorData\data`）。
- **回收规则**：
  - `-pentest` 主容器：随整场评测任务暂停 / 完成 / 删除销毁。
  - `-binary` 热切容器：Engine 维护每任务每 Profile 的活跃意图引用计数与 `lastUsedAt`；**单子意图退出不销毁**；后台巡检器发现 `activeRefs == 0 && idle >= 10m`（或该 Profile 对应题目全部 `solved/stopped`）时自动停毁回收内存；整场评测任务暂停 / 完成 / 删除时按前缀全量清理。

### 3. Profile 自动识别与热切状态机

- **确定性初判（开题 0 延迟）**：
  - 题面/附件含 `.elf`/`.bin`/`.so`/`.c`/`.cpp`/`libc`/`pwn`/`rev`/`overflow`/`uaf`/`fuzz` 或纯 TCP 非 HTTP 目标 → 初判 `binary`；
  - 其余 Web / 运维面板 / 内网渗透题 → 初判 `pentest`。
- **盘中热切（混合判定）**：
  - 新增工具 `activate_profile(profile: "pentest" | "binary", reason: string)`，允许 L1 Scout、Worker（跨阶段发现本地 ELF/SUID 需调试或二进制题需连内网 Web）或 Planner 显式激活第二个 Profile；
  - 激活动作写入任务活动流与挑战状态表（`active_profiles TEXT[]`），前端任务详情页可见且支持人工一键覆写/切换。

---

## 分阶段实施计划（D1–D5）

### D1：分层工具镜像构建与离线门禁
- **文件落点**：
  - 新建 `deploy/toolbox/Dockerfile.base`、`deploy/toolbox/Dockerfile.pentest`、`deploy/toolbox/Dockerfile.binary`（保留 `Dockerfile.lateral` 兼容历史引用）。
  - 扩展 `scripts/verify-toolbox-image.mjs` 支持 `--profile pentest|binary`，在 `--network none` 离线模式下逐项冒烟：
    - `pentest`：原有 19 项 + `ffuf`/`sqlmap`/`httpx`/`python3 -c "import curl_cffi"`。
    - `binary`：`gdb`/`pwndbg`/`python3 -c "import pwn, z3"`/`ROPgadget`/`one_gadget`/`patchelf`/`checksec`/`r2`/`qemu-x86_64`/`afl-fuzz`/`clang -fsanitize=address`。
- **验收标准**：双镜像在 E 盘 Docker 环境构建完成，离线烟测 100% PASS。

### D2：多 Profile 容器调度、热切工具与两级回收
- **文件落点**：
  - `db/schema.sql`：`task_challenge_state` 幂等增列 `active_profiles TEXT[] NOT NULL DEFAULT '{}'`。
  - `server/benchmark_container.go`：支持按 `(taskID, profile)` 锁控懒拉起 `ctftutor-bench-worker-<taskID>-<profile>`、引用计数 + 10 分钟空闲 TTL 回收协程、任务终止按前缀全量清理。
  - `server/domain_profile.go`（新建）：确定性初判函数 `InferChallengeProfile(title, desc, attachments)` + `activate_profile` 工具实现 + Profile → Agent Role / Model 路由解析（如 `binary` 优先匹配 `worker-binary` Agent 绑定模型，未配时回退 `worker`）。
  - `server/engine.go`：Worker 启动前按题目的生效 Profile 挂载对应容器与模型，并把 `activate_profile` 注入工具集。
  - `server/domain_profile_test.go`（新建）：覆盖初判准确性、并发引用计数保护、空闲 TTL 回收与任务终结全清理。
- **验收标准**：`go vet` + 独立库 `artex_test` 单测全 PASS（0 SKIP）。

### D3：异步后台作业协议（打通 Fuzzing 与长扫描）
- **文件落点**：
  - `agent/docker_bash.go`：新增轻量后台作业工具组（或 `DockerBash` 扩展模式）：
    - `bg_run(command, workdir, timeout_sec)`：容器内以 `nohup ... > /work/bg/<job_id>.log 2>&1 & echo $!` 启动，立即返回 `job_id`、PID 与日志路径（上限单任务同时 2 个后台作业，防资源耗尽；同样受安全底线正则约束）。
    - `bg_status(job_id, tail_lines)`：返回存活状态、已耗时、日志尾部（≤ 4KB），若是 `afl++` 作业自动摘要 `fuzzer_stats` 与 `crashes/` 数量。
    - `bg_stop(job_id)`：终止作业进程组并回收。
  - `agent/docker_bash_test.go`：覆盖参数校验、并发上限、安全底线拦截与 `afl++` 状态摘要解析。
- **验收标准**：`go test ./agent/` PASS；容器内实测 `afl-fuzz` 后台运行 60s 不触发 2 分钟前台超时，可正常轮询与停机。

### D4：多阶段渗透自愈 + 应用层对抗规避 + 二进制/WAF 种子实战卡
- **文件落点**：
  - `server/engine.go`（或 `server/foothold_probe.go` 新建）：**接力前 1 秒隧道确定性探活**——若该题 Foothold 账本登记了 SOCKS/`chisel`/`gost` 通道，新 Worker 启动前在容器内做一次 1 秒 TCP/SOCKS 探活，将「通道存活 / 已断（附重建命令）」置顶写入接力上下文。
  - `server/kb_fingerprint_push.go`：**WAF/限速特征自动触发推卡**——检测最近工具输出/态势中的 `403`/`406`/`429`/`ModSecurity`/`Cloudflare`/`雷池`/`安全狗`/`WAF` 等特征时，自动将 WAF 规避实战卡置顶推入（仍受 1500B 上限约束）。
  - `kb/playbooks/seed_playbooks.jsonl`：追加 **18–22 张高密度种子卡**：
    - `binary_pwn`（12–14 张）：ELF 保护速查与架构识别、栈溢出与偏移定位、ret2libc/PIE 泄露、格式化字符串任意读写、堆 UAF/tcache poison、ASan/UBSan 崩溃归因、`pwntools` 远程交互与超时处理、AFL++ 最小 Harness 编写与语料变异、`bg_run` 后台 Fuzz 轮询与 Crash 去重、反模式（硬猜 libc 版本 / 前台死跑 Fuzz 超时）。
    - `waf_evasion`（6–8 张）：分块传输绕过、双 URL/Unicode/十六进制编码绕过、`Content-Type` 切换（JSON/multipart/form）、HTTP 参数污染与方法覆盖、`curl_cffi` TLS 指纹伪装、`ffuf -rate` 慢速降噪防 429 封禁、反模式（遇 403 硬扫全字典触发封 IP）。
  - `skills/binary-fuzz-exploit/SKILL.md`（新建）与 `skills/waf-evasion/SKILL.md`（新建）：规范二进制异步挖掘与 WAF 渐进式绕过工作流。
- **验收标准**：`seed_playbooks.jsonl` 全量 JSONL schema 校验 0 错；`artex_test` 覆盖隧道探活注入与 WAF 指纹推卡。

### D5：前端可视化与按 Profile 模型调配
- **文件落点**：
  - `web/src/components/ctf/`（任务详情挑战状态区）：展示每道题当前激活的 Profile 徽章（`pentest` / `binary`）、容器状态（运行中/空闲倒计时）、后台作业数量，并支持人工一键切换/叠加 Profile。
  - `web/src/app/(main)/system/agents/`：预置可选 `worker-binary` 角色槽位说明，支持用户给二进制解题单独绑定强推理模型、给渗透解题绑定高速模型（复用现有 `agents.llm_profile_id` 机制，无需改表）。
- **验收标准**：`cd web && npx tsc --noEmit` 0 错误；浏览器实测任务详情页与 `/system/agents` 交互正常。

---

## 阶段依赖与验证总表

| 阶段 | 依赖 | 核心产物 | 验收门禁 |
|---|---|---|---|
| **D1** 分层镜像 | E 盘 Docker 已迁完 | `Dockerfile.{pentest,binary}` + 离线烟测 | 已完成（`pentest` 22/22 + `binary` 12/12 离线全 PASS） |
| **D2** Profile 路由与热切回收 | D1 | `benchmark_container.go`、`domain_profile.go`、`activate_profile`、`benchmark_scheduler.go` | 已完成（`go vet` + `artex_test` PASS） |
| **D3** 后台异步作业 | D1 | `bg_run`/`bg_status`/`bg_stop` + AFL++ 摘要 | 已完成（`agent/` 5/5 PASS） |
| **D4** 隧道探活 + WAF 规避 + 20 张种子卡 | D2, D3 | `foothold_probe.go`、WAF 触发推卡、58 张种子卡、2 个新 Skill | 已完成（58/58 JSONL + `artex_test` PASS） |
| **D5** 前端 Profile/作业审计与模型槽位 | D2, D3 | `challenge-vault-panel.tsx` 徽章/热切、`system/agents` `worker-binary` 引导 | 已完成（`tsc --noEmit` 0 错误） |

## 风险与回退
- **镜像构建耗时与离线可复现**：`afl++`/`pwndbg` 依赖较多，D1 需固定 apt/pip 版本并在构建后立即跑 `--network none` 冒烟；若 `binary` 镜像构建失败，不影响现有 `pentest` 主链正常跑题。
- **后台作业僵尸进程**：`bg_run` 必须建独立进程组（`setsid`），`bg_stop` 与容器回收按 PGID 强杀，并限制单任务并发 ≤ 2、单作业最大时长 15 分钟自动终止。
- **跨 Profile 模型成本**：`worker-binary` 仅在用户显式在 `/system/agents` 绑定强推理模型时生效，未配置时默认沿用 `worker` 模型，不产生意外费用。
