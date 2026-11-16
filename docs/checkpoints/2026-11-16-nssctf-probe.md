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

## 全链路实测（用户测试 token，2026-11-16）

用户提供的测试 agent（cbbot）上完整跑了一遍，代价是 1 次未解出（rating 1200 → 1182）：

| 步骤 | 结果 |
|---|---|
| 领题 `POST /skill/agent/arena/next/` | attempt 13641，state active，problem=Misc/rating 1288，带 annex |
| 详情 `GET .../attempt/13641/` | 结构是 `data.attempt.problem.*`；**题目没有 title，也没有 problem id** |
| CTFTutor 预览 | `nssctf-e2e:7:collection::13641` → aligned（category=Misc→misc，difficulty 人工 override） |
| 建题 | task 2747 |
| 附件 | `flag-2.txt` 1958 字节，sha256 已落库 |
| 提交负例 | `NSSCTF{e2e_wrong_probe_zzz}` → CTFTutor `state=rejected` |
| 放弃 `POST .../abandon/` | state=abandoned，rating_delta=-18，current=null |

**据此修正预设**：`challenge_detail` 的所有路径改为 `$.data.attempt.problem.*`，`id` 取 attempt id；
`name/category` 只能用 `type_label`（平台不提供标题）；`terms_note` 写明「不代领题、放弃走平台接口」。

## 已知未验证项（原任务卡 §14）

- GZCTF `POST /api/tokens` 的 `[RequireAdmin]` 对选手态的影响：未实测（需要自建实例 + 管理员）。
- BUUCTF 验证码形态、ctfshow 可达性：未做任何登录尝试（合规边界）。

## 附：本机真实 CTFd 端到端（Task 19）结果

环境：Docker Hub 直连拉取停滞，改用镜像源 `docker.1ms.run/ctfd/ctfd` 成功（本地 tag 为 ctfd/ctfd:latest）；
容器 `ctfd-e2e` 跑在 `127.0.0.1:8000`，SQLite + 管理员 API Token。

**全链路通过：**

| 步骤 | 结果 |
|---|---|
| 体检 | `ok=true`，`list_challenges` HTTP 200，提取出真实题目字段 |
| 拉题预览 | `ctfd-e2e:6:collection::1` 对齐为 `aligned`（category=web；difficulty 由人工 override 补） |
| 建题 | task 2745 创建成功 |
| 提交负例 | `flag{wrong}` → `state=rejected`（CTFd 返回 correct:false） |
| 提交正例 | `flag{e2e_ok}` → `state=submitted` |
| 附件 | challenge #2 上传 `a.txt` → commit 后 `challenge_files` 记录 sha256=`dfd8…dca4`、16 字节，与本地一致 |

**据此修正的预设/实现（真实响应与文档不符处）：**
1. CTFd 3.7 的 `GET /api/v1/challenges` 只返回 `{success,data}`，**没有 `meta.pagination`** →
   预设删掉 total/page 提取，item_map 的 `is_solved` 改用 `solved_by_me`。
2. `data.files` 是**字符串 URL 数组**（相对路径 `/files/<hash>/<name>`）→ 客户端把字符串解析成带绝对 URL 的
   `AttachmentRef` 并写回 raw，导入附件按此下载。
3. `Validate` 的 base_url 只查形态（http/https + host）；私网放行改由运行期
   `ARTEX_PLATFORM_ALLOW_LOCAL_BASE` 控制，否则自托管/本机实例根本无法保存。
4. 提交需要 `confirm: true`（既有 D2 人工确认闸门），子 flag 在 spec 适配器上显式拒绝而不是静默按单 flag 提交。

## 附：GZCTF 未验证项的源码级结论（2026-11-16）

Docker Hub 直连与 4 个公共镜像源均拿不到 `gzctf/gzctf`；改用源码构建设试：
`dotnet build`（.NET 10 SDK）在 ImageSharp 4.1.3 处失败——
**该组件要求商业许可**（`SixLabors.ImageSharp.targets: No Six Labors license found`），
仓库 `PROPRIETARY_COMPONENTS.md` 亦声明含专有组件。因此本机无法起 GZCTF 实例，属许可阻塞而非配置问题。

改读官方源码得到两条可直接落地的事实：

1. `Controllers/ApiTokenController.cs` 的 `[RequireAdmin]` 确证：**选手态不能自签 API token**，
   只有管理员能签发——原任务卡的开放问题①（GZCTF token 自助入口）到此有定论。
2. `Controllers/GameController.cs`：`GET /api/game?count=&skip=` 返回 `ArrayResponse<BasicGameInfoModel>`（data[] 含 id/title）；
   `POST /api/game/{id}` 是 **JoinGame**（需要 team/division），题目与提交都绑定「组队 + 入赛」语义。

据此把 `gzctf` 预设从「猜的四能力」改为**只保留赛列表**（list_collections），
其余能力显式 `unsupported`，并在 `terms_note` 写明组队模型与管理员签发 token 的限制。

