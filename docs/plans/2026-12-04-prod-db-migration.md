# 生产数据库迁移与回滚实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把在用 CTFTutor PostgreSQL 从旧渗透 schema 一次性迁移到仅保留 CTF 能力的新 schema，并保留可演练、可切换的数据库与镜像回滚路径。

**Architecture:** 先停应用、冻结写入，做完整逻辑备份；把备份恢复到同集群的两个新库，一个演练迁移，一个保持旧 schema 作为回滚库。生产库用 `psql --single-transaction` 原子应用 `db/schema.sql`，再启动新镜像。失败时停止新镜像，把失败库改名留证，把回滚库改名为生产库名，再启动迁移前镜像。

**Tech Stack:** PostgreSQL 16（生产 compose/start.sh 均为 `postgres:16-alpine`）、`pg_dump`/`pg_restore`、Docker Compose v2、`scripts/start.sh`、Go 内嵌 `db/schema.sql`。

**Spec:** [渗透遗产拆除实施计划](2026-12-03-pentest-demolition-impl.md) · [部署手册](../deploy.md)

## Global Constraints

- 本文件是方案，不是执行授权；执行停应用、迁移生产库、改名数据库、删除回滚资产前须逐次确认。
- 迁移前必须有可恢复备份；没有已校验的备份不得运行会 DROP 表/列的 schema。
- 同一时间只操作一套栈：compose 栈（`ctftutor-ctftutor-1` + `postgres` + 卷 `ctftutor_pgdata`）或 `scripts/start.sh` 栈（`ctftutor` + `ctftutor-postgres` + 卷 `ctftutor-pgdata`），禁止混用。
- 凭据、`.env`、`jwt.key`、备份正文不得写入仓库、日志、截图或聊天；备份目录权限 `0700`，文件 `0600`。
- 不使用 `docker compose down -v`、`scripts/start.sh clean`、`DROP DATABASE`、`CASCADE` 作为迁移或排障捷径。
- 生产迁移只在 Docker 新镜像验收通过后执行；镜像验收与数据库迁移分开授权。
- 迁移代码必须来自用户确认的提交；工作树有未确认改动时不得构建生产镜像。

---

## 0. 执行参数与目标识别

以下变量在同一个 Git Bash 会话中设置；`STAMP` 一旦生成，后续命令和证据文件都复用它。

```bash
STAMP="$(date +%Y%m%d-%H%M%S)"
BACKUP_ROOT="$HOME/ctftutor-backups/$STAMP"
install -d -m 700 "$BACKUP_ROOT"
PG_CONTAINER=""
APP_CONTAINER=""
APP_IMAGE="ctf-toolbox-slim:local"
DB_NAME=""
```

- [ ] **Step 1: 确认当前实际栈**

```bash
docker compose ps
./scripts/start.sh status
```

Expected: 只有一个栈在服务。若两套都存在，先由用户确认哪一套是生产目标；不得同时迁移。

- [ ] **Step 2: 设置目标容器**

compose 栈：

```bash
PG_CONTAINER="$(docker compose ps -q postgres)"
APP_CONTAINER="$(docker compose ps -q ctftutor)"
```

`scripts/start.sh` 栈：

```bash
PG_CONTAINER=ctftutor-postgres
APP_CONTAINER=ctftutor
```

- [ ] **Step 3: 记录数据库名、版本与容器身份**

```bash
DB_NAME="$(docker exec "$PG_CONTAINER" sh -lc 'printf %s "$POSTGRES_DB"')"
DATA_SOURCE="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Source}}{{end}}{{end}}' "$APP_CONTAINER")"
test -n "$DATA_SOURCE"
docker exec "$PG_CONTAINER" sh -lc 'postgres --version; printf "db=%s user=%s\n" "$POSTGRES_DB" "$POSTGRES_USER"'
docker inspect -f '{{.Id}} {{.Image}} {{.Config.Image}}' "$APP_CONTAINER"
docker exec "$APP_CONTAINER" sh -lc 'ctftutor -h 2>&1 | head -1 || true'
printf '%s\n' "$STAMP" "$PG_CONTAINER" "$APP_CONTAINER" "$DB_NAME" "$DATA_SOURCE" > "$BACKUP_ROOT/target.txt"
```

