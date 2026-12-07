---
title: Benchmark Harness 与技能自动沉淀实施计划
type: plan
status: planned
owner: agent
created: 2026-12-01
updated: 2026-12-01
canonical: docs/plans/2026-12-01-benchmark-harness-skill-retro-impl.md
related:
  - docs/plans/2026-12-01-benchmark-harness-skill-retro-design.md
  - AGENTS.md
  - .context/PROJECT_STATE.md
---

# Benchmark Harness 与技能自动沉淀实施计划

> **For agentic workers:** 按 P0→P6 顺序执行；每个 Task 以「测试 → 实现 → 验证」闭环，未经 P0 盘点不得写产品代码。复选框表示步骤，不表示已完成。设计唯一 owner 是同目录 `-design.md`；本文件只拥有任务拆分、接口接线与验收命令。

**Goal:** 在独立验收栈上跑可重复的固定题集评测，产出解题率/token/耗时/失败原因与两组批次对比；批次完成后由独立评审 agent 产出技能补丁，门禁通过后自动写入 `skills/`，按 holdout 验证决定保留或回滚。

**Architecture:** 复用现有 `evaluation_*` 三表与调度；服务端只加只读指标/对比、retro 评审与提案审计；宿主侧 Node 脚本负责语料、跑批、补丁应用、备份回滚与验证批次编排。技能热加载依赖每次工具装配重新 `skill.LoadDir`。

**Tech Stack:** Go 1.26.3、PostgreSQL 幂等迁移、Next.js 16/React 19 静态导出、Node 内置 `node:test`、现有 LLM provider（`providerForProfile`）与 `run_model_calls`/`llm_usage` 账本。

**Spec:** [2026-12-01-benchmark-harness-skill-retro-design.md](2026-12-01-benchmark-harness-skill-retro-design.md)。设计稿已于 2026-12-01 由用户确认；其中两处实施修订已在设计稿内标注：接口前缀统一为 `/api/ctf/evaluations/*`；reviewer 成本走既有 `llm_usage`/`llm_record`，不改 `run_model_calls`。

## Global Constraints

- 不重构解题 planner/worker、平台网关、执行器账本或通用 ChatAgent；不动 ScopeGuard 与探针裁决。
- 首版语料只收：solve 模式 + 自动验证 + 非平台在线题 + 回环/无 host + 仅 flag 探针 + ≥1 checkpoint。
- 服务端不写 `skills/`；技能文件只由宿主机脚本改，`start.sh` 的 `:ro` 挂载保持不变。
- 补丁仅追加：≤20 行、≤2000 字节、不改 frontmatter、不新建技能、不删内容。
- 不自动 commit/push；应用前必须有备份与 sha256，回滚必须核对 sha。
- reviewer 与解题 profile 必须不同且解题 profile 可确定；否则 fail-closed 拒绝评审。M3 首版 retro 以 `planner_worker` 批次为主，`direct_cli` 需任务侧存在 active/llm profile 才能评审。
- 新接口全部 owner 限定；不存在与跨 owner 一律 404。
- 真实批次/起独立栈/付费模型逐次授权；本计划只在 P6 请求用户授权后执行。
- 测试库必须独立（`ctftutor_test_clean` 等），不可达时用例 skip，全 skip 不算通过。
- 只改本计划列出的文件；`git status` 中他人未提交改动不 reset/stash/覆盖。

## 0. 文档地图与执行准备（P0，不写产品代码）

- [ ] 读根 AGENTS.md、本计划与设计稿、`.context/PROJECT_STATE.md`、`docs/architecture.md` 相关行。
- [ ] `git status` + `git log -3` 记录基线 SHA 与脏文件清单；确认与 P1 白名单（`db/schema.sql`、新文件）无冲突。有冲突时先与用户协调基线或切独立工作树。
- [ ] 确认开发/验收栈归属：`docker ps`、端口 9787/9788/5174、Postgres 实例；本轮不重启不覆盖。
- [ ] 确认测试库：`psql $CTF_PG_DSN -c 'select current_database()'`，库名须含 `test`/`e2e`（`db/testDSN` 规则）。
- [ ] 记录前端命令：`npm --prefix web run check`（biome）、`cd web && npx tsc --noEmit`、`npm --prefix web run build:static`。
- [ ] 只读盘点以下现状并记录行号：`server/evaluation.go` 路由表、`db/evaluation.go` 的 `EvaluationBatch` 缺 `strategy` 字段、`server/assembly.go:41` 热加载、`server/diagnosis_review.go` 校验模式、`settings` 读写。
- [ ] 将本计划登记到 `docs/index.md`（实施计划行），并核对 `git check-ignore -v` 不忽略新文件。

**P0 通过判据**：基线 SHA、脏文件清单、测试库名、端口归属、命令清单五项齐全；无未解释的冲突。

## 1. 冻结合同（后续 Task 不得改名）

### 1.1 HTTP 接口（均 owner 限定）

| 方法/路径 | 请求 | 响应 |
|---|---|---|
| `POST /api/ctf/evaluations/preflight` | `{"task_ids":[int64]}`（≤50） | `{"items":[{"task_id":int64,"ok":bool,"reason":string}]}` |
| `GET /api/ctf/evaluations/{id}/metrics` | — | `EvaluationMetricsDTO`（§1.2） |
| `GET /api/ctf/evaluations/compare?base=&cand=` | query int64 | `CompareDTO`（§1.2） |
| `POST /api/ctf/evaluations/{id}/retro` | 空体或 `{"request_id":""}` | `{"proposals":[SkillProposalDTO],"rejected":[{"pattern":string,"reason":string}]}` |
| `GET /api/ctf/skill-proposals?batch_id=` | — | `{"items":[SkillProposalDTO]}` |
| `POST /api/ctf/skill-proposals/{id}/state` | `{"status":"applied|verified|reverted|rejected","reason":"","verification_batch_id":0}` | `{"ok":true}` |

错误一律 `{"error": string}`；跨 owner 与不存在统一 404。

### 1.2 Go 类型（`db/evaluation_metrics.go` / `db/skill_proposals.go`）

