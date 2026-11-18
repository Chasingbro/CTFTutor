# GZCTF 本机实例验证（2026-11-18）

> 环境：独立 worktree `D:/_Project/CTFTutor-gzctf`，分支 `feat/gzctf-local-verify`。
> 目标实例：本机 Docker，容器名 `gzctf-e2e`（+ 独立 PostgreSQL），只监听回环。
> 依据：任务卡 [tasks/2026-11-18-gzctf-local-verify/card.md](../../tasks/2026-11-18-gzctf-local-verify/card.md)、
> 提交 `94ab392`（GZCTF 预设按源码实证降级为赛列表）。
> 源码基准：`GZTimeWalker/GZCTF` develop 分支 HEAD `7e61deefdd3d5232c9dfaabcc7cd856932f774ed`（= tag `v1.9.1`）。

## 坐标修正（相对 94ab392）

| 项 | 94ab392 记录 | 本轮实测前确认 |
|---|---|---|
| 镜像 | `gzctf/gzctf`（Docker Hub 与 4 个镜像源均 404） | `gztime/gzctf:latest`（官方 Quick Start 与 Docker Hub 一致）；`gzctf/gzctf` 在 Docker Hub 返回 `object not found` |
| compose | 假设仓库根有 `docker-compose.yml` | develop 仓库根**没有** compose 文件；官方 compose 片段在文档 `https://gzctf.gzti.me/guide/start/quick-start.md`（经 `llms.txt` 索引发现） |
| 分支 | `main`（raw 404） | 默认分支是 `develop`；`main` 不存在 |

## 源码依据（四项待测点）

以下路径都相对 `src/GZCTF/`（develop @ `7e61deef`）。

### 1) 赛列表：`GET /api/game`

- 出处：`Controllers/GameController.cs` — `[Route("api/[controller]")]`（第 29 行）+ `[HttpGet] Games(...)`（第 91–95 行）。
- 参数：`count`（`[Range(0, 50)]`，默认 10）、`skip`（默认 0）；**没有** `page`/`per_page`。
- 响应：`ArrayResponse<BasicGameInfoModel>`。`ArrayResponse` 定义在 `Utils/Shared.cs:123`：
  `{ data: T[], length: int (Data.Length), total?: int }`；`total` 由 `Repositories/GameRepository.cs:103-108` 填入未隐藏比赛总数。
- 元素字段（`Models/Request/Game/BasicGameInfoModel.cs`）：`id`、`title`、`summary`、`poster`、`limit`、
  `start`、`end`（后两者 `DateTimeOffset`，序列化为 ISO 字符串）。
- 鉴权：方法上**没有** `[RequireUser]`/`[Authorize]`，匿名可读（与 `94ab392` 的 `GET /api/game?count=&skip=` 结论一致）。
- **不存在** `GET /api/v1` 路由：控制器路由前缀都是 `api/[controller]`；仓库内 `api/v1` 只出现在前端依赖版本号与集成测试的 OpenAPI 文档路径，不构成业务路由。

### 2) 题目列表：`GET /api/game/{id}/Details` / `GET /api/game/{id}/Challenges/{challengeId}`

- 出处：`Controllers/GameController.cs` — `[HttpGet("{id:int}/Details")]`（第 727 行）与
  `[HttpGet("{id:int}/Challenges/{challengeId:int}")]`（第 918 行附近）。
- `Details` 响应 `GameDetailModel`（`Models/Request/Game/GameDetailModel.cs`）：
  `challenges` 是 **`Dictionary<ChallengeCategory, IEnumerable<ChallengeInfo>>`**（按类别分组的对象，不是数组），
  另有 `challengeCount`、`rank`、`teamToken`、`writeupRequired`、`writeupDeadline`。
- 前置条件：`Details` 内部 `GetContextInfo` 要求**已入赛**（有 `Participation`），否则返回 400/404；
  `Challenges/{challengeId}` 还要求 `ViewChallenge` 权限与该题的 `GameInstance`（即已加入比赛且题目可见）。
- **不存在** `GET /api/v1/game/{id}/challenges`（旧预设的 URL 形状与源码不符）。

### 3) 提交 flag：`POST /api/game/{id}/Challenges/{challengeId}`