Expected: 生产 PostgreSQL 为 16.x；目标库名非空；不得把 `POSTGRES_PASSWORD` 写入文件或终端。

- [ ] **Step 4: 记录源码与镜像身份**

```bash
git rev-parse HEAD | tee "$BACKUP_ROOT/source-commit.txt"
git status --porcelain | tee "$BACKUP_ROOT/source-dirty.txt"
docker image inspect "$APP_IMAGE" --format '{{.Id}}' | tee "$BACKUP_ROOT/image-before.txt"
```

Expected: `source-dirty.txt` 为空。若非空，停止；先由用户确认并形成可追溯提交，再构建新镜像。

- [ ] **Step 5: 迁移前安全门**

任一条不满足即停止：

```bash
docker exec "$PG_CONTAINER" sh -lc 'psql -X -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT count(*) FROM tasks WHERE status='"'"'running'"'"' OR queued"'
docker exec "$PG_CONTAINER" sh -lc 'psql -X -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT pg_size_pretty(pg_database_size(current_database()))"'
docker exec "$PG_CONTAINER" df -h /var/lib/postgresql/data
df -h "$BACKUP_ROOT"
```

Expected: 活动任务数为 0；若不为 0，先等待结束或由用户明确接受中断并列出任务 ID。数据库容器与备份盘均需至少容纳“数据库大小 + `data/` + 迁移前镜像”的总量。

---

## 1. 迁移前基线

- [ ] **Step 1: 写只读基线 SQL**

```bash
cat > "$BACKUP_ROOT/baseline.sql" <<'SQL'
\pset pager off
SELECT 'task_total', count(*) FROM tasks;
SELECT 'task_mode', coalesce(string_agg(mode || '=' || n, ',' ORDER BY mode), '')
FROM (SELECT mode, count(*) AS n FROM tasks GROUP BY mode) s;
SELECT 'asset_total', count(*) FROM assets;
SELECT 'asset_max_id', coalesce(max(id), 0) FROM assets;
SELECT 'finding_total', count(*) FROM findings;
SELECT 'finding_max_id', coalesce(max(id), 0) FROM findings;
SELECT 'user_total', count(*) FROM users;
SELECT 'active_tasks', count(*) FROM tasks WHERE status = 'running' OR queued;
SELECT 'solve_coach_fp', md5(coalesce(string_agg(
  concat_ws('|', id, mode, status, paused, queued, description, created_at, completed_at),
  E'\n' ORDER BY id), ''))
FROM tasks WHERE mode IN ('solve','coach');
SELECT 'legacy_tables', coalesce(string_agg(tablename, ',' ORDER BY tablename), '')
FROM pg_tables
WHERE schemaname = current_schema() AND tablename IN (
  'companies','company_scope','asset_intercept_rules','task_intercept_rules',
  'finding_retests','traffic_evidence_snapshots','finding_traffic_bindings',
  'notification_channels','notification_events','notification_deliveries');
SELECT 'retained_tables', coalesce(string_agg(tablename, ',' ORDER BY tablename), '')
FROM pg_tables
WHERE schemaname = current_schema() AND tablename IN (
  'assets','findings','task_scope','review_notification_channels',
  'intercept_rules','intercept_pending');
SQL
```

- [ ] **Step 2: 保存生产库迁移前基线**

```bash
docker exec -i "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f -' \
  < "$BACKUP_ROOT/baseline.sql" | tee "$BACKUP_ROOT/prod-before.txt"
```

- [ ] **Step 3: 有条件记录旧通知渠道数**

```bash
if [ "$(docker exec "$PG_CONTAINER" sh -lc 'psql -X -Atc "SELECT to_regclass('"'"'notification_channels'"'"') IS NOT NULL" -U "$POSTGRES_USER" -d "$POSTGRES_DB"')" = "t" ]; then
  docker exec "$PG_CONTAINER" sh -lc \
    'psql -X -Atc "SELECT count(*) FROM notification_channels" -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
    | tee "$BACKUP_ROOT/legacy-channels-before.txt"
else
  printf '0\n' | tee "$BACKUP_ROOT/legacy-channels-before.txt"
fi
```

