# 开发者上手路径

> 面向**第一次接触本仓库、要使用和开发**的人。本文件只拥有「学习顺序 + 每段判据 + 代码阅读路线」，
> 不复述命令与排障——那些的 owner 是 [../deploy.md](../deploy.md)、[quickstart.md](quickstart.md)、
> [../architecture.md](../architecture.md)。
>
> 先读 [../../README.md](../../README.md) 知道这是什么，再按下面四段走。
> 全程「先能跑 → 再看懂在做什么 → 再读代码 → 再改代码」，不要一上来啃架构。

## 先认识 CTF 主流程

[快速入门](quickstart.md)带你完成第一道题，[概念手册](concepts.md)解释任务协作与判定。任务内发现用于记录观察，不等同于 checkpoint 或 flag 判定。

## 第一段：能跑起来（半天）

目标：有一个能登录、能看到界面的实例。**不追求理解任何内部机制。**

只学 **compose 栈**一套。三套栈抢同一个 9787 端口是本项目最容易卡死新人的地方，等需要热更新了再引入。

按 [../deploy.md](../deploy.md)「构建与启动」做三件有依赖的事：预拉基础镜像（经 `docker.1ms.run`）→ 带 HTTPS 代理 build → `up -d`。默认构建 `ctf-toolbox-slim`（Web/Pwn、Playwright、Python CTF 与基础逆向），需要 tshark/Ghidra/jadx 时再切 `ctf-toolbox` 完整镜像。

**判据**：
- `curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health` 返回 `{"ok":true}`
- 浏览器进 `http://localhost:9787` → `/setup` 建管理员 → `/login` 用该账号登录成功

**卡住只查** [../deploy.md](../deploy.md) 的排障表，覆盖 90% 新人故障（镜像拉取重置、GitHub/Playwright 下载失败、白屏、engine idle）。

**第一天就要知道**：没配 LLM 时后端 `engine idle`——能登录、能看界面，但任务不执行。**这不是装坏了**，是已知约束。配 LLM 走 [quickstart.md](quickstart.md) 第 1 步（环境变量或「系统 → LLM」页面）。

## 第二段：看懂它在做什么（1 天）

目标：建立**产品心智模型**，完全不碰代码。只有知道「一次解题发生了什么」，后面才读得懂包划分。

在 UI 上亲手走一条主线：**建题 → 派发 → 看 AI 解题 → 看 checkpoint 判定 → 看 writeup/复盘**。

边走边记牢三个核心概念（整个项目的骨架）：

1. **LLM 提议，确定性探针裁决**。flag 和 checkpoint 的判定必须走 `probe/`（五类探针），LLM 不能自证通过。这是本项目和上游 ARTEX 最本质的区别，也是合规边界的地基。
2. **两种模式**：`solve`（AI 自主解题）vs `coach`（执行类工具转 dry-run，给人类选手按 L1–L4 分级释放提示）。`tasks.mode` 默认值是 `solve`；历史 `pentest` 任务已迁移为 `solve` 并永久退役，不能恢复执行。
3. **三级合规边界**：local（回环）/ sandbox（登记 CIDR 的本地靶机）/ declared（人工确认的远程靶机）。**空白名单只放行回环地址，不会退化成「不限制」**。

**判据**：能用自己的话说清「为什么 flag 判定不能交给 LLM」。

材料只读 [../../README.md](../../README.md)「功能」节 + [../../AGENTS.md](../../AGENTS.md)「合规边界」表与「改造范围速查」四条。**不要读** [../../CTF-Tutor-计划书.md](../../CTF-Tutor-计划书.md) 全书（很长），按模块需要再查。机制原理（双图、planner/worker、收敛）可对照 [concepts.md](concepts.md) 读，但记得上面的口吻警告。

## 第三段：读懂代码结构（1–2 天）

这时才打开 [../architecture.md](../architecture.md)，**只读开头「包职责速览」那张 10 行的表**。下面的「能力→落点对照」有 70+ 行，当字典查，不通读。

### 路线一：一次请求怎么走到裁决

顺着代码读，理解「LLM 提议 → 探针裁决」落到哪几个文件：

```text
cmd/ctftutor/main.go      入口：三个 flag(-addr/-data/-proxy)、Manager、HTTP server、SIGTERM 优雅关闭
  → server/server.go       路由装配、BuildVersion
  → server/auth.go         JWT + owner-only + 越权一律 404（不是 403）
  → server/run_probe.go    把本任务 task_scope 注入 spec.scope
  → probe/probe.go         AllowedTarget() 纯函数裁决内核——合规边界的核心
```

### 路线二：源码怎么变成单二进制（最不直观的部分）

```text
web/  (Next.js 16 + React 19)
  → NEXT_EXPORT=1 npm run build:static   产出 web/out/（静态 HTML）
  → 拷入 server/webui/dist
  → CGO_ENABLED=0 go build -tags embedui ./cmd/ctftutor
       （靠 go:embed all: 前缀才能把 _next/ 内嵌进二进制）
```

