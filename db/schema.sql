-- ARTEX PostgreSQL schema (单一数据源)
-- 幂等：可重复执行（IF NOT EXISTS / OR REPLACE / DROP TRIGGER IF EXISTS）。

-- ==============================================================-- 0. 通用：updated_at 触发器
-- =====================================================================
CREATE OR REPLACE FUNCTION set_updated_at() RETURNS trigger AS $$
BEGIN NEW.updated_at = now(); RETURN NEW; END;
$$ LANGUAGE plpgsql;

-- 安全的 text→inet 转换：非法值返回 NULL 而不是抛 22P02。assets.ip 是自由文本
-- (Agent / 资产 API 可能写进主机名)，裸转 a.ip::inet 会让单独一行脏数据把整条
-- 任务范围匹配语句打挂。调用方用 try_inet(...) IS NULL 跳过这些行。
-- 不用 pg_input_is_valid 是因为那要 PG16+，这里要兼容更老的存量库。
CREATE OR REPLACE FUNCTION try_inet(value text) RETURNS inet AS $$
BEGIN
    RETURN value::inet;
EXCEPTION WHEN others THEN
    RETURN NULL;
END;
$$ LANGUAGE plpgsql IMMUTABLE STRICT;

-- =====================================================================
-- A. 资产层：assets（题目资产；企业归属已退役）
-- =====================================================================