Expected: `active_tasks=0`；`legacy_tables` 与当前旧库一致；基线文件只含计数、哈希与对象名，不含业务正文或凭据。

---

## 2. 停应用与制作恢复资产

- [ ] **Step 1: 标记迁移前镜像**

```bash
docker image tag "$(docker inspect -f '{{.Image}}' "$APP_CONTAINER")" "ctf-toolbox-pre-migration-$STAMP"
docker image inspect "ctf-toolbox-pre-migration-$STAMP" --format '{{.Id}}' | tee "$BACKUP_ROOT/image-rollback-tag.txt"
docker image inspect "$APP_IMAGE" --format '{{.Id}}' | tee "$BACKUP_ROOT/image-production-before.txt"
```

Expected: 两个 ID 一致。验收前不得执行 `docker image prune` 或删除该 tag。

- [ ] **Step 2: 停应用，保留数据库**

compose 栈：

```bash
docker compose stop ctftutor
```

`scripts/start.sh` 栈：

```bash
docker stop ctftutor
```

- [ ] **Step 3: 确认没有客户端连接**

```bash
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -Atc "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='"'"'client backend'"'"'" -U "$POSTGRES_USER" -d "$POSTGRES_DB"'
```

Expected: `0`。若不为 0，先查明连接来源；不得直接终止未知进程。

- [ ] **Step 4: 逻辑备份数据库**

```bash
docker exec "$PG_CONTAINER" sh -lc \
  'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-owner --no-privileges' \
  > "$BACKUP_ROOT/db-$STAMP.dump"
docker exec "$PG_CONTAINER" sh -lc \
  'pg_dumpall -U "$POSTGRES_USER" --globals-only' \
  > "$BACKUP_ROOT/globals-$STAMP.sql"
```

- [ ] **Step 5: 备份运行数据目录**

```bash
tar -C "$(dirname "$DATA_SOURCE")" -czf "$BACKUP_ROOT/data-$STAMP.tar.gz" "$(basename "$DATA_SOURCE")"
```

Expected: 备份的是应用容器 `/app/data` 的实际挂载源，不是另一套栈的 `data/`。

- [ ] **Step 6: 校验备份可读并记录哈希**

```bash
docker exec -i "$PG_CONTAINER" sh -lc 'pg_restore --list' \
  < "$BACKUP_ROOT/db-$STAMP.dump" > "$BACKUP_ROOT/db-$STAMP.list"
test -s "$BACKUP_ROOT/db-$STAMP.list"
sha256sum "$BACKUP_ROOT"/db-"$STAMP".dump "$BACKUP_ROOT"/globals-"$STAMP".sql \
  "$BACKUP_ROOT"/data-"$STAMP".tar.gz | tee "$BACKUP_ROOT/SHA256SUMS"
chmod 600 "$BACKUP_ROOT"/*
```

Expected: `pg_restore --list` 成功且清单非空；三个文件哈希已记录。备份包含凭据数据，不得上传或入库。

---

## 3. 异库恢复与迁移演练

- [ ] **Step 1: 创建两个恢复库**

```bash
PREFLIGHT_DB="artex_preflight_$STAMP"
ROLLBACK_DB="artex_rollback_$STAMP"
FAILED_DB="artex_failed_$STAMP"
printf '%s\n%s\n%s\n' "$PREFLIGHT_DB" "$ROLLBACK_DB" "$FAILED_DB" \
  | tee "$BACKUP_ROOT/databases.txt"
for db in "$PREFLIGHT_DB" "$ROLLBACK_DB"; do
  docker exec -T "$PG_CONTAINER" sh -lc \
    'dropdb -U "$POSTGRES_USER" --if-exists "$1" && createdb -U "$POSTGRES_USER" "$1"' \
    sh "$db"
done
```

- [ ] **Step 2: 把备份恢复到两个库**