**判据**：能回答这三个问题——
- 为什么改了前端要重新 build 二进制？（前端是静态导出后内嵌进 Go 二进制的）
- 为什么漏了 `-tags embedui` 会白屏？（没有这个 tag 就不内嵌 `server/webui/dist`）
- 为什么容器 ENTRYPOINT 是 [../../start.sh](../../start.sh) 不是二进制？（它负责 SIGTERM 转发 + 崩溃退避重启，绕过它会导致 `docker stop` 时任务被硬杀）

## 第四段：能改代码

这时才引入 **dev 栈**：`./dev.sh`（后端宿主 `:9787` + air 热重载 + next dev `:5174`）。细节见 [../deploy.md](../deploy.md)「本机热更新开发」。

改代码前必须先记住两件事，否则会污染数据：

- **测试库隔离**：跑 `go test ./server/` 时 `CTF_PG_DSN` 必须指向独立的 test/e2e 库（库名含 `test`）。测试 Manager 会认领真实任务，连开发库会污染数据。而 DSN 不可达或库名不对时会**全 skip 也算「通过」**——这是项目明写的假绿陷阱，「全 SKIP 不算通过」。逐包 JSON 验证步骤见 [../architecture.md](../architecture.md)「验证命令」。
- **不默认清库**：[../../scripts/start.sh](../../scripts/start.sh) 的 `clean` 会销毁容器、库卷和整个 `data/`（含账号与题库），**绝不能当排障捷径**。

**判据**：能独立完成「改一处 → 本地验证 → 说清验证证据」，并知道每轮收尾要刷新 [.context/PROJECT_STATE.md](../../.context/PROJECT_STATE.md)。

入门练手任务建议挑边界清楚的小活：给某个 API 补一个 owner-only 过滤测试，或改一个前端页面文案走完整条「改代码 → dev.sh 看效果 → 跑 check/tsc」链路。验证命令见 [../../README.md](../../README.md)「测试」节。

## 必背：三套栈对照

这是本项目最隐蔽的坑——两套 Docker 栈容器名/卷名都不同、却抢同一个 9787。联调前先停掉另一套。

| 栈 | 入口 | 后端跑在哪 | 前端 | 容器 / 卷 | 用途 |
|---|---|---|---|---|---|
| dev 热更新 | [../../dev.sh](../../dev.sh) | **宿主进程** :9787（air 热重载） | next dev :5174 | 只依赖已有 `ctftutor-postgres`（宿主 5433） | 日常开发 |
| compose 栈 | [../../docker-compose.yml](../../docker-compose.yml) | 容器 :8787 → 宿主 9787 | 已内嵌进二进制 | `ctftutor-ctftutor-1` + 卷 `ctftutor_pgdata` | 标准部署 |
| 验收/演示栈 | [../../scripts/start.sh](../../scripts/start.sh) | 容器 :8787 → 宿主 9787 | 已内嵌进二进制 | `ctftutor` + `ctftutor-postgres` + 卷 `ctftutor-pgdata` | 一键验收 |

细节、端口覆盖变量与排障全部归 [../deploy.md](../deploy.md) owner，本表只帮你分清「现在是哪套」。

## 新人高频坑速查

| 坑 | 真相 |
|---|---|
| 登录了但任务不动 | 没配 LLM，后端 `engine idle`，不是 bug |
| 改了前端页面没生效 | 前端是静态导出后**内嵌进二进制**的，要重新 build；dev 栈才有 HMR |
| 页面白屏 | 手工编译漏了 `-tags embedui` |
| 9787 端口被占 / 起不来 | 另一套栈在跑，先 `docker compose stop ctftutor` 或 `scripts/start.sh stop` |
| `go test` 全绿但没真跑 | DSN 不可达或库名不含 test/e2e → 全 SKIP，**不算通过** |
| 想清环境重跑 | 别用 `scripts/start.sh clean`，它会连账号题库一起删 |
| `docker stop` 后任务断在半路 | 直接跑了二进制而非经 `start.sh`，SIGTERM 没转发 |

## 延伸阅读

- 系统是什么 / 功能 / 配置：[../../README.md](../../README.md)
- 包职责与能力落点：[../architecture.md](../architecture.md)
- 部署 / 排障 / 三套栈细节：[../deploy.md](../deploy.md)
- 工程契约与合规边界（开工必读）：[../../AGENTS.md](../../AGENTS.md)
- 当前阶段与阻塞：[../../.context/PROJECT_STATE.md](../../.context/PROJECT_STATE.md)
- 总设计依据（按需查模块，不通读）：[../../CTF-Tutor-计划书.md](../../CTF-Tutor-计划书.md)
- 全局架构可视化：[ctftutor-architecture.html](ctftutor-architecture.html)