CREATE TABLE IF NOT EXISTS assets (
    id              BIGSERIAL PRIMARY KEY,
    type            TEXT NOT NULL CHECK (type IN (
                        'root_domain','ip','subdomain','app','service','endpoint'
                    )),
    task_ids        BIGINT[] NOT NULL DEFAULT '{}',
    domain          TEXT,
    root_domain     TEXT,
    ip              TEXT,
    c_segment       CIDR,
    port            INTEGER CHECK (port BETWEEN 1 AND 65535),
    bound_domains   TEXT[]  NOT NULL DEFAULT '{}',
    open_ports      JSONB[] NOT NULL DEFAULT '{}',
    record_type     TEXT,
    record_value    TEXT[],
    bundle_id       TEXT,
    app_name        TEXT,
    category        TEXT,
    app_description TEXT,
    url             TEXT,
    service_type    TEXT CHECK (service_type IN ('http','other')),
    service_name    TEXT,
    favicon_mmh3    TEXT,
    status_code     INTEGER,
    content_length  BIGINT,
    page_title      TEXT,
    technologies    TEXT[]  NOT NULL DEFAULT '{}',
    auth            JSONB[] NOT NULL DEFAULT '{}',
    method          TEXT,
    params          JSONB[] NOT NULL DEFAULT '{}',
    extra           JSONB   NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_root_domain  ON assets(domain) WHERE type = 'root_domain';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_ip           ON assets(ip)     WHERE type = 'ip';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_subdomain    ON assets(domain, COALESCE(record_type,'')) WHERE type = 'subdomain';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_app_bundle   ON assets(bundle_id) WHERE type = 'app' AND bundle_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_app_name     ON assets(app_name)  WHERE type = 'app' AND bundle_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_service_http ON assets(url) WHERE type = 'service' AND service_type = 'http';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_service_other
    ON assets(COALESCE(domain,''), COALESCE(ip,''), port, service_name) WHERE type = 'service' AND service_type = 'other';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_endpoint     ON assets(url, method) WHERE type = 'endpoint';
CREATE INDEX IF NOT EXISTS idx_av2_task_ids     ON assets USING GIN(task_ids);
CREATE INDEX IF NOT EXISTS idx_av2_domain       ON assets(domain)      WHERE domain IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_root_domain  ON assets(root_domain) WHERE root_domain IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_ip           ON assets(ip)          WHERE ip IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_c_segment    ON assets USING GIST(c_segment inet_ops) WHERE c_segment IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_technologies ON assets USING GIN(technologies) WHERE type = 'service';
CREATE INDEX IF NOT EXISTS idx_av2_bound_domains ON assets USING GIN(bound_domains) WHERE type = 'ip';
CREATE INDEX IF NOT EXISTS idx_av2_open_ports   ON assets USING GIN(open_ports)    WHERE type = 'ip';
CREATE INDEX IF NOT EXISTS idx_av2_last_seen    ON assets(last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_av2_type_seen    ON assets(type, last_seen DESC);
-- 企业归属退役：先摘 assets 的 company 索引与列（遗留行按 task_ids 关系保留）。
DROP INDEX IF EXISTS idx_av2_company;
DROP INDEX IF EXISTS idx_av2_company_type;
ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_company_source_check;
ALTER TABLE assets DROP COLUMN IF EXISTS company_source;
ALTER TABLE assets DROP COLUMN IF EXISTS company_id;
ALTER TABLE assets DROP COLUMN IF EXISTS icp;
ALTER TABLE assets DROP COLUMN IF EXISTS app_icp;
DROP TRIGGER IF EXISTS trg_av2_upd ON assets;
CREATE TRIGGER trg_av2_upd BEFORE UPDATE ON assets
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- B. 推理探索层
-- =====================================================================
CREATE TABLE IF NOT EXISTS explorations (
    id          BIGSERIAL PRIMARY KEY,
    description TEXT,
    goal        TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'open'
                  CHECK (status IN ('open','achieved','failed')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- cold-digest (§2.3): per-task planner round counter — bumped once each time the
-- planner wakes and processes a round. Drives the ≥R cold-node debounce (measured in
-- this exploration's own rounds, not global node ids or wall-clock).
ALTER TABLE explorations ADD COLUMN IF NOT EXISTS round_no BIGINT NOT NULL DEFAULT 0;
DROP TRIGGER IF EXISTS trg_exp_upd ON explorations;
CREATE TRIGGER trg_exp_upd BEFORE UPDATE ON explorations
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS exploration_nodes (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL,
    payload        JSONB NOT NULL DEFAULT '{}',
    priority       INT  NOT NULL DEFAULT 0,
    state          TEXT NOT NULL DEFAULT 'open',
    origin         TEXT,
    owner          TEXT,
    blocked_reason TEXT,
    delete_reason  TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ,
    CONSTRAINT ck_node_kind CHECK (kind IN ('begin','goal','intent','fact','finding','hint','guidance','digest')),
    CONSTRAINT ck_node_state CHECK (
        (kind='begin'    AND state IN ('open')) OR
        (kind='intent'   AND state IN ('open','running','paused','done','blocked','exhausted','stopped','deleted')) OR
        (kind='goal'     AND state IN ('open','met','abandoned')) OR
        (kind='fact'     AND state IN ('confirmed','dismissed','origin','hypothesis')) OR
        (kind='finding'  AND state IN ('confirmed','dismissed')) OR
        (kind='hint'     AND state IN ('active','consumed')) OR
        (kind='guidance' AND state IN ('active','adopted','archived')) OR
        (kind='digest'   AND state IN ('active','superseded'))
    )
);
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS blocked_reason TEXT;
-- 意图假删除(soft delete):state='deleted' 时,delete_reason 记用户填写的删除原因。
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS delete_reason TEXT;
-- cold-digest (§2.3/§5.3): content_version bumps on any change that could alter a
-- digest body (summary/state/confidence); cold_since_round stamps the planner round
-- a node most recently went from "has a live downstream branch" to none (NULL = hot).
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS content_version  INT    NOT NULL DEFAULT 0;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS cold_since_round BIGINT;
-- ck_node_kind: existing installs predate 'digest' and 'guidance' — recreate to allow them.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='exploration_nodes'::regclass
          AND conname='ck_node_kind'
          AND (pg_get_constraintdef(oid) NOT LIKE '%digest%'
               OR pg_get_constraintdef(oid) NOT LIKE '%guidance%')
    ) THEN
        ALTER TABLE exploration_nodes DROP CONSTRAINT ck_node_kind;
        ALTER TABLE exploration_nodes ADD CONSTRAINT ck_node_kind
            CHECK (kind IN ('begin','goal','intent','fact','finding','hint','guidance','digest'));
    END IF;
END $$;
-- ck_node_state: recreate when it lacks 'paused', 'superseded', 'deleted', 'hypothesis',
-- or 'guidance' branches.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='exploration_nodes'::regclass
          AND conname='ck_node_state'
          AND (pg_get_constraintdef(oid) NOT LIKE '%paused%'
               OR pg_get_constraintdef(oid) NOT LIKE '%superseded%'
               OR pg_get_constraintdef(oid) NOT LIKE '%deleted%'
               OR pg_get_constraintdef(oid) NOT LIKE '%hypothesis%'
               OR pg_get_constraintdef(oid) NOT LIKE '%guidance%')
    ) THEN
        ALTER TABLE exploration_nodes DROP CONSTRAINT ck_node_state;
        ALTER TABLE exploration_nodes ADD CONSTRAINT ck_node_state CHECK (
            (kind='begin'    AND state IN ('open')) OR
            (kind='intent'   AND state IN ('open','running','paused','done','blocked','exhausted','stopped','deleted')) OR
            (kind='goal'     AND state IN ('open','met','abandoned')) OR
            (kind='fact'     AND state IN ('confirmed','dismissed','origin','hypothesis')) OR
            (kind='finding'  AND state IN ('confirmed','dismissed')) OR
            (kind='hint'     AND state IN ('active','consumed')) OR
            (kind='guidance' AND state IN ('active','adopted','archived')) OR
            (kind='digest'   AND state IN ('active','superseded'))
        );
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_expnodes_part     ON exploration_nodes(exploration_id, kind);
CREATE INDEX IF NOT EXISTS idx_expnodes_frontier ON exploration_nodes(exploration_id, priority DESC)
    WHERE kind='intent' AND state='open';
CREATE INDEX IF NOT EXISTS idx_expnodes_race_group ON exploration_nodes(exploration_id, (payload->>'race_group_id'))
    WHERE payload ? 'race_group_id';
CREATE INDEX IF NOT EXISTS idx_expnodes_challenge_key ON exploration_nodes(exploration_id, (payload->>'challenge_key'))
    WHERE payload ? 'challenge_key';
DROP TRIGGER IF EXISTS trg_expnodes_upd ON exploration_nodes;
CREATE TRIGGER trg_expnodes_upd BEFORE UPDATE ON exploration_nodes
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS exploration_edges (
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    src_id         BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    dst_id         BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    rel            TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, src_id, rel, dst_id),
    CONSTRAINT ck_edge_noself CHECK (src_id <> dst_id),
    CONSTRAINT ck_edge_rel CHECK (rel IN ('spawns','derived_from','yields','proves','covers','guides','continues'))
);
CREATE INDEX IF NOT EXISTS idx_expedges_src ON exploration_edges(src_id, rel);
CREATE INDEX IF NOT EXISTS idx_expedges_dst ON exploration_edges(dst_id, rel);
-- cold-digest (§1) + intel-graph + worker-continuation: recreate rel CHECK when it lacks 'covers', 'guides', or 'continues'.
DO $$
DECLARE cname text;
BEGIN
    SELECT conname INTO cname FROM pg_constraint
     WHERE conrelid='exploration_edges'::regclass AND contype='c'
       AND pg_get_constraintdef(oid) LIKE '%rel%'
       AND (pg_get_constraintdef(oid) NOT LIKE '%covers%'
            OR pg_get_constraintdef(oid) NOT LIKE '%guides%'
            OR pg_get_constraintdef(oid) NOT LIKE '%continues%');
    IF cname IS NOT NULL THEN
        EXECUTE 'ALTER TABLE exploration_edges DROP CONSTRAINT '||quote_ident(cname);
        ALTER TABLE exploration_edges ADD CONSTRAINT ck_edge_rel
            CHECK (rel IN ('spawns','derived_from','yields','proves','covers','guides','continues'));
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS exploration_anchors (
    node_id   BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    asset_id  BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    PRIMARY KEY (node_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_anchor_asset ON exploration_anchors(asset_id);

-- task_constraints: operator-authored operation constraints (allow/deny) for a task.
-- Extracted by the goals decomposer at round 0 (from goal/description), editable at
-- runtime by the main agent + 总览「约束管理」. Injected into the planner/worker system
-- prompt each round (config-gated) to keep exploration within the operator's boundary.
CREATE TABLE IF NOT EXISTS task_constraints (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL CHECK (kind IN ('allow','deny')),
    text           TEXT NOT NULL,
    origin         TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_constraints_exp ON task_constraints(exploration_id);

CREATE TABLE IF NOT EXISTS activity (
    id                 BIGSERIAL PRIMARY KEY,
    exploration_id     BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    node_id            BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    worker             TEXT,
    kind               TEXT,
    tool               TEXT,
    tool_use_id        TEXT,
    is_error           BOOLEAN NOT NULL DEFAULT false,
    summary            TEXT,
    detail             TEXT,
    metadata           JSONB NOT NULL DEFAULT '{}',
    input_tokens       INTEGER,
    output_tokens      INTEGER,
    cache_read_tokens  INTEGER,
    cache_write_tokens INTEGER,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE activity ADD COLUMN IF NOT EXISTS metadata JSONB NOT NULL DEFAULT '{}';
-- main_seg segments the main-agent session into resettable conversations: a new
-- main session bumps the segment so its transcript + activity start clean while the
-- task's graph/assets/goal are untouched. NULL == legacy rows == segment 0 (the
-- original session). Only worker='mainagent' rows carry it.
ALTER TABLE activity ADD COLUMN IF NOT EXISTS main_seg INTEGER;
CREATE INDEX IF NOT EXISTS idx_act_node  ON activity(exploration_id, node_id, id);
CREATE INDEX IF NOT EXISTS idx_act_since ON activity(exploration_id, id);
CREATE INDEX IF NOT EXISTS idx_act_tool_call ON activity(exploration_id, tool_use_id, id)
  WHERE kind IN ('tool_use', 'tool_result');
-- Main/Plan history pages filter by worker (both carry NULL node_id, so idx_act_node
-- can't distinguish them); this covers reverse pagination of those sessions.
CREATE INDEX IF NOT EXISTS idx_act_worker ON activity(exploration_id, worker, id);
-- Main-session pages filter by segment on top of worker='mainagent'; this partial
-- index covers reverse pagination within one segment.
CREATE INDEX IF NOT EXISTS idx_act_main_seg ON activity(exploration_id, main_seg, id)
    WHERE worker='mainagent';
-- Task-list polls aggregate result usage and find the latest event repeatedly.
-- Cover the token columns for index-only aggregation and the timestamp order for
-- per-exploration latest-activity lookups.
CREATE INDEX IF NOT EXISTS idx_act_result_usage ON activity(exploration_id)
    INCLUDE (input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
    WHERE kind='result';
CREATE INDEX IF NOT EXISTS idx_act_latest ON activity(exploration_id, created_at DESC);
-- 外部 CLI 轨迹投影的幂等键：同一 exploration 下同一 (session,turn,event) 只落一行。
CREATE UNIQUE INDEX IF NOT EXISTS uq_act_cli_bridge
    ON activity(exploration_id, tool_use_id)
    WHERE tool_use_id IS NOT NULL AND tool_use_id LIKE 'cli:%';

-- main_sessions records the resettable main-agent conversation segments of a task.
-- Segment 0 (the original session) is implicit and never stored; this table holds
-- only the extra segments created by "新建会话" (seq >= 1). The current segment is
-- MAX(seq) or 0. Each segment gets its own transcript file + activity slice; the
-- task's exploration graph/assets/goal are shared and never reset.
CREATE TABLE IF NOT EXISTS main_sessions (
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    seq            INTEGER NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, seq)
);

-- =====================================================================
-- C. LLM profiles
-- =====================================================================
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS llm_profiles (
    id               BIGSERIAL PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    format           TEXT NOT NULL CHECK (format IN ('openai','anthropic','openai-responses')),
    base_url         TEXT,
    proxy            TEXT,
    model            TEXT NOT NULL,
    api_key          TEXT,
    api_key_hint     TEXT,
    rate_per_second  DOUBLE PRECISION NOT NULL DEFAULT 0,
    rate_per_minute  DOUBLE PRECISION NOT NULL DEFAULT 0,
    context_window_k INTEGER NOT NULL DEFAULT 0,
    -- 思考参数拆成两个独立字段：thinking_type=思考开关(''/disabled/enabled)，
    -- reasoning_effort=思考强度(''/low/medium/high/xhigh/max)，互不牵连。
    reasoning_effort TEXT NOT NULL DEFAULT '',
    thinking_type    TEXT NOT NULL DEFAULT '',
    is_default       BOOLEAN NOT NULL DEFAULT false,
    -- 轮询(故障转移)参数，见 docs/LLM轮询设计.md：
    --   priority     顺位，越大越先被选中；激活配置(is_default)永远排链首，与本值无关。
    --   pool_exclude true=不作为故障转移目标(仍可被 agent/任务显式绑定使用)。
    priority         INTEGER NOT NULL DEFAULT 0,
    pool_exclude     BOOLEAN NOT NULL DEFAULT false,
    -- streaming=true(默认)走流式 SSE；false 走真·非流式(stream:false，一次性 JSON)。
    streaming        BOOLEAN NOT NULL DEFAULT true,
    -- 单次回复的输出上限(token)。0=不发送该字段，由服务端默认值决定——保持既有行为。
    -- 与 context_window_k(模型总容量，仅本地用于压缩阈值)是两回事：本值会随请求发出。
    max_tokens       INTEGER NOT NULL DEFAULT 0,
    -- 输出上限用哪个请求字段名，仅对 format='openai' 生效：
    --   ''                      = max_tokens(默认，兼容绝大多数网关)
    --   'max_completion_tokens' = 新字段；OpenAI 推理模型(o 系列/GPT-5)只认它，
    --                             发 max_tokens 会被 unsupported_parameter 拒绝。
    -- anthropic(max_tokens 必填)与 openai-responses(max_output_tokens)自带字段名，不受此值影响。
    max_tokens_field TEXT NOT NULL DEFAULT '',
    -- 自定义会话头：非空时每次请求带一个该名字的 HTTP 头，头值=当前运行的 session id
    -- (chat 会话/worker 意图)。用于某些按 session-id 头做提示缓存/粘性路由的网关。''=不发送。
    session_header_key TEXT NOT NULL DEFAULT '',
    -- 重试覆盖：次数 0=用全局默认/-1=关闭/>0=该值；间隔 0=用默认指数退避/>0=固定毫秒。
    -- 三组分别对应建连重试、空响应重试、同 provider 安全窗口重试，详见下方 ALTER 处注释。
    retry_connect_attempts    INTEGER NOT NULL DEFAULT 0,
    retry_connect_interval_ms INTEGER NOT NULL DEFAULT 0,
    retry_empty_attempts      INTEGER NOT NULL DEFAULT 0,
    retry_empty_interval_ms   INTEGER NOT NULL DEFAULT 0,
    retry_stream_attempts     INTEGER NOT NULL DEFAULT 0,
    retry_stream_interval_ms  INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_llm_one_default ON llm_profiles(is_default) WHERE is_default;
DROP TRIGGER IF EXISTS trg_llm_upd ON llm_profiles;
CREATE TRIGGER trg_llm_upd BEFORE UPDATE ON llm_profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
-- 轮询顺位/排除标记；补旧库。默认 0 / false = 全部配置都参与轮询。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS priority     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS pool_exclude BOOLEAN NOT NULL DEFAULT false;
-- 流式开关；补旧库。默认 true = 保持既有的流式行为，旧配置无感升级。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS streaming    BOOLEAN NOT NULL DEFAULT true;
-- 放开 format 约束以容纳 openai-responses(OpenAI Responses API)；补旧库。
-- 每次启动执行,幂等:先删旧 CHECK 再建含三值的新 CHECK。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_format_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_format_check
    CHECK (format IN ('openai','anthropic','openai-responses'));

-- 输出上限及其字段名；补旧库。默认 0 / '' = 不发送上限、沿用 max_tokens 字段名，
-- 旧配置行为完全不变。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS max_tokens       INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS max_tokens_field TEXT    NOT NULL DEFAULT '';
-- 同 format：先删再建，保证每次启动幂等。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_max_tokens_field_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_max_tokens_field_check
    CHECK (max_tokens_field IN ('','max_completion_tokens'));
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_max_tokens_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_max_tokens_check
    CHECK (max_tokens >= 0);
-- 自定义会话头名；补旧库。默认 '' = 不发送，旧配置行为不变。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS session_header_key TEXT NOT NULL DEFAULT '';

-- 单配置的重试覆盖（见 docs/LLM重试设计.md）。三组各自一对「次数 + 固定间隔」，
-- 语义统一：次数 0=沿用全局默认、-1=关闭该层重试、>0=用该值；间隔 0=沿用该层的
-- 默认指数退避、>0=改用这个固定毫秒数。全部默认 0，所以旧库/旧配置行为不变。
--   connect = 建连重试（SDK doStream：连接重置/超时/429/5xx，流开始前）
--   empty   = 空响应重试（SDK：完成但没有任何 content block，仅 openai 格式）
--   stream  = 同 provider 安全窗口重试（本项目 task_llm：未交付输出前的断流重放）
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_connect_attempts    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_connect_interval_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_empty_attempts      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_empty_interval_ms   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_stream_attempts     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_stream_interval_ms  INTEGER NOT NULL DEFAULT 0;
-- 同 format：先删再建，保证每次启动幂等。次数下限 -1(关闭)，间隔不能为负。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_retry_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_retry_check CHECK (
    retry_connect_attempts >= -1 AND retry_empty_attempts >= -1 AND retry_stream_attempts >= -1
    AND retry_connect_interval_ms >= 0 AND retry_empty_interval_ms >= 0 AND retry_stream_interval_ms >= 0);

-- 思考开关字段 thinking_type，从旧的单一 reasoning_effort 语义一次性拆分而来。
-- schema.sql 每次启动都执行，故迁移必须只跑一次：仅当该列尚不存在时才回填，
-- 否则每次启动都会把用户后来手动设的组合覆盖回去。旧 reasoning_effort 语义：
--   'off'                    → 显式关闭  → thinking_type='disabled'，强度清空
--   'low/medium/high/max'    → 开启+强度 → thinking_type='enabled'，强度保留
--   ''                       → 不发送    → 两者皆空(默认)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'llm_profiles' AND column_name = 'thinking_type'
    ) THEN
        ALTER TABLE llm_profiles ADD COLUMN thinking_type TEXT NOT NULL DEFAULT '';
        UPDATE llm_profiles SET thinking_type = 'enabled'
            WHERE reasoning_effort IN ('low','medium','high','max');
        UPDATE llm_profiles SET thinking_type = 'disabled', reasoning_effort = ''
            WHERE reasoning_effort = 'off';
    END IF;
END $$;

-- LLM 轮询熔断状态：某个配置连续失败(余额不足/key 失效/限流)后进入冷却，冷却期内
-- 轮询直接跳过它。内存态为准，这里落库只为重启后不丢冷却窗口——加载时只取尚未
-- 到期的行(open_until > now)，已到期的自然回到"正常"，等下一次调用半开试探。
CREATE TABLE IF NOT EXISTS llm_profile_health (
    profile_id  BIGINT PRIMARY KEY REFERENCES llm_profiles(id) ON DELETE CASCADE,
    fails       INTEGER NOT NULL DEFAULT 0,  -- 当前连续失败次数(成功即清零)
    trips       INTEGER NOT NULL DEFAULT 0,  -- 累计熔断次数,用于冷却时间指数退避
    open_until  TIMESTAMPTZ,                 -- 冷却截止;NULL/过期 = 未熔断
    last_error  TEXT NOT NULL DEFAULT '',
    last_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- =====================================================================
-- D. 任务层
-- =====================================================================
-- Global task categories are intentionally independent from task templates.
-- Deleting a category only moves its tasks back to the uncategorized bucket.
CREATE TABLE IF NOT EXISTS task_categories (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT NOT NULL,
    nkey       TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_categories_name ON task_categories(name, id);
DROP TRIGGER IF EXISTS trg_task_categories_upd ON task_categories;
CREATE TRIGGER trg_task_categories_upd BEFORE UPDATE ON task_categories
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS tasks (
    id             BIGSERIAL PRIMARY KEY,
    name           TEXT NOT NULL DEFAULT '',
    category_id    BIGINT REFERENCES task_categories(id) ON DELETE SET NULL,
    description    TEXT NOT NULL,
    goal           TEXT NOT NULL,
    exploration_id BIGINT NOT NULL UNIQUE
                     REFERENCES explorations(id) ON DELETE RESTRICT,
    status         TEXT NOT NULL DEFAULT 'created'
                     CHECK (status IN ('created','running','paused','done','failed','timeout')),
    paused         BOOLEAN NOT NULL DEFAULT false,
    queued         BOOLEAN NOT NULL DEFAULT false,
    queued_at      TIMESTAMPTZ,
    queue_mode     TEXT NOT NULL DEFAULT '',
    llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    active_llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    llm_chain_revision BIGINT NOT NULL DEFAULT 0,
    parent_ref     TEXT,
    timeout_seconds INTEGER NOT NULL DEFAULT 0,
    plan_heartbeat_seconds INTEGER NOT NULL DEFAULT 300,
    coverage_enabled BOOLEAN NOT NULL DEFAULT true,
    pinned_at      TIMESTAMPTZ,
    first_run_at   TIMESTAMPTZ,
    deadline_at    TIMESTAMPTZ,
    archived_at    TIMESTAMPTZ,
    deleted_at     TIMESTAMPTZ,
    completed_at   TIMESTAMPTZ,
    execution_retired_at TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_tasks_alive  ON tasks(created_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status)          WHERE deleted_at IS NULL;

-- 融合赛马组持久化表：记录同一目标/题目下的多路异构 Worker 赛马组、候选 Flag 池与观察窗状态。
CREATE TABLE IF NOT EXISTS race_groups (
    id                        TEXT PRIMARY KEY,
    task_id                   BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    challenge_key             TEXT NOT NULL DEFAULT '',
    title                     TEXT NOT NULL DEFAULT '',
    status                    TEXT NOT NULL DEFAULT 'running'
                                CHECK (status IN ('scouting','running','awaiting_decision','solved','exhausted','cancelled')),
    scout_intent_id           BIGINT,
    winner_intent_id          BIGINT,
    winner_flag               TEXT NOT NULL DEFAULT '',
    flag_mode                 TEXT NOT NULL DEFAULT 'single',
    expected_flag_count       INT NOT NULL DEFAULT 1,
    post_candidate_window_sec INT NOT NULL DEFAULT 45,
    window_expires_at         TIMESTAMPTZ,
    flag_candidates           JSONB NOT NULL DEFAULT '[]',
    branch_specs              JSONB NOT NULL DEFAULT '[]',
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_race_groups_task ON race_groups(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_race_groups_chal ON race_groups(task_id, challenge_key);
DROP TRIGGER IF EXISTS trg_tasks_upd ON tasks;
CREATE TRIGGER trg_tasks_upd BEFORE UPDATE ON tasks
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
-- planner 心跳触发间隔(秒);补旧库。默认 300s(5min)。见 docs/planner-trigger-impl-plan.md
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS plan_heartbeat_seconds INTEGER NOT NULL DEFAULT 300;
-- 并发上限挂起态;补旧库。true=因并发上限排队、等待空位自动启动。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queued BOOLEAN NOT NULL DEFAULT false;
-- 资产覆盖度功能开关;补旧库。true(默认)=计算/展示测试覆盖度、自动累积测试范围、
-- 给 agent 开放 add_task_scope/list_untested_assets;false=全部关闭(见 task_scope.go)。
-- 存量任务默认 true 保持原行为。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS coverage_enabled BOOLEAN NOT NULL DEFAULT true;
-- queued_at makes admission FIFO reflect the actual enqueue order rather than the
-- task creation order. queue_mode distinguishes first bootstrap from resuming an
-- exploration that already owns goals/history.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queued_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queue_mode TEXT NOT NULL DEFAULT '';
-- 可选的任务名称;补旧库。空串=未命名,前端展示时回退到描述。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS category_id BIGINT REFERENCES task_categories(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS active_llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS llm_chain_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
-- 企业归属退役：移除任务的企业列（任务关系与资产关联不受影响）。
ALTER TABLE tasks DROP COLUMN IF EXISTS company_id;
CREATE INDEX IF NOT EXISTS idx_tasks_category ON tasks(category_id, created_at DESC)
    WHERE deleted_at IS NULL AND category_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_pinned ON tasks(pinned_at DESC)
    WHERE deleted_at IS NULL AND pinned_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_archived ON tasks(archived_at DESC)
    WHERE archived_at IS NOT NULL;

-- Cold task archives retain only compact metadata in PostgreSQL. The complete
-- task payload lives in a versioned .tar.zst package under data/archives/tasks.
-- task_id stays unique so an operation can be retried safely after a restart.
CREATE TABLE IF NOT EXISTS task_archives (
    id                         BIGSERIAL PRIMARY KEY,
    task_id                    BIGINT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    state                      TEXT NOT NULL DEFAULT 'archive_queued' CHECK (state IN (
                                   'archive_queued','archiving','archive_failed','ready',
                                   'restore_queued','restoring','restore_failed',
                                   'delete_queued','deleting','delete_failed'
                               )),
    phase                      TEXT NOT NULL DEFAULT 'queued',
    progress                   INTEGER NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    error                      TEXT NOT NULL DEFAULT '',
    warnings                   JSONB NOT NULL DEFAULT '[]',
    format_version             INTEGER NOT NULL DEFAULT 2,
    archive_path               TEXT NOT NULL DEFAULT '',
    sha256                     TEXT NOT NULL DEFAULT '',
    original_size              BIGINT NOT NULL DEFAULT 0,
    compressed_size            BIGINT NOT NULL DEFAULT 0,
    task_name                  TEXT NOT NULL DEFAULT '',
    task_description           TEXT NOT NULL DEFAULT '',
    task_goal                  TEXT NOT NULL DEFAULT '',
    original_status            TEXT NOT NULL DEFAULT '',
    category_id_snapshot       BIGINT,
    category_name_snapshot     TEXT NOT NULL DEFAULT '',
    source_task_ids            BIGINT[] NOT NULL DEFAULT '{}',
    remaining_timeout_seconds  BIGINT NOT NULL DEFAULT 0,
    data_counts                JSONB NOT NULL DEFAULT '{}',
    aggregate_stats            JSONB NOT NULL DEFAULT '{}',
    archived_at                TIMESTAMPTZ,
    requested_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                 TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE task_archives ALTER COLUMN format_version SET DEFAULT 2;
CREATE INDEX IF NOT EXISTS idx_task_archives_state ON task_archives(state, requested_at, id);
CREATE INDEX IF NOT EXISTS idx_task_archives_archived ON task_archives(archived_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_task_archives_sources ON task_archives USING GIN(source_task_ids);
DROP TRIGGER IF EXISTS trg_task_archives_upd ON task_archives;
CREATE TRIGGER trg_task_archives_upd BEFORE UPDATE ON task_archives
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Reusable task description/goal presets. nkey is the normalized, case-insensitive
-- identity used to reject visually equivalent duplicate names.
CREATE TABLE IF NOT EXISTS task_templates (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL,
    nkey        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL,
    goal        TEXT NOT NULL,
    -- 预设的任务分类；分类删除时置空（与 tasks.category_id 一致，不阻断）。
    category_id     BIGINT REFERENCES task_categories(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 补旧库(已发版,加列带 IF NOT EXISTS)。
ALTER TABLE task_templates ADD COLUMN IF NOT EXISTS category_id BIGINT REFERENCES task_categories(id) ON DELETE SET NULL;
-- 任务级资产拦截规则已随退场计划删除：旧库的预设规则快照列一并清除。
ALTER TABLE task_templates DROP COLUMN IF EXISTS intercept_rules;
CREATE INDEX IF NOT EXISTS idx_task_templates_updated ON task_templates(updated_at DESC, id DESC);
DROP TRIGGER IF EXISTS trg_task_templates_upd ON task_templates;
CREATE TRIGGER trg_task_templates_upd BEFORE UPDATE ON task_templates
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Direct, read-only task context inheritance. Relations are intentionally not
-- recursive: a task sees only the source tasks explicitly chosen at creation.
CREATE TABLE IF NOT EXISTS task_relations (
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    source_task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, source_task_id),
    CONSTRAINT ck_task_relation_not_self CHECK (task_id <> source_task_id)
);
CREATE INDEX IF NOT EXISTS idx_task_relations_source ON task_relations(source_task_id);

-- Task/asset provenance supplements the legacy assets.task_ids association. The
-- array remains the compatibility source for existing query and cleanup paths;
-- this relation records how each association was obtained for operator review.
CREATE TABLE IF NOT EXISTS task_asset_links (
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    asset_id       BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    source         TEXT NOT NULL DEFAULT 'system',
    source_summary TEXT NOT NULL DEFAULT '',
    source_node_id BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_task_asset_links_asset ON task_asset_links(asset_id, task_id);
CREATE INDEX IF NOT EXISTS idx_task_asset_links_node ON task_asset_links(source_node_id)
    WHERE source_node_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_task_asset_links_upd ON task_asset_links;
CREATE TRIGGER trg_task_asset_links_upd BEFORE UPDATE ON task_asset_links
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Keep provenance rows synchronized when existing asset upsert paths append or
-- remove task ids. Detailed callers overwrite the generic source after upsert.
CREATE OR REPLACE FUNCTION sync_task_asset_links() RETURNS trigger AS $$
BEGIN
    INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
    SELECT task.id, NEW.id, 'system', '任务执行期间自动关联'
    FROM unnest(NEW.task_ids) AS requested(task_id)
    JOIN tasks task ON task.id=requested.task_id AND task.deleted_at IS NULL
    ON CONFLICT (task_id, asset_id) DO NOTHING;

    DELETE FROM task_asset_links link
    WHERE link.asset_id=NEW.id
      AND NOT (link.task_id=ANY(NEW.task_ids));
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_assets_task_links ON assets;
CREATE TRIGGER trg_assets_task_links AFTER INSERT OR UPDATE OF task_ids ON assets
    FOR EACH ROW EXECUTE FUNCTION sync_task_asset_links();

-- Existing installations receive an auditable legacy source without rewriting
-- task_ids. Ignore stale array ids that no longer resolve to a live task.
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
SELECT task.id, asset.id, 'legacy', '由历史任务资产关联迁移'
FROM assets asset
CROSS JOIN LATERAL unnest(asset.task_ids) AS requested(task_id)
JOIN tasks task ON task.id=requested.task_id AND task.deleted_at IS NULL
ON CONFLICT (task_id, asset_id) DO NOTHING;

-- Ordered task-level LLM failover chain. A quota-exhausted entry is skipped
-- until the user saves/resets the chain, which clears all failure state.
CREATE TABLE IF NOT EXISTS task_llm_profiles (
    task_id          BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    profile_id       BIGINT NOT NULL REFERENCES llm_profiles(id) ON DELETE CASCADE,
    position         INTEGER NOT NULL CHECK (position >= 0),
    status           TEXT NOT NULL DEFAULT 'ready'
                       CHECK (status IN ('ready','quota_exhausted')),
    last_error       TEXT,
    exhausted_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, profile_id),
    UNIQUE (task_id, position)
);
CREATE INDEX IF NOT EXISTS idx_task_llm_profiles_order ON task_llm_profiles(task_id, position);
CREATE INDEX IF NOT EXISTS idx_task_llm_profiles_profile ON task_llm_profiles(profile_id, task_id);
CREATE INDEX IF NOT EXISTS idx_tasks_llm_profile ON tasks(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_active_llm_profile ON tasks(active_llm_profile_id) WHERE active_llm_profile_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_task_llm_profiles_upd ON task_llm_profiles;
CREATE TRIGGER trg_task_llm_profiles_upd BEFORE UPDATE ON task_llm_profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One-time-compatible backfill: old pinned tasks become one-entry chains. A user
-- can still clear the chain later because the update path also clears the legacy
-- llm_profile_id column, preventing this block from re-adding it on restart.
INSERT INTO task_llm_profiles(task_id, profile_id, position)
SELECT t.id, t.llm_profile_id, 0
FROM tasks t
WHERE t.llm_profile_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM task_llm_profiles x WHERE x.task_id=t.id)
ON CONFLICT DO NOTHING;
UPDATE tasks t
SET active_llm_profile_id = t.llm_profile_id
WHERE t.active_llm_profile_id IS NULL
  AND t.llm_profile_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM task_llm_profiles x WHERE x.task_id=t.id AND x.profile_id=t.llm_profile_id);

-- 任务测试范围（资产覆盖度的分母 + 授权边界）。
--   自动填(source='auto')：insertAssets 顶层按 worker 显式插入的资产类型加保守范围
--     （root_domain→root_domain，subdomain/service/endpoint→subdomain(host)，ip→ip）；
--     side-effect 派生的资产不入范围（钩子在 handler 顶层，派生在 db 层内部）。
--   agent 填(source='agent')：add_task_scope 加 root_domain/subdomain/ip/cidr。
-- 覆盖度 = 匹配 active 行的 assets（分母）中，被 fact 节点锚定过的占比（分子）。
CREATE TABLE IF NOT EXISTS task_scope (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('root_domain','subdomain','ip','cidr')),
    domain      TEXT,          -- root_domain / subdomain
    net         CIDR,          -- ip / cidr
    source      TEXT NOT NULL DEFAULT 'auto' CHECK (source IN ('auto','agent','manual')),
    reason      TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 旧库升级：企业范围退役，删除 ICP/关键词授权并收紧类型约束。
DELETE FROM task_scope WHERE kind IN ('company','icp','keyword');
DROP INDEX IF EXISTS idx_ts_company;
DROP INDEX IF EXISTS uq_task_scope_v2;
ALTER TABLE task_scope DROP COLUMN IF EXISTS company_id;
ALTER TABLE task_scope DROP COLUMN IF EXISTS value;
ALTER TABLE task_scope DROP CONSTRAINT IF EXISTS task_scope_kind_check;
ALTER TABLE task_scope ADD CONSTRAINT task_scope_kind_check
    CHECK (kind IN ('root_domain','subdomain','ip','cidr'));
-- 去重：同一 task 的同一条范围只存一次（自动填批量插入靠它幂等）。
DELETE FROM task_scope dup USING task_scope keep
WHERE dup.id > keep.id
  AND dup.task_id = keep.task_id AND dup.kind = keep.kind
  AND dup.domain IS NOT DISTINCT FROM keep.domain
  AND dup.net IS NOT DISTINCT FROM keep.net;
DROP INDEX IF EXISTS uq_task_scope;
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_scope_v2 ON task_scope(
    task_id, kind, COALESCE(domain,''), COALESCE(net::text,''));
CREATE INDEX IF NOT EXISTS idx_ts_domain  ON task_scope(domain) WHERE kind IN ('root_domain','subdomain');
CREATE INDEX IF NOT EXISTS idx_ts_net     ON task_scope USING GIST(net inet_ops) WHERE kind IN ('ip','cidr');

-- 企业归属退役的收尾：依赖列已全部移除后再删表。不用 CASCADE——若仍有遗漏
-- 依赖，让升级显式失败，而不是静默连带删除其它对象。
DROP TABLE IF EXISTS company_scope;
DROP TABLE IF EXISTS companies;

-- =====================================================================
-- E. Agents / 提示词模板 / 变量目录
-- =====================================================================
CREATE TABLE IF NOT EXISTS agents (
    id                BIGSERIAL PRIMARY KEY,
    key               TEXT NOT NULL UNIQUE CHECK (key ~ '^[a-z][a-z0-9_]*$'),
    name              TEXT NOT NULL,
    description       TEXT,
    role              TEXT NOT NULL,
    builtin           BOOLEAN NOT NULL DEFAULT true,
    enabled           BOOLEAN NOT NULL DEFAULT true,
    llm_profile_id    BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    current_prompt_id BIGINT,
    max_turns         INTEGER NOT NULL DEFAULT 0,
    run_seconds       INTEGER NOT NULL DEFAULT 1200,
    web_search        BOOLEAN NOT NULL DEFAULT false,
    interactive_shell BOOLEAN NOT NULL DEFAULT false,
    wrapup_prompt     TEXT NOT NULL DEFAULT '',
    wrapup_max_turns  INTEGER NOT NULL DEFAULT 0,
    task_timeout_wrapup_prompt    TEXT NOT NULL DEFAULT '',
    task_timeout_wrapup_max_turns INTEGER NOT NULL DEFAULT 0,
    trigger_run_mode     TEXT    NOT NULL DEFAULT 'serial'  CHECK (trigger_run_mode IN ('serial','parallel')),
    trigger_merge_mode   TEXT    NOT NULL DEFAULT 'all' CHECK (trigger_merge_mode IN ('by_task','all','none')),
    trigger_max_parallel INTEGER NOT NULL DEFAULT 5,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT agents_role_ck CHECK (role IN ('goals','main','planner','worker','assistant'))
);
-- 加列迁移(已发版,旧库升级补列;新库 CREATE 已含。迁移不带 CHECK:旧库存量安全 + 后端写入白名单兜底)。
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_run_mode     TEXT    NOT NULL DEFAULT 'serial';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_merge_mode   TEXT    NOT NULL DEFAULT 'all';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_max_parallel INTEGER NOT NULL DEFAULT 5;
-- per-agent LLM 绑定(agent 级默认模型):列自初版即在上方 CREATE 中,此 ALTER 仅为极旧库兜底(幂等)。
ALTER TABLE agents ADD COLUMN IF NOT EXISTS llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL;
-- run_seconds 单次 run 墙钟默认 600→1200:只改列默认(影响将来新插入的行),不动旧库存量行。
ALTER TABLE agents ALTER COLUMN run_seconds SET DEFAULT 1200;
CREATE INDEX IF NOT EXISTS idx_agents_llm_profile ON agents(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_agents_upd ON agents;
CREATE TRIGGER trg_agents_upd BEFORE UPDATE ON agents
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS agent_prompts (
    id            BIGSERIAL PRIMARY KEY,
    agent_id      BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    version       INT NOT NULL,
    template_text TEXT NOT NULL,
    note          TEXT,
    updated_by    TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (agent_id, version)
);
-- 循环外键：agents.current_prompt_id → agent_prompts.id（需在两表创建后加）
DO $$ BEGIN
    ALTER TABLE agents ADD CONSTRAINT fk_agents_curprompt
        FOREIGN KEY (current_prompt_id) REFERENCES agent_prompts(id) ON DELETE SET NULL;
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

CREATE TABLE IF NOT EXISTS agent_prompt_vars (
    id          BIGSERIAL PRIMARY KEY,
    agent_id    BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    var_name    TEXT NOT NULL,
    description TEXT,
    example     TEXT,
    source      TEXT NOT NULL CHECK (source IN ('exploration','runtime','distilled')),
    UNIQUE (agent_id, var_name)
);

-- =====================================================================
-- F. MCP 服务
-- =====================================================================
CREATE TABLE IF NOT EXISTS mcp_servers (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    transport   TEXT NOT NULL CHECK (transport IN ('stdio','http','sse')),
    command     TEXT,
    args        JSONB NOT NULL DEFAULT '[]',
    env         JSONB NOT NULL DEFAULT '{}',
    url         TEXT,
    enabled     BOOLEAN NOT NULL DEFAULT true,
    insecure    BOOLEAN NOT NULL DEFAULT false,  -- http: 跳过 TLS 证书校验(自签证书场景, issue #108)
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Allow legacy MCP SSE servers on databases created before SSE support.
ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS mcp_servers_transport_check;
ALTER TABLE mcp_servers ADD CONSTRAINT mcp_servers_transport_check
    CHECK (transport IN ('stdio','http','sse'));
-- 旧库补列(schema.sql 每次启动都会 Exec)。
ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS insecure BOOLEAN NOT NULL DEFAULT false;
DROP TRIGGER IF EXISTS trg_mcp_upd ON mcp_servers;
CREATE TRIGGER trg_mcp_upd BEFORE UPDATE ON mcp_servers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS mcp_tools_cache (
    id            BIGSERIAL PRIMARY KEY,
    server_id     BIGINT NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    tool_name     TEXT NOT NULL,
    description   TEXT,
    schema        JSONB,
    discovered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (server_id, tool_name)
);

-- =====================================================================
-- G. 可见性：agent × mcp / skill
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_visibility (
    agent_id      BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    resource_kind TEXT   NOT NULL CHECK (resource_kind IN ('mcp')),
    resource_id   BIGINT NOT NULL,
    mcp_tool_name TEXT   NOT NULL DEFAULT '',
    enabled       BOOLEAN NOT NULL DEFAULT true,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, resource_kind, resource_id, mcp_tool_name)
);
CREATE INDEX IF NOT EXISTS idx_vis_resource ON agent_visibility(resource_kind, resource_id);

CREATE TABLE IF NOT EXISTS agent_skill_visibility (
    agent_id   BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    skill_name TEXT   NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, skill_name)
);
CREATE INDEX IF NOT EXISTS idx_askv_skill ON agent_skill_visibility(skill_name);

-- Skill 调用账本（见 db/skill_usage.go）。一次 Skill() 调用一行，只记维度不记正文。
-- 刻意不设外键：任务/会话删除后统计仍要保留（与 llm_usage 同理），skill 本身也只是
-- 文件系统上的目录名，没有对应的表。
CREATE TABLE IF NOT EXISTS skill_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    skill          TEXT NOT NULL,
    agent_key      TEXT,
    task_id        BIGINT,
    exploration_id BIGINT,
    intent_id      BIGINT,
    session_id     TEXT,
    args_len       INTEGER NOT NULL DEFAULT 0,
    -- false = 模型点名了一个不存在的 skill(未命中)。这类行同样保留：它反映"想用但没有"
    -- 的缺口，是补 skill 的依据。
    found          BOOLEAN NOT NULL DEFAULT true,
    source         TEXT NOT NULL DEFAULT 'invoke'
);
ALTER TABLE skill_usage ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'invoke';
CREATE INDEX IF NOT EXISTS idx_skill_usage_skill ON skill_usage(skill, ts DESC);
CREATE INDEX IF NOT EXISTS idx_skill_usage_task  ON skill_usage(task_id);

-- 任务内知识点命中账本：只记 search_local_kb 命中 kb_nodes 的节点，
-- 供任务「会话」tab 展示当前任务命中的知识节点。task_id 维度聚合；
-- 无外键，任务或节点删除后统计保留。
CREATE TABLE IF NOT EXISTS task_kb_node_hits (
    id        BIGSERIAL PRIMARY KEY,
    ts        TIMESTAMPTZ NOT NULL DEFAULT now(),
    task_id   BIGINT NOT NULL,
    node_id   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_kb_node_hits_task ON task_kb_node_hits(task_id, node_id);

-- 题目级活态战果账本（Hard / 多 Flag / 多阶段渗透专项）：按 (task_id, challenge_key)
-- 记录当前阶段（recon_entry / intranet_lateral / completed）、Flag 进度、热容器状态、
-- 已控 Foothold/凭据/活跃隧道/内网主机、一键复现脚本路径与多阶段效能审计指标。
CREATE TABLE IF NOT EXISTS task_challenge_state (
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    challenge_key  TEXT NOT NULL,
    phase          TEXT NOT NULL DEFAULT 'recon_entry',
    flags_solved   INTEGER NOT NULL DEFAULT 0,
    flags_total    INTEGER NOT NULL DEFAULT 0,
    hot_container  BOOLEAN NOT NULL DEFAULT false,
    repro_script   TEXT NOT NULL DEFAULT '',
    footholds      JSONB NOT NULL DEFAULT '[]'::jsonb,
    creds          JSONB NOT NULL DEFAULT '[]'::jsonb,
    tunnels        JSONB NOT NULL DEFAULT '[]'::jsonb,
    hosts          JSONB NOT NULL DEFAULT '[]'::jsonb,
    metrics        JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, challenge_key)
);
CREATE INDEX IF NOT EXISTS idx_task_challenge_state_task ON task_challenge_state(task_id, updated_at DESC);
ALTER TABLE task_challenge_state ADD COLUMN IF NOT EXISTS active_profiles TEXT[] NOT NULL DEFAULT '{}';

-- 工具调用账本（见 db/tool_usage.go）。一次实际 CoreTool.Call 一行，只记归属维度，
-- 不保存工具参数或返回内容。刻意不设外键，任务、会话或自定义工具删除后仍保留统计。
CREATE TABLE IF NOT EXISTS tool_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    tool_key       TEXT NOT NULL,
    agent_key      TEXT,
    task_id        BIGINT,
    exploration_id BIGINT,
    intent_id      BIGINT,
    session_id     TEXT
);
CREATE INDEX IF NOT EXISTS idx_tool_usage_tool ON tool_usage(tool_key, ts DESC);
CREATE INDEX IF NOT EXISTS idx_tool_usage_task ON tool_usage(task_id);

-- =====================================================================
-- H. 内置工具目录
-- =====================================================================
CREATE TABLE IF NOT EXISTS tools (
    key         TEXT PRIMARY KEY,
    system      BOOLEAN NOT NULL DEFAULT true,
    description TEXT    NOT NULL DEFAULT '',
    schema      JSONB   NOT NULL DEFAULT '{}',
    agents      JSONB   NOT NULL DEFAULT '[]',
    enabled     BOOLEAN NOT NULL DEFAULT true,
    kind        TEXT    NOT NULL DEFAULT 'builtin',
    exec        JSONB   NOT NULL DEFAULT '{}',
    deferred    BOOLEAN NOT NULL DEFAULT false,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_tools_upd ON tools;
CREATE TRIGGER trg_tools_upd BEFORE UPDATE ON tools
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- I. 会话（对话页）
-- =====================================================================
CREATE TABLE IF NOT EXISTS conversations (
    id             BIGSERIAL PRIMARY KEY,
    agent_key      TEXT NOT NULL,
    title          TEXT NOT NULL DEFAULT '',
    llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    pinned_at      TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE conversations ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_conversations_llm_profile ON conversations(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_conversations_pinned ON conversations(pinned_at DESC) WHERE pinned_at IS NOT NULL;
DROP TRIGGER IF EXISTS trg_conversations_upd ON conversations;
CREATE TRIGGER trg_conversations_upd BEFORE UPDATE ON conversations
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS conversation_activities (
    id                 BIGSERIAL PRIMARY KEY,
    conversation_id    BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    worker             TEXT,
    kind               TEXT,
    tool               TEXT,
    tool_use_id        TEXT,
    is_error           BOOLEAN NOT NULL DEFAULT false,
    summary            TEXT,
    detail             TEXT,
    input_tokens       INTEGER,
    output_tokens      INTEGER,
    cache_read_tokens  INTEGER,
    cache_write_tokens INTEGER,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_conv_act ON conversation_activities(conversation_id, id);
CREATE INDEX IF NOT EXISTS idx_conv_act_tool_call ON conversation_activities(conversation_id, tool_use_id, id)
  WHERE kind IN ('tool_use', 'tool_result');

-- =====================================================================
-- J. Agent 触发器
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_triggers (
    id                          BIGSERIAL PRIMARY KEY,
    agent_key                   TEXT NOT NULL,
    enabled                     BOOLEAN NOT NULL DEFAULT true,
    interval_sec                INTEGER NOT NULL DEFAULT 0,
    on_finding                  BOOLEAN NOT NULL DEFAULT false,
    on_goal_met                 BOOLEAN NOT NULL DEFAULT false,
    on_task_timeout             BOOLEAN NOT NULL DEFAULT false,
    on_tool_call                BOOLEAN NOT NULL DEFAULT false,
    on_task_create              BOOLEAN NOT NULL DEFAULT false,
    interval_message            TEXT NOT NULL DEFAULT '',
    finding_message             TEXT NOT NULL DEFAULT '',
    goal_message                TEXT NOT NULL DEFAULT '',
    task_timeout_message        TEXT NOT NULL DEFAULT '',
    tool_call_message           TEXT NOT NULL DEFAULT '',
    task_create_message         TEXT NOT NULL DEFAULT '',
    tool_names                  TEXT NOT NULL DEFAULT '',
    last_fire                   TIMESTAMPTZ,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_triggers_agent ON agent_triggers(agent_key);
-- 加列迁移(已发版,旧库升级补列;新库 CREATE 已含这些列,ALTER 为 no-op)。幂等,每次启动可重复执行。
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS on_tool_call        BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS tool_call_message   TEXT    NOT NULL DEFAULT '';
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS tool_names          TEXT    NOT NULL DEFAULT '';
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS on_task_create      BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS task_create_message TEXT    NOT NULL DEFAULT '';
DROP TRIGGER IF EXISTS trg_agent_triggers_upd ON agent_triggers;
CREATE TRIGGER trg_agent_triggers_upd BEFORE UPDATE ON agent_triggers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS scheduler_state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

DELETE FROM agent_triggers t
USING agents a
WHERE t.agent_key = a.key AND a.key = 'pentest' AND a.builtin;
UPDATE tools
SET agents = agents - 'pentest'
WHERE jsonb_typeof(agents) = 'array' AND agents ? 'pentest'
  AND EXISTS (SELECT 1 FROM agents WHERE key = 'pentest' AND builtin);
DELETE FROM agents WHERE key = 'pentest' AND builtin;

WITH retired_reporter AS (
    DELETE FROM agents
    WHERE key = 'reporter' AND NOT builtin AND name = '报告撰写'
      AND description = '漏洞详细报告撰写：发现漏洞时自动触发，查取证据与执行过程后写 Markdown 报告并回写。'
      AND EXISTS (
          SELECT 1 FROM agent_triggers
          WHERE agent_key = 'reporter' AND on_tool_call AND tool_names = '["report_finding"]'
      )
    RETURNING key
), removed_triggers AS (
    DELETE FROM agent_triggers WHERE agent_key IN (SELECT key FROM retired_reporter)
)
UPDATE tools
SET agents = agents - 'reporter'
WHERE jsonb_typeof(agents) = 'array' AND agents ? 'reporter'
  AND EXISTS (SELECT 1 FROM retired_reporter);

DELETE FROM tools WHERE system AND key IN (
    'traffic_search', 'traffic_get', 'traffic_blob',
    'get_finding_traffic', 'bind_finding_traffic', 'update_finding_report',
    'get_finding_retest_context', 'record_finding_retest_result',
    'add_company_scope', 'list_companies'
);

-- =====================================================================
-- K. 拦截规则
-- =====================================================================
CREATE TABLE IF NOT EXISTS intercept_rules (
    id              BIGSERIAL PRIMARY KEY,
    name            TEXT NOT NULL,
    enabled         BOOLEAN NOT NULL DEFAULT true,
    priority        INTEGER NOT NULL DEFAULT 0,
    match_target    TEXT NOT NULL CHECK (match_target IN ('tool_name', 'tool_input')),
    match_type      TEXT NOT NULL CHECK (match_type IN ('string', 'regex')),
    pattern         TEXT NOT NULL,
    action          TEXT NOT NULL CHECK (action IN ('allow', 'deny', 'ask')),
    message         TEXT NOT NULL DEFAULT '',
    timeout_enabled BOOLEAN NOT NULL DEFAULT true,
    timeout_seconds INTEGER NOT NULL DEFAULT 60,
    timeout_action  TEXT    NOT NULL DEFAULT 'deny',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
DROP TRIGGER IF EXISTS trg_intercept_rules_upd ON intercept_rules;
CREATE TRIGGER trg_intercept_rules_upd BEFORE UPDATE ON intercept_rules
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS intercept_pending (
    id              BIGSERIAL PRIMARY KEY,
    rule_id         BIGINT REFERENCES intercept_rules(id) ON DELETE SET NULL,
    conversation_id BIGINT REFERENCES conversations(id) ON DELETE CASCADE,
    task_id         TEXT,
    agent_name      TEXT NOT NULL DEFAULT '',
    tool_name       TEXT NOT NULL,
    tool_input      JSONB NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending', 'allowed', 'denied', 'timeout')),
    -- 判定理由:规则命中时为规则 message;LLM 兜底判定时为模型给的简短理由(前缀 [模型])。
    reason          TEXT NOT NULL DEFAULT '',
    decided_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_intercept_pending_status ON intercept_pending(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_intercept_pending_task   ON intercept_pending(task_id, created_at DESC);
-- 补旧库:reason 列(已发版,加列要带 IF NOT EXISTS)。
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT '';
-- Detail payloads are lazy-loaded; NULL preserves the meaning of legacy history.
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS audit JSONB;
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS decision_source TEXT NOT NULL DEFAULT '';
UPDATE intercept_pending SET decision_source=CASE WHEN rule_id IS NOT NULL THEN 'rule'
 WHEN reason LIKE '[模型]%' THEN 'model' ELSE 'unknown' END WHERE decision_source='';

-- =====================================================================
-- L. 漏洞发现持久化
-- =====================================================================
CREATE TABLE IF NOT EXISTS findings (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    node_id     BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    vulnclass   TEXT NOT NULL DEFAULT '',
    -- 漏洞名称(可读标题)；为空时前端回退展示 vulnclass。severity 取值：
    -- critical 严重 / high 高 / medium 中 / low 低（不加 CHECK，与 status 一致由 server 白名单校验）。
    name        TEXT NOT NULL DEFAULT '',
    severity    TEXT NOT NULL DEFAULT '',
    summary     TEXT NOT NULL DEFAULT '',
    evidence    TEXT NOT NULL DEFAULT '',
    worker      TEXT NOT NULL DEFAULT '',
    asset_ids   JSONB NOT NULL DEFAULT '[]',
    -- 处置状态：pending 待处理 / in_progress 处理中 / confirmed 已确认 / resolved 已处理 / fixed 已修复 /
    -- false_positive 误报 / ignored 忽略 / duplicate 重复 / risk_accepted 风险接受。
    -- 取值不加 CHECK：旧库靠下面的 ALTER 补列,CHECK 无法回填,统一由 server 侧白名单校验。
    status      TEXT NOT NULL DEFAULT 'pending',
    -- 漏洞详细报告(Markdown)；默认空,仅详情页读取/展示,不进列表接口以免 payload 膨胀。
    report      TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE findings ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS name   TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_findings_task ON findings(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_findings_time ON findings(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_findings_status ON findings(status, created_at DESC);
-- 「按资产」视图靠 asset_ids @> '[<id>]' 反查发现,没有这个 GIN 索引就是全表扫。
CREATE INDEX IF NOT EXISTS idx_findings_asset_ids ON findings USING GIN(asset_ids jsonb_path_ops);

-- 旧漏洞复测后端已拆除：先解绑会话删除触发器，再清理函数与表（不用 CASCADE）。
DROP TRIGGER IF EXISTS trg_conversation_retest_delete ON conversations;
DROP FUNCTION IF EXISTS stop_deleted_conversation_retest();
DROP TABLE IF EXISTS finding_retests;

ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report_evidence_version BIGINT NOT NULL DEFAULT 0;

-- 旧抓包证据后端已拆除：先删绑定表，再删快照表（不用 CASCADE，遗漏依赖应显式失败）。
DROP TABLE IF EXISTS finding_traffic_bindings;
DROP TABLE IF EXISTS traffic_evidence_snapshots;

-- =====================================================================
-- M. 后端日志持久化
-- =====================================================================
CREATE TABLE IF NOT EXISTS server_logs (
    id         BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    level      TEXT NOT NULL DEFAULT 'info',
    tag        TEXT NOT NULL DEFAULT '',
    text       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_server_logs_id ON server_logs(id DESC);

-- Independent /btw history and the latest provider-ready main checkpoint.
CREATE TABLE IF NOT EXISTS side_question_sessions (
    session_key TEXT PRIMARY KEY,
    conversation_id BIGINT REFERENCES conversations(id) ON DELETE CASCADE,
    task_id BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    exploration_id BIGINT REFERENCES explorations(id) ON DELETE CASCADE,
    intent_id BIGINT REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    run_id BIGINT NOT NULL,
    version BIGINT NOT NULL,
    snapshot JSONB NOT NULL,
    generation BIGINT NOT NULL DEFAULT 0,
    CHECK ((conversation_id IS NOT NULL AND task_id IS NULL AND exploration_id IS NULL AND intent_id IS NULL)
        OR (conversation_id IS NULL AND task_id IS NOT NULL AND exploration_id IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_side_sessions_conv ON side_question_sessions(conversation_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_task ON side_question_sessions(task_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_exp ON side_question_sessions(exploration_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_intent ON side_question_sessions(intent_id);

CREATE TABLE IF NOT EXISTS side_question_requests (
    id TEXT PRIMARY KEY,
    ordinal BIGSERIAL UNIQUE,
    session_key TEXT NOT NULL REFERENCES side_question_sessions(session_key) ON DELETE CASCADE,
    generation BIGINT NOT NULL,
    client_id TEXT NOT NULL,
    question TEXT NOT NULL,
    answer TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('running','completed','failed','cancelled','interrupted')),
    error TEXT NOT NULL DEFAULT '',
    model JSONB NOT NULL,
    snapshot_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    sequence BIGINT NOT NULL DEFAULT 0,
    usage JSONB NOT NULL DEFAULT '{}',
    UNIQUE(session_key,generation,client_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_side_request_running ON side_question_requests(session_key) WHERE status='running';
CREATE INDEX IF NOT EXISTS idx_side_requests_history ON side_question_requests(session_key,ordinal DESC);

-- Additive v3 archive fields; old archives restore these as empty objects.
ALTER TABLE side_question_sessions ADD COLUMN IF NOT EXISTS memory JSONB NOT NULL DEFAULT '{}';
ALTER TABLE side_question_requests ADD COLUMN IF NOT EXISTS context_info JSONB NOT NULL DEFAULT '{}';

-- =====================================================================
-- 资产拦截规则已退役（退场计划：删除侦察语义的全局/任务级 ASSET 拦截）
-- 旧库可能仍留有这两张表：直接丢弃。命令拦截(intercept_rules)与审批
-- (intercept_pending)不受影响，仍由 §K 维护。
-- =====================================================================
DROP TABLE IF EXISTS asset_intercept_rules;
DROP TABLE IF EXISTS task_intercept_rules;

-- =====================================================================
-- M. 复习提醒渠道
--
-- 知识库到期提醒只复用通用 IM 渠道的**发送能力**，不消费任何漏洞事件或投递
-- 队列：提醒由 server 的定时器直接对启用渠道同步发送。本表取代旧
-- notification_channels；旧库升级时先把渠道配置迁入本表，再删除旧的三张表。
-- =====================================================================

CREATE TABLE IF NOT EXISTS review_notification_channels (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT NOT NULL,
    -- dingtalk 钉钉 / feishu 飞书 / wecom 企业微信 / webhook 通用 / telegram / email
    kind         TEXT NOT NULL,
    enabled      BOOLEAN NOT NULL DEFAULT true,
    -- 凭据(明文存储，UI 掩码回显；见 server 侧 notify.MaskConfig)。六种渠道字段差异极大，
    -- 统一 JSONB + Go 侧按 kind 严格校验，避免为每渠道加一堆 NULL 列：
    --   dingtalk {webhook,secret}
    --   feishu   {webhook,secret}
    --   wecom    {webhook}
    --   webhook  {url,method,content_type,headers{},body_template}
    --   telegram {bot_token,chat_id,base_url}
    --   email    {host,port,username,password,from,to[],tls}
    config       JSONB NOT NULL DEFAULT '{}',
    -- 以下三列仅为兼容旧渠道配置保留：复习提醒按启用渠道即时发送，
    -- 不使用推送模式、过滤条件或限流。
    mode         TEXT NOT NULL DEFAULT 'realtime',
    filter       JSONB NOT NULL DEFAULT '{}',
    rate_per_min INTEGER NOT NULL DEFAULT 20,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_review_notification_channels_upd ON review_notification_channels;
CREATE TRIGGER trg_review_notification_channels_upd BEFORE UPDATE ON review_notification_channels
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 旧库升级：仅在旧渠道表仍存在时迁移。保留 id 与全部配置；不打印任何行数据。
DO $$
BEGIN
    IF to_regclass(format('%I.notification_channels', current_schema())) IS NOT NULL THEN
        INSERT INTO review_notification_channels
            (id, name, kind, enabled, config, mode, filter, rate_per_min, created_at, updated_at)
        SELECT id, name, kind, enabled, config, mode, filter, rate_per_min, created_at, updated_at
        FROM notification_channels
        ON CONFLICT (id) DO NOTHING;
        -- 显式带 id 插入不会推进序列；对齐到 max(id)+1，避免后续插入撞主键。
        PERFORM setval(
            pg_get_serial_sequence('review_notification_channels', 'id'),
            COALESCE((SELECT max(id) FROM review_notification_channels), 0) + 1,
            false);
    END IF;
END $$;

-- 删除旧漏洞推送后端：先子表(投递)，再事件与渠道。不用 CASCADE——
-- 若有遗漏依赖，让升级显式失败而不是静默连带删除其它对象。
DROP TABLE IF EXISTS notification_deliveries;
DROP TABLE IF EXISTS notification_events;
DROP TABLE IF EXISTS notification_channels;

-- =====================================================================
-- J. CTF Tutor 扩展层（阶段 A–D）
--    幂等：全部 IF NOT EXISTS / 条件重建；顺序 users → tasks.owner_id →
--    challenge_files → probe_results → kb_*。不改动任何上游表结构语义。
-- =====================================================================

-- J1. 多用户与角色（计划书 §12.2）。owner=部署者自身，coach=同学互评，
--     trainee=学生主用户；owner 与 trainee 由 role/level 正交表达，不单独建表。
CREATE TABLE IF NOT EXISTS users (
    id             BIGSERIAL PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE,
    display_name   TEXT NOT NULL DEFAULT '',
    pass_hash      TEXT NOT NULL DEFAULT '',
    role           TEXT NOT NULL DEFAULT 'trainee'
                     CHECK (role IN ('owner','coach','trainee')),
    level          TEXT NOT NULL DEFAULT 'beginner'
                     CHECK (level IN ('beginner','intermediate','competitor')),
    preferred_mode TEXT NOT NULL DEFAULT 'teaching',
    hint_budget_pref INTEGER NOT NULL DEFAULT 5,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at  TIMESTAMPTZ,
    disabled       BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS idx_users_role ON users(role) WHERE disabled = false;

-- coach 可见性的唯一来源：只列在这里的学员数据 coach 才能看到。
CREATE TABLE IF NOT EXISTS coach_assignments (
    coach_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    trainee_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (coach_id, trainee_id),
    CONSTRAINT ck_coach_not_self CHECK (coach_id <> trainee_id)
);
CREATE INDEX IF NOT EXISTS idx_coach_assign_trainee ON coach_assignments(trainee_id);
CREATE INDEX IF NOT EXISTS idx_coach_assign_coach   ON coach_assignments(coach_id);

-- J2. 题目资产枚举扩展：附件类资产（计划书 §4.1 / §5.1）。
--     照抄 ck_node_kind 的 DO $$ 条件重建模式，避免裸 ALTER。
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='assets'::regclass
          AND conname='assets_type_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%attachment%'
    ) THEN
        ALTER TABLE assets DROP CONSTRAINT assets_type_check;
        ALTER TABLE assets ADD CONSTRAINT assets_type_check CHECK (type IN (
            'root_domain','ip','subdomain','app','service','endpoint',
            'attachment','binary','source_pkg','pcap','disk_image'
        ));
    END IF;
END $$;
-- assets.role：attack_surface 计入覆盖度，material（题目附件）不计入。
ALTER TABLE assets ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'attack_surface';
ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_role_check;
ALTER TABLE assets ADD CONSTRAINT assets_role_check
    CHECK (role IN ('attack_surface','material'));

-- J3. 一次解题会话的 CTF 元数据（计划书 §7.1）。
--     mode 仅剩 solve/coach，默认 solve；渗透模式已退役（瘦身计划）。
--     存量 pentest 行一次性迁移为 solve 并强制 paused=true / 退出队列；
--     非终态行落为终态 failed（镜像 SetStatus 的 completed_at 盖章），
--     使启动自恢复（server shouldRestoreRuntime 只跳过终态/排队行）无资格拉起；
--     统一任务准入也会拒绝 execution_retired_at 非空的历史任务，不能手动重跑。
--     只保留为历史记录；solve/coach 行与其原有终态不动。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS challenge_card JSONB NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS execution_retired_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'solve';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS owner_id BIGINT REFERENCES users(id) ON DELETE SET NULL;
-- 转换前先移除旧模式行的 task_scope 授权记录：全局代理 allow 聚合会读取所有
-- solve/coach 任务（含终态），转换会让这些未参与授权的范围提升成允许名单。
-- 只删授权行，任务/资产/附件不动。
DELETE FROM task_scope
WHERE task_id IN (SELECT id FROM tasks WHERE mode='pentest');
UPDATE tasks
SET mode='solve', paused=true, queued=false, queued_at=NULL, queue_mode='',
    execution_retired_at=COALESCE(execution_retired_at, now()),
    status=CASE WHEN status IN ('done','failed','timeout') THEN status ELSE 'failed' END,
    completed_at=CASE WHEN status IN ('done','failed','timeout') THEN completed_at
                      ELSE COALESCE(completed_at, now()) END
WHERE mode='pentest';
ALTER TABLE tasks ALTER COLUMN mode SET DEFAULT 'solve';
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_mode_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_mode_check
    CHECK (mode IN ('solve','coach'));
CREATE INDEX IF NOT EXISTS idx_tasks_owner ON tasks(owner_id, created_at DESC)
    WHERE deleted_at IS NULL;

-- J4. 题目附件（计划书 §7.2）。实体存磁盘 ./data/files/<task_id>/，DB 只存元数据。
--     role='answer' 的文件永不进入 agent 上下文（工具层 visibility 拦截）。
CREATE TABLE IF NOT EXISTS challenge_files (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    filename    TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    size_bytes  BIGINT NOT NULL,
    mime        TEXT NOT NULL DEFAULT '',
    role        TEXT NOT NULL DEFAULT 'material'
                  CHECK (role IN ('material','answer','solve_script')),
    stored_path TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(task_id, sha256)
);
CREATE INDEX IF NOT EXISTS idx_challenge_files_task ON challenge_files(task_id, id);

-- J5. 探针全量历史（计划书 §7.3）。保留全部而非只存最新：CCI 的 E 项与
--     卡点分类都需要历史序列。
CREATE TABLE IF NOT EXISTS probe_results (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    probe_id    TEXT NOT NULL,
    pass        BOOLEAN NOT NULL,
    observed    TEXT NOT NULL DEFAULT '',
    elapsed_ms  INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    ran_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_probe_results_task
    ON probe_results(task_id, probe_id, ran_at DESC);

-- J6. checkpoint 定义（来源：challenge_card.checkpoints，落库供探针执行与闸门查询）。
CREATE TABLE IF NOT EXISTS task_checkpoints (
    task_id    BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    checkpoint_id TEXT NOT NULL,
    title      TEXT NOT NULL DEFAULT '',
    weight     REAL NOT NULL DEFAULT 1,
    concept    TEXT NOT NULL DEFAULT '',
    probe      JSONB NOT NULL DEFAULT '{}',
    ord        INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, checkpoint_id)
);

-- J7. 知识节点与复习调度（计划书 §7.6）。SM-2 简化版状态落在 kb_review_state。
CREATE TABLE IF NOT EXISTS kb_nodes (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    category   TEXT NOT NULL DEFAULT '',
    material   JSONB NOT NULL DEFAULT '[]',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS kb_prereq (
    node_id   TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    prereq_id TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    PRIMARY KEY (node_id, prereq_id),
    CONSTRAINT ck_kb_noself CHECK (node_id <> prereq_id)
);
CREATE TABLE IF NOT EXISTS kb_review_state (
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    node_id       TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    ef            REAL NOT NULL DEFAULT 2.5,
    interval_days INTEGER NOT NULL DEFAULT 1,
    due_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_result   TEXT NOT NULL DEFAULT '',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, node_id)
);
CREATE INDEX IF NOT EXISTS idx_kb_review_due ON kb_review_state(user_id, due_at);

-- J8. agents.role 追加 coach（计划书 §4.1 C1）。同样是条件重建。
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='agents'::regclass
          AND conname='agents_role_ck'
          AND pg_get_constraintdef(oid) NOT LIKE '%coach%'
    ) THEN
        ALTER TABLE agents DROP CONSTRAINT agents_role_ck;
        ALTER TABLE agents ADD CONSTRAINT agents_role_ck
            CHECK (role IN ('goals','main','planner','worker','assistant','coach'));
    END IF;
END $$;

-- J9. CTF 教学模式知识库（docs/plans/2026-11-12-ctf-teaching-mode.md §7）。
-- kb_nodes 只扩列，不改旧语义；kb_prereq / kb_review_state 保留做旧 API 兼容。
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'concept';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'published';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS aliases TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS teaching JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'seed';
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
-- K1-1：playbook 列承载可执行程序性实战卡（fingerprints / verify_cmd / exploit_steps /
-- expected_signal / pitfalls 等），heuristic 类节点保持空对象。
ALTER TABLE kb_nodes ADD COLUMN IF NOT EXISTS playbook JSONB NOT NULL DEFAULT '{}'::jsonb;
-- 条件重建 kind 约束：新增 playbook（可执行程序性实战卡）与 antipattern（高频死路避坑卡）。
-- 只在旧约束缺新类型时重建，避免每次启动都 DROP/ADD 同一约束。
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='kb_nodes'::regclass
          AND conname='kb_nodes_kind_check'
          AND pg_get_constraintdef(oid) LIKE '%playbook%'
          AND pg_get_constraintdef(oid) LIKE '%antipattern%'
    ) THEN
        ALTER TABLE kb_nodes DROP CONSTRAINT IF EXISTS kb_nodes_kind_check;
        ALTER TABLE kb_nodes ADD CONSTRAINT kb_nodes_kind_check
            CHECK (kind IN ('concept','technique','tool','heuristic','playbook','antipattern'));
    END IF;
END $$;
ALTER TABLE kb_nodes DROP CONSTRAINT IF EXISTS kb_nodes_status_check;
ALTER TABLE kb_nodes ADD  CONSTRAINT kb_nodes_status_check
    CHECK (status IN ('draft','review','published','archived'));
ALTER TABLE kb_nodes DROP CONSTRAINT IF EXISTS kb_nodes_source_check;
ALTER TABLE kb_nodes ADD  CONSTRAINT kb_nodes_source_check
    CHECK (source IN ('seed','agent','human'));
CREATE INDEX IF NOT EXISTS idx_kb_nodes_status ON kb_nodes(status, category);

-- K1-1 / K2：向量嵌入存储。复用 postgres:16-alpine 内置的 REAL[] 承载 L2 归一化向量，
-- 不引入 pgvector，避免替换 PG 镜像/迁移数据卷风险；检索在 Go 内存索引里做余弦点积。
-- content_hash 用于增量同步：仅在节点内容摘要变化时重算向量。
CREATE TABLE IF NOT EXISTS kb_node_embeddings (
    node_id      TEXT PRIMARY KEY REFERENCES kb_nodes(id) ON DELETE CASCADE,
    model        TEXT NOT NULL DEFAULT '',
    dims         INT NOT NULL DEFAULT 0,
    vec          REAL[] NOT NULL DEFAULT '{}',
    content_hash TEXT NOT NULL DEFAULT '',
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 容错启用 pg_trgm：混合检索第二路用 similarity() 做模糊词面召回。镜像通常已内置，
-- 但极小概率权限不足，失败静默降级为纯关键词加权（不影响启动）。
DO $$ BEGIN
    CREATE EXTENSION IF NOT EXISTS pg_trgm;
EXCEPTION WHEN OTHERS THEN NULL;
END $$;

-- 通用边。kb_prereq 继续存在，作为旧 API/旧数据的兼容视图来源。
CREATE TABLE IF NOT EXISTS kb_edges (
    id         BIGSERIAL PRIMARY KEY,
    src_id     TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    dst_id     TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('prereq','part_of','alternative','uses')),
    source     TEXT NOT NULL DEFAULT 'agent' CHECK (source IN ('seed','agent','human')),
    status     TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','review','published','archived')),
    evidence   JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT ck_kb_edges_noself CHECK (src_id <> dst_id),
    UNIQUE (src_id, dst_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_kb_edges_src ON kb_edges(src_id, kind);
CREATE INDEX IF NOT EXISTS idx_kb_edges_dst ON kb_edges(dst_id, kind);

-- 知识包：一道题一次提取，版本化。
CREATE TABLE IF NOT EXISTS kb_packs (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    exploration_id  BIGINT,
    version         INT NOT NULL DEFAULT 1,
    status          TEXT NOT NULL DEFAULT 'extracting'
                     CHECK (status IN ('extracting','review','published','failed','archived')),
    title           TEXT NOT NULL DEFAULT '',
    summary         TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    prompt_version  TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    review_notes    TEXT NOT NULL DEFAULT '',
    reviewed_by     BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at    TIMESTAMPTZ,
    UNIQUE (task_id, version)
);
ALTER TABLE kb_packs ADD COLUMN IF NOT EXISTS report JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_kb_packs_task ON kb_packs(task_id, status);

-- 题目子图成员：哪道题引入/使用了哪些节点。
CREATE TABLE IF NOT EXISTS kb_pack_nodes (
    pack_id   BIGINT NOT NULL REFERENCES kb_packs(id) ON DELETE CASCADE,
    node_id   TEXT NOT NULL REFERENCES kb_nodes(id) ON DELETE CASCADE,
    role      TEXT NOT NULL DEFAULT 'used' CHECK (role IN ('introduced','used')),
    step_nos  INT[] NOT NULL DEFAULT '{}',
    evidence  JSONB NOT NULL DEFAULT '{}'::jsonb,
    position  INT NOT NULL DEFAULT 0,
    PRIMARY KEY (pack_id, node_id)
);

-- 解题步骤：观察/假设/动作/结果 + 证据 + 预测。
CREATE TABLE IF NOT EXISTS kb_steps (
    id                 BIGSERIAL PRIMARY KEY,
    pack_id            BIGINT NOT NULL REFERENCES kb_packs(id) ON DELETE CASCADE,
    step_no            INT NOT NULL,
    title              TEXT NOT NULL DEFAULT '',
    observation        TEXT NOT NULL DEFAULT '',
    hypothesis         TEXT NOT NULL DEFAULT '',
    action             TEXT NOT NULL DEFAULT '',
    result             TEXT NOT NULL DEFAULT '',
    tool_node_id       TEXT REFERENCES kb_nodes(id) ON DELETE SET NULL,
    concept_ids        TEXT[] NOT NULL DEFAULT '{}',
    activity_ids       BIGINT[] NOT NULL DEFAULT '{}',
    is_key_step        BOOLEAN NOT NULL DEFAULT false,
    prediction_prompt  TEXT NOT NULL DEFAULT '',
    prediction_answer  TEXT NOT NULL DEFAULT '',
    folded             BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (pack_id, step_no)
);
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS goal TEXT NOT NULL DEFAULT '';
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS command TEXT NOT NULL DEFAULT '';
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS log_full TEXT NOT NULL DEFAULT '';
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS log_truncated BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS log_findings JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE kb_steps ADD COLUMN IF NOT EXISTS decision TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_kb_steps_pack ON kb_steps(pack_id, step_no);
-- =====================================================================
-- CTF2 平台接入（D2 spec §5，2026-11-14）
-- 7 张表：账号/账本/出站调用/提交/MCP grant/入站调用/审计。
-- =====================================================================
-- 平台适配器：一份 spec = 一个平台怎么调（设计稿 §5.1）。
-- preset 由 go:embed 内置并在启动时幂等 upsert；custom 由用户生成、可改可删。
CREATE TABLE IF NOT EXISTS platform_adapters (
    id              BIGSERIAL PRIMARY KEY,
    key             TEXT NOT NULL UNIQUE,
    label           TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('preset','custom')),
    provenance      TEXT NOT NULL DEFAULT 'custom'
                    CHECK (provenance IN ('official','opensource','reverse-engineered','custom')),
    spec            JSONB NOT NULL,
    capabilities    TEXT[] NOT NULL DEFAULT '{}',
    unsupported     TEXT[] NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'unverified'
                    CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code TEXT NOT NULL DEFAULT '',
    last_probe_at   TIMESTAMPTZ,
    created_by      BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_adapters_kind ON platform_adapters(kind);
DROP TRIGGER IF EXISTS trg_platform_adapters_upd ON platform_adapters;
CREATE TRIGGER trg_platform_adapters_upd BEFORE UPDATE ON platform_adapters
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS platform_accounts (
    id             BIGSERIAL PRIMARY KEY,
    platform       TEXT NOT NULL DEFAULT 'ctf2' CHECK (platform <> ''),
    adapter_id     BIGINT REFERENCES platform_adapters(id),
    label          TEXT NOT NULL,
    base_url       TEXT NOT NULL DEFAULT '',
    identity_kind  TEXT NOT NULL CHECK (identity_kind IN ('agent','pat','api_token','cookie','signed_key')),
    credential_enc TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    key_version    INT NOT NULL DEFAULT 1,
    scopes         TEXT[] NOT NULL DEFAULT '{}',
    allowed_tools  TEXT[] NOT NULL DEFAULT '{}',
    quota          JSONB NOT NULL DEFAULT '{}',
    status         TEXT NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code TEXT NOT NULL DEFAULT '',
    last_check_at  TIMESTAMPTZ,
    created_by     BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (platform, label),
    CHECK (credential_enc <> '' OR credential_ref <> '')
);
DROP TRIGGER IF EXISTS trg_platform_accounts_upd ON platform_accounts;
CREATE TRIGGER trg_platform_accounts_upd BEFORE UPDATE ON platform_accounts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
-- 任务级一次性临时凭据（如 TSecBench/BCTF 临时 Token）：ephemeral=true 时不展示在全局可复用平台页，随任务销毁自动级联清理。
ALTER TABLE platform_accounts ADD COLUMN IF NOT EXISTS ephemeral BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE platform_accounts ADD COLUMN IF NOT EXISTS bound_task_id BIGINT REFERENCES tasks(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_platform_accounts_ephemeral ON platform_accounts(ephemeral, bound_task_id);

CREATE TABLE IF NOT EXISTS platform_challenges (
    id             BIGSERIAL PRIMARY KEY,
    account_id     BIGINT NOT NULL REFERENCES platform_accounts(id) ON DELETE CASCADE,
    platform       TEXT NOT NULL DEFAULT 'ctf2',
    source_kind    TEXT NOT NULL DEFAULT 'practice' CHECK (source_kind IN ('practice','collection','arena_attempt','exercise')),
    practice_ground_id TEXT NOT NULL,
    challenge_id   TEXT NOT NULL,
    remote_key     TEXT NOT NULL UNIQUE,
    raw_payload    JSONB NOT NULL,
    payload_sha256 TEXT NOT NULL,
    local_task_id  BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    alignment_status TEXT NOT NULL DEFAULT 'pending' CHECK (alignment_status IN ('aligned','pending','conflict','degraded')),
    alignment      JSONB NOT NULL DEFAULT '{}',
    suite_mode     TEXT NOT NULL DEFAULT 'unknown' CHECK (suite_mode IN ('single','any','all','unknown')),
    submission_type TEXT NOT NULL DEFAULT 'unknown' CHECK (submission_type IN ('flag','choice','unknown')),
    environment_id TEXT NOT NULL DEFAULT '',
    environment_status TEXT NOT NULL DEFAULT '',
    environment_urls JSONB NOT NULL DEFAULT '[]'::jsonb,
    environment_expires_at TIMESTAMPTZ,
    first_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_challenges_account ON platform_challenges(account_id, alignment_status);
CREATE INDEX IF NOT EXISTS idx_platform_challenges_task ON platform_challenges(local_task_id);
DROP TRIGGER IF EXISTS trg_platform_challenges_upd ON platform_challenges;
CREATE TRIGGER trg_platform_challenges_upd BEFORE UPDATE ON platform_challenges
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS platform_runs (
    id             BIGSERIAL PRIMARY KEY,
    account_id     BIGINT REFERENCES platform_accounts(id) ON DELETE SET NULL,
    operation      TEXT NOT NULL,
    request_sha256 TEXT NOT NULL DEFAULT '',
    http_status    INT NOT NULL DEFAULT 0,
    error_code     TEXT NOT NULL DEFAULT '',
    retryable      BOOLEAN NOT NULL DEFAULT false,
    retry_after_ms INT NOT NULL DEFAULT 0,
    elapsed_ms     INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_runs_account ON platform_runs(account_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_platform_runs_error ON platform_runs(error_code);

CREATE TABLE IF NOT EXISTS platform_submissions (
    id             BIGSERIAL PRIMARY KEY,
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    platform_challenge_id BIGINT NOT NULL REFERENCES platform_challenges(id) ON DELETE RESTRICT,
    sub_flag_id    TEXT NOT NULL DEFAULT '',
    flag_hmac      TEXT NOT NULL,
    flag_enc       TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL CHECK (state IN ('intent','approved','submitting','submitted','rejected','unknown','canceled')),
    source         TEXT NOT NULL DEFAULT 'human' CHECK (source IN ('worker','human')),
    requested_by   BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_by    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_at    TIMESTAMPTZ,
    idempotency_key TEXT NOT NULL,
    platform_submission_id TEXT NOT NULL DEFAULT '',
    attempt        INT NOT NULL DEFAULT 0,
    accepted       BOOLEAN NOT NULL DEFAULT false,
    is_solved      BOOLEAN NOT NULL DEFAULT false,
    last_error_code TEXT NOT NULL DEFAULT '',
    fail_count     INT NOT NULL DEFAULT 0,
    retry_after_ms INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_submissions_idem_active
    ON platform_submissions(idempotency_key)
    WHERE state IN ('intent','approved','submitting','submitted','unknown');
CREATE INDEX IF NOT EXISTS idx_platform_submissions_task ON platform_submissions(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_platform_submissions_challenge ON platform_submissions(platform_challenge_id, state);
DROP TRIGGER IF EXISTS trg_platform_submissions_upd ON platform_submissions;
CREATE TRIGGER trg_platform_submissions_upd BEFORE UPDATE ON platform_submissions
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS mcp_grants (
    id             BIGSERIAL PRIMARY KEY,
    name           TEXT NOT NULL,
    token_sha256   TEXT NOT NULL UNIQUE,
    owner_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scopes         TEXT[] NOT NULL DEFAULT '{}',
    expires_at     TIMESTAMPTZ,
    revoked_at     TIMESTAMPTZ,
    last_used_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mcp_grant_calls (
    id             BIGSERIAL PRIMARY KEY,
    grant_id       BIGINT NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    tool           TEXT NOT NULL,
    args_sha256    TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL CHECK (status IN ('ok','error')),
    error_code     TEXT NOT NULL DEFAULT '',
    elapsed_ms     INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_mcp_grant_calls_grant ON mcp_grant_calls(grant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS platform_audit (
    id             BIGSERIAL PRIMARY KEY,
    event          TEXT NOT NULL CHECK (event IN ('flag_revealed','submission_result','submission_retry','manual_mark_submitted','manual_mark_failed','grant_revoked','account_disabled','circuit_break','agenthub_connection_disabled','agenthub_dispatch_created','agenthub_flag_matched','adapter_created','adapter_updated','adapter_deleted','adapter_probed','adapter_disabled')),
    actor_user_id  BIGINT REFERENCES users(id) ON DELETE SET NULL,
    ref_type       TEXT NOT NULL CHECK (ref_type IN ('submission','account','grant','challenge','connection','agent_session','adapter')),
    ref_id         BIGINT NOT NULL,
    detail         JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_audit_ref ON platform_audit(ref_type, ref_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_platform_audit_event ON platform_audit(event, created_at DESC);

-- ck_platform_audit_event / ck_platform_audit_ref_type: agenthub 接入枢纽的新
-- 事件与引用类型（2026-11-15）。已装库按 DO $$ 条件重建，含新值则跳过。
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='platform_audit'::regclass
          AND conname='platform_audit_event_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%agenthub%'
    ) THEN
        ALTER TABLE platform_audit DROP CONSTRAINT platform_audit_event_check;
        ALTER TABLE platform_audit ADD CONSTRAINT platform_audit_event_check
            CHECK (event IN ('flag_revealed','submission_result','submission_retry','manual_mark_submitted','manual_mark_failed','grant_revoked','account_disabled','circuit_break','agenthub_connection_disabled','agenthub_dispatch_created','agenthub_flag_matched'));
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='platform_audit'::regclass
          AND conname='platform_audit_ref_type_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%connection%'
    ) THEN
        ALTER TABLE platform_audit DROP CONSTRAINT platform_audit_ref_type_check;
        ALTER TABLE platform_audit ADD CONSTRAINT platform_audit_ref_type_check
            CHECK (ref_type IN ('submission','account','grant','challenge','connection','agent_session'));
    END IF;
END $$;

-- =====================================================================
-- 平台适配层框架（PlatformAdapterFramework，2026-11-16）
-- platform_adapters 建表见平台账号段之前；这里是既有约束的条件重建。
-- 每个 DO 块都以「新值是否已存在」为幂等判据，重启重跑安全。
-- =====================================================================
ALTER TABLE platform_accounts ADD COLUMN IF NOT EXISTS adapter_id BIGINT REFERENCES platform_adapters(id);
-- 账号级 base_url 覆盖（2026-11-23 平台账号精简 KTD1）：非秘密地址，空串表示沿用模板地址来源。
ALTER TABLE platform_accounts ADD COLUMN IF NOT EXISTS base_url TEXT NOT NULL DEFAULT '';

-- platform 的取值从 IN ('ctf2') 放宽为非空：CHECK 不能跨表引用 platform_adapters.key，
-- key 的有效性由 adapter_id 外键 + 应用层校验保证（设计稿 §5.2）。
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_accounts_platform_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%<> ''''%' THEN
        ALTER TABLE platform_accounts DROP CONSTRAINT platform_accounts_platform_check;
        ALTER TABLE platform_accounts ADD CONSTRAINT platform_accounts_platform_check
            CHECK (platform <> '');
    END IF;
END $$;

DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_accounts_identity_kind_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%signed_key%' THEN
        ALTER TABLE platform_accounts DROP CONSTRAINT platform_accounts_identity_kind_check;
        ALTER TABLE platform_accounts ADD CONSTRAINT platform_accounts_identity_kind_check
            CHECK (identity_kind IN ('agent','pat','api_token','cookie','signed_key'));
    END IF;
END $$;

DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conname = 'platform_challenges_source_kind_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%arena_attempt%' THEN
        ALTER TABLE platform_challenges DROP CONSTRAINT platform_challenges_source_kind_check;
        ALTER TABLE platform_challenges ADD CONSTRAINT platform_challenges_source_kind_check
            CHECK (source_kind IN ('practice','collection','arena_attempt','exercise'));
    END IF;
END $$;

-- 适配器审计事件与引用类型；与上面的 agenthub 块相互独立，各自以自己的新值为幂等判据。
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='platform_audit'::regclass
          AND conname='platform_audit_event_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%adapter_probed%'
    ) THEN
        ALTER TABLE platform_audit DROP CONSTRAINT platform_audit_event_check;
        ALTER TABLE platform_audit ADD CONSTRAINT platform_audit_event_check
            CHECK (event IN ('flag_revealed','submission_result','submission_retry','manual_mark_submitted','manual_mark_failed','grant_revoked','account_disabled','circuit_break','agenthub_connection_disabled','agenthub_dispatch_created','agenthub_flag_matched','adapter_created','adapter_updated','adapter_deleted','adapter_probed','adapter_disabled'));
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='platform_audit'::regclass
          AND conname='platform_audit_ref_type_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%adapter%'
    ) THEN
        ALTER TABLE platform_audit DROP CONSTRAINT platform_audit_ref_type_check;
        ALTER TABLE platform_audit ADD CONSTRAINT platform_audit_ref_type_check
            CHECK (ref_type IN ('submission','account','grant','challenge','connection','agent_session','adapter'));
    END IF;
END $$;
-- ck_platform_audit_event: VPN 连接治理事件（2026-11-18）。连接的建/改/删/启/停
-- 统一记 vpn_connection_changed，detail.action 区分动作；ref_type 用既有 'connection'。
-- 生命周期计时/错误另落 platform_runs.operation（自由 TEXT，无需扩枚举）。
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='platform_audit'::regclass
          AND conname='platform_audit_event_check'
          AND pg_get_constraintdef(oid) NOT LIKE '%vpn_connection_changed%'
    ) THEN
        ALTER TABLE platform_audit DROP CONSTRAINT platform_audit_event_check;
        ALTER TABLE platform_audit ADD CONSTRAINT platform_audit_event_check
            CHECK (event IN ('flag_revealed','submission_result','submission_retry','manual_mark_submitted','manual_mark_failed','grant_revoked','account_disabled','circuit_break','agenthub_connection_disabled','agenthub_dispatch_created','agenthub_flag_matched','adapter_created','adapter_updated','adapter_deleted','adapter_probed','adapter_disabled','vpn_connection_changed'));
    END IF;
END $$;
-- =====================================================================
-- P. Windows 本机连接器（计划 2026-11-20 U1/U2）：设备、配对请求、发现客户端引用。
-- 纪律：长期连接器 token 与短时配对码都只落 sha256 摘要 + 末 4 位 hint；
-- 明文只在生成/兑换的响应里出现一次，不进日志、不进浏览器列表 DTO。
-- 所有查询按 owner_id 逐资源过滤；撤销只改 status，摘要保留作审计线索。
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_connectors (
    id                     BIGSERIAL PRIMARY KEY,
    owner_id               BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    label                  TEXT NOT NULL DEFAULT '',
    hostname               TEXT NOT NULL DEFAULT '',
    os                     TEXT NOT NULL DEFAULT '',
    version                TEXT NOT NULL DEFAULT '',
    deployment_fingerprint TEXT NOT NULL DEFAULT '',
    token_sha256           TEXT NOT NULL DEFAULT '',
    token_hint             TEXT NOT NULL DEFAULT '',
    status                 TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','revoked')),
    last_seen_at           TIMESTAMPTZ,
    revoked_at             TIMESTAMPTZ,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_connectors_owner ON agent_connectors(owner_id, id);
-- 摘要唯一：同一 token 只能对应一台设备（空摘要不参与唯一约束）。
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_connectors_token
    ON agent_connectors(token_sha256) WHERE token_sha256 <> '';
DROP TRIGGER IF EXISTS trg_agent_connectors_upd ON agent_connectors;
CREATE TRIGGER trg_agent_connectors_upd BEFORE UPDATE ON agent_connectors
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS agent_pairing_requests (
    id                    BIGSERIAL PRIMARY KEY,
    owner_id              BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_sha256           TEXT NOT NULL,
    deployment_fingerprint TEXT NOT NULL DEFAULT '',
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','redeemed','revoked')),
    expires_at            TIMESTAMPTZ NOT NULL,
    redeemed_connector_id BIGINT REFERENCES agent_connectors(id) ON DELETE SET NULL,
    redeemed_at           TIMESTAMPTZ,
    created_by            BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_pairing_code ON agent_pairing_requests(code_sha256);
CREATE INDEX IF NOT EXISTS idx_agent_pairing_owner ON agent_pairing_requests(owner_id, created_at DESC);
DROP TRIGGER IF EXISTS trg_agent_pairing_requests_upd ON agent_pairing_requests;
CREATE TRIGGER trg_agent_pairing_requests_upd BEFORE UPDATE ON agent_pairing_requests
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 发现客户端引用：U3 负责填充内容，本表只保证归属与稳定引用。
-- identity_sha256 是可执行文件/包身份摘要，不是秘密。
-- status 是生命周期；state 是可运行性（只有 discovered 可用于添加连接），
-- reason 是非秘密短原因，仅 unsupported/version_unavailable 有值。
CREATE TABLE IF NOT EXISTS agent_discovered_clients (
    id              BIGSERIAL PRIMARY KEY,
    connector_id    BIGINT NOT NULL REFERENCES agent_connectors(id) ON DELETE CASCADE,
    owner_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_key      TEXT NOT NULL,
    runtime_kind    TEXT NOT NULL DEFAULT '',
    label           TEXT NOT NULL DEFAULT '',
    version         TEXT NOT NULL DEFAULT '',
    identity_sha256 TEXT NOT NULL DEFAULT '',
    argv            JSONB NOT NULL DEFAULT '[]'::jsonb,
    status          TEXT NOT NULL DEFAULT 'discovered' CHECK (status IN ('discovered','stale','removed')),
    state           TEXT NOT NULL DEFAULT 'discovered',
    reason          TEXT NOT NULL DEFAULT '',
    discovered_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 存量库补列：旧行按 discovered/空原因保留，历史发现项行为不变。
ALTER TABLE agent_discovered_clients
    ADD COLUMN IF NOT EXISTS state  TEXT NOT NULL DEFAULT 'discovered',
    ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT '';
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_discovered_clients'::regclass AND conname='agent_discovered_clients_state_check') THEN
        ALTER TABLE agent_discovered_clients ADD CONSTRAINT agent_discovered_clients_state_check
            CHECK (state IN ('discovered','unsupported','version_unavailable'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_discovered_clients'::regclass AND conname='agent_discovered_clients_reason_len_check') THEN
        ALTER TABLE agent_discovered_clients ADD CONSTRAINT agent_discovered_clients_reason_len_check
            CHECK (char_length(reason) <= 200);
    END IF;
END $$;
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_discovered_client
    ON agent_discovered_clients(connector_id, client_key);
CREATE INDEX IF NOT EXISTS idx_agent_discovered_owner ON agent_discovered_clients(owner_id, connector_id);
DROP TRIGGER IF EXISTS trg_agent_discovered_clients_upd ON agent_discovered_clients;
CREATE TRIGGER trg_agent_discovered_clients_upd BEFORE UPDATE ON agent_discovered_clients
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- 4 张表：连接（卡片）/会话/回合镜像/出站调用流水。
-- 凭据复用 platform/credential 同一 master.key；flag 裁决仍走本地探针。
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_connections (
    id               BIGSERIAL PRIMARY KEY,
    -- label 唯一性按执行位置拆分（见下方部分唯一索引）：server_local 全局唯一，
    -- windows_connector 只在本机内唯一，不同电脑可以有同名连接。
    label            TEXT NOT NULL,
    adapter_kind     TEXT NOT NULL CHECK (adapter_kind IN ('openai-chat','anthropic','http-template','claude-cli','custom-cli')),
    base_url         TEXT NOT NULL DEFAULT '',
    model            TEXT NOT NULL DEFAULT '',
    credential_enc   TEXT NOT NULL DEFAULT '',
    credential_ref   TEXT NOT NULL DEFAULT '',
    credential_hint  TEXT NOT NULL DEFAULT '',
    is_local_endpoint BOOLEAN NOT NULL DEFAULT false,
    template         JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- CLI 型智能体（claude-cli/custom-cli）字段；API 型保持空值。
    command          TEXT NOT NULL DEFAULT '',
    workdir          TEXT NOT NULL DEFAULT '',
    env_json         JSONB NOT NULL DEFAULT '{}'::jsonb,
    timeout_ms       INTEGER NOT NULL DEFAULT 0,
    bypass_perms     BOOLEAN NOT NULL DEFAULT true,
    mcp_token_enc    TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified','ok','error','disabled')),
    last_error_code  TEXT NOT NULL DEFAULT '',
    last_check_at    TIMESTAMPTZ,
    created_by       BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT agent_connections_credential_any_check
        CHECK (adapter_kind IN ('claude-cli','custom-cli') OR credential_enc <> '' OR credential_ref <> ''),
    CONSTRAINT agent_connections_cli_command_check
        CHECK (adapter_kind NOT IN ('claude-cli','custom-cli') OR command <> '')
);
DROP TRIGGER IF EXISTS trg_agent_connections_upd ON agent_connections;
CREATE TRIGGER trg_agent_connections_upd BEFORE UPDATE ON agent_connections
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 既有库迁移：CLI 型智能体（ADAPTER 五值 + 命令列 + 凭据豁免）。
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS command TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS workdir TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS env_json JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS timeout_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS bypass_perms BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE agent_connections ADD COLUMN IF NOT EXISTS mcp_token_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_connections ALTER COLUMN base_url SET DEFAULT '';
-- 执行位置与配置来源（计划 KTD3）：存量行一律 server_local + 客户端配置，
-- 查询与旧连接行为保持不变；只有显式绑定时才写 connector/profile 引用。
ALTER TABLE agent_connections
    ADD COLUMN IF NOT EXISTS execution_location   TEXT NOT NULL DEFAULT 'server_local',
    ADD COLUMN IF NOT EXISTS connector_id         BIGINT,
    ADD COLUMN IF NOT EXISTS discovered_client_id BIGINT,
    ADD COLUMN IF NOT EXISTS config_source        TEXT NOT NULL DEFAULT 'client',
    ADD COLUMN IF NOT EXISTS llm_profile_id       BIGINT;
DO $$
DECLARE cur text;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_connector_fk') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_connector_fk
            FOREIGN KEY (connector_id) REFERENCES agent_connectors(id) ON DELETE SET NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_discovered_client_fk') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_discovered_client_fk
            FOREIGN KEY (discovered_client_id) REFERENCES agent_discovered_clients(id) ON DELETE SET NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_llm_profile_fk') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_llm_profile_fk
            FOREIGN KEY (llm_profile_id) REFERENCES llm_profiles(id) ON DELETE SET NULL;
    END IF;
    -- 隔离执行位置（2026-11-20 U6）：新增 container / linux_vm。旧库已有窄约束，
    -- 必须按定义重建，不能只补「不存在时新增」，否则升级库仍会拒绝新值。
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_execution_location_check';
    IF cur IS NULL OR cur NOT LIKE '%container%' OR cur NOT LIKE '%linux_vm%' THEN
        EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_execution_location_check';
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_execution_location_check
            CHECK (execution_location IN ('server_local','windows_connector','container','linux_vm'));
    END IF;
    -- 非 server_local 的执行位置都必须绑定一台执行设备；反向不强制（历史引用可保留）。
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_connector_binding_check';
    IF cur IS NULL OR cur NOT LIKE '%container%' OR cur NOT LIKE '%linux_vm%' THEN
        EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_connector_binding_check';
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_connector_binding_check
            CHECK (execution_location NOT IN ('windows_connector','container','linux_vm') OR connector_id IS NOT NULL);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_config_source_check') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_config_source_check
            CHECK (config_source IN ('client','llm_profile'));
    END IF;
    -- 配置来源与 profile 引用必须一致：选了平台 profile 就不能为空，反之不能残留旧引用。
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_profile_binding_check') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_profile_binding_check
            CHECK ((config_source = 'llm_profile') = (llm_profile_id IS NOT NULL));
    END IF;
END $$;
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_adapter_kind_check';
    IF cur IS NULL OR cur NOT LIKE '%custom-cli%' OR cur NOT LIKE '%pi-cli%' THEN
        EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_adapter_kind_check';
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_adapter_kind_check
            CHECK (adapter_kind IN ('openai-chat','anthropic','http-template','claude-cli','pi-cli','custom-cli'));
    END IF;
END $$;
DO $$
DECLARE cur text;
BEGIN
    -- 旧库的凭据 CHECK 是匿名约束（autoname=agent_connections_check），
    -- 与新的具名约束并存时必须先摘掉旧的那条，否则 CLI 行仍被拒绝。
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_check';
    IF cur IS NOT NULL THEN
        ALTER TABLE agent_connections DROP CONSTRAINT agent_connections_check;
    END IF;
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_credential_any_check';
    IF cur IS NULL OR cur NOT LIKE '%pi-cli%' THEN
        EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_credential_any_check';
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_credential_any_check
            CHECK (adapter_kind IN ('claude-cli','pi-cli','custom-cli') OR credential_enc <> '' OR credential_ref <> '');
    END IF;
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_cli_command_check';
    IF cur IS NULL OR cur NOT LIKE '%pi-cli%' OR cur NOT LIKE '%connector_id IS NOT NULL%' THEN
        EXECUTE 'ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_cli_command_check';
        -- Windows 连接的 argv 来自本机发现结果（U3），command 模板为空；其余 CLI 行仍必须有 command。
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_cli_command_check
            CHECK (adapter_kind NOT IN ('claude-cli','pi-cli','custom-cli') OR command <> '' OR connector_id IS NOT NULL);
    END IF;
END $$;
-- 连接归属与授权（计划 2026-11-20 U4/U6 平台侧）：owner_id 决定 windows_connector
-- 连接的可见性（server_local 保持旧的全员可见），authorization_status 是连接级一次性
-- 授权的状态机（pending → authorized，revoked 保留可审计原因）。存量行回填 created_by，
-- authorization_status 默认 authorized 只是为了让 server_local 行不出现「待授权」。
ALTER TABLE agent_connections
    ADD COLUMN IF NOT EXISTS owner_id             BIGINT,
    ADD COLUMN IF NOT EXISTS authorization_status TEXT NOT NULL DEFAULT 'authorized',
    ADD COLUMN IF NOT EXISTS authorized_at        TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS authorized_by        BIGINT;
UPDATE agent_connections SET owner_id = created_by WHERE owner_id IS NULL AND created_by IS NOT NULL;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_owner_fk') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_owner_fk
            FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE SET NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_authorized_by_fk') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_authorized_by_fk
            FOREIGN KEY (authorized_by) REFERENCES users(id) ON DELETE SET NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
        WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_authorization_status_check') THEN
        ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_authorization_status_check
            CHECK (authorization_status IN ('pending','authorized','revoked'));
    END IF;
END $$;
-- 旧的全局 label 唯一约束（列级 UNIQUE 也是具名约束）：先摘掉再按执行位置重建。
ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_label_key;
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_connections_label_server_local
    ON agent_connections(label) WHERE execution_location = 'server_local';
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_connections_label_connector
    ON agent_connections(connector_id, label) WHERE execution_location = 'windows_connector';
INSERT INTO agent_connections(label, adapter_kind, base_url, command, status)
    VALUES ('claude-cli','claude-cli','','claude -p --output-format stream-json --verbose','unverified')
    ON CONFLICT (label) WHERE execution_location = 'server_local' DO NOTHING;
INSERT INTO agent_connections(label, adapter_kind, base_url, command, status)
    VALUES ('pi-cli','pi-cli','','pi --mode json','unverified')
    ON CONFLICT (label) WHERE execution_location = 'server_local' DO NOTHING;

CREATE TABLE IF NOT EXISTS agent_sessions (
    id             BIGSERIAL PRIMARY KEY,
    connection_id  BIGINT NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
    task_id        BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    kind           TEXT NOT NULL DEFAULT 'chat' CHECK (kind IN ('chat','dispatch','cli')),
    title          TEXT NOT NULL DEFAULT '',
    external_key   TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','awaiting_reply','done','failed','canceled','interrupted')),
    flag_candidate TEXT NOT NULL DEFAULT '',
    flag_probe_id  BIGINT,
    created_by     BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_conn ON agent_sessions(connection_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_task ON agent_sessions(task_id);
DROP TRIGGER IF EXISTS trg_agent_sessions_upd ON agent_sessions;
CREATE TRIGGER trg_agent_sessions_upd BEFORE UPDATE ON agent_sessions
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 既有库迁移：CLI 会话 kind 与 interrupted 状态。
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_sessions'::regclass AND conname='agent_sessions_kind_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%cli%' THEN
        ALTER TABLE agent_sessions DROP CONSTRAINT agent_sessions_kind_check;
        ALTER TABLE agent_sessions ADD CONSTRAINT agent_sessions_kind_check
            CHECK (kind IN ('chat','dispatch','cli'));
    END IF;
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='agent_sessions'::regclass AND conname='agent_sessions_status_check';
    IF cur IS NOT NULL AND cur NOT LIKE '%interrupted%' THEN
        ALTER TABLE agent_sessions DROP CONSTRAINT agent_sessions_status_check;
        ALTER TABLE agent_sessions ADD CONSTRAINT agent_sessions_status_check
            CHECK (status IN ('open','awaiting_reply','done','failed','canceled','interrupted'));
    END IF;
END $$;

-- 运行租约与客户端协议：一次外部执行 = 一个 agent_sessions 行（前端称 run_id）。
-- 存量行按空值保留；新 CLI 会话由 AdmitCLIRun 原子占用并写 owner/epoch。
ALTER TABLE agent_sessions
    ADD COLUMN IF NOT EXISTS runtime_kind       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS native_session_id  TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS execution_owner    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS lease_epoch        BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS lease_expires_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS started_at         TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS ended_at           TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS last_output_at     TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS terminal_reason    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS client_request_id  TEXT NOT NULL DEFAULT '';
-- 幂等键：同一任务下同一请求只对应一个会话（空值不参与唯一约束）。
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_sessions_request
    ON agent_sessions(task_id, client_request_id)
    WHERE client_request_id <> '' AND task_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS agent_session_turns (
    id         BIGSERIAL PRIMARY KEY,
    session_id BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('user','assistant','tool','error','system')),
    content    TEXT NOT NULL DEFAULT '',
    tool_events JSONB NOT NULL DEFAULT '[]'::jsonb,
    elapsed_ms INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_session_turns_session ON agent_session_turns(session_id, id);

-- 固定评测集：批次 → 冻结题项 → 每次独立尝试。模板题只作来源，
-- 每次尝试另建任务/会话，不复制历史证据、平台账本或探索图。
CREATE TABLE IF NOT EXISTS evaluation_batches (
    id              BIGSERIAL PRIMARY KEY,
    owner_id        BIGINT REFERENCES users(id) ON DELETE SET NULL,
    title           TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending','running','completed','canceled','interrupted','blocked')),
    connection_id   BIGINT REFERENCES agent_connections(id) ON DELETE SET NULL,
    runtime_kind    TEXT NOT NULL DEFAULT '',
    max_concurrency INT NOT NULL DEFAULT 1,
    max_attempts    INT NOT NULL DEFAULT 1,
    attempt_timeout_seconds INT NOT NULL,
    batch_deadline_at TIMESTAMPTZ,
    scheduler_owner TEXT NOT NULL DEFAULT '',
    lease_expires_at TIMESTAMPTZ,
    block_reason    TEXT NOT NULL DEFAULT '',
    request_id      TEXT NOT NULL DEFAULT '',
    started_at      TIMESTAMPTZ,
    ended_at        TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_evaluation_batches_request
    ON evaluation_batches(owner_id, request_id) WHERE request_id <> '';

CREATE TABLE IF NOT EXISTS evaluation_items (
    id             BIGSERIAL PRIMARY KEY,
    batch_id       BIGINT NOT NULL REFERENCES evaluation_batches(id) ON DELETE CASCADE,
    ordinal        INT NOT NULL,
    source_task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    name           TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'pending'
                   CHECK (status IN ('pending','running','passed','failed','error','timeout','canceled','interrupted','blocked')),
    snapshot       JSONB NOT NULL DEFAULT '{}'::jsonb,
    snapshot_sha256 TEXT NOT NULL DEFAULT '',
    attempt_count  INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (batch_id, ordinal)
);

CREATE TABLE IF NOT EXISTS evaluation_attempts (
    id            BIGSERIAL PRIMARY KEY,
    batch_id      BIGINT NOT NULL REFERENCES evaluation_batches(id) ON DELETE CASCADE,
    item_id       BIGINT NOT NULL REFERENCES evaluation_items(id) ON DELETE CASCADE,
    attempt_no    INT NOT NULL,
    task_id       BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    session_id    BIGINT REFERENCES agent_sessions(id) ON DELETE SET NULL,
    status        TEXT NOT NULL DEFAULT 'running'
                  CHECK (status IN ('running','passed','failed','error','timeout','canceled','interrupted')),
    terminal_reason TEXT NOT NULL DEFAULT '',
    deadline_at   TIMESTAMPTZ,
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at      TIMESTAMPTZ,
    UNIQUE (item_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS idx_evaluation_attempts_running
    ON evaluation_attempts(batch_id, status);

CREATE TABLE IF NOT EXISTS agent_connection_runs (
    id            BIGSERIAL PRIMARY KEY,
    connection_id BIGINT REFERENCES agent_connections(id) ON DELETE SET NULL,
    operation     TEXT NOT NULL,
    http_status   INT NOT NULL DEFAULT 0,
    error_code    TEXT NOT NULL DEFAULT '',
    retryable     BOOLEAN NOT NULL DEFAULT false,
    retry_after_ms INT NOT NULL DEFAULT 0,
    elapsed_ms    INT NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_connection_runs_conn ON agent_connection_runs(connection_id, created_at DESC);

-- 单次启动记录：一次授权启动 = 一行，绑定 connector+connection+session(+epoch)。
-- (session_id, epoch) 唯一，供 U5 用 session+epoch 去重：重放旧 epoch 不会得到第二行。
CREATE TABLE IF NOT EXISTS agent_connector_starts (
    id              BIGSERIAL PRIMARY KEY,
    connector_id    BIGINT NOT NULL REFERENCES agent_connectors(id) ON DELETE CASCADE,
    connection_id   BIGINT NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
    session_id      BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    task_id         BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    owner_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    epoch           BIGINT NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'authorized'
                    CHECK (status IN ('authorized','claimed','started','stopped','revoked','failed')),
    authorized_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at      TIMESTAMPTZ,
    ended_at        TIMESTAMPTZ,
    terminal_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_connector_starts_session
    ON agent_connector_starts(session_id, epoch);
CREATE INDEX IF NOT EXISTS idx_agent_connector_starts_connector
    ON agent_connector_starts(connector_id, id);

-- 隔离执行器运行命名空间（2026-11-20 U6）：容器/VM 运行的一次性启动授权与
-- 停止意图。与 agent_connector_starts 分开，避免同一设备的 Windows 运行语义
-- （本机 argv、控制通道 cancel_run）与隔离运行互相借用。清理状态仍由
-- execution_environments 拥有，这里的 stopped 只代表进程已确认停止。
CREATE TABLE IF NOT EXISTS executor_run_starts (
    id                BIGSERIAL PRIMARY KEY,
    connector_id      BIGINT NOT NULL REFERENCES agent_connectors(id) ON DELETE CASCADE,
    connection_id     BIGINT NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
    session_id        BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    task_id           BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    owner_id          BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    epoch             BIGINT NOT NULL DEFAULT 1 CHECK (epoch > 0),
    status            TEXT NOT NULL DEFAULT 'authorized'
                      CHECK (status IN ('authorized','claimed','started','stopping','stopped','failed','revoked')),
    stop_final_status TEXT NOT NULL DEFAULT ''
                      CHECK (stop_final_status IN ('','canceled','done','failed')),
    stop_reason       TEXT NOT NULL DEFAULT '',
    terminal_reason   TEXT NOT NULL DEFAULT '',
    authorized_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at        TIMESTAMPTZ,
    ended_at          TIMESTAMPTZ,
    UNIQUE (session_id, epoch)
);
CREATE INDEX IF NOT EXISTS idx_executor_run_starts_connector
    ON executor_run_starts(connector_id, id) WHERE status='authorized';

-- 控制通道命令：连接断开不丢已登记状态——命令落库，连接器以 last_acked_id 为
-- 游标反复领取，只有显式 ack 才结束。payload 只放非秘密调度参数（如 request id）。
CREATE TABLE IF NOT EXISTS agent_connector_commands (
    id           BIGSERIAL PRIMARY KEY,
    connector_id BIGINT NOT NULL REFERENCES agent_connectors(id) ON DELETE CASCADE,
    owner_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL CHECK (kind IN ('discovery_request','cancel_run','notice')),
    payload      JSONB NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivered','acked')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at TIMESTAMPTZ,
    acked_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_agent_connector_commands_open
    ON agent_connector_commands(connector_id, id) WHERE status <> 'acked';

-- =====================================================================
-- N. 统一建题工作区：题目草稿（2026-11-16）
-- 草稿在用户确认前只属于 owner；task_id 一旦写入即冻结（revision 不再前进）。
-- 输入 JSON 的结构由前端/服务层解释，DB 只保证归属与版本单调。
-- =====================================================================
CREATE TABLE IF NOT EXISTS challenge_drafts (
    id            TEXT PRIMARY KEY,
    owner_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    input         JSONB NOT NULL DEFAULT '{}'::jsonb,
    revision      BIGINT NOT NULL DEFAULT 1,
    connection_id BIGINT REFERENCES agent_connections(id) ON DELETE SET NULL,
    task_id       BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (revision >= 1)
);
CREATE INDEX IF NOT EXISTS idx_challenge_drafts_owner ON challenge_drafts(owner_id, updated_at DESC);
ALTER TABLE challenge_drafts ADD COLUMN IF NOT EXISTS committed_at TIMESTAMPTZ;

-- Infrastructure ledger only: session/task remain authoritative for solve results.
CREATE TABLE IF NOT EXISTS execution_environments (
    id BIGSERIAL PRIMARY KEY,
    session_id BIGINT NOT NULL REFERENCES agent_sessions(id),
    epoch BIGINT NOT NULL CHECK (epoch > 0),
    user_id BIGINT NOT NULL REFERENCES users(id),
    manager_owner TEXT NOT NULL CHECK (btrim(manager_owner) <> ''),
    backend TEXT NOT NULL CHECK (backend IN ('container','linux_vm')),
    instance_id TEXT NOT NULL DEFAULT '',
    vcpus INTEGER NOT NULL CHECK (vcpus > 0),
    memory_bytes BIGINT NOT NULL CHECK (memory_bytes > 0),
    disk_bytes BIGINT NOT NULL CHECK (disk_bytes > 0),
    artifact_bytes BIGINT NOT NULL CHECK (artifact_bytes > 0),
    policy_digest TEXT NOT NULL CHECK (btrim(policy_digest) <> ''),
    state TEXT NOT NULL DEFAULT 'preparing'
        CHECK (state IN ('preparing','starting','running','stopping','closed','blocked','cleanup_failed')),
    cleanup_evidence_ref TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (session_id, epoch),
    CHECK (state NOT IN ('starting','running') OR btrim(instance_id) <> ''),
    CHECK (state <> 'blocked' OR instance_id = ''),
    CHECK (state NOT IN ('closed','cleanup_failed') OR btrim(cleanup_evidence_ref) <> '')
);
CREATE INDEX IF NOT EXISTS idx_execution_environments_user ON execution_environments(user_id, id);
CREATE INDEX IF NOT EXISTS idx_execution_environments_cleanup_failed
    ON execution_environments(backend) WHERE state='cleanup_failed';
DROP TRIGGER IF EXISTS trg_challenge_drafts_upd ON challenge_drafts;
CREATE TRIGGER trg_challenge_drafts_upd BEFORE UPDATE ON challenge_drafts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS challenge_draft_messages (
    id         BIGSERIAL PRIMARY KEY,
    draft_id   TEXT NOT NULL REFERENCES challenge_drafts(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('user','assistant')),
    content    TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_challenge_draft_messages_draft ON challenge_draft_messages(draft_id, id);

-- 填题图片：只存元数据与服务端相对路径，二进制落在 dataDir/challenge-drafts/<draft>/。
CREATE TABLE IF NOT EXISTS challenge_draft_images (
    id          TEXT PRIMARY KEY,
    draft_id    TEXT NOT NULL REFERENCES challenge_drafts(id) ON DELETE CASCADE,
    mime        TEXT NOT NULL,
    size_bytes  BIGINT NOT NULL,
    width       INT NOT NULL,
    height      INT NOT NULL,
    stored_path TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_challenge_draft_images_draft ON challenge_draft_images(draft_id, created_at);

-- =====================================================================
-- O. 平台网关 VPN 连接层（PlatformVPNGateway，2026-11-18）
-- 设计稿 docs/plans/2026-11-18-platform-vpn-gateway.md（已拍板：B 容器 sidecar /
-- 双层白名单 / 账号级生命周期 / host 兜底 P3）。
-- 连接级 allowed_cidrs 是隧道承载白名单（创建时人工确认）；任务级许可仍走
-- task_scope 精确 host + target_authorized，probe.AllowedTarget 与 traffic
-- scopeAddon 三处闸门不动——VPN 只是路径，不是许可。
-- 凭据正文只落 secrets/vpn/<id>/（gitignored），DB 仅存 config_ref 引用。
-- 生命周期事件复用 platform_runs（operation 自由文本），不新增审计表。
-- =====================================================================
CREATE TABLE IF NOT EXISTS vpn_connections (
    id                BIGSERIAL PRIMARY KEY,
    account_id        BIGINT NOT NULL UNIQUE REFERENCES platform_accounts(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL DEFAULT 'wireguard' CHECK (kind IN ('wireguard','openvpn','host')),
    label             TEXT NOT NULL DEFAULT '',
    config_ref        TEXT NOT NULL DEFAULT '',
    allowed_cidrs     TEXT[] NOT NULL DEFAULT '{}',
    status            TEXT NOT NULL DEFAULT 'stopped' CHECK (status IN ('stopped','starting','running','degraded','error')),
    socks_addr        TEXT NOT NULL DEFAULT '',
    container_name    TEXT NOT NULL DEFAULT '',
    last_error_code   TEXT NOT NULL DEFAULT '',
    last_handshake_at TIMESTAMPTZ,
    refcount          INTEGER NOT NULL DEFAULT 0,
    created_by        BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_vpn_connections_status ON vpn_connections(status);
-- host 兜底（P3）：split_tunnel=false（客户端强制全局路由）登记时需显式确认；
-- probe_target 是登记网段内的可达性探针 host:port，仅 host 模式使用。
ALTER TABLE vpn_connections ADD COLUMN IF NOT EXISTS split_tunnel BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE vpn_connections ADD COLUMN IF NOT EXISTS probe_target TEXT NOT NULL DEFAULT '';
-- 任务级一次性临时 VPN 通道：ephemeral=true 时跟随 bound_task_id 生命周期，任务暂停/终态/删除自动停毁，不落全局可复用表。
ALTER TABLE vpn_connections ADD COLUMN IF NOT EXISTS ephemeral BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE vpn_connections ADD COLUMN IF NOT EXISTS bound_task_id BIGINT REFERENCES tasks(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_vpn_connections_ephemeral ON vpn_connections(ephemeral, bound_task_id);
DROP TRIGGER IF EXISTS trg_vpn_connections_upd ON vpn_connections;
CREATE TRIGGER trg_vpn_connections_upd BEFORE UPDATE ON vpn_connections
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- P. 统一解题协作运行（planner_worker / direct_cli，2026-11-23）
-- 计划 docs/plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md U1/KTD10。
-- 四张新表由 U1 一次冻结列名/约束；U2/U4 只写 Go 服务，不改本段。
-- 角色快照只存配置摘要（剔除 key），不存原始 provider key/提示正文。
-- =====================================================================

-- 运行扩展行：与 agent_sessions 一对一，保存策略、角色快照、worker 上限与规划租约。
CREATE TABLE IF NOT EXISTS collaborative_runs (
    session_id         BIGINT PRIMARY KEY REFERENCES agent_sessions(id) ON DELETE CASCADE,
    strategy           TEXT NOT NULL DEFAULT 'direct_cli'
                       CHECK (strategy IN ('planner_worker','direct_cli')),
    planner_profile_id BIGINT,
    planner_snapshot   JSONB NOT NULL DEFAULT '{}'::jsonb,
    worker_profile_id  BIGINT,
    worker_snapshot    JSONB NOT NULL DEFAULT '{}'::jsonb,
    worker_limit       INT NOT NULL DEFAULT 1 CHECK (worker_limit > 0),
    planning_owner     TEXT NOT NULL DEFAULT '',
    planning_epoch     BIGINT NOT NULL DEFAULT 0,
    planning_expiry    TIMESTAMPTZ,
    budget             JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_collaborative_runs_upd ON collaborative_runs;
CREATE TRIGGER trg_collaborative_runs_upd BEFORE UPDATE ON collaborative_runs
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 领取关联：意图 × session/epoch × slot/generation。只在 open→running CAS 获胜时创建。
-- state 是领取关联状态，不扩 exploration_nodes 的意图枚举。
CREATE TABLE IF NOT EXISTS worker_assignments (
    id          BIGSERIAL PRIMARY KEY,
    session_id  BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    epoch       BIGINT NOT NULL CHECK (epoch > 0),
    intent_id   BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    worker_slot INT NOT NULL CHECK (worker_slot >= 0),
    generation  BIGINT NOT NULL DEFAULT 1 CHECK (generation > 0),
    state       TEXT NOT NULL DEFAULT 'running'
                CHECK (state IN ('running','stopping','stopped')),
    expiry      TIMESTAMPTZ NOT NULL,
    control_seq BIGINT NOT NULL DEFAULT 0,
    control_ack BIGINT NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (session_id, epoch, intent_id, generation)
);
CREATE INDEX IF NOT EXISTS idx_worker_assignments_active
    ON worker_assignments(session_id, epoch, state);
DROP TRIGGER IF EXISTS trg_worker_assignments_upd ON worker_assignments;
CREATE TRIGGER trg_worker_assignments_upd BEFORE UPDATE ON worker_assignments
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 模型调用账本：逐 attempt 预留/结算。worker_slot=-1 表示 planner（非 slot）调用。
-- 不存 key/提示正文；usage 只记 token 计数等可信用量。
CREATE TABLE IF NOT EXISTS run_model_calls (
    id             BIGSERIAL PRIMARY KEY,
    session_id     BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    epoch          BIGINT NOT NULL CHECK (epoch > 0),
    role           TEXT NOT NULL CHECK (role IN ('planner','worker')),
    worker_slot    INT NOT NULL DEFAULT -1,
    intent_id      BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    profile_id     BIGINT,
    call_id        TEXT NOT NULL,
    attempt_no     INT NOT NULL DEFAULT 1 CHECK (attempt_no > 0),
    status         TEXT NOT NULL DEFAULT 'reserved'
                   CHECK (status IN ('reserved','settled','unsettled_released','failed','canceled')),
    reserved_tokens BIGINT NOT NULL DEFAULT 0,
    usage          JSONB NOT NULL DEFAULT '{}'::jsonb,
    stop_reason    TEXT NOT NULL DEFAULT '',
    error_redacted TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (session_id, epoch, worker_slot, call_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS idx_run_model_calls_unsettled
    ON run_model_calls(session_id, epoch, status) WHERE status='reserved';
DROP TRIGGER IF EXISTS trg_run_model_calls_upd ON run_model_calls;
CREATE TRIGGER trg_run_model_calls_upd BEFORE UPDATE ON run_model_calls
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 协作操作幂等去重：同 (session,epoch,tool,operation_id) 同正文返回原结果，异正文冲突。
CREATE TABLE IF NOT EXISTS collab_operations (
    id             BIGSERIAL PRIMARY KEY,
    session_id     BIGINT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    epoch          BIGINT NOT NULL CHECK (epoch > 0),
    tool           TEXT NOT NULL,
    operation_id   TEXT NOT NULL,
    request_sha256 TEXT NOT NULL,
    result         JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (session_id, epoch, tool, operation_id)
);

-- 评测批次纳入统一策略/角色快照/预算（U1 冻结列，U7 接线取消/超时）。
ALTER TABLE evaluation_batches
    ADD COLUMN IF NOT EXISTS strategy      TEXT NOT NULL DEFAULT 'direct_cli',
    ADD COLUMN IF NOT EXISTS role_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS budget        JSONB NOT NULL DEFAULT '{}'::jsonb;
DO $$
DECLARE cur text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO cur FROM pg_constraint
     WHERE conrelid='evaluation_batches'::regclass AND conname='evaluation_batches_strategy_check';
    IF cur IS NULL THEN
        ALTER TABLE evaluation_batches ADD CONSTRAINT evaluation_batches_strategy_check
            CHECK (strategy IN ('planner_worker','direct_cli'));
    END IF;
END $$;

-- =====================================================================
-- P. 全局侧边栏 AI 填表副驾（2026-11-26，P2）
-- 设计/实施：docs/plans/2026-11-26-sidebar-form-assistant-design.md 与
-- docs/plans/2026-11-26-sidebar-form-assistant-impl.md §2/§4。
-- 只新增 sidebar_* 账本；不改变业务表。所有读写按 owner_id 绑定，
-- 不存在与跨 owner 统一 sql.ErrNoRows（HTTP 404）。迁移必须可重复执行。
-- =====================================================================
CREATE TABLE IF NOT EXISTS sidebar_conversations (
    id         TEXT PRIMARY KEY,
    owner_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title      TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sidebar_conversations_owner
    ON sidebar_conversations(owner_id, updated_at DESC);

-- run_id 不建外键：messages 与 runs 互相引用，插入顺序是先消息后 run。
CREATE TABLE IF NOT EXISTS sidebar_messages (
    id                BIGSERIAL PRIMARY KEY,
    conversation_id   TEXT NOT NULL REFERENCES sidebar_conversations(id) ON DELETE CASCADE,
    owner_id          BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_message_id TEXT NOT NULL DEFAULT '',
    role              TEXT NOT NULL CHECK (role IN ('user','assistant')),
    content           TEXT NOT NULL DEFAULT '',
    image_ids         JSONB NOT NULL DEFAULT '[]'::jsonb,
    run_id            TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sidebar_messages_conversation
    ON sidebar_messages(conversation_id, id);
-- 同会话 clientMessageId 幂等；assistant 消息没有客户端 ID，用部分索引排除空串。
CREATE UNIQUE INDEX IF NOT EXISTS uq_sidebar_messages_client
    ON sidebar_messages(conversation_id, client_message_id)
    WHERE client_message_id <> '';

CREATE TABLE IF NOT EXISTS sidebar_runs (
    id               TEXT PRIMARY KEY,
    conversation_id  TEXT NOT NULL REFERENCES sidebar_conversations(id) ON DELETE CASCADE,
    owner_id         BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    message_id       BIGINT NOT NULL REFERENCES sidebar_messages(id) ON DELETE CASCADE,
    status           TEXT NOT NULL DEFAULT 'queued'
                       CHECK (status IN ('queued','running','completed','failed','cancelled')),
    target           JSONB NOT NULL,
    base_revision    TEXT NOT NULL DEFAULT '',
    request          JSONB NOT NULL DEFAULT '{}'::jsonb,
    result           JSONB NOT NULL DEFAULT '{}'::jsonb,
    error            TEXT NOT NULL DEFAULT '',
    cancel_requested BOOLEAN NOT NULL DEFAULT false,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 同会话最多一个未终结 run；并发第二轮由部分唯一索引兜底，服务端先返回 409。
CREATE UNIQUE INDEX IF NOT EXISTS uq_sidebar_runs_active
    ON sidebar_runs(conversation_id)
    WHERE status IN ('queued','running');
CREATE INDEX IF NOT EXISTS idx_sidebar_runs_owner
    ON sidebar_runs(owner_id, created_at DESC);

CREATE TABLE IF NOT EXISTS sidebar_events (
    id         BIGSERIAL PRIMARY KEY,
    event_id   TEXT NOT NULL UNIQUE,
    run_id     TEXT NOT NULL REFERENCES sidebar_runs(id) ON DELETE CASCADE,
    seq        BIGINT NOT NULL CHECK (seq >= 1),
    type       TEXT NOT NULL CHECK (type IN
                 ('run_started','text','tool_started','tool_finished','proposal','error','run_finished')),
    payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_sidebar_events_run ON sidebar_events(run_id, seq);

-- 来源由后端工具登记（P2 尚无外部工具，P3 起写入）；字段只能引用本会话真实来源。
CREATE TABLE IF NOT EXISTS sidebar_sources (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES sidebar_conversations(id) ON DELETE CASCADE,
    owner_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    run_id          TEXT REFERENCES sidebar_runs(id) ON DELETE SET NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('web','image','python','text')),
    title           TEXT NOT NULL DEFAULT '',
    url             TEXT NOT NULL DEFAULT '',
    excerpt         TEXT NOT NULL DEFAULT '',
    location        TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sidebar_sources_conversation
    ON sidebar_sources(conversation_id, created_at);

CREATE TABLE IF NOT EXISTS sidebar_proposals (
    id              TEXT PRIMARY KEY,
    run_id          TEXT NOT NULL REFERENCES sidebar_runs(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES sidebar_conversations(id) ON DELETE CASCADE,
    owner_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target          JSONB NOT NULL,
    base_revision   TEXT NOT NULL DEFAULT '',
    fields          JSONB NOT NULL DEFAULT '[]'::jsonb,
    status          TEXT NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending','applied','stale','discarded')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sidebar_proposals_run ON sidebar_proposals(run_id, created_at);
CREATE INDEX IF NOT EXISTS idx_sidebar_proposals_owner
    ON sidebar_proposals(owner_id, created_at DESC);

-- 图片句柄归属会话与 owner；二进制落在 dataDir/sidebar-assistant/<conversation>/，
-- stored_path 只给服务端定位文件，永不出站。
CREATE TABLE IF NOT EXISTS sidebar_images (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES sidebar_conversations(id) ON DELETE CASCADE,
    owner_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mime            TEXT NOT NULL CHECK (mime IN ('image/png','image/jpeg')),
    size_bytes      BIGINT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 8388608),
    width           INTEGER NOT NULL DEFAULT 0 CHECK (width >= 0),
    height          INTEGER NOT NULL DEFAULT 0 CHECK (height >= 0),
    stored_path     TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sidebar_images_conversation
    ON sidebar_images(conversation_id, created_at);

-- =====================================================================
-- Q. Benchmark 技能沉淀提案（2026-12-01，M3）
-- 设计/实施：docs/plans/2026-12-01-benchmark-harness-skill-retro-design.md
-- 只新增提案账本；技能文件写入始终发生在宿主机脚本。
-- =====================================================================
CREATE TABLE IF NOT EXISTS skill_proposals (
    id                    BIGSERIAL PRIMARY KEY,
    owner_id              BIGINT REFERENCES users(id) ON DELETE SET NULL,
    batch_id              BIGINT NOT NULL REFERENCES evaluation_batches(id) ON DELETE CASCADE,
    finding               JSONB NOT NULL DEFAULT '{}'::jsonb,
    skill                 TEXT NOT NULL DEFAULT '',
    patch                 TEXT NOT NULL DEFAULT '',
    status                TEXT NOT NULL DEFAULT 'proposed'
                          CHECK (status IN ('proposed','applied','verified','reverted','rejected')),
    reject_reason         TEXT NOT NULL DEFAULT '',
    verification_batch_id BIGINT REFERENCES evaluation_batches(id) ON DELETE SET NULL,
    applied_at            TIMESTAMPTZ,
    verified_at           TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_skill_proposals_owner ON skill_proposals(owner_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_skill_proposals_batch ON skill_proposals(batch_id);
-- 回写 skills/<skill>/SKILL.md 时的回滚基线：apply 前保存旧正文与写入后的文件
-- 指纹（sha256），revert 时据此精确还原；未 apply 的提案这两列为空。
ALTER TABLE skill_proposals ADD COLUMN IF NOT EXISTS skill_path TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_proposals ADD COLUMN IF NOT EXISTS pre_apply_body TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_proposals ADD COLUMN IF NOT EXISTS applied_body_sha256 TEXT NOT NULL DEFAULT '';

-- P1-4：建批即冻结协作 worker 上限；strategy/role_snapshot/budget 见上方 U1 段。
ALTER TABLE evaluation_batches
    ADD COLUMN IF NOT EXISTS worker_limit INT NOT NULL DEFAULT 0;

-- =====================================================================
-- R. 任务复盘（2026-12-03，T1：运行选择与不可变报告）
-- 设计/实施：docs/plans/2026-12-03-task-retro-skill-evidence.md §T1
--
-- task_retro_evidence_runs 是服务端独占的「普通文档 / 防御质检」证据库。
-- 首版没有可信的生产运行来源，因此没有任何 HTTP 或生产代码写入它；只有
-- db 层的夹具写入函数 SeedDocumentQAEvidenceRun。不要把它接到 tasks /
-- agent_sessions / evaluation_attempts 等解题或进攻账本上。
-- =====================================================================
CREATE TABLE IF NOT EXISTS task_retro_evidence_runs (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    owner_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_kind TEXT NOT NULL DEFAULT 'document_qa' CHECK (source_kind = 'document_qa'),
    status      TEXT NOT NULL CHECK (status IN ('running','succeeded','failed','canceled')),
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at    TIMESTAMPTZ,
    -- 只保存脱敏摘要（计数/结论/短摘录），不保存全量轨迹或请求参数正文。
    summary     JSONB NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT task_retro_evidence_runs_terminal_ended CHECK (
        (status = 'running' AND ended_at IS NULL)
        OR (status <> 'running' AND ended_at IS NOT NULL)
    )
);
CREATE INDEX IF NOT EXISTS idx_task_retro_evidence_runs_task
    ON task_retro_evidence_runs(task_id, owner_id, ended_at DESC);

-- 复盘报告只追加：重新生成写新行（新 id、新 revision），不覆盖旧行。
-- 报告的 selections 冻结运行摘要与指纹；源证据删除/改写只影响读回时的
-- 来源可用性标注，不改报告内容。
CREATE TABLE IF NOT EXISTS task_retro_reports (
    id          BIGSERIAL PRIMARY KEY,
    owner_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    revision    INTEGER NOT NULL CHECK (revision > 0),
    selections  JSONB NOT NULL,
    decisions   JSONB NOT NULL DEFAULT '[]'::jsonb,
    patterns    JSONB NOT NULL DEFAULT '[]'::jsonb,
    candidates  JSONB NOT NULL DEFAULT '[]'::jsonb,
    skill_usage JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (owner_id, revision)
);
CREATE INDEX IF NOT EXISTS idx_task_retro_reports_owner
    ON task_retro_reports(owner_id, id DESC);

CREATE OR REPLACE FUNCTION task_retro_reports_block_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'task_retro_reports 只追加：报告以新 revision 落新行，不能原地改写';
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_task_retro_reports_immutable ON task_retro_reports;
CREATE TRIGGER trg_task_retro_reports_immutable BEFORE UPDATE ON task_retro_reports
    FOR EACH ROW EXECUTE FUNCTION task_retro_reports_block_update();

-- =====================================================================
-- R-续. 任务复盘 T3：只读技能目录与真实调用观测（2026-12-03）
-- 设计/实施：docs/plans/2026-12-03-task-retro-skill-evidence.md §T3
--
-- 与 skill_usage 旧账本并存但不互通：旧表记录调用前的 found，无法反推成功、
-- 版本或覆盖；本段两张表只由夹具写入函数（RecordDocumentQASkillInvocation /
-- RecordDocumentQASkillCoverage）填充，没有 HTTP 写入口。生产采集未接线，
-- 因此生产路径的统计只能是「未观测」，不得把旧账本或模型自报当成本表数据。
--
-- 只存维度（运行、调用 ID、技能、实际装载版本、结果），刻意不存参数、
-- 提示词或轨迹正文。
-- =====================================================================
CREATE TABLE IF NOT EXISTS task_retro_skill_invocations (
    id            BIGSERIAL PRIMARY KEY,
    run_id        BIGINT NOT NULL REFERENCES task_retro_evidence_runs(id) ON DELETE CASCADE,
    task_id       BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    owner_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invocation_id      TEXT NOT NULL CHECK (length(invocation_id) BETWEEN 1 AND 128),
    skill_id      TEXT NOT NULL CHECK (length(skill_id) BETWEEN 1 AND 128),
    skill_revision TEXT NOT NULL CHECK (length(skill_revision) BETWEEN 1 AND 128),
    status        TEXT NOT NULL CHECK (status IN ('succeeded','failed')),
    recorded_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- 同一运行内同一调用 ID 只落一行：重复上报幂等，计数不会翻倍。
    UNIQUE (run_id, invocation_id)
);
CREATE INDEX IF NOT EXISTS idx_task_retro_skill_invocations_task
    ON task_retro_skill_invocations(task_id, owner_id);

-- 采集完成度记录：complete 是唯一能支持「零调用」结论的来源；
-- 缺记录但有事件只能算 partial，两者都没有是 unobserved。
CREATE TABLE IF NOT EXISTS task_retro_skill_coverage (
    run_id      BIGINT PRIMARY KEY REFERENCES task_retro_evidence_runs(id) ON DELETE CASCADE,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    owner_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    coverage    TEXT NOT NULL CHECK (coverage IN ('complete','partial')),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 观测证据只追加：重复上报由唯一约束吸收，已记录的版本与结果不能原地改写。
CREATE OR REPLACE FUNCTION task_retro_skill_invocations_block_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'task_retro_skill_invocations 只追加：调用结果与装载版本记录后冻结';
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_task_retro_skill_invocations_immutable ON task_retro_skill_invocations;
CREATE TRIGGER trg_task_retro_skill_invocations_immutable BEFORE UPDATE ON task_retro_skill_invocations
    FOR EACH ROW EXECUTE FUNCTION task_retro_skill_invocations_block_update();

CREATE OR REPLACE FUNCTION task_retro_skill_coverage_block_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'task_retro_skill_coverage 只追加：完成度记录后冻结';
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_task_retro_skill_coverage_immutable ON task_retro_skill_coverage;
CREATE TRIGGER trg_task_retro_skill_coverage_immutable BEFORE UPDATE ON task_retro_skill_coverage
    FOR EACH ROW EXECUTE FUNCTION task_retro_skill_coverage_block_update();

-- =====================================================================
-- S. 候选 flag 人工平台验证（2026-12-04，writeup 复核）
--
-- 候选 flag 一律 pending，等 owner 自行去平台提交并回填结论；服务端不自动
-- 外部提交，也不以探针通过代替人工结论。flag_enc 由 server 的 platformBox
-- 加密，flag_hmac 只用于去重（同一候选只登记一次）。
-- pending / rejected 期间自动解题保持暂停：终态写入与完成判定都必须先看这张表。
-- =====================================================================
CREATE TABLE IF NOT EXISTS task_flag_reviews (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    owner_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    flag_hmac   TEXT NOT NULL CHECK (length(flag_hmac) = 64),
    flag_enc    TEXT NOT NULL CHECK (flag_enc <> ''),
    source      TEXT NOT NULL CHECK (source IN ('submit_flag','manual_probe','agenthub_dispatch','worker_finding','activity_capture')),
    activity_id BIGINT REFERENCES activity(id) ON DELETE SET NULL,
    state       TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','accepted','rejected')),
    feedback    TEXT NOT NULL DEFAULT '',
    reviewed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at TIMESTAMPTZ,
    CONSTRAINT task_flag_reviews_reviewed CHECK (
        (state = 'pending' AND reviewed_at IS NULL)
        OR (state <> 'pending' AND reviewed_at IS NOT NULL)
    ),
    -- 同一候选只登记一次：历史日志回放与重复上报幂等，已拒绝的旧候选不会被重新激活。
    UNIQUE (task_id, flag_hmac)
);
-- 同一题同一时刻只允许一个待验证候选：人一次只验一个，新候选必须等前一个结论。
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_flag_reviews_pending
    ON task_flag_reviews(task_id) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS idx_task_flag_reviews_task
    ON task_flag_reviews(task_id, id DESC);

-- 复核审计只追加：登记/通过/拒绝各一行，记录操作者与结论；不改写历史。
CREATE TABLE IF NOT EXISTS task_flag_review_events (
    id         BIGSERIAL PRIMARY KEY,
    review_id  BIGINT NOT NULL REFERENCES task_flag_reviews(id) ON DELETE CASCADE,
    task_id    BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    actor_id   BIGINT REFERENCES users(id) ON DELETE SET NULL,
    event      TEXT NOT NULL CHECK (event IN ('registered','accepted','rejected')),
    detail     JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_flag_review_events_task
    ON task_flag_review_events(task_id, id DESC);

-- 无人评测题单快照：平台 GET /openapi/v1/challenges 每次成功拉取覆盖一次；
-- 平台失败（含 409）时 /benchmark/status 回退这份快照并标 stale，不再丢成空列表。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS benchmark_snapshot JSONB;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS benchmark_snapshot_at TIMESTAMPTZ;

-- 任务工作区索引：可重建的派生数据，按 task_id 独立保留。
-- 刻意不进 task_archives 的快照表清单与 insertArchiveRows 白名单：
-- 归档会把任务冷存（软删），索引必须留下来供赛后审计。
CREATE TABLE IF NOT EXISTS task_workspace_index (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    rel_path    TEXT NOT NULL,
    size_bytes  BIGINT NOT NULL DEFAULT 0,
    sha256      TEXT NOT NULL DEFAULT '',
    mtime       TIMESTAMPTZ NOT NULL DEFAULT now(),
    kind        TEXT NOT NULL DEFAULT 'file',
    intent_id   BIGINT NOT NULL DEFAULT 0,
    unique_code TEXT NOT NULL DEFAULT '',
    purpose     TEXT NOT NULL DEFAULT '',
    sensitive   BOOLEAN NOT NULL DEFAULT false,
    source      TEXT NOT NULL DEFAULT 'scan' CHECK (source IN ('scan','agent')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, rel_path)
);
CREATE INDEX IF NOT EXISTS idx_task_workspace_index_task
    ON task_workspace_index(task_id, mtime DESC);

-- flag 候选池快照：文件仍是 agent 共享黑板，这里只留一份可跨归档查询的副本。
CREATE TABLE IF NOT EXISTS task_flag_pool_snapshots (
    task_id    BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 任务级只读运行审计（计划 2026-12-11-task-audit-agent）。
-- 从已提交 activity 做白名单投影：只落规则/原因枚举、计数、服务端证据编号与
-- 覆盖状态；不含命令、工具输出、文件、凭据、flag 或题目正文。
-- evidence_id 是同一任务内的稳定身份，(task_id, evidence_id) 唯一，重复扫描只
-- 更新计数/时间，配合有界回看覆盖 PG 序列的迟提交。
CREATE TABLE IF NOT EXISTS task_runtime_audit (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    evidence_id     TEXT NOT NULL,
    rule_version    TEXT NOT NULL,
    rule_id         TEXT NOT NULL CHECK (rule_id IN
                      ('tool_failure','permission_block','run_interrupted','high_call_volume','observation_gap')),
    reason          TEXT NOT NULL CHECK (reason IN
                      ('tool_error','platform_block','run_error','call_volume_hint','coverage_truncated')),
    count           INTEGER NOT NULL DEFAULT 1 CHECK (count >= 0),
    coverage        TEXT NOT NULL DEFAULT 'unknown' CHECK (coverage IN ('complete','partial','unknown')),
    source_event_id BIGINT NOT NULL DEFAULT 0,
    window_min_id   BIGINT NOT NULL DEFAULT 0,
    window_max_id   BIGINT NOT NULL DEFAULT 0,
    window_size     INTEGER NOT NULL DEFAULT 0,
    window_digest   TEXT NOT NULL DEFAULT '',
    model_rank      INTEGER NOT NULL DEFAULT 0,
    model_selected  BOOLEAN NOT NULL DEFAULT false,
    first_seen_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, evidence_id)
);
CREATE INDEX IF NOT EXISTS idx_task_runtime_audit_task
    ON task_runtime_audit(task_id, rule_id, id);

-- 每任务的扫描水位/覆盖/最近一次模型整理状态。coverage 显式区分「窗口完整」与
-- 「有界回看被截断」，后者不得当作零事件。
CREATE TABLE IF NOT EXISTS task_runtime_audit_state (
    task_id           BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    last_processed_at TIMESTAMPTZ,
    scanned_max_id    BIGINT NOT NULL DEFAULT 0,
    covered_from_id   BIGINT NOT NULL DEFAULT 0,
    activity_total    INTEGER NOT NULL DEFAULT 0,
    coverage          TEXT NOT NULL DEFAULT 'unknown' CHECK (coverage IN ('complete','partial','unknown')),
    last_model_status TEXT NOT NULL DEFAULT '',
    window_min_id     BIGINT NOT NULL DEFAULT 0,
    window_max_id     BIGINT NOT NULL DEFAULT 0,
    window_size       INTEGER NOT NULL DEFAULT 0,
    window_digest     TEXT NOT NULL DEFAULT '',
    generation        BIGINT NOT NULL DEFAULT 0,
    task_status       TEXT NOT NULL DEFAULT '',
    task_paused       BOOLEAN NOT NULL DEFAULT false,
    rule_version      TEXT NOT NULL DEFAULT '',
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 第一轮修复：为已存在的库补列（保持幂等；只加不删）。
ALTER TABLE task_runtime_audit       ADD COLUMN IF NOT EXISTS window_min_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit       ADD COLUMN IF NOT EXISTS window_max_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit       ADD COLUMN IF NOT EXISTS window_size   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit       ADD COLUMN IF NOT EXISTS window_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS window_min_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS window_max_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS window_size   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS window_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS generation    BIGINT NOT NULL DEFAULT 0;
-- 第二轮修复：读侧比较陈旧时隙所需的状态字段（只加不删）。
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS task_status   TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS task_paused   BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE task_runtime_audit_state ADD COLUMN IF NOT EXISTS rule_version  TEXT NOT NULL DEFAULT '';

-- 每任务终身的模型整理预算；原子预留、跨重启持久化。
CREATE TABLE IF NOT EXISTS task_runtime_audit_budget (
    task_id          BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    model_calls_used INTEGER NOT NULL DEFAULT 0 CHECK (model_calls_used >= 0),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 任务运行复盘（计划 2026-12-11-task-retro-center，6A）。
-- 证据只来自 task_runtime_audit ledger 的白名单投影，不存命令/输出/题面/凭据。
-- 报告不可变：同一 owner 内 (task_id, evidence_digest) 唯一，重复或并发创建复用
-- 同一行；证据内容、任务状态、覆盖率、规则版本或扫描窗口身份变化 → 新版本
-- 报告。唯一性按 owner 隔离：任务换归属后，B 对同一快照生成自己的报告，
-- 不复用 A 的 ID。
CREATE TABLE IF NOT EXISTS task_runtime_retro_reports (
    id               BIGSERIAL PRIMARY KEY,
    task_id          BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    owner_id         BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    task_status      TEXT NOT NULL CHECK (task_status IN
                       ('created','running','paused','done','failed','timeout')),
    evidence_state   TEXT NOT NULL CHECK (evidence_state IN ('available','insufficient')),
    evidence_version TEXT NOT NULL,
    evidence_digest  TEXT NOT NULL,
    coverage         TEXT NOT NULL DEFAULT 'unknown' CHECK (coverage IN ('complete','partial','unknown')),
    window_min_id    BIGINT NOT NULL DEFAULT 0,
    window_max_id    BIGINT NOT NULL DEFAULT 0,
    window_size      INTEGER NOT NULL DEFAULT 0,
    window_digest    TEXT NOT NULL DEFAULT '',
    evidence         JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_runtime_retro_reports_owner
    ON task_runtime_retro_reports(owner_id, created_at DESC, id DESC);

-- 快照冻结的扫描窗口身份（来自同一 ledger/state 查询的稳定窗口字段）。
-- 旧库补列；唯一键从 (task_id, evidence_digest) 迁到按 owner 隔离。
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS window_min_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS window_max_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS window_size   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS window_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runtime_retro_reports
    DROP CONSTRAINT IF EXISTS task_runtime_retro_reports_task_id_evidence_digest_key;
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_runtime_retro_reports_owner_snapshot
    ON task_runtime_retro_reports(owner_id, task_id, evidence_digest);

-- P3 异步 LLM Judge 复盘（docs/plans/2026-12-14-retro-judge-skills-regression.md）。
-- 这几列只描述「对这份不可变快照的 AI 复盘」：不改写 evidence / recommendations，
-- 提案一律停在待人工采纳态（judge_decisions 记采纳/忽略），绝不自动改生产知识库。
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS judge_status    TEXT NOT NULL DEFAULT 'none';
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS judge_error     TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS judge_payload   JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS judge_decisions JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE task_runtime_retro_reports ADD COLUMN IF NOT EXISTS judge_updated_at TIMESTAMPTZ;
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'ck_task_runtime_retro_judge_status'
    ) THEN
        ALTER TABLE task_runtime_retro_reports
            ADD CONSTRAINT ck_task_runtime_retro_judge_status
            CHECK (judge_status IN ('none','queued','running','done','failed'));
    END IF;
END $$;

-- 人工采纳/验证标注与原报告分表：只更新这里的两个状态列，快照内容不改写。
-- CHECK 兜底「必须先采纳才能验证」；取消采纳由条件更新重置验证状态。
CREATE TABLE IF NOT EXISTS task_runtime_retro_recommendations (
    id                 BIGSERIAL PRIMARY KEY,
    report_id          BIGINT NOT NULL REFERENCES task_runtime_retro_reports(id) ON DELETE CASCADE,
    rec_key            TEXT NOT NULL,
    title              TEXT NOT NULL DEFAULT '',
    action             TEXT NOT NULL DEFAULT '',
    verification       TEXT NOT NULL DEFAULT '',
    adoption_state     TEXT NOT NULL DEFAULT 'pending'
                         CHECK (adoption_state IN ('pending','adopted','rejected')),
    verification_state TEXT NOT NULL DEFAULT 'unverified'
                         CHECK (verification_state IN ('unverified','verified','failed')),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (report_id, rec_key),
    CHECK (verification_state = 'unverified' OR adoption_state = 'adopted')
);
-- =====================================================================
-- R. 长亭 Cyber Arena participant 接入（2026-12-10，计划 §3.4 / §4）
--
-- attempt 是比赛级会话（平台配额按 attempt 计），一次 attempt 服务多个任务；
-- 任务只通过题卡 arena 段引用 attempt_db_id，不复制 attempt 行。
-- access_raw 只存端点与类型：WireGuard 私钥 / SOCKS5 密码永不入库
-- （约束在 DB 层兜底，写入方仍必须先脱敏）。
-- =====================================================================
CREATE TABLE IF NOT EXISTS arena_participants (
    id             BIGSERIAL PRIMARY KEY,
    account_id     BIGINT NOT NULL REFERENCES platform_accounts(id) ON DELETE CASCADE,
    competition_id TEXT NOT NULL,
    participant_id TEXT NOT NULL,
    name           TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- participant 是 per-competition 的：同账号同比赛只缓存一行（register 幂等）。
    UNIQUE (account_id, competition_id)
);
DROP TRIGGER IF EXISTS trg_arena_participants_upd ON arena_participants;
CREATE TRIGGER trg_arena_participants_upd BEFORE UPDATE ON arena_participants
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS arena_attempts (
    id               BIGSERIAL PRIMARY KEY,
    account_id       BIGINT NOT NULL REFERENCES platform_accounts(id) ON DELETE CASCADE,
    competition_id   TEXT NOT NULL,
    participant_id   TEXT NOT NULL DEFAULT '',
    attempt_ref      TEXT NOT NULL,          -- 平台 attempt 标识
    mode             TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','closed')),
    expires_at       TIMESTAMPTZ,
    -- 已脱敏的 access（WireGuard/SOCKS5 端点，不含私钥/密码）。
    access_raw       JSONB NOT NULL DEFAULT '{}'::jsonb,
    solver_token_ref TEXT NOT NULL DEFAULT '', -- 凭据引用（file:/env:），token 正文只在运行期注入
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at        TIMESTAMPTZ,
    -- 脱敏兜底：任何以 private_key / preshared_key / password 为键的写入直接拒绝。
    CONSTRAINT arena_attempts_access_raw_redacted CHECK (
        access_raw::text !~ '"(private_key|preshared_key|password)"[[:space:]]*:'
    ),
    -- 终态与关闭时间必须同时成立，避免「closed 但没有 closed_at」的中间态。
    CONSTRAINT arena_attempts_closed_consistent CHECK (
        (status = 'active' AND closed_at IS NULL) OR (status = 'closed' AND closed_at IS NOT NULL)
    ),
    UNIQUE (account_id, competition_id, attempt_ref)
);
CREATE INDEX IF NOT EXISTS idx_arena_attempts_account
    ON arena_attempts(account_id, id DESC);

-- Arena 评测批次（计划 §3.6）：runtime_kind='arena' 的批次绑定平台 attempt，
-- 整场 report 归一后落在同一行，与 TSecBench 批次共用指标读接口。
-- 列只对 arena 批次有意义；ADD COLUMN IF NOT EXISTS 保证「重启即迁移」幂等。
ALTER TABLE evaluation_batches ADD COLUMN IF NOT EXISTS arena_attempt_id BIGINT
    REFERENCES arena_attempts(id) ON DELETE SET NULL;
ALTER TABLE evaluation_batches ADD COLUMN IF NOT EXISTS arena_report JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_evaluation_batches_arena_attempt
    ON evaluation_batches(arena_attempt_id) WHERE arena_attempt_id IS NOT NULL;

-- 平台 attempt 响应声明的靶场地址进 task_scope（计划 §4）：行带 source='arena-attempt'
-- 与 attempt_id，attempt close / 一键收回时按 attempt_id 删除。
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS attempt_id BIGINT;
-- source CHECK 只在存量定义缺少 arena-attempt 时才重建：每次启动无条件 DROP/ADD
-- 会对存量 task_scope 重新校验并持锁扫描，重放也不再是幂等的「无操作」。
DO $$
DECLARE cdef text;
BEGIN
    SELECT pg_get_constraintdef(c.oid) INTO cdef
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
      JOIN pg_namespace n ON n.oid = t.relnamespace
     WHERE n.nspname = current_schema() AND t.relname = 'task_scope'
       AND c.conname = 'task_scope_source_check';
    IF cdef IS NULL OR position('arena-attempt' in cdef) = 0 THEN
        ALTER TABLE task_scope DROP CONSTRAINT IF EXISTS task_scope_source_check;
        ALTER TABLE task_scope ADD CONSTRAINT task_scope_source_check
            CHECK (source IN ('auto','agent','manual','arena-attempt'));
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_ts_attempt
    ON task_scope(attempt_id) WHERE attempt_id IS NOT NULL;

-- =====================================================================
-- S. Arena 网络通道（2026-12-10，Task 8）
--
-- access 下发的 SOCKS5 / WireGuard 通道按 attempt 登记一行。凭据正文
-- （SOCKS5 口令、WireGuard 私钥）只进 secrets/ 下 gitignored 的临时文件，
-- 表里只有端点与文件名引用；attempt close 时与平台声明范围一并收回。
-- WireGuard 通道复用 vpn_connections 行承载 sidecar，行上带 arena_attempt_id
-- 以示它是 attempt 专属的一次性通道（ephemeral=true，不进通用生命周期循环）。
-- =====================================================================
CREATE TABLE IF NOT EXISTS arena_channels (
    id                BIGSERIAL PRIMARY KEY,
    attempt_id        BIGINT NOT NULL REFERENCES arena_attempts(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL CHECK (kind IN ('socks5','wireguard')),
    endpoint          TEXT NOT NULL DEFAULT '',
    secret_ref        TEXT NOT NULL DEFAULT '',
    vpn_connection_id BIGINT REFERENCES vpn_connections(id) ON DELETE SET NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- 引用只能是 secrets 目录内的裸文件名：拒绝绝对路径与 .. 越目录读取。
    CONSTRAINT arena_channels_secret_ref_bare CHECK (secret_ref !~ '[/\\]' AND position('..' in secret_ref) = 0),
    UNIQUE (attempt_id, kind)
);

ALTER TABLE vpn_connections ADD COLUMN IF NOT EXISTS arena_attempt_id BIGINT
    REFERENCES arena_attempts(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_vpn_connections_arena_attempt
    ON vpn_connections(arena_attempt_id) WHERE arena_attempt_id IS NOT NULL;
-- 原有 account_id UNIQUE 表达「每个平台账号一条长期连接」；Arena 临时通道按
-- attempt 计数，同账号可有多条。唯一性收窄为「非 arena 行仍按账号唯一、arena
-- 行按 attempt 唯一」，两段都用部分唯一索引兜住。
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'vpn_connections'::regclass
                  AND conname = 'vpn_connections_account_id_key') THEN
        ALTER TABLE vpn_connections DROP CONSTRAINT vpn_connections_account_id_key;
    END IF;
END $$;
CREATE UNIQUE INDEX IF NOT EXISTS uq_vpn_connections_account_singleton
    ON vpn_connections(account_id) WHERE arena_attempt_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_vpn_connections_arena_attempt
    ON vpn_connections(arena_attempt_id) WHERE arena_attempt_id IS NOT NULL;

-- Read-only study reporting. A running interval belongs to one intent.
-- Old intents have no start evidence and remain unknown, even if resumed.
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS study_run_since TIMESTAMPTZ;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS study_run_ms BIGINT;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS study_has_run BOOLEAN;
CREATE OR REPLACE FUNCTION record_study_interval() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE stamp TIMESTAMPTZ := clock_timestamp();
BEGIN
    IF NEW.kind <> 'intent' THEN RETURN NEW; END IF;
    IF TG_OP = 'INSERT' THEN
        NEW.study_run_ms := 0;
        NEW.study_has_run := NEW.state = 'running';
        IF NEW.state = 'running' THEN NEW.study_run_since := stamp; END IF;
    ELSIF OLD.state IS DISTINCT FROM NEW.state THEN
        IF NEW.state = 'running' THEN
            NEW.study_has_run := true;
            NEW.study_run_since := stamp;
        ELSIF OLD.state = 'running' THEN
            NEW.study_run_ms := CASE WHEN stamp >= OLD.study_run_since
                THEN OLD.study_run_ms + floor(extract(epoch FROM stamp - OLD.study_run_since)*1000)::bigint END;
            NEW.study_run_since := NULL;
        END IF;
    END IF;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS trg_study_interval ON exploration_nodes;
CREATE TRIGGER trg_study_interval BEFORE INSERT OR UPDATE OF state ON exploration_nodes
    FOR EACH ROW EXECUTE FUNCTION record_study_interval();

-- Private, inert text only. Never a source of agent instructions or published KB.
CREATE TABLE IF NOT EXISTS retro_study_materials (
    id BIGSERIAL PRIMARY KEY,
    owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    report_id BIGINT NOT NULL REFERENCES task_runtime_retro_reports(id) ON DELETE CASCADE,
    proposal_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('concept','skill')),
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    revision TEXT NOT NULL,
    reviewed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(report_id,proposal_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_study_material_title
    ON retro_study_materials(owner_id,kind,lower(title));

-- Personal study records are separate from task execution and platform scores.
CREATE TABLE IF NOT EXISTS study_records (
    owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL DEFAULT 1,
    settings JSONB NOT NULL DEFAULT '{}',
    baseline JSONB,
    frozen JSONB,
    frozen_at TIMESTAMPTZ,
    archived BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY(owner_id,task_id),
    CHECK ((frozen IS NULL) = (frozen_at IS NULL)),
    CHECK (NOT archived OR frozen IS NOT NULL)
);
CREATE TABLE IF NOT EXISTS study_issues (
    id BIGSERIAL PRIMARY KEY,
    owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    report_id BIGINT REFERENCES task_runtime_retro_reports(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL DEFAULT 1,
    content JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS study_issues_owner ON study_issues(owner_id,task_id);