```bash
for db in "$PREFLIGHT_DB" "$ROLLBACK_DB"; do
  docker exec -i "$PG_CONTAINER" sh -lc \
    'pg_restore -U "$POSTGRES_USER" -d "$1" --no-owner --no-privileges --exit-on-error' \
    sh "$db" < "$BACKUP_ROOT/db-$STAMP.dump"
done
```

- [ ] **Step 3: 确认恢复库与生产基线一致**

```bash
docker exec -i "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
  sh "$PREFLIGHT_DB" < "$BACKUP_ROOT/baseline.sql" \
  > "$BACKUP_ROOT/preflight-before.txt"
diff -u "$BACKUP_ROOT/prod-before.txt" "$BACKUP_ROOT/preflight-before.txt"
```

Expected: `diff` 无输出。回滚库不再应用新 schema；它必须保持迁移前结构。

- [ ] **Step 4: 在演练库应用迁移两次**

```bash
for pass in 1 2; do
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 --single-transaction -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$PREFLIGHT_DB" < db/schema.sql
done
```

Expected: 两遍都 exit 0；第二遍证明幂等。

- [ ] **Step 5: 保存演练后基线并核对不变量**

`post-baseline.sql` 只放迁移后追加查询：

```bash
cat > "$BACKUP_ROOT/post-baseline.sql" <<'SQL'
SELECT 'retired_total', count(*) FROM tasks WHERE execution_retired_at IS NOT NULL;
SELECT 'retired_bad_queue', count(*) FROM tasks
WHERE execution_retired_at IS NOT NULL
  AND (NOT paused OR queued OR queued_at IS NOT NULL OR queue_mode <> '');
SELECT 'retired_scope', count(*) FROM task_scope
WHERE task_id IN (SELECT id FROM tasks WHERE execution_retired_at IS NOT NULL);
SELECT 'invalid_mode', count(*) FROM tasks WHERE mode NOT IN ('solve','coach');
SELECT 'mode_default', column_default FROM information_schema.columns
WHERE table_schema=current_schema() AND table_name='tasks' AND column_name='mode';
SELECT 'legacy_columns', count(*) FROM information_schema.columns
WHERE table_schema=current_schema()
  AND ((table_name='assets' AND column_name IN ('company_id','company_source','icp','app_icp'))
    OR (table_name='tasks' AND column_name='company_id')
    OR (table_name='task_scope' AND column_name IN ('company_id','value')));
SELECT 'review_channels_total', count(*) FROM review_notification_channels;
SQL
```

run：

```bash
{
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$PREFLIGHT_DB" < "$BACKUP_ROOT/baseline.sql"
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$PREFLIGHT_DB" < "$BACKUP_ROOT/post-baseline.sql"
} | tee "$BACKUP_ROOT/preflight-after.txt"
```

Expected:

- `task_total`、`asset_total`、`finding_total`、`user_total` 与迁移前相同。
- `solve_coach_fp` 与迁移前完全相同。
- `legacy_tables` 为空；`retained_tables` 含 `review_notification_channels`。
- `retired_bad_queue=0`、`retired_scope=0`、`invalid_mode=0`、`legacy_columns=0`。
- `mode_default` 为 `'solve'::text`。
- `review_channels_total` 等于 `legacy-channels-before.txt` 的值。

- [ ] **Step 6: 新镜像对演练库做完整启动**

仅在 Docker 新镜像验收通过后执行。先中和演练库中的外部副作用：

```bash
cat > "$BACKUP_ROOT/neutralize-preflight.sql" <<'SQL'
UPDATE tasks SET paused=true, queued=false, queued_at=NULL, queue_mode='';
UPDATE review_notification_channels SET enabled=false;
UPDATE vpn_connections SET status='stopped'
WHERE status IN ('running','starting','degraded');
SQL
docker exec -i "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
  sh "$PREFLIGHT_DB" < "$BACKUP_ROOT/neutralize-preflight.sql"
SCRATCH_DSN="$(docker exec "$PG_CONTAINER" sh -lc \
  'printf "postgres://%s:%s@127.0.0.1:5432/%s?sslmode=disable" "$POSTGRES_USER" "$POSTGRES_PASSWORD" "$1"' \
  sh "$PREFLIGHT_DB")"
docker volume create "ctftutor-migration-preflight-$STAMP" >/dev/null
docker run -d --rm --name "ctftutor-migration-preflight-$STAMP" \
  --network "container:$PG_CONTAINER" \
  -v "ctftutor-migration-preflight-$STAMP:/app/data" \
  -e CTF_PG_DSN="$SCRATCH_DSN" "$APP_IMAGE" >/dev/null
```