- 出处：`Controllers/GameController.cs` — `[HttpPost("{id:int}/Challenges/{challengeId:int}")]`（第 965–970 行），
  标注 `[RequireUser]` 与 `[EnableRateLimiting(nameof(RateLimiter.LimitPolicy.Submit))]`。
- 请求体 `FlagSubmitModel`（`Models/Request/Game/FlagSubmitModel.cs`）：只有一个字段 `flag`；
  **challenge id 在路径里**，不在 body。
- 服务端先 `configService.DecryptApiData(model.Flag)`（`Services/Config/ConfigService.cs:123`）：
  仅当 `GlobalConfig.ApiEncryption=true` 时要求客户端用实例公钥加密 flag（公钥经 `GET /api/config` 的
  `apiPublicKey` 下发，`Models/Internal/Configs.cs:369`）；默认 `ApiEncryption=false`，即明文 flag。
- **不存在** `POST /api/v1/game/{id}/submit`；旧预设的 `{challengeId, flag}` body 形状与源码不符。

### 4) 签发 API token：`POST /api/tokens`

- 出处：`Controllers/ApiTokenController.cs` — **类级** `[RequireAdmin]`（第 14 行）+ `[Route("api/tokens")]`（第 16 行），
  `[HttpPost] GenerateToken([FromBody] ApiTokenCreateModel)`。
- `ApiTokenCreateModel`（`Models/Request/Admin/ApiTokenModel.cs`）：`name`（必填，≤128）、`expiresIn`（`uint?`，可选）；
  响应 `ApiTokenResponse { token, info }`。
- 鉴权链细节（`Middlewares/PrivilegeAuthentication.cs`）：`RequireAdminAttribute` = `RequirePrivilege(Role.Admin)`，
  `allowToken=false`；只有 `RequireAdminOrTokenAttribute` 才放行 `Authorization: Bearer <api-token>`
  （`ContextHelper.HasValidToken`，解析 `Bearer` 前缀）。全仓库检索 `RequireAdminOrToken` 仅命中该文件自身（定义与派生），
  **当前没有任何控制器使用它**。
- 登录态来自 ASP.NET Identity Cookie（`Extensions/Startup/IdentityExtension.cs`：Cookie 名 `GZCTF_Token`，
  `SignIn.RequireConfirmedEmail = true`）。因此 API token 即使由管理员签发，也**不参与任何控制器路由的认证**；
  选手态更无法自签 token（类级 `[RequireAdmin]`）。

### 影响适配面的其它源码事实

- **入赛**：`POST /api/game/{id}`（`JoinGame`，`[RequireUser]`），body `GameJoinModel { teamId, divisionId?, inviteCode? }`；
  要求调用者属于该 team（`GameController.cs` 第 165–200 行）。
- **建用户**：`POST /api/admin/users`（`[RequireAdmin]`，body `UserCreateModel[]`，含 `teamName`），
  `ToUserInfo()` 直接置 `EmailConfirmed = true`（`Models/Request/Admin/UserCreateModel.cs`），可绕过自助注册的邮件确认；
  自助注册 `POST /api/account/register` 在 `RequireConfirmedEmail=true` 下无法直接登录。
- **建赛/建题/加 flag**（管理员 Cookie 会话）：`POST /api/edit/games`、`POST /api/edit/games/{id}/challenges`、
  `POST /api/edit/games/{id}/challenges/{cId}/flags`（`Controllers/EditController.cs` 第 127、561、909 行）。
- **CSRF**：`ValidateAntiForgeryToken` / `AutoValidateAntiforgeryToken` 全仓库只出现在 `PasskeyController.cs`，
  其余 API 无 CSRF 头要求。
- **限流**：`Games` 有 `Query` 限流，提交流有 `Submit` 限流；实测需控制频率（预设 `min_interval_ms=500` 满足）。

## 已验证的环境事实

- 官方镜像坐标：`gztime/gzctf:latest`（文档 `guide/start/quick-start.md` 与 Docker Hub 一致）；
  `gzctf/gzctf` 在 Docker Hub 返回 `object not found`，`ghcr.io/gztimewalker/gzctf/gzctf:latest` 为文档列出的备用源。
