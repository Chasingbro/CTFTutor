# Arena worker 镜像契约（solver 模式）

本文件是 `ctftutor-worker` 二进制在长亭 Cyber Arena `hosted_agent`
场景下的运行契约：平台按本文件注入环境、判断存活、解释退出码。同一二进制、同一
镜像同时服务既有的 stdio / http 两种传输模式与 Arena solver 模式，靠环境变量分流，
**不新增可执行入口**。

> **P1 待校准**：下面的变量名、提交端点与模型出口协议都是本仓库自定的假设，
> 平台实际注入的变量名以平台为准（计划 §3.7）。本文件的变量清单在 Task 11 前
> 需要用实机 bootstrap 核对；核对前不得当作平台事实引用。

## 模式分流

检测顺序固定，前一条命中即不再看后面：

| 优先级 | 条件 | 行为 |
|---|---|---|
| 1 | `CTF_WORKER_TRANSPORT=stdio` | 隔离生产路径（帧管道 + executor 中继），guest 不持 URL/token |
| 2 | `ARENA_SOLVER_API_BASE` / `ARENA_BENCHMARK_TOKEN` / `ARENA_CHALLENGE_UNIQUE_CODE` 任一非空 | Arena solver 模式（本文件主体） |
| 3 | 其他 | http 直连模式（仅测试/非隔离） |

单独设置模型出口变量（`ARENA_MODEL_PROXY_*` / `ARENA_LLM_*`）不会进入 solver
模式，避免误注入的 LLM 变量劫持 stdio 路径。

## 环境变量清单

变量名 **P1 待校准**：平台实际注入的等价变量可能不同名，届时只改
`worker/solver_env.go` 的常量与本文，不改逻辑。启动即校验，缺任一必需项
`exit 2` 并把变量名打到 stderr；**不做默认值猜测、不发任何网络请求**。

必需（solver 面）：

| 变量 | 含义 | 敏感性 |
|---|---|---|
| `ARENA_SOLVER_API_BASE` | solver 面（`/openapi/v1`）基址 | 否 |
| `ARENA_BENCHMARK_TOKEN` | solver 面凭据（`BENCHMARK_TOKEN` 头） | **是**：仅进程环境，不落盘、不打印、错误信息里脱敏 |
| `ARENA_CHALLENGE_UNIQUE_CODE` | 本容器负责的题目 | 否 |

模型出口二选一，**出口①优先**；`ARENA_MODEL_PROXY_URL` 非空即选①，
缺 `ARENA_MODEL_PROXY_MODEL` 只报①的缺失项，不静默回退②；两者都没有则把两组
必需变量一起报出来。

| 出口 | 变量 | 说明 |
|---|---|---|
| ① model-proxy（默认） | `ARENA_MODEL_PROXY_URL`、`ARENA_MODEL_PROXY_MODEL` | 集群内 OpenAI 兼容代理；请求带占位凭据 `arena-model-proxy`，代理不做鉴权 |
| ② 自带 key | `ARENA_LLM_API_KEY`、`ARENA_LLM_BASE_URL`、`ARENA_LLM_MODEL` | 直连外部 LLM；key 只经环境传递、不打印 |

可选：`CTF_WORKER_CONTEXT_WINDOW`（token 数，>0 时启用 SDK 会话压缩；非法值按
配置错误 `exit 2`）、`ARENA_INTERACTIVE=1`（标记本容器由 CTFTutor 在本机 docker
启动，即 interactive 模式；只用于日志归因，不改变行为，也不是进入 solver 模式的
触发条件）。

## 端口与网络

- **无入站端口**：solver 模式只有出站 HTTP（solver 面 + 模型出口），不监听任何
  socket，不需要平台做端口暴露或反向代理。
- 出站目标：`ARENA_SOLVER_API_BASE` 与模型出口 base URL。solver 面客户端显式
  `Proxy: nil`，不吃容器内 `HTTP(S)_PROXY`（集群内直连）；模型出口沿用 norma
  适配器默认客户端的行为，容器内若设置代理变量会生效。
- 靶场网络（SOCKS5 / WireGuard）由平台 attempt 侧的 access 通道提供，属 Task 8
  范围，本模式下 worker 只按平台给的地址访问题面环境。