等待健康检查并检查启动错误：

```bash
ok=0
for _ in $(seq 1 60); do
  if docker exec "ctftutor-migration-preflight-$STAMP" \
    curl -fsS http://127.0.0.1:8787/api/health; then ok=1; break; fi
  sleep 1
done
test "$ok" = 1
docker logs "ctftutor-migration-preflight-$STAMP" 2>&1 \
  | grep -E 'apply schema:|seed builtins:|panic:|fatal error:' && exit 1 || true
docker stop "ctftutor-migration-preflight-$STAMP" >/dev/null
docker volume rm "ctftutor-migration-preflight-$STAMP" >/dev/null
```

Expected: `/api/health` 返回 `{"ok":true}`；日志没有 schema/seed 失败。该容器只挂临时数据卷，不挂生产 `data/`。

- [ ] **Step 7: 演练结论门**

只有以下全部满足才进入生产迁移：恢复库基线一致、两遍迁移成功、迁移后不变量全部通过、新镜像对演练库启动健康。任一失败即停止并保留全部证据。

---

## 4. 生产迁移与切换

- [ ] **Step 1: 再次确认冻结状态**

```bash
docker ps --filter "ancestor=$APP_IMAGE" --format '{{.Names}} {{.Status}}'
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -Atc "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='"'"'client backend'"'"'" -U "$POSTGRES_USER" -d "$POSTGRES_DB"'
```

Expected: 没有运行中的新镜像容器；数据库客户端连接数为 0。

- [ ] **Step 2: 原子应用生产 schema**

```bash
docker exec -i "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 --single-transaction -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f -' \
  < db/schema.sql
```

Expected: exit 0。`--single-transaction` 保证失败时生产库回到迁移前状态。

- [ ] **Step 3: 启动前校验迁移结果**

```bash
{
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$DB_NAME" < "$BACKUP_ROOT/baseline.sql"
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$DB_NAME" < "$BACKUP_ROOT/post-baseline.sql"
} | tee "$BACKUP_ROOT/prod-after-schema.txt"
```

Expected: 与演练库 `preflight-after.txt` 的不变量相同。若失败，执行第 6 节回滚，不启动新镜像。

- [ ] **Step 4: 启动新镜像**

compose 栈：

```bash
docker compose up -d --force-recreate ctftutor
```

`scripts/start.sh` 栈：

```bash
CTF_APP_IMAGE="$APP_IMAGE" ./scripts/start.sh -d
```

- [ ] **Step 5: 等健康并核对启动日志**

compose 栈：

```bash
ok=0
for _ in $(seq 1 60); do
  if curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health; then ok=1; break; fi
  sleep 1
done
test "$ok" = 1
docker compose logs --tail=200 ctftutor
```

`scripts/start.sh` 栈：

```bash
ok=0
for _ in $(seq 1 60); do
  if curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health; then ok=1; break; fi
  sleep 1
done
test "$ok" = 1
docker logs --tail=200 ctftutor
```

Expected: 健康检查返回 `{"ok":true}`；日志无 `apply schema:`、`seed builtins:`、panic 或 fatal。

- [ ] **Step 6: 启动后基线**

```bash
{
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$DB_NAME" < "$BACKUP_ROOT/baseline.sql"
  docker exec -i "$PG_CONTAINER" sh -lc \
    'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
    sh "$DB_NAME" < "$BACKUP_ROOT/post-baseline.sql"
} | tee "$BACKUP_ROOT/prod-after.txt"
```

Expected: 与 `prod-after-schema.txt` 相同；任务、资产、finding、用户计数与迁移前一致；退役任务不排队、不保留范围授权。