- 镜像体积约 173MB（单镜像 mono 形态，应用 + 前端一体）。
- 镜像 digest（2026-11-18 由官方镜像与 DaoCloud 镜像 `docker.m.daocloud.io/gztime/gzctf:latest` 双向核对）：
  - manifest list：`sha256:29e54ee2e323f77fceb165b4678aa440168e43be3bb760c077c1720ef2130d56`
  - linux/amd64 manifest：`sha256:fba914e261b00e9a9de539972cd3625a4e2ce0a0d39bfa69eaec1def13fbc13b`
  - linux/arm64 manifest：`sha256:a0dfa295e9bf43f1af3c1db030a39b9ff040dc3455a9163374ecb964e3c53242`
- 仓库默认分支是 `develop`（`main` 不存在）；develop HEAD `7e61deef` = tag `v1.9.1`。
- GitHub Releases（v1.9.1 / v1.9.0 / v1.8.7）**无二进制资产**，仅有源码；源码构建在 2026-11-16 因
  ImageSharp 商业许可受阻（见 `94ab392`），因此本机实例只能走官方镜像。
- 强依赖 PostgreSQL：`appsettings.json` 的 `ConnectionStrings.Database` 必须指向 postgres；
  官方称「compose 自带 pg」，但 compose 文件不在仓库根，需按 quick-start 文档片段自建。
- 容器内 Web 端口为 8080（官方 compose 映射 `80:8080`）；`GZCTF_ADMIN_PASSWORD` 仅在数据库未初始化时生效。
- 本机 Docker daemon 可连通 Docker Hub 与 DaoCloud，但拉取速率极低（hello-world 约 2 分钟，173MB 镜像 20 分钟以上未完成），
  本轮镜像未落地，属网络传输受限，不是镜像源或认证问题。

## 未完成项（本轮）

1. `GET /api/game?count=&skip=` 的真实响应（HTTP 状态码 + `{data,length,total}` 片段）。
2. `GET /api/game/{id}/Details` 的真实响应（challenges 的分组对象形状）。
3. `POST /api/game/{id}/Challenges/{cId}` 正例与错 flag 负例（含 `Status/{submitId}` 的 `AnswerResult`）。
4. `POST /api/tokens`：选手 Cookie 会话被 `[RequireAdmin]` 拒绝的实测状态码；管理员签发后 Bearer token 在业务路由上的实际效果。

四项均只有源码依据、**没有实测证据**；不得据此把任何能力升级为 supported。

## 续作 runbook（镜像就绪后）

```bash
# 0) 只检查，不重复拉取
docker images | grep -i gzctf

# 1) 核对 digest（应等于上面两个 sha256），再打官方 tag
docker buildx imagetools inspect docker.m.daocloud.io/gztime/gzctf:latest   # Digest: sha256:29e54ee2…
docker tag docker.m.daocloud.io/gztime/gzctf:latest gztime/gzctf:latest

# 2) 自己的临时目录准备（不写进仓库）
mkdir -p /tmp/gzctf-e2e/data/files && cd /tmp/gzctf-e2e
#   生成 .env：POSTGRES_PASSWORD / GZCTF_ADMIN_PASSWORD / XOR_KEY / PLAYER_PASSWORD（不回显）
#   appsettings.json：Database=Host=db:5432;...;XorKey=...;CaptchaConfig.Provider=None
#   compose.yml：gzctf-e2e 容器 + gzctf-e2e-db（postgres:16-alpine），端口 127.0.0.1:18001:8080
docker compose -p gzctf-e2e up -d
docker logs -f gzctf-e2e      # 等到 "Now listening on: http://[::]:8080"

# 3) 四项实测（Cookie 会话用 curl -c/-b；选手用户经管理员接口创建，EmailConfirmed=true）
#    3.1 curl -s -w '%{http_code}' http://127.0.0.1:18001/api/game?count=10&skip=0
#    3.2 管理端建赛/建题/加 flag/启用题，选手建队并入赛后再拉 Details
#    3.3 提交正例与错 flag，轮询 /api/game/{id}/Challenges/{cId}/Status/{submitId}
#    3.4 选手会话 POST /api/tokens（预期 401/403）；管理员签发 token 后用 Bearer 调业务路由
#    每步原始响应与提取结果并列写入上面的「实测记录」表。

# 4) 收尾（不留后台服务）
docker compose -p gzctf-e2e down -v
docker rm -f gzctf-e2e gzctf-e2e-db 2>/dev/null
docker network ls | grep gzctf-e2e   # 应为空
rm -rf /tmp/gzctf-e2e
```


