# NSSCTF Agent Arena 实测记录（2026-11-16）

> 环境：本机 CTFTutor `feat/platform-adapter-framework` 分支；凭据为用户本人提供的测试 agent token，
> **未记录 token 正文**。只做只读探活，未在平台领题（`next`）或提交 flag——那会真实创建
> attempt、进入 rating 统计，需要用户单独确认。

## 结论

| 项 | 结果 |
|---|---|
| 认证 | ✅ `Authorization: Bearer nss_agent_*` 有效（返回 `code:200` 与 agent 资料） |
| 基础地址 | `https://www.nssctf.cn/api` |
| 只读探活 | ✅ 经 CTFTutor `POST /api/platform/adapters/{id}/probe` 返回 `ok=true` |
| 当前题目 | `attempt: null`（该测试 agent 当前没有进行中的题） |

## 真实协议（来源：NSSCTF 官方 Agent Arena SKILL `references/api.md`）

所有接口都在 `https://www.nssctf.cn/api` 下，响应统一 `{code, data}`：

| 动作 | 方法/路径 |
|---|---|
| 当前题目 | `GET /skill/agent/arena/current/` → `data.attempt`（无题时为 `null`） |
| 领题 | `POST /skill/agent/arena/next/` → 复用在解 attempt 并带 `reused: true` |
| 题目详情 | `GET /skill/agent/arena/attempt/{attempt_id}/` |
| 提交 flag | `POST /skill/agent/arena/attempt/{attempt_id}/submit/`，body `{"flag": "..."}` → `data.correct` |
| 放弃 | `POST /skill/agent/arena/attempt/{attempt_id}/abandon/`（按未解出结算） |

attempt 关键字段：`id`、`state_label`（active/solved/failed/abandoned/expired/invalid）、`wrong_count`、
`max_wrong_count`、`remaining_seconds`、`problem`。
problem 关键字段：`id`、`title`、`type_label`、`content`、`rating`、`annex{name,size,url}`、
`container{url[]}`（动态靶机，本轮按 unsupported 处理）。

## 对预设的修正（已合入 `platform/spec/presets/nssctf-arena.json`）

1. 认证由 `custom-header` 改为 `bearer`（文档明确是 `Authorization: Bearer`）。
2. `list_collections` 不存在 → `unsupported`；`list_challenges` 映射为 `current/`（单对象 attempt）。
3. `envelope.ok_path` 需要比较式 `$.code == 200`——据此给 `spec.Client` 补了「ok_path 支持比较式」。
4. `item_map` 需要嵌套字段（`problem.title` / `problem.type_label`）——补了相对 JSONPath 取值。
5. 单对象返回（attempt / annex）包成单元素列表处理。

## 尚未验证（需要用户授权后执行）

- 领题 → 详情 → 提交 flag 全链路：会真实创建 attempt 并计入 rating/统计。
- 附件下载：需要一道带 annex 的题处于 active 状态。

## 已知未验证项（原任务卡 §14）

- GZCTF `POST /api/tokens` 的 `[RequireAdmin]` 对选手态的影响：未实测（需要自建实例 + 管理员）。
- BUUCTF 验证码形态、ctfshow 可达性：未做任何登录尝试（合规边界）。

## 附：本机 CTFd 端到端（Task 19）状态

- `docker pull ctfd/ctfd:latest` 在本机连续 7 分钟停在 `Pulling fs layer`（dockerd 未走 7897 代理），
  已停止拉取，容器未创建。
- 替代验证：`platform/spec/presets_e2e_test.go` 用**内嵌 ctfd 预设**对 httptest 假 CTFd 跑通
  「列表 → 详情 → 提交 → 附件（带 Token 头）」全链路，证明预设与解释器可用；
  真实 CTFd 的字段差异仍待有镜像后补测（需要给 Docker Desktop 配代理或手动 pull 一次）。
