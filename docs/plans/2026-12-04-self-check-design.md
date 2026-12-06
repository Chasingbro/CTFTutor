# 服务自检设计稿

**日期：** 2026-12-04  
**状态：** 已实施（Task 1–7 完成，Task 8 回归与文档进行中，浏览器验收待做）  
**范围：** 新增 owner-only 后台服务健康检查页；热配置在新页编辑；本地自检 + 手动探测  
**不包含：** 镜像重建、Web 端构建镜像、自动外部探测、生产库迁移

## 1. 问题与目标

当前 `/api/health` 只返回 `{"ok":true,"service":"ctftutor","version":"dev"}`。用户无法从界面判断：

- 哪些后台循环正在运行，最近一次 tick 是否成功；
- PostgreSQL、LLM 引擎、出站代理、任务归档、VPN 生命周期等依赖处于什么状态；
- 部署层配置来自哪里、哪些密钥已经设置；
- 哪些运行时配置可以立即调整，调整后何时生效。

目标是增加一个“服务自检”页面，让 owner 在一个页面内看到后台服务、关键依赖、脱敏配置和手动探测结果，并直接编辑安全的 DB 热配置。

## 2. 非目标

- 不替代现有 `/api/health`，容器/负载均衡仍使用轻量接口。
- 不自动向 LLM、搜索服务、VPN 或平台发真实请求；外部探测必须由 owner 手动点击。
- 不新增数据库表；健康数据是进程内存态，重启后归零。
- 不把部署层的密码、DSN 密码、API Key、JWT key 返回前端。
- 不在本功能中重建或切换已冻结的 `ctf-toolbox-slim:stage-20261204`。

## 3. 用户体验

### 3.1 入口

导航“系统与配置 → 配置中心”下新增子项：

- `服务自检` → `/system/self-check`

现有 `/system/settings` 保留，页面内的运行配置表单抽成共享组件，两处复用。
导航按 JWT 中的真实 role 过滤：非 owner 不显示“服务自检”，搜索面板同步过滤；后端仍独立执行 ownerOnly。

### 3.2 页面结构

1. **总览横幅**
   - 整体状态：正常 / 降级 / 阻塞；
   - 版本、启动时长、最后刷新时间；
   - “刷新”按钮；可见时每 10 秒轮询，页面隐藏时暂停。
2. **后台服务**
   - 服务卡片/表格：名称、类型、状态、最后心跳、期望周期、最近错误、详情；
   - 首批：HTTP 服务、PostgreSQL、LLM 引擎、Trigger 调度器、评测循环、复习提醒、VPN 生命周期、任务归档 worker、MCP 启动发现、出站代理、隔离执行后端。
3. **运行配置**
   - 复用现有热配置表单：全局代理、搜索、并发、任务并发、LLM 轮询、Python、注入范围、noa、复习提醒、复盘 reviewer/自动应用；
   - 保存仍走 `/api/settings`，显示“即时生效 / 对之后运行生效 / 需重建 provider 链”的提示。
4. **部署配置（只读）**
   - 构建版本、Go 版本、实例 ID、启动时间；
   - DB 配置来源 + 脱敏 DSN；
   - data/skills 路径、JWT key 是否存在；
   - HTTP 监听地址、出站代理地址、执行镜像标识（若环境提供）。
5. **手动探测**
   - LLM 连通性：复用现有 `/api/llm/test`；
   - 网络搜索：复用现有 `/api/settings/web-search/test`；
   - Docker daemon：固定命令、5 秒超时、不拉镜像、不启动容器；
   - 每次显示耗时、结果、错误；不自动执行。

## 4. 后端架构

### 4.1 服务注册表

新增 `server/selfcheck.go`：

- `selfCheckRegistry`：进程内、并发安全；
- 服务记录：`key/label/kind/interval/started_at/last_beat/last_error/status/detail`；
- 类型：
  - `interval`：有期望 tick（调度器、评测、复习提醒、VPN）；
  - `resident`：长期运行、无固定周期（归档 worker）；
  - `oneshot`：启动发现（MCP）；
  - `ondemand`：按需执行（CLI/隔离执行状态，只展示登记与最近活动）。
- 方法：`Register`、`Beat`、`Fail`、`Complete`、`Disable`、`Snapshot`；
- 时钟可注入，便于测试心跳超时。

状态判定：

- `interval`：`now - last_beat > 3 × interval` → `stale`；
- `resident`：注册后即正常；`Fail` 后为错误；启动恢复失败为 `disabled`；
- `oneshot`：启动中 → 完成 / 错误；部分失败为 `degraded`；
- 未注册为 `not_started`；数据库未初始化为 `disabled`；
- 配置为空的组件（如 VPN 无连接、隔离后端未登记）显示 `not_configured`，不等同故障。
- 整体状态：DB 不可用为 `blocked`；任何 `error/stale/degraded` 为 `degraded`；其余为 `healthy`。

### 4.2 心跳接入点

在现有启动循环内记录心跳，不改变业务逻辑：