```go
type EvaluationMetrics struct {
    BatchID     int64
    Strategy    string
    TokenStatus string // "ledger" | "unavailable"
    Items       []EvaluationItemMetrics
    Totals      EvaluationMetricsTotals
}
type EvaluationItemMetrics struct {
    ItemID              int64
    SourceTaskID        *int64
    Name                string
    Status              string
    Attempts            int
    WallMS              int64
    InputTokens         *int64 // direct_cli 为 nil
    OutputTokens        *int64
    FailureReasons      map[string]int
}
type EvaluationMetricsTotals struct {
    Items, Passed int
    WallMS        int64
    InputTokens   *int64
    OutputTokens  *int64
    ItemsByStatus map[string]int
}

type SkillProposal struct {
    ID                  int64           `json:"id"`
    OwnerID             *int64          `json:"owner_id"`
    BatchID             int64           `json:"batch_id"`
    Finding             json.RawMessage `json:"finding"`
    Skill               string          `json:"skill"`
    Patch               string          `json:"patch"`
    Status              string          `json:"status"`
    RejectReason        string          `json:"reject_reason"`
    VerificationBatchID *int64          `json:"verification_batch_id"`
    AppliedAt           *time.Time      `json:"applied_at"`
    VerifiedAt          *time.Time      `json:"verified_at"`
    CreatedAt           time.Time       `json:"created_at"`
}
```

### 1.3 脚本 CLI 与退出码

- `node scripts/eval-corpus.mjs --base-url URL --username U --password-env CTF_EVAL_PASSWORD --task-ids 1,2,3 --holdout 0.25 --out data/eval/corpus.json`
- `node scripts/eval-bench.mjs run --base-url URL --username U --password-env CTF_EVAL_PASSWORD --corpus data/eval/corpus.json --connection-id N --strategy planner_worker --timeout-minutes 90 --out data/eval/reports/<ts>/`
- `node scripts/eval-bench.mjs run … --auto-retro --skill-root ./skills`（M3 编排）
- 退出码：`0` 通过；`1` 运行错误；`2` 门禁拒绝（未应用任何改动）；`3` 验证回归已自动回滚。

### 1.4 文件职责

| 文件 | 职责 |
|---|---|
| `db/schema.sql`（追加 Q 段） | `skill_proposals` 表 |
| `db/skill_proposals.go` / `_test.go` | 提案 CRUD 与状态机 |
| `db/evaluation_metrics.go` / `_test.go` | 指标聚合；`EvaluationBatch` 补 `Strategy` |
| `server/evaluation_metrics_api.go` / `_test.go` | preflight、metrics、compare 路由 |
| `server/retro.go` / `_test.go` | 评审输入组装与 reviewer 调用 |
| `server/retro_gates.go` / `_test.go` | 纯函数门禁 |
| `server/skill_proposals_api.go` / `_test.go` | retro 与提案路由 |
| `scripts/eval-corpus.mjs` / `.test.mjs` | 语料校验与落盘 |
| `scripts/eval-bench.mjs` / `.test.mjs` | 跑批、报告、M3 编排 |
| `scripts/skill-apply.mjs` / `.test.mjs` | 备份、追加、回滚 |
| `web/.../evaluations/*`、`web/src/lib/api.ts` | 指标表与对比视图 |

## 2. P1：数据与指标层

### Task P1-1：`skill_proposals` 表与状态机

**Files:** Modify `db/schema.sql`（文件末尾追加）；Create `db/skill_proposals.go`、`db/skill_proposals_test.go`。

**Interfaces:**
- Consumes: 现有 `users`、`evaluation_batches` 外键；测试复用 `db/evaluation_test.go` 的 `seedEvalBatch`/`dropEvalBatch`。
- Produces: `CreateSkillProposal(ownerID, batchID int64, finding json.RawMessage, skill, patch string) (int64, error)`、`ListSkillProposals(ownerID int64, batchID *int64) ([]SkillProposal, error)`、`SkillProposalByID(id int64) (*SkillProposal, error)`、`SetSkillProposalState(id int64, status, reason string, verificationBatchID *int64) (bool, error)`。

- [ ] **Step 1: 写 schema**

```sql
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
```

- [ ] **Step 2: 写失败测试**（`db/skill_proposals_test.go`）

```go
package db

import "testing"

func TestSkillProposalLifecycle(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('sp-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	batchID := seedEvalBatch(t, d, "completed", 1, 1)
	defer dropEvalBatch(t, d, batchID)

	id, err := d.CreateSkillProposal(ownerID, batchID, []byte(`{"pattern":"上传题未确认解析"}`), "ctf-web", "- 先确认写入目录可执行。")
	if err != nil || id == 0 {
		t.Fatalf("CreateSkillProposal = %d, %v", id, err)
	}
	list, err := d.ListSkillProposals(ownerID, &batchID)
	if err != nil || len(list) != 1 || list[0].Status != "proposed" {
		t.Fatalf("列表异常: %+v, %v", list, err)
	}
	if ok, err := d.SetSkillProposalState(id, "verified", "", nil); err != nil || ok {
		t.Fatalf("proposed→verified 应被拒绝, got %v, %v", ok, err)
	}
	if ok, err := d.SetSkillProposalState(id, "applied", "", nil); err != nil || !ok {
		t.Fatalf("proposed→applied 失败: %v, %v", ok, err)
	}
	if ok, err := d.SetSkillProposalState(id, "reverted", "holdout 回归", nil); err != nil || !ok {
		t.Fatalf("applied→reverted 失败: %v, %v", ok, err)
	}
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `CTF_PG_DSN=postgres://…/ctftutor_test_clean go test ./db/ -run TestSkillProposalLifecycle -v`
Expected: 编译失败（方法未定义）。

- [ ] **Step 4: 最小实现**

```go
package db

import (
	"encoding/json"
	"time"
)

type SkillProposal struct {
	ID                  int64           `json:"id"`
	OwnerID             *int64          `json:"owner_id"`
	BatchID             int64           `json:"batch_id"`
	Finding             json.RawMessage `json:"finding"`
	Skill               string          `json:"skill"`
	Patch               string          `json:"patch"`
	Status              string          `json:"status"`
	RejectReason        string          `json:"reject_reason"`
	VerificationBatchID *int64          `json:"verification_batch_id"`
	AppliedAt           *time.Time      `json:"applied_at"`
	VerifiedAt          *time.Time      `json:"verified_at"`
	CreatedAt           time.Time       `json:"created_at"`
}

var skillProposalTransitions = map[string]map[string]bool{
	"proposed": {"applied": true, "rejected": true},
	"applied":  {"verified": true, "reverted": true},
}

func (d *DB) CreateSkillProposal(ownerID, batchID int64, finding json.RawMessage, skill, patch string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO skill_proposals(owner_id,batch_id,finding,skill,patch)
		VALUES (NULLIF($1,0),$2,$3,$4,$5) RETURNING id`, ownerID, batchID, finding, skill, patch).Scan(&id)
	return id, err
}