---

## 5. 切换后验收

- [ ] **Step 1: 认证浏览器验收**

登录实际生产账号，逐项确认：

- 任务列表能打开，历史 CTF `solve` / `coach` 题仍可见。
- 已退役历史题只读、不能重跑、不能排队；不显示渗透流程入口。
- 题目详情、附件、分级 hint、checkpoint、flag 提交流程可用。
- 全局 findings/traffic/资产拦截入口不存在；任务级 finding detail 仍可用。
- 复习提醒渠道页面仍存在；旧漏洞通知队列入口不存在。
- 命令拦截/审批和危险命令防护仍可用。

- [ ] **Step 2: 只读 API 核对**

```bash
curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health
```

Expected: `{"ok":true}`。不要在验收阶段启动真实解题任务、真实 LLM 或外部平台调用；真实测试需另行授权。

- [ ] **Step 3: 记录验收窗口**

```bash
printf 'cutover_start=%s\ncutover_end=%s\n' "$STAMP" "$(date +%Y%m%d-%H%M%S)" \
  | tee "$BACKUP_ROOT/cutover-window.txt"
```

保留 `BACKUP_ROOT`、`ROLLBACK_DB`、迁移前镜像 tag 和失败时的 `FAILED_DB`，直到用户验收完成并明确同意清理。

---

## 6. 回滚

### 触发条件

出现任一情况立即回滚：迁移事务报错、启动后不变量不符、健康检查持续失败、认证浏览器出现关键 CTF 流程不可用、发现任务/资产/finding 数据异常丢失。

若 `FAILED_DB` 已存在，停止并使用新的 `STAMP`；不得覆盖上一次失败库。

### 回滚步骤

- [ ] **Step 1: 停新应用**

compose 栈：

```bash
docker compose stop ctftutor
```

`scripts/start.sh` 栈：

```bash
docker stop ctftutor
```

- [ ] **Step 2: 禁止生产库新连接并终止残留会话**

```bash
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres -c "ALTER DATABASE \"$1\" ALLOW_CONNECTIONS false"' \
  sh "$DB_NAME"
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -Atc "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname IN ('"'"'$1'"'"','"'"'$2'"'"') AND pid<>pg_backend_pid()" -U "$POSTGRES_USER" -d postgres' \
  sh "$DB_NAME" "$ROLLBACK_DB"
```

Expected: 终止命令返回若干 PID；随后连接数为 0。

- [ ] **Step 3: 保留失败库，把回滚库改名为生产库**

```bash
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres -c "ALTER DATABASE \"$1\" RENAME TO \"$2\""' \
  sh "$DB_NAME" "$FAILED_DB"
docker exec "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres -c "ALTER DATABASE \"$1\" RENAME TO \"$2\""' \
  sh "$ROLLBACK_DB" "$DB_NAME"
```

Expected: 原生产库名指向回滚库；失败库保留为 `FAILED_DB`，不得删除。

- [ ] **Step 4: 恢复迁移前镜像**

compose 栈：

```bash
docker tag "ctf-toolbox-pre-migration-$STAMP" "$APP_IMAGE"
docker compose up -d --force-recreate ctftutor
```

`scripts/start.sh` 栈：

```bash
CTF_APP_IMAGE="ctf-toolbox-pre-migration-$STAMP" CTF_IMAGE_VARIANT=ctf-toolbox-slim ./scripts/start.sh -d
```

- [ ] **Step 5: 核对回滚结果**

```bash
ok=0
for _ in $(seq 1 60); do
  if curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health; then ok=1; break; fi
  sleep 1
done
test "$ok" = 1
docker exec -i "$PG_CONTAINER" sh -lc \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -f -' \
  sh "$DB_NAME" < "$BACKUP_ROOT/baseline.sql" | tee "$BACKUP_ROOT/rollback-baseline.txt"
diff -u "$BACKUP_ROOT/prod-before.txt" "$BACKUP_ROOT/rollback-baseline.txt"
```

Expected: 健康检查通过；基线 diff 无输出；登录后旧版 UI 正常。