| 服务 | 落点 |
|---|---|
| Trigger 调度器 | `server/scheduler.go` 每 tick |
| 评测循环 | `server/evaluation.go` 每 tick |
| 复习提醒 | `server/review_notify.go` 每 tick |
| VPN 生命周期 | `server/vpn_lifecycle.go` 每 tick |
| 任务归档 worker | `server/task_archives.go` 启动、每轮 claim、失败/禁用 |
| MCP 启动发现 | `server/mcpdiscover.go` 一次性开始/完成/失败 |

HTTP、PostgreSQL、LLM、代理、隔离后端作为依赖/部署项在 API 聚合时读取，不伪造心跳。

### 4.3 API

新增 owner-only 接口：

`GET /api/system/self-check`

返回：

```json
{
  "collected_at": "2026-12-04T...",
  "overall": "healthy|degraded|blocked",
  "version": "dev",
  "go_version": "go1.26.3",
  "instance_id": "...",
  "uptime_seconds": 123,
  "services": [],
  "deployment": [],
  "counts": {"active_tasks": 0, "queued_tasks": 0}
}
```

`POST /api/system/self-check/probe`

```json
{"kind": "docker"}
```

只接受固定白名单 `docker`；返回 `ok/elapsed_ms/message/checked_at`。LLM/搜索复用现有测试接口，不复制实现。

### 4.4 配置与脱敏

- 热配置继续由 `getSettings`/`putSettings` 提供，不新增配置表。
- 部署项只读：
  - `config.Path()`；
  - 数据库只返回 source + 结构化摘要（host/db），不返回 DSN 全文、用户名密码或 query；
  - data/skills 路径与存在性；
  - JWT key 是否加载；
  - `CTF_HTTP_ADDR`；代理只返回 `scheme://host[:port]`，剥离 userinfo/path/query；
  - `CTF_TOOL_IMAGE`（可选环境变量；未设置时显示“未提供”）。
- 所有错误在经过 `redactSelfCheckError` 后才可返回或记录：URL userinfo、`api_key/token/secret/pass*` 键值、`Bearer …` 统一替换为 `****`；解析失败的 DSN 只显示“已配置（无法安全展示）”。
- 任何密码、DSN 密码、API Key、JWT 内容永不进入响应、日志或前端错误消息。
- 权限：`ownerOnly`；非 owner 返回 403；未登录 401。

## 5. 前端设计

- 新页面 `web/src/app/(main)/system/self-check/page.tsx`；
- 从 `system/settings/page.tsx` 抽出 `RuntimeSettingsForm` 到
  `web/src/components/system/runtime-settings-form.tsx`，两页复用；
- 新增纯函数模块 `web/src/lib/self-check.ts`：状态分组/排序、uptime 格式化、整体状态标签；
- API 类型加到 `web/src/lib/types.ts`，请求封装加到 `web/src/lib/api.ts`；
- 状态颜色只表达语义：正常绿、降级黄、错误红、未配置/停用灰；不使用虚假的百分比分数；
- 页面隐藏时停止轮询；刷新失败保留旧数据并显示最近错误。

## 6. 失败语义

- DB ping 失败或 DB 未初始化：整体 `blocked`，计数显示“未知”，其他进程内服务仍展示。
- 某个定时循环超时：该服务 `stale`，整体至少 `degraded`。
- VPN 无连接、隔离后端未登记、代理未配置：`not_configured`，不算故障。
- MCP 启动发现全部或部分失败：服务 `error/degraded`，不阻塞页面；详情包含成功/失败计数。
- Docker 手动探测失败：只更新探测结果，不改变后台服务状态。
- 页面 API 失败：保留上次成功数据，显示“数据可能过期”。
- 健康数据不持久化；重启后重新建立基线。

## 7. 安全边界

- 新 API 全部 owner-only；不暴露给 trainee/coach。
- 探测接口只接受 `docker` 固定值，不接受命令、URL、镜像名、参数。
- Docker 探测使用 `exec.CommandContext` 固定参数，5 秒超时；不访问网络、不拉镜像、不创建容器。
- 复用现有 LLM/搜索测试接口时，服务端错误先经 `redactSelfCheckError` 再回传；前端只展示安全摘要。
- 部署配置只读；热配置写入继续受现有 owner + 校验约束。
- 任何新日志不得打印 secret 正文；错误返回统一为脱敏消息。

## 8. 验收

- 后端单测：注册表状态/超时、Beat 清除错误、MCP 部分失败降级、GET/POST 的匿名/trainee/coach/owner 矩阵、脱敏哨兵、探测白名单与超时。
- 后端回归：`go test ./server/`、`go vet ./server/`。
- 前端：`tsc --noEmit`、纯函数 node tests、静态导出。
- 浏览器（`./dev.sh`）：
  - owner 能看到服务、配置、探测；
  - 修改一个热配置后刷新仍保留；
  - trainee 无导航入口，直接请求接口得 403；
  - 响应中不含任何 secret 正文；
  - 页面隐藏时轮询暂停，手动探测有耗时/错误展示。
- 不重建冻结工具镜像；不改数据库 schema。

## 9. 已定决策

- 本轮把 `CTF_TOOL_IMAGE` 加入 compose/`scripts/start.sh` 的运行环境并在自检页只读展示；开发栈未设置时显示“未提供”，不影响功能。
- Docker 探测在 dev 宿主与容器内都返回不可用/可用两种合法状态；不可用只标记该探测失败，不把整体状态判为阻塞。
