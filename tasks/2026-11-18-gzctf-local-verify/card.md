---
status: done
acceptance_source: null
---

# 任务卡：本机 GZCTF 实例验证（GZCTFLocalVerify）

- 日期：2026-11-18
- 分支 / 工作树：`feat/gzctf-local-verify` / `D:/_Project/CTFTutor-gzctf`
- 依据：`docs/plans/2026-11-16-platform-adapter-framework-impl.md` Task 20 Step 3，以及提交 `94ab392`（GZCTF 预设按源码实证降级为赛列表，记录许可阻塞）

## 一句话

平台适配层里 GZCTF 是唯一能本机自证的外部平台：起独立实例，把「赛列表 / 题目 / 提交 / token 签发」四个未测点变成实测证据，验证预设降级是否正确。

## 任务

1. 先读 `platform/spec/presets/` 的 gzctf 预设与提交 `94ab392`，确认许可阻塞边界：只做本机实例验证，不绕过、不把阻塞项升级为 supported。
2. 按 GZCTF 官方 compose 起独立实例（容器名 `gzctf-e2e`，自带数据库，端口自选空闲，不碰 `ctftutor*` 容器与 5433 库）。
3. 逐项实测并在 checkpoint 里并列记录 probe-raw / probe-extracted：
   - `GET /api/v1` 赛列表（`list_collections`）
   - `GET /api/v1/game/{id}/challenges`
   - `POST /api/v1/game/{id}/submit` 正例与错 flag 负例
   - `POST /api/tokens` 的 `[RequireAdmin]`：选手态能否自签 token
4. 结论写入 `docs/checkpoints/2026-11-18-gzctf-local-verify.md`；需要改预设时只动 `platform/spec/presets/gzctf.json`，每个字段附证据出处，禁止「看起来像」。

## 边界

- 只本机实例：不接真实外部平台、不读凭据正文、不批量注册、不绕验证码。
- 结束必须 `docker rm -f gzctf-e2e`，不留后台服务；不把 GZCTF 依赖装进本项目镜像。
- 出站只走本机回环，符合 ScopeGuard 边界。

## 验证

- probe 输出（脱敏）写入 checkpoint；改预设时给前后对比。
- 改了 Go/预设才跑相关包测试，独立库 `ctftutor_gzctf_test`（已建）；口令取 `docker exec ctftutor-postgres printenv POSTGRES_PASSWORD`（不回显、不进文档）；纯文档改动写清未跑。
- `node scripts/check-docs.mjs` 无新增 error。
- 需要前端联调时：`CTF_DEV_HTTP_PORT=9807 CTF_DEV_PROXY_PORT=9808 CTF_DEV_WEB_PORT=5195 ./dev.sh`。
- 前端检查基线：master 8446204 的 `npm run check` 为 biome 284 errors / 170 warnings / 110 infos（既有问题），只要求不新增。

## 本轮记录（AGENTS 协作试行，收尾填写）

| 启动读取文档数/字节 | 实际改动文档数 | 纠正过期指令次数 | 用户必须行动次数 |
|---|---|---|---|
| 待填 | 待填 | 待填 | 待填 |

## 收尾

- 提交到本分支，汇报证据摘要与未测项；`accepted` 只能由用户给出。
- 合并由主控会话执行。

## 实测结果（2026-11-18）

镜像经 DaoCloud 加速源下载完成，digest 与官方一致（`sha256:29e54ee2…`），本机起 `gzctf-e2e` + 独立 Postgres 完成四项实测：赛列表匿名 200 `{data,length,total}`；题目列表为按类别分组对象；提交正例 `Accepted`、负例 `WrongAnswer`；`POST /api/tokens` 匿名 401、选手 403（需管理员签发）。预设已按实测把 `extract.total` 改为 `$.total`，其余能力维持 unsupported；`go test ./platform/spec/` 通过。证据与复现要点见 [checkpoint](../../docs/checkpoints/2026-11-18-gzctf-local-verify.md)。