func (d *DB) ListSkillProposals(ownerID int64, batchID *int64) ([]SkillProposal, error) {
	q := `SELECT id,owner_id,batch_id,finding,skill,patch,status,reject_reason,
		verification_batch_id,applied_at,verified_at,created_at FROM skill_proposals WHERE owner_id=$1`
	args := []any{ownerID}
	if batchID != nil {
		q += ` AND batch_id=$2`
		args = append(args, *batchID)
	}
	rows, err := d.Query(q+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillProposal{}
	for rows.Next() {
		var p SkillProposal
		if err := rows.Scan(&p.ID, &p.OwnerID, &p.BatchID, &p.Finding, &p.Skill, &p.Patch,
			&p.Status, &p.RejectReason, &p.VerificationBatchID, &p.AppliedAt, &p.VerifiedAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetSkillProposalState 只允许相邻合法迁移；不匹配返回 (false,nil)。
func (d *DB) SetSkillProposalState(id int64, status, reason string, verificationBatchID *int64) (bool, error) {
	var cur string
	if err := d.QueryRow(`SELECT status FROM skill_proposals WHERE id=$1`, id).Scan(&cur); err != nil {
		return false, nil // 存在性由调用方先行判定
	}
	if !skillProposalTransitions[cur][status] {
		return false, nil
	}
	var vb any // 直接传 (*int64)(nil) 会被驱动拒绝，nil 时传 untyped nil
	if verificationBatchID != nil {
		vb = *verificationBatchID
	}
	res, err := d.Exec(`UPDATE skill_proposals SET status=$2, reject_reason=$3,
		verification_batch_id=COALESCE($4,verification_batch_id),
		applied_at=CASE WHEN $2='applied' THEN now() ELSE applied_at END,
		verified_at=CASE WHEN $2 IN ('verified','reverted') THEN now() ELSE verified_at END
		WHERE id=$1 AND status=$5`, id, status, reason, vb, cur)
	if err != nil { return false, err }
	n, _ := res.RowsAffected()
	return n == 1, nil
}
```

- [ ] **Step 5: 跑测试 + 幂等重启验证**

Run: `CTF_PG_DSN=… go test ./db/ -run TestSkillProposalLifecycle -v && psql $CTF_PG_DSN -c 'select count(*) from skill_proposals'`
Expected: PASS；重复跑不报表已存在。

### Task P1-2：指标聚合与 `EvaluationBatch.Strategy`

**Files:** Create `db/evaluation_metrics.go`、`db/evaluation_metrics_test.go`；Modify `db/evaluation.go`（`EvaluationBatch` 加字段、两处 SELECT/Scan 补 `strategy`）。

**Interfaces:**
- Consumes: `evaluation_items/attempts`、`agent_sessions`、`run_model_calls`（`usage` 键：`input_tokens`/`output_tokens`）。
- Produces: `func (d *DB) EvaluationMetrics(batchID int64) (*EvaluationMetrics, error)`。

- [ ] **Step 1: 失败测试**

```go
func TestEvaluationMetricsLedger(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	batchID := seedEvalBatch(t, d, "running", 1, 2)
	defer dropEvalBatch(t, d, batchID)
	if _, err := d.Exec(`UPDATE evaluation_batches SET strategy='planner_worker', status='completed' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	var connID, sessID int64
	if err := d.QueryRow(`INSERT INTO agent_connections(label,adapter_kind) VALUES ('metrics-'||$1,'claude-cli') RETURNING id`,
		uniqueSuffix()).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO agent_sessions(connection_id,kind,status) VALUES ($1,'cli','done') RETURNING id`,
		connID).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	items, err := d.ListBatchItems(batchID)
	if err != nil || len(items) != 2 {
		t.Fatalf("题项: %v %d", err, len(items))
	}
	if _, err := d.Exec(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,session_id,status,terminal_reason,started_at,ended_at)
		VALUES ($1,$2,1,$3,'passed','',now()-interval '60 seconds',now()),
		       ($1,$4,1,$3,'failed','wrong flag',now()-interval '30 seconds',now())`,
		batchID, items[0].ID, sessID, items[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO run_model_calls(session_id,epoch,role,worker_slot,call_id,status,usage)
		VALUES ($1,1,'worker',0,'c1','settled','{"input_tokens":100,"output_tokens":20}'),
		       ($1,1,'worker',0,'c2','settled','{"input_tokens":20,"output_tokens":0}')`, sessID); err != nil {
		t.Fatal(err)
	}
	m, err := d.EvaluationMetrics(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if m.TokenStatus != "ledger" || m.Totals.InputTokens == nil || *m.Totals.InputTokens != 120 {
		t.Fatalf("token 聚合错误: %+v", m.Totals)
	}
	if m.Totals.Passed != 1 || m.Totals.WallMS < 89000 || m.Totals.WallMS > 91000 {
		t.Fatalf("通过数/耗时错误: %+v", m.Totals)
	}
	if got := m.Items[1].FailureReasons["wrong flag"]; got != 1 {
		t.Fatalf("失败原因计数错误: %+v", m.Items[1].FailureReasons)
	}
	if _, err := d.Exec(`UPDATE evaluation_batches SET strategy='direct_cli' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	m, _ = d.EvaluationMetrics(batchID)
	if m.TokenStatus != "unavailable" || m.Totals.InputTokens != nil {
		t.Fatalf("direct_cli 应无账本: %+v", m.Totals)
	}
}
```

- [ ] **Step 2: 定义窗口与空账本口径（实现前先写死断言）**

```go
// direct_cli 无平台中继账本：TokenStatus="unavailable"，两个 token 字段为 nil。
// planner_worker：有 attempts 但无 settled 行时仍为 "ledger"，tokens=0。
```

- [ ] **Step 3: 跑测试确认失败**：`go test ./db/ -run TestEvaluationMetricsLedger -v` → FAIL（未定义）。

- [ ] **Step 4: 实现聚合**

```go
func (d *DB) EvaluationMetrics(batchID int64) (*EvaluationMetrics, error) {
	var strategy string
	if err := d.QueryRow(`SELECT strategy FROM evaluation_batches WHERE id=$1`, batchID).Scan(&strategy); err != nil {
		return nil, err
	}
	// 1) items LEFT JOIN attempts 聚合 attempts/耗时
	// 2) 失败原因：SELECT item_id,terminal_reason,count(*) ... WHERE status IN ('failed','timeout') GROUP BY 1,2
	// 3) sessions：收集 attempts.session_id；一条查询聚合 settled usage
	//    SELECT session_id,
	//      COALESCE(SUM(CASE WHEN status='settled' THEN (usage->>'input_tokens')::bigint END),0),
	//      COALESCE(SUM(CASE WHEN status='settled' THEN (usage->>'output_tokens')::bigint END),0)
	//    FROM run_model_calls WHERE session_id = ANY($1) GROUP BY session_id
	// 4) direct_cli → TokenStatus="unavailable"，token 指针为 nil；否则填值
	return m, nil
}
```

- [ ] **Step 5: 跑测试**：`go test ./db/ -run 'TestEvaluationMetrics' -v` → PASS。

### Task P1-3：preflight / metrics / compare 路由

**Files:** Create `server/evaluation_metrics_api.go`、`server/evaluation_metrics_api_test.go`；Modify `server/evaluation.go:registerEvaluationRoutes`（仅加 3 行注册）。

**Interfaces:**
- Consumes: `buildEvaluationSnapshot`、`evaluationSummary`、`s.requireAgentHub`/`s.requireOwner`、`viewerFrom`、`db.EvaluationMetrics`。
- Produces: 路由名与 §1.1 一致；纯函数 `compareMetrics(base, cand *db.EvaluationMetrics) []compareRow` 供测试。

- [ ] **Step 1: 注册路由**

```go
mux.HandleFunc("POST /api/ctf/evaluations/preflight", s.preflightEvaluation)
mux.HandleFunc("GET /api/ctf/evaluations/{id}/metrics", s.evaluationMetrics)
mux.HandleFunc("GET /api/ctf/evaluations/compare", s.compareEvaluations)
```

- [ ] **Step 2: preflight 处理器（含归属与上限）**

```go
func (s *Server) preflightEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) { return }
	var req struct{ TaskIDs []int64 `json:"task_ids"` }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { writeErr(w, 400, "请求体无效"); return }
	if len(req.TaskIDs) == 0 || len(req.TaskIDs) > 50 { writeErr(w, 400, "task_ids 数量须为 1–50"); return }
	items := make([]map[string]any, 0, len(req.TaskIDs))
	for _, id := range req.TaskIDs {
		_, err := s.buildEvaluationSnapshot(id)
		row := map[string]any{"task_id": id, "ok": err == nil, "reason": ""}
		if err != nil { row["reason"] = err.Error() }
		items = append(items, row)
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
```

- [ ] **Step 3: metrics 与 compare（复用 owner 判定）**

```go
func (s *Server) evaluationMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) { return }
	id, ok := pathInt(r, "id"); if !ok { writeErr(w, 400, "批次 id 无效"); return }
	batch, err := s.m.pg.EvaluationBatchByID(id)
	v, _ := viewerFrom(r)
	if err != nil || (batch.OwnerID != nil && *batch.OwnerID != v.ID) {
		writeErr(w, 404, "批次不存在"); return
	}
	m, err := s.m.pg.EvaluationMetrics(id)
	if err != nil { writeErr(w, 500, "读取指标失败: "+err.Error()); return }
	writeJSON(w, 200, m)
}
// compare：两侧各自取 batch+metrics 并做同样的 viewerFrom 归属检查；
// 按 SourceTaskID 对齐（两 nil 时 key=item:<id>），缺失侧输出 {"missing":true}；
// delta 用指针判空，direct_cli 的 token delta 输出 null。
```

- [ ] **Step 4: 测试（负向 + 对齐）**

```go
func TestCompareMetricsAlign(t *testing.T) {
	base := &db.EvaluationMetrics{Items: []db.EvaluationItemMetrics{{ItemID: 1, SourceTaskID: ptrInt64(7), Status: "failed"}}}
	cand := &db.EvaluationMetrics{Items: []db.EvaluationItemMetrics{{ItemID: 2, SourceTaskID: ptrInt64(7), Status: "passed"}, {ItemID: 3, SourceTaskID: ptrInt64(8), Status: "failed"}}}
	rows := compareMetrics(base, cand)
	// 期望：7 对齐且 delta.passed=true；8 的 base 为 missing
}
```

- [ ] **Step 5: 跑测试与静态检查**

Run: `CTF_PG_DSN=… go test ./server/ -run 'Preflight|EvaluationMetrics|CompareMetrics' -v && go vet ./server/ ./db/`
Expected: PASS。

## 3. P2：语料与跑批脚本

### Task P2-1：`eval-corpus.mjs`

**Files:** Create `scripts/eval-corpus.mjs`、`scripts/eval-corpus.test.mjs`。

**Interfaces:**
- Consumes: `POST /api/ctf/evaluations/preflight`、`POST /api/auth/login`（`data.token`）。
- Produces: `corpus.json` `{created_at, holdout_ratio, tasks:[{task_id,name,holdout:bool}], preflight:[{task_id,ok,reason}]}`；导出纯函数 `splitHoldout(ids, ratio)` 与 `buildCorpus({taskIds, preflight, ratio})`。

- [ ] **Step 1: 失败测试**

```js
import test from 'node:test';
import assert from 'node:assert/strict';
import { splitHoldout, buildCorpus } from './eval-corpus.mjs';

test('holdout 至少 1 题且不超过一半', () => {
  assert.equal(splitHoldout([1,2,3,4], 0.25).length, 1);
  assert.equal(splitHoldout([1,2], 0.25).length, 1);
  assert.equal(splitHoldout([1], 0.25).length, 0); // 单题不能既训练又留出
});
test('预检失败题不得进入语料', () => {
  const c = buildCorpus({ taskIds:[1,2], preflight:[{task_id:1,ok:true,reason:''},{task_id:2,ok:false,reason:'无 checkpoint'}], ratio:0.25 });
  assert.deepEqual(c.tasks.map(t=>t.task_id), [1]);
  assert.equal(c.preflight.length, 2);
});
```

- [ ] **Step 2: 跑测试确认失败**：`node --test scripts/eval-corpus.test.mjs` → FAIL（模块不存在）。

- [ ] **Step 3: 实现**

```js
export function splitHoldout(ids, ratio) {
  const n = ids.length < 2 ? 0 : Math.max(1, Math.round(ids.length * ratio));
  return ids.slice().sort((a,b)=>a-b).slice(-n).sort((a,b)=>a-b);
}
export function buildCorpus({ taskIds, preflight, ratio }) {
  const ok = new Set(preflight.filter(p=>p.ok).map(p=>p.task_id));
  const ids = taskIds.filter(id=>ok.has(id));
  const holdout = new Set(splitHoldout(ids, ratio));
  return { created_at:new Date().toISOString(), holdout_ratio:ratio,
    tasks: ids.map(id=>({ task_id:id, holdout:holdout.has(id) })), preflight };
}
// main：登录 → preflight → buildCorpus → mkdir -p data/eval && writeFile；密码只从 env 读。
```

- [ ] **Step 4: 跑测试**：`node --test scripts/eval-corpus.test.mjs` → PASS。

### Task P2-2：`eval-bench.mjs` 跑批与报告

**Files:** Create `scripts/eval-bench.mjs`、`scripts/eval-bench.test.mjs`。

**Interfaces:**
- Consumes: §1.1 接口、corpus.json。
- Produces: `report.json`/`report.md`；导出 `buildReport(detail, metrics)` 与 `decideVerification({base, verification, holdoutTaskIds, failedTaskIds})`。

- [ ] **Step 1: 失败测试（判定纯函数）**

```js
test('holdout 回归即回滚', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, failedNonHoldout: [3,4] },
    verification: { status:'completed', errorOrBlocked:0, holdoutPassed:1, newlyPassed:[3] },
    holdoutTaskIds:[1,2], failedTaskIds:[3,4],
  });
  assert.equal(r.keep, false);
  assert.match(r.reasons.join(), /holdout/);
});
test('失败子集无转绿也回滚', () => {
  const r = decideVerification({
    base: { holdoutPassed: 2, failedNonHoldout: [3,4] },
    verification: { status:'completed', errorOrBlocked:0, holdoutPassed:2, newlyPassed:[] },
    holdoutTaskIds:[1,2], failedTaskIds:[3,4],
  });
  assert.equal(r.keep, false);
});
```

- [ ] **Step 2: 跑测试确认失败** → FAIL。

- [ ] **Step 3: 实现跑批主流程**

```js
// login → POST /api/ctf/evaluations {task_ids, connection_id, strategy, max_concurrency:2,
//   max_attempts:1, attempt_timeout_seconds, batch_seconds, request_id:`bench-${Date.now()}`}
// → POST /{id}/start → 每 10s GET 详情至 status ∈ {completed,canceled,interrupted,blocked}
// → GET /{id}/metrics → buildReport → 写 report.json/report.md；终端非 completed 时 exit 1。
```

- [ ] **Step 4: 跑测试**：`node --test scripts/eval-bench.test.mjs` → PASS。

## 4. P3：前端指标与对比

### Task P3-1：评测详情指标表与对比视图

**Files:** Modify `web/src/app/(main)/ctf/evaluations/page.tsx`、`web/src/lib/api.ts`；Create `web/src/components/ctf/evaluation-metrics.tsx`、`web/src/components/ctf/evaluation-compare.tsx`。

**Interfaces:**
- Consumes: §1.1 三个 GET 接口与既有 `http` 封装。
- Produces: 详情页「指标」卡片（合计 + 逐题表，token 为 null 时显示 `—（direct_cli 无账本）`）；对比区（两个下拉选批次 → 并排表 + delta 着色）。

- [ ] **Step 1: 先写类型与组件骨架**

```tsx
// evaluation-metrics.tsx
export interface EvaluationMetrics {
  batch_id: number; strategy: string; token_status: "ledger" | "unavailable";
  items: { item_id: number; source_task_id: number | null; name: string; status: string;
    attempts: number; wall_ms: number; input_tokens: number | null; output_tokens: number | null;
    failure_reasons: Record<string, number> }[];
  totals: { items: number; passed: number; wall_ms: number; input_tokens: number | null;
    output_tokens: number | null; items_by_status: Record<string, number> };
}
export function EvaluationMetricsCard({ batchId }: { batchId: number }) {
  // useEffect 拉 /api/ctf/evaluations/{id}/metrics；token 为 null 时显示 "—（direct_cli 无账本）"
}
// evaluation-compare.tsx
export function EvaluationCompare({ batches }: { batches: { id: number; title: string }[] }) {
  // 两个 Select → GET /api/ctf/evaluations/compare?base=&cand= → 并排表，delta 正绿负红
}
```

- [ ] **Step 2: 接页**：批次详情加载后并行取 metrics；对比区懒加载 compare。
- [ ] **Step 3: 静态检查**：`npm --prefix web run check && cd web && npx tsc --noEmit` → PASS。
- [ ] **Step 4: 构建**：`npm --prefix web run build:static` → 成功；P6 再做浏览器核验。

## 5. P4：Retro 评审服务端

### Task P4-1：评审输入组装

**Files:** Create `server/retro.go`（本任务仅输入部分）、`server/retro_test.go`。

**Interfaces:**
- Consumes: `agent_session_turns`（session_id 的 role/content/tool_events）、`run_model_calls` 用量、`s.coachTrace`/`s.diagnoseTask`、`skill.LoadDir(s.skillDir)`。
- Produces: `type retroInput struct{ ... }`、`func (s *Server) buildRetroInput(batch db.EvaluationBatch) (retroInput, error)`；纯函数 `renderRetroPrompt(in retroInput) string`。

- [ ] **Step 1: 失败测试（确定性裁剪）**

```go
func TestRenderRetroPromptCaps(t *testing.T) {
	in := retroInput{ Attempts: []retroAttempt{{ID:1, Turns: 60}}, SkillNames: []string{"ctf-web"} }
	s := renderRetroPrompt(in)
	if strings.Contains(s, "#60") && !strings.Contains(s, "truncated") {
		t.Fatalf("超量轨迹未标注截断")
	}
	if len(s) > 64*1024 { t.Fatalf("prompt 超过 64KiB") }
}
```

- [ ] **Step 2: 实现裁剪契约（写死常量）**

```go
const (
	retroMaxAttempts   = 6   // 仅失败/超时 attempts
	retroMaxTurns      = 40  // 每个 attempt 只取最近 turn
	retroTurnRunes     = 160 // 每行截断
	retroPromptMaxBytes = 48 * 1024
)
// judge 输入：item snapshot 的 name/description/goal/checkpoints（不含 flag 答案）、
// terminal_reason、coach 诊断（Type/Label/Advice）、脱敏后 turn 摘要。
// 脱敏：tokenPattern/flagPattern 打码；tool_events 只保留工具名与是否 error。
```

- [ ] **Step 3: 跑测试** → PASS；`go vet ./server/`。

### Task P4-2：reviewer 调用与独立门禁

**Files:** Modify `server/retro.go`；Create `server/retro_reviewer_test.go`。

**Interfaces:**
- Consumes: `settings`（`reviewer_profile_id`、`auto_skill_apply`）、`providerForProfile`、`tasks.active_llm_profile_id`/`llm_profile_id`。
- Produces: `func (s *Server) retroReviewer() (profileID int64, prov llm.Provider, cfg agent.Config, err error)`；纯函数 `reviewerIndependence(ok bool, solverIDs []int64, reviewerID int64) error`。

- [ ] **Step 1: 失败测试（独立性纯函数）**

```go
func TestReviewerIndependence(t *testing.T) {
	if err := reviewerIndependence(true, []int64{3,4}, 5); err != nil { t.Fatalf("不同 profile 应放行: %v", err) }
	if err := reviewerIndependence(true, []int64{3,4}, 3); err == nil { t.Fatal("相同 profile 必须拒绝") }
	if err := reviewerIndependence(false, nil, 5); err == nil { t.Fatal("缺少 reviewer 配置必须拒绝") }
	if err := reviewerIndependence(true, nil, 5); err == nil { t.Fatal("无法确定解题 profile 必须拒绝") }
}
```

- [ ] **Step 2: 实现 solverIDs 查询**

```sql
SELECT DISTINCT COALESCE(t.active_llm_profile_id, t.llm_profile_id)
FROM evaluation_attempts a JOIN tasks t ON t.id=a.task_id
WHERE a.batch_id=$1 AND COALESCE(t.active_llm_profile_id, t.llm_profile_id) IS NOT NULL
```

- [ ] **Step 3: reviewer 调用（一次、有上限）**

```go
const retroReviewTimeout = 90 * time.Second
const retroMaxTokens = 3000
// prov.Complete(ctx, llm.CompletionRequest{System: []string{retroReviewSystem},
//   Messages: []llm.Message{llm.UserText(prompt)}, MaxTokens: retroMaxTokens, Thinking: "disabled"})
// 输出严格 JSON 数组；解析失败 → 整批判定失败（不落提案），错误码 502。
```

- [ ] **Step 4: 测试 + 静态检查**：`go test ./server/ -run 'ReviewerIndependence' -v && go vet ./server/`。

### Task P4-3：门禁纯函数

**Files:** Create `server/retro_gates.go`、`server/retro_gates_test.go`。

**Interfaces:**
- Consumes: `retroFinding`（§设计稿 B3）、`skill.LoadDir` 产出的技能名集合、现有 `tokenPattern`/`flagPattern`。
- Produces: `func gateFinding(f retroFinding, w gateWorld) error`；`gateWorld{SkillNames map[string]bool; SkillBodies map[string]string; FailedAttemptIDs map[int64]bool; FailedNonHoldoutTaskIDs map[int64]bool}`。

- [ ] **Step 1: 失败测试（每类拒绝各 1 例）**

```go
func TestGateFindingRejects(t *testing.T) {
	base := retroFinding{Pattern:"上传题未确认解析漏洞", EvidenceAttemptIDs:[]int64{1,2},
		Edit: retroEdit{Skill:"ctf-web", Patch:"- 先确认上传目录可执行。"}, RerunTaskIDs:[]int64{5}}
	w := gateWorld{SkillNames: map[string]bool{"ctf-web":true}, SkillBodies: map[string]string{"ctf-web":"# x"},
		FailedAttemptIDs: map[int64]bool{1:true,2:true}, FailedNonHoldoutTaskIDs: map[int64]bool{5:true}}
	if err := gateFinding(base, w); err != nil { t.Fatalf("基线应通过: %v", err) }
	cases := []struct{ name string; mutate func(*retroFinding, *gateWorld) }{
		{"技能不存在", func(f *retroFinding, _ *gateWorld){ f.Edit.Skill = "ctf-nope" }},
		{"证据不足", func(f *retroFinding, _ *gateWorld){ f.EvidenceAttemptIDs = []int64{1} }},
		{"证据不属于失败尝试", func(f *retroFinding, _ *gateWorld){ f.EvidenceAttemptIDs = []int64{1,9} }},
		{"超行数", func(f *retroFinding, _ *gateWorld){ f.Edit.Patch = strings.Repeat("- x\n", 21) }},
		{"含 flag", func(f *retroFinding, _ *gateWorld){ f.Edit.Patch += "\nflag{abc}" }},
		{"含内网地址", func(f *retroFinding, _ *gateWorld){ f.Edit.Patch += "\n访问 10.0.0.8" }},
		{"改 frontmatter", func(f *retroFinding, _ *gateWorld){ f.Edit.Patch = "---\nname: x\n---" }},
		{"rerun 不在失败集", func(f *retroFinding, _ *gateWorld){ f.RerunTaskIDs = []int64{6} }},
	}
	for _, c := range cases { /* 变异后 gateFinding 必须返回非 nil error */ }
}
```

- [ ] **Step 2: 实现**

```go
var ipv4Any = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
func gateFinding(f retroFinding, w gateWorld) error {
	// 1) pattern 8–200 字；2) skill 存在；3) len(evidence)>=2 且全部 ∈ FailedAttemptIDs
	// 4) patch ≤20 行、≤2000 字节、含 "---" 行即拒；5) tokenPattern/flagPattern/ipv4Any(非 127.0.0.1) 命中即拒
	// 6) rerun ⊆ FailedNonHoldoutTaskIDs；7) 与 SkillBodies[skill] 归一化后完全重复即拒（MVP 去重）
}
```

- [ ] **Step 3: 跑测试**：`go test ./server/ -run TestGateFindingRejects -v` → PASS。

### Task P4-4：设置项、retro 与提案路由

**Files:** Create `server/skill_proposals_api.go`、`server/skill_proposals_api_test.go`；Modify `server/evaluation.go`（`registerEvaluationRoutes` 加 3 条）、`server/server.go`（`:1129` 处加 `s.registerSkillProposalRoutes(mux)`；`putSettings`/`settingsPayload` 扩展）、`server/server.go` 或 `server/skill_proposals_api.go` 定义常量。

**Interfaces:**
- Consumes: P4-1/2/3、`db.CreateSkillProposal`/`ListSkillProposals`/`SkillProposalByID`/`SetSkillProposalState`、`s.m.pg.GetSetting/SetSetting/GetBool`。
- Produces: §1.1 的 retro、list、state 三接口；设置键 `reviewer_profile_id`（整数文本）与 `auto_skill_apply`（bool）。

- [ ] **Step 0: 设置常量和读写**

```go
const (
	settingReviewerProfileID = "reviewer_profile_id"
	settingAutoSkillApply    = "auto_skill_apply"
)
// putSettings 请求体新增：
//   ReviewerProfileID *int64 `json:"reviewer_profile_id"`
//   AutoSkillApply    *bool  `json:"auto_skill_apply"`
// 写入：SetSetting(settingReviewerProfileID, strconv.FormatInt(*req.ReviewerProfileID,10))
//      SetBool(settingAutoSkillApply, *req.AutoSkillApply)
// settingsPayload 追加：
//   "reviewer_profile_id": reviewerID（缺失回 0），"auto_skill_apply": GetBool(...)
```

- [ ] **Step 1: retro 处理器（幂等 + fail-closed）**

```go
func (s *Server) retroEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) { return }
	id, ok := pathInt(r, "id"); if !ok { writeErr(w, 400, "批次 id 无效"); return }
	batch, err := s.m.pg.EvaluationBatchByID(id)
	v, _ := viewerFrom(r)
	if err != nil || (batch.OwnerID != nil && *batch.OwnerID != v.ID) { writeErr(w, 404, "批次不存在"); return }
	if !s.m.pg.GetBool(settingAutoSkillApply, false) { writeErr(w, 409, "自动技能应用未开启"); return }
	if existing, _ := s.m.pg.ListSkillProposals(v.ID, &id); len(existing) > 0 {
		writeJSON(w, 200, map[string]any{"proposals": existing, "rejected": []any{}}); return
	}
	// buildRetroInput → reviewer → 解析 findings → 逐条 gateFinding →
	// 接受者 CreateSkillProposal(v.ID,batch,finding,skill,patch)；拒绝者只回传原因，不落库。
}
```

- [ ] **Step 2: state 与 list 处理器**：list 按 owner + 可选 batch_id；state 先 `SkillProposalByID` 验 owner（404）再 `SetSkillProposalState`，非法迁移返回 409。
- [ ] **Step 3: 测试**：retro 未开开关 409；跨 owner 404；state 非法迁移 409（用 httptest + 测试库）。
- [ ] **Step 4: 跑测试**：`CTF_PG_DSN=… go test ./server/ -run 'Retro|SkillProposal' -v` → PASS。

## 6. P5：应用、验证与编排（宿主侧）

### Task P5-1：`skill-apply.mjs`

**Files:** Create `scripts/skill-apply.mjs`、`scripts/skill-apply.test.mjs`。

**Interfaces:**
- Produces: `backupSkill(skillRoot, skill, stamp)`、`applyAppend(skillRoot, skill, patch)`、`restoreSkill(skillRoot, skill, stamp)`、`sha256File(path)`；备份根 `data/skill-backups/<stamp>/<skill>/SKILL.md`。

- [ ] **Step 1: 失败测试（临时目录）**

```js
test('追加保留原文且可回滚', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'skill-'));
  fs.mkdirSync(path.join(dir,'ctf-web'), {recursive:true});
  const f = path.join(dir,'ctf-web','SKILL.md');
  fs.writeFileSync(f, '# CTF Web\n');
  const before = sha256File(f);
  const stamp = backupSkill(dir,'ctf-web','t1');
  applyAppend(dir,'ctf-web','\n## 常见坑\n- 上传目录先确认可执行。\n');
  assert.match(fs.readFileSync(f,'utf8'), /上传目录/);
  restoreSkill(dir,'ctf-web',stamp);
  assert.equal(sha256File(f), before);
});
```

- [ ] **Step 2: 实现**：`applyAppend` 先确保文件以 `\n` 结尾再追加；备份前若存在同 stamp 目录则拒绝（防覆盖）；恢复用 `copyFileSync` 后重算 sha 返回。
- [ ] **Step 3: 跑测试**：`node --test scripts/skill-apply.test.mjs` → PASS。

### Task P5-2：`--auto-retro` 编排

**Files:** Modify `scripts/eval-bench.mjs`（新增编排函数）、`scripts/eval-bench.test.mjs`。

**Interfaces:**
- Consumes: §1.1 全部接口、`skill-apply.mjs`、corpus.json。
- Produces: `runAutoRetro(ctx)`：retro → 宿主复检 → 应用 → 状态 applied → 建验证批次（失败子集 + holdout，`max_attempts=1`）→ 轮询 → `decideVerification` → verified/reverted。

- [ ] **Step 1: 失败测试（编排判定的失败路径顺序）**

```js
test('验证批次 error 一律回滚', () => {
  const r = decideVerification({
    base:{ holdoutPassed:2, failedNonHoldout:[3] },
    verification:{ status:'completed', errorOrBlocked:1, holdoutPassed:3, newlyPassed:[3] },
    holdoutTaskIds:[1,2], failedTaskIds:[3],
  });
  assert.equal(r.keep, false);
});
```

- [ ] **Step 2: 实现编排（顺序固定）**

```js
// 1) POST /{id}/retro；2) 每条 proposal 复检：技能文件存在、行数/字节上限、含 "---" 拒绝；
// 3) backupSkill → applyAppend → POST state=applied；
// 4) 用 corpus.tasks 中 failed && !holdout + 全部 holdout 的 task_id 建验证批次并 start；
// 5) 轮询 → GET metrics(base=原批次, cand=验证批次) → decideVerification；
// 6) keep：POST state=verified；否则 restoreSkill + POST state=reverted(reason) → exit 3。
// 任一步 HTTP 非 2xx → exit 1；应用前失败 → exit 2（未改动文件）。
```

- [ ] **Step 3: 跑测试**：`node --test scripts/eval-bench.test.mjs` → PASS。

## 7. P6：独立栈实机验收与文档

### Task P6-1：独立验收栈真实闭环（需用户授权）

- [ ] 建独立库 `ctftutor_eval`（新建而非复用 `artex_test`）与独立端口段；配置独立 LLM profile（solver）与 reviewer profile（不同 profile、优先跨厂商）；`settings.auto_skill_apply=1`。
- [ ] 建 10–20 道合格模板题（solve + 自动验证 + 回环 + flag checkpoint；来源为 CTFd mock 离线附件题或既有任务），用 `eval-corpus.mjs` 生成 corpus 并确认全部 `ok=true`。
- [ ] 跑 `eval-bench.mjs run`（无 retro）→ 批次 completed + 报告落盘；metrics 抽 3 题与手写 SQL 对账。
- [ ] 跑第二次批次（同语料不同 profile/prompt）→ compare 报告可解释；direct_cli 场景 token 为 null 且标注。
- [ ] `--auto-retro`：真实产出 ≥1 提案；门禁负向样本（flag/越权/证据不足/超行数）各验 1 例；应用后 `git diff` 可见、备份与 sha 可核、无自动提交。
- [ ] 人为构造回滚场景（测试分支上应用一个会伤 holdout 的补丁）→ 验证自动恢复原文件 sha 并标 reverted。

### Task P6-2：文档与回归门禁

- [ ] 更新 `docs/architecture.md`（评测/retro 能力行）、`.context/PROJECT_STATE.md`（一行阶段）、`docs/index.md`（实施计划行）。
- [ ] 跑：`node scripts/check-docs.mjs`、`go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/`（独立库）、`go vet ./...`、`npm --prefix web run check`、`cd web && npx tsc --noEmit`。
- [ ] 汇报分层证据：本地（单测/静态检查）→ 依赖（PG/容器）→ 镜像（如需重建）分别列明；未跑项写明原因。

## 8. 协作协议

- 单写者：`db/schema.sql`、`server/evaluation.go` 路由段、`web/.../evaluations/page.tsx` 同一时刻只允许一个实现者。
- 角色分离：实现者不得自审 P4/P6；评审与实机验收由独立 agent 执行（CTFTutor·验证官 / 合规闸门审查员）。
- 每 Task 完成后更新本文件复选框与「执行记录」，不新建第二本进度账。
- 真实批次、起栈、付费调用前逐次向用户确认；未授权时以 P0–P5 单测与演练替代。

## 9. 覆盖自检（设计 → 任务）

| 设计条目 | 落点 |
|---|---|
| A1 语料 + holdout | P1-3 preflight、P2-1 corpus |
| A2 跑批与报告 | P2-2 |
| A3 指标（token/耗时/原因） | P1-2、P1-3 |
| A4 两组对比 + 页面 | P1-3、P3-1 |
| B1 触发与编排 | P5-2 |
| B2 输入、独立性、成本 | P4-1、P4-2 |
| B3 输出契约与门禁 | P4-3 |
| B4 应用/验证/回滚 | P5-1、P5-2 |
| B5 数据与协议 | P1-1、P1-3、P4-4 |
| 安全边界（owner 404、不写 skills、不 commit） | 全局约束 + P4-4 + P5-1 |
| 验收判据 1–8 | P6-1、P6-2 |

## 10. 执行记录

2026-12-02（feat/benchmark-harness-skill-retro，本地未 push）：
- P1-1 `723d97d`；P1-2 `f65ac09`；P1-3 `8e0dd1d`；P2-1 `2763130`；P2-2 `92f3789`；P3-1 `d2dbb76`；P4-1 `9785697`；P4-2 `212b1b4`；P4-3 `a970ed2`；P4-4a `17e6027`；P4-4b `917e3a5`；P5-1 `19c4148`；P5-2 `d7608d1`（均含评审修复轮）。
- 执行期裁定：①新增 P1-4/P1-5，评测批次接线 planner_worker（建批冻结 strategy/role_snapshot/budget/worker_limit；派发抽公共启动段）；②P4-4 拆 P4-4a/4b；③holdout/任务身份统一用 `evaluation_items.source_task_id`，attempt 的临时 task_id 不作语料身份；④compare 实际 wire 为 `{base,cand,rows,totals}`（§1.1 原稿的 items 两层形状作废，以服务端为准）。
- 未决：P6-1 真实独立栈验收（新库/独立 profile/10–20 题语料/真实模型）未执行，需用户授权起栈与批次；P6-2 文档已更新，全量回归见提交说明。

2026-12-02 P6-1 实机验收（独立栈 19787 / DB `ctftutor_eval` / claude-cli + Magpie solver+reviewer）：
- 语料 10 题（id 1–10，holdout 9/10）preflight 全 ok；单题 1/1 PASS；全量批次 8/10（失败为诱饵哈希与一次超时）。
- 实机发现并修复：`8e4f12f` MCP 配置相对路径 + claude stderr 不可见；`f874bf0` retro 请求 60s 超时；`c163622` reviewer 编号/置信度字符串；`cea3b60` 输出上限 3000→8192 并记录 stop_reason；`a6df5e8` prompt 附「数字 id=题名」映射；`6ae8172` reverted 保留 verification_batch_id。
- retro 实机：reviewer（qwen3.8-max）产出 3 条提案，全部过门禁落库；M3 编排应用（备份 `data/skill-backups/20261202T125909Z`）→ 验证批次 9（失败 2+holdout 2）→ 判定未通过 → 自动回滚，skills sha 恢复，提案 state=reverted。
- 用户验收待；验收栈仍运行（停止方式见 `data/eval-acceptance/state.json` 与 start-eval.cmd）。