## 健康检查

- 存活判据：进程存活。worker 不提供 `/healthz`，平台按进程生命周期管理容器。
- 进度判据：stderr 单行日志（下节）；收到 `event=challenge.ready` 表示已接到题，
  收到 `event=solver.finished` 表示链路收尾并即将退出。
- 建议的超时：单题最长运行时间由平台 attempt 决定；worker 自身只在收到 SIGTERM
  时取消 LLM 循环、关闭题目环境后退出（退出码 0）。

## 退出码语义

| 退出码 | 含义 | 典型场景 |
|---|---|---|
| 0 | 正常收尾 | 交 flag 成功 / flag 被拒 / 平台已标记完成 / 无候选 / 收到 SIGTERM 优雅停机 |
| 1 | 运行期故障 | 拉题失败（含 401 凭据错误）、模型循环错误、提交或关闭环境失败（传送层） |
| 2 | 配置缺失或非法 | 缺任一必需变量、模型出口无法构造、`CTF_WORKER_CONTEXT_WINDOW` 非法 |

退出码表达 worker 自身健康，**不表达是否解出**：flag 对错由平台判题，被判
rejected 仍按 0 退出（日志 `event=flag.all_rejected`）。

## 日志格式

- 目标：stderr（stdout 留给 stdio 模式的帧管道，solver 模式不使用 stdout）。
- 单行，`arena-solver ` 前缀 + 本地时间 + `event=<点名> key=value ...`，例如：

```
arena-solver 2026/12/10 15:04:05 event=challenge.ready code="arena-1" difficulty="easy" total_score=100 flags=1 completed=false
arena-solver 2026/12/10 15:04:31 event=intent.finished turns=7 reason="completed" in_tokens=8123 out_tokens=640
arena-solver 2026/12/10 15:04:32 event=flag.accepted index=0 candidates=1
arena-solver 2026/12/10 15:04:33 event=environment.closed code="arena-1" status=200
```

- 事件名：`challenge.pull.failed` / `challenge.ready` / `solve.skipped` /
  `intent.finished` / `flag.none` / `flag.submit.failed` / `flag.accepted` /
  `flag.rejected` / `flag.all_rejected` / `environment.closed` /
  `environment.close.failed`。
- **红线**：日志不出现 `ARENA_BENCHMARK_TOKEN`、模型 key、flag 明文。平台回显
  凭据的错误正文在出界前替换为 `***`。

## model-proxy 发现方式

- 平台把代理地址作为 `ARENA_MODEL_PROXY_URL` 注入（计划 §3.7 记录的集群内形态为
  `model-proxy-<workload>.<attempt-ns>.svc:8090`，需补 scheme 与前缀路径）；
  worker 不做服务发现、不遍历 DNS，**只认这一个变量**。
- 协议按 OpenAI 兼容 chat completions 处理（`POST <base>/chat/completions`，
  流式 SSE），与出口②共用 norma 的 OpenAI 适配器，不改 `llm` 内核。

## 未实测项（P1）

1. 平台实际注入的变量名与上表是否一致（最高风险项）。
2. solver 面提交端点：当前假设 `POST /openapi/v1/challenges/submit`，请求体
   `{unique_code, flag}`，响应 `{correct, message}`。
3. 题单响应信封：接受裸数组与 `{items:[...]}` 两种；平台不回显 `unique_code`
   时按「单元素即本题」容忍。
4. model-proxy 的 URL 形态（scheme / 版本前缀）与是否携带鉴权头。
5. 关闭单题环境在 hosted_agent 场景下是否由 worker 负责（当前实现会关闭）。

以上任一项实测结果不同，只需改 `platform/solver/arena.go`、`worker/solver_env.go`
与本文，不改链路结构。

## 本地验证

真实平台不参与验证；用 fake solver 面 + fake model 出口 + 子进程 worker：

```bash
go test ./worker/ ./platform/solver/ ./cmd/ctftutor-worker/ -count=1
```

覆盖：hosted 全链路（带 token 领题 → 经 model-proxy 跑 LLM → 交 flag → 关环境 →
exit 0）、BYOK 出口、逐项缺 env（exit 2 + 零请求）、token 不出现在输出、stdio/http
分支零回归。