## 实测记录（2026-11-18 已回填）

实例：`gztime/gzctf:latest`（digest 与 Docker Hub manifest 一致 `sha256:29e54ee2…`，Version 1.9.1），独立 `gzctf-e2e` + `gzctf-e2e-db`（postgres:16-alpine），仅 `127.0.0.1:18001`。配置：`CaptchaConfig.Provider=None`、`acceptWithoutReview=true`（见下）。

| # | 待测点 | 实测请求 | HTTP | 原始响应 / 关键片段 | 提取结果 |
|---|---|---|---|---|---|
| 1 | 赛列表（匿名） | `GET /api/game?count=10&skip=0` | 200 | `{"data":[],"length":0,"total":0}` | items=`$.data`；**total 应为 `$.total`**（`$.length` 只是本页条数） |
| 2 | 题目列表 | 选手登录建队后 `POST /api/game/1` body `{"teamId":1}`，再 `GET /api/game/1/Details` | 200 | `challenges` 为按类别分组对象：`{"Web":[{id,title,category,score,solved:0,...}]}` | 无法映射为平铺 `items[]`；需按 category 展开 |
| 3a | 提交正例 | `POST /api/game/1/Challenges/1` body `{"flag":"flag{e2e_test}"}` → 返回 submitId=1；`GET .../Status/1` | 200 | `"Accepted"` | 正例通过 |
| 3b | 提交负例 | 同上错 flag → submitId=2；`GET .../Status/2` | 200 | `"WrongAnswer"` | 负例通过 |
| 4 | token 签发 | 匿名 `POST /api/tokens`；选手 Cookie `POST /api/tokens`；管理员登录 | 401 / 403 / 200 | `{"title":"Please log in first"}`；`{"title":"Access denied"}`；Admin 角色=3 | **选手无法自签 token**，需管理员签发 |

### 过程中确认的前置条件（复现要点）

- 管理员账号仅在数据库首次初始化时按 `GZCTF_ADMIN_PASSWORD` 创建；密码必须含大写字母，否则初始化日志报 `Password requires uppercase letters` 且不建号。
- 选手态拉题必须先 `POST /api/team` 建队、再 `POST /api/game/{id}`（body `{"teamId":…}`）入赛；未入赛时 `Details` 返回 400 `Your registration has been rejected or banned`。
- 赛题默认需要审核；创建时 `acceptWithoutReview=false` 会把入赛置为待审，改 `true` 需重新入赛（先 `DELETE /api/game/{id}`）才会自动通过。
- 赛题启用（`PUT /api/edit/games/{id}/Challenges/{cId}` `isEnabled=true`）前必须先加 flag（`POST .../Flags`），否则 400 `Challenge_NoFlag`。

## 预设处置（已按实测结论处理）

- 已改：`extract.total` 由 `$.length` 改为 `$.total`（实测匿名赛列表响应含真实总数）。
- 维持 `unsupported`：`list_challenges`（`Details.challenges` 是按类别分组的对象，且需入赛）、`challenge_detail`/`attachments`/`submit_flag`（均需队伍入赛，超出 v1 agent 直连能力面，且 token 需管理员签发）。
- 待办：若后续要做「人工陪跑」式接入，可在后端用管理员 token + 指定队伍身份扩展；本轮不做。

- 现状：`platform/spec/presets/gzctf.json` 只保留 `list_collections`（`GET {{base_url}}/api/game`，
  `extract.items=$.data`、`extract.total=$.length`），其余能力显式 `unsupported`。
- 源码层面已确认：`extract.total` 取 `$.length` 语义是「本页条数」，真正的总数在 `$.total`；
  `list_challenges` 返回按类别分组的对象，v1 的 `items` 平铺数组形状无法直接映射。
  是否修改以实测响应为准，改动时逐字段附出处。