- [ ] **Step 6: 数据目录回退**

仅当新版本损坏了 `data/` 时才执行：

```bash
mv "$DATA_SOURCE" "$DATA_SOURCE.before-rollback-$STAMP"
tar -C "$(dirname "$DATA_SOURCE")" -xzf "$BACKUP_ROOT/data-$STAMP.tar.gz"
```

Expected: 原目录被移走，`DATA_SOURCE` 从备份重建；迁移后上传的附件只保留在 `*.before-rollback-*` 目录。执行前须确认。

### 回滚边界

- 回滚使用迁移前备份，迁移后新写入的数据不会出现在回滚库；需要保留时先从 `FAILED_DB` 导出差异。
- 只回退镜像而不回退数据库不可接受：旧镜像面对新 schema 可能读写错误。
- `FAILED_DB` 的 `ALLOW_CONNECTIONS=false` 是故意保留的；排障前须显式改回并授权。

---

## 7. 验收后清理与保留

- [ ] **Step 1: 用户验收通过后再清理**

至少保留一个完整备份、迁移前镜像 tag 和回滚演练记录。只有用户明确验收并同意后才可：

```bash
docker exec "$PG_CONTAINER" sh -lc 'dropdb -U "$POSTGRES_USER" --if-exists "$1"' sh "$PREFLIGHT_DB"
docker exec "$PG_CONTAINER" sh -lc 'dropdb -U "$POSTGRES_USER" --if-exists "$1"' sh "$ROLLBACK_DB"
```

Expected: 删除的只是演练/回滚库；`BACKUP_ROOT` 仍保留。用户未验收前不得执行。

- [ ] **Step 2: 保留期建议**

建议保留 `db-$STAMP.dump`、`data-$STAMP.tar.gz`、`SHA256SUMS` 至切换后 7 天；`FAILED_DB` 仅在发生回滚时存在，保留到复盘结束。删除任何备份或旧镜像 tag 前再次确认。

- [ ] **Step 3: 更新 owner 文档**

执行完成后把实际库名变量、开始/结束时间、迁移前后基线差异、回滚是否触发写入本计划“执行记录”，并同步：

- [`.context/PROJECT_STATE.md`](../../.context/PROJECT_STATE.md)：生产库状态与剩余风险。
- [`docs/index.md`](../index.md)：本计划状态。
- [`docs/deploy.md`](../deploy.md)：只保留链接与操作入口，不复制本计划步骤。

---

## 风险与硬边界

| 风险 | 处理 |
|---|---|
| 迁移 DROP 旧表/列，旧镜像不能直接重连新库 | 回滚必须恢复旧库；已准备 `ROLLBACK_DB` 并做恢复校验 |
| schema 由启动时自动执行，失败可能留下部分结构 | 生产先用 `psql --single-transaction` 应用；启动只做幂等复核与 seed |
| 真实生产库含凭据、题目、附件 | 备份目录 `0700`、文件 `0600`；不上传、不入库、不截图；不打印 `.env` |
| 演练启动触发真实 LLM/通知/VPN | 只在隔离恢复库启动，先暂停任务、关闭渠道、停 VPN；仅挂临时数据卷 |
| 两套 Docker 栈容器/卷名不同 | 第 0 节先识别唯一目标，后续变量固定 |
| 回滚后新数据丢失 | 回滚前先确定 RPO；必要时从失败库导出差异，再由用户确认 |
| 迁移后 schema 仍需 seed | 新镜像在演练库完整启动通过后才允许生产切换 |
| Docker 引擎当前不可用 | 镜像构建/验收、演练启动和生产切换全部阻塞；本计划不触发 Docker |

## 完成判据

- 迁移前备份已生成、可列出、哈希已记录。
- 恢复库基线等于生产迁移前基线；两遍 schema 应用成功。
- 演练后不变量全部通过，新镜像在演练库健康启动。
- 生产迁移在单事务内成功；启动前后基线一致；关键 CTF 流程浏览器验收通过。
- 回滚库与迁移前镜像 tag 在用户验收前保持可用。
