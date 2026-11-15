# CTFTutor 双向接入 CTF2（D2）实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [x]`) syntax for tracking.

**Goal:** 让 CTFTutor 作为外置 Agent 双向接入 CTF2：出站完成「拉题→建题→派发→解题→人工确认→提交→对账」闭环，入站提供 5 个只读 MCP 工具。

**Architecture:** `platform/` 四个纯包（typed client / gateway / align / credential）+ `db` 7 张新表 + `server/platform_api.go` 编排层 + `server/mcp_server.go` 入站 JSON-RPC。`platform/` 不 import `server`，建题/回滚/提交编排全部在 server 层，避免导入环。

**Tech Stack:** Go 1.26.3（标准库为主：`crypto/aes`、`crypto/hkdf` 或 `golang.org/x/crypto/hkdf`、`net/http/httptest`）、PostgreSQL（`db/schema.sql` 启动幂等迁移）、Next.js 16 + React 19（静态导出）、既有 `probe`/`score` 纯函数内核。

**Spec:** `docs/superpowers/specs/2026-11-14-ctf2-agent-integration-design.md`（git-ignored 本机文件；已用户批准 + 4 轮互审 26 finding 全修）。执行者必须先读 spec，本计划的接口与 spec §5/§7/§8/§10/§16 一一对应。

## Global Constraints

- **导入方向**：`platform/*` 与 `db` 不得 import `server`；`probe` 不引入 DB/网络依赖。
- **表与迁移**：只追加 `db/schema.sql`（`CREATE TABLE IF NOT EXISTS` 等），不改既有表约束；新增表恰 7 张。
- **凭据**：token/PAT/flag 明文不得写入日志、transcript（工具入参脱敏除外条款见 Task 11）、导出、前端、聊天回复；`credential_enc`/`flag_enc` 永不回显。
- **提交**：`confirmation=true` 是服务端常量；worker 只能 propose，approve 必须 JWT + `confirm=true` + owner/coach。
- **scope**：环境 host 只允许 `AddAgentScope(taskID, "ip"|"subdomain", ...)`，禁 CIDR/通配；仍走 `probe.AllowedTarget`。
- **测试**：DB 测试统一 `db.TestDSN()`（库名不含 test/e2e 自动跳过），**绝不指向开发库**；平台调用一律 fake `httptest.Server`，不真实打 CTF2。
- **验证命令**：`go test ./platform/... ./probe/ ./db/ ./server/` + `cd web && npm run check`；每个 Task 结束跑一次受影响包。
- **commit**：用户批准计划即授权逐 Task commit（仅本计划产物）；不 push、不开 PR；message 用 `feat(platform): ...`。
- **开关**：`settings` 表 4 键（`platform.enabled`/`platform.pull_enabled`/`platform.submit_enabled`/`mcp.inbound_enabled`）按请求直读，默认全关；关 `mcp.inbound_enabled` 不写 `revoked_at`。

## File Structure

新建：
- `platform/credential/credential.go`（+`_test.go`）：master.key 加载/生成、AES-256-GCM、HKDF 派生、flag HMAC。
- `platform/ctf2/types.go`、`platform/ctf2/client.go`（+`_test.go`）：OpenAPI DTO、typed client、错误映射。
- `platform/gateway/gateway.go`（+`_test.go`）：限流/熔断/`platform_runs` 记录，窄接口注入。
- `platform/align/align.go`（+`_test.go`）：字段对齐纯函数。
- `db/platform.go`（+`_test.go`）：7 表 CRUD 与状态迁移。
- `server/platform_api.go`（+`_test.go`）：account/pull/commit/environment/submission 编排。
- `server/mcp_server.go`（+`_test.go`）：入站 grant 鉴权 + JSON-RPC 子集 + 5 工具。
- `web/src/app/(main)/ctf/platform/page.tsx`：平台设置页。

修改：
- `db/schema.sql`（追加 7 表）、`probe/probe.go`（新类型）、`server/challenge_api.go`（runCheckpoint 平台分支）、`server/challenge_dispatch.go`（派发前置校验）、`server/task_llm.go`（worker 工具注入）、`server/auth.go`（精确路径豁免）、`server/server.go`（路由注册）、`server/challenge_redact.go`（平台字段过滤）、transcript 落盘路径（工具入参脱敏）。

## 共享辅助函数签名（跨 Task 契约）

以下 helper 在首次使用它的 Task 中实现，签名以此块为准；后续 Task 直接调用，不得改名。

```go
// server/platform_api.go（Task 6 起）
func (s *Server) platformBox() *credential.Box            // 懒加载 LoadOrCreateBox(s.keyDir, hasAccounts)；keyDir 来自 server.New
func (s *Server) platformClient(accountID int64) (*ctf2.Client, db.PlatformAccount, error) // 解密 credential_enc 或读 credential_ref 构造 client；base_url 走 settings 键 platform.base_url（默认 https://ctf2.dasctf.com，测试可覆盖）
func (s *Server) platformClientForSubmission(sub db.PlatformSubmission) (*ctf2.Client, db.PlatformChallenge, error)
func (s *Server) submitViaGateway(c *ctf2.Client, pc db.PlatformChallenge, flag, subFlagID string) (ctf2.SubmitResult, error)
func (s *Server) submitEnabled() bool                     // settings 键 platform.submit_enabled，同 platformEnabled 直读模式
func (s *Server) inboundEnabled() bool                    // settings 键 mcp.inbound_enabled

// db/platform.go（Task 1 类型，Task 7/9/11/12 逐步补方法）
func (d *DB) UpsertPlatformChallenge(accountID int64, ground string, ch ctf2.Challenge, res align.Result, raw []byte) (PlatformChallenge, error)
func (d *DB) PlatformChallengeByRemoteKey(key string) (PlatformChallenge, error)
func (d *DB) PlatformChallengeByTask(taskID int64) (PlatformChallenge, bool, error)
func (d *DB) LinkPlatformChallengeTask(pcID, taskID int64) error
func (d *DB) ActiveSubmissionByKey(key string) (PlatformSubmission, bool, error)
func (d *DB) MarkSubmitting(id int64, first bool, actor int64) error // UPDATE ... WHERE state IN ('intent','approved') 原子守卫；first 时写 approved_by/at
func (d *DB) PlatformSubmissionFacts(taskID int64, spec map[string]any) (states map[string]string, mode string, err error)
func (d *DB) GrantByTokenHash(hash string) (MCPGrant, error)
func (d *DB) RecordGrantCall(grantID int64, tool, argsSHA string, ok bool, errCode string, elapsedMs int)

// db.PlatformChallenge 的便捷方法（Task 9）
func (pc PlatformChallenge) Title() string
func (pc PlatformChallenge) Description() string
func (pc PlatformChallenge) Goal() string
func (pc PlatformChallenge) CardForCommit(mode string) db.ChallengeCard // Category/Difficulty 取 alignment 映射值；Origin="ctf2"；VerifyMode="manual"；ConnectionInfo=""
func (pc PlatformChallenge) PlatformCheckpoint() db.Checkpoint
func (pc PlatformChallenge) HasContainer() bool
func (pc PlatformChallenge) ConnectionInfoMatches(info string) bool // 主 URL 与 environment_urls 当前值一致

// db.PlatformSubmission 的便捷方法（Task 12）
func (s PlatformSubmission) Masked() map[string]any // 掩码=长度+前缀，无 flag_enc/flag_hmac/idempotency_key

// db 事务（Task 9；若 db 包已有等价封装则复用并改签名对齐）
func (d *DB) WithTx(fn func(tx *Tx) error) error

// server 测试 helper（server/*_test.go，Task 6 建）
func newTestServer(t *testing.T) *Server
func doJSON(t *testing.T, s *Server, method, path string, body any, token string) *httptest.ResponseRecorder
func doRaw(t *testing.T, s *Server, method, path string, body []byte, token string) *httptest.ResponseRecorder
func ownerToken(t *testing.T, s *Server) string
func enableSetting(t *testing.T, s *Server, key string)
```

---

## M0 账号与拉题预览

### Task 1: 7 张表 DDL + `db/platform.go` 骨架

**Files:**
- Modify: `db/schema.sql`（文件末尾追加）
- Create: `db/platform.go`、`db/platform_test.go`

**Interfaces:**
- Produces: `db.PlatformAccount{ID, Label, IdentityKind, CredentialEnc, CredentialRef, Status string; ...}`、`db.PlatformChallenge{...}`、`db.PlatformSubmission{ID, TaskID int64; State, FlagHMAC, FlagEnc, IdempotencyKey string; ...}`、常量 `SubStateIntent/Approved/Submitting/Submitted/Rejected/Unknown/Canceled`。

- [x] **Step 1: 写失败测试** `db/platform_test.go`

```go
package db

import "testing"

func TestPlatformTablesAndConstraints(t *testing.T) {
	d := openTestDB(t) // 仓库既有测试入口；内部用 TestDSN()，非 test 库自动 t.Skip
	for _, table := range []string{"platform_accounts", "platform_challenges", "platform_runs",
		"platform_submissions", "mcp_grants", "mcp_grant_calls", "platform_audit"} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_name=$1`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing: n=%d err=%v", table, n, err)
		}
	}
	// 幂等：重复执行 schema 不报错（启动幂等重跑契约）。
	if err := applySchemaForTest(d); err != nil {
		t.Fatalf("schema re-apply: %v", err)
	}
}

func TestSubmissionPartialUniqueIdempotency(t *testing.T) {
	d := openTestDB(t)
	taskID := seedTask(t, d)
	pcID := seedPlatformChallenge(t, d, taskID)
	key := "idem-key-1"
	id1 := insertSubmission(t, d, taskID, pcID, key, SubStateIntent)
	// active 状态同键必须冲突
	if _, err := d.Exec(`INSERT INTO platform_submissions(task_id, platform_challenge_id, state, flag_hmac, idempotency_key)
		VALUES ($1,$2,'intent','h',$3)`, taskID, pcID, key); err == nil {
		t.Fatal("duplicate active idempotency_key must fail")
	}
	// 转 rejected 后允许同键新行
	mustExec(t, d, `UPDATE platform_submissions SET state='rejected' WHERE id=$1`, id1)
	insertSubmission(t, d, taskID, pcID, key, SubStateIntent)
}
```

测试辅助（同文件实现）：`openTestDB` 复用仓库现有测试 DB 打开方式（参照 `db` 包既有 `_test.go`）；`seedTask`/`seedPlatformChallenge`/`insertSubmission`/`mustExec` 为简短 SQL helper。

- [x] **Step 2: 跑测试确认失败**

Run: `go test ./db/ -run TestPlatform -v`
Expected: FAIL（表不存在）。

- [x] **Step 3: 追加 DDL**（`db/schema.sql` 末尾；完整列定义照 spec §5.1-5.7，关键约束如下）

```sql
CREATE TABLE IF NOT EXISTS platform_accounts (
  id BIGSERIAL PRIMARY KEY,
  platform TEXT NOT NULL DEFAULT 'ctf2' CHECK (platform IN ('ctf2')),
  label TEXT NOT NULL,
  identity_kind TEXT NOT NULL CHECK (identity_kind IN ('agent','pat')),
  credential_enc TEXT NOT NULL DEFAULT '',
  credential_ref TEXT NOT NULL DEFAULT '',
  key_version INT NOT NULL DEFAULT 1,
  scopes TEXT[] NOT NULL DEFAULT '{}',
  allowed_tools TEXT[] NOT NULL DEFAULT '{}',
  quota JSONB NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified','ok','error','disabled')),
  last_error_code TEXT NOT NULL DEFAULT '',
  last_check_at TIMESTAMPTZ,
  created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE(platform,label),
  CHECK (credential_enc <> '' OR credential_ref <> '')
);
CREATE TABLE IF NOT EXISTS platform_challenges (
  id BIGSERIAL PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES platform_accounts(id) ON DELETE CASCADE,
  platform TEXT NOT NULL DEFAULT 'ctf2',
  source_kind TEXT NOT NULL DEFAULT 'practice' CHECK (source_kind IN ('practice')),
  practice_ground_id TEXT NOT NULL,
  challenge_id TEXT NOT NULL,
  remote_key TEXT NOT NULL UNIQUE,
  raw_payload JSONB NOT NULL,
  payload_sha256 TEXT NOT NULL,
  local_task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
  alignment_status TEXT NOT NULL DEFAULT 'pending' CHECK (alignment_status IN ('aligned','pending','conflict','degraded')),
  alignment JSONB NOT NULL DEFAULT '{}',
  suite_mode TEXT NOT NULL DEFAULT 'unknown' CHECK (suite_mode IN ('single','any','all','unknown')),
  submission_type TEXT NOT NULL DEFAULT 'unknown' CHECK (submission_type IN ('flag','choice','unknown')),
  environment_id TEXT NOT NULL DEFAULT '',
  environment_status TEXT NOT NULL DEFAULT '',
  environment_urls JSONB NOT NULL DEFAULT '[]',
  environment_expires_at TIMESTAMPTZ,
  first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_challenges_account ON platform_challenges(account_id, alignment_status);
CREATE INDEX IF NOT EXISTS idx_platform_challenges_task ON platform_challenges(local_task_id);
CREATE TABLE IF NOT EXISTS platform_runs (
  id BIGSERIAL PRIMARY KEY,
  account_id BIGINT REFERENCES platform_accounts(id) ON DELETE SET NULL,
  operation TEXT NOT NULL,
  request_sha256 TEXT NOT NULL DEFAULT '',
  http_status INT NOT NULL DEFAULT 0,
  error_code TEXT NOT NULL DEFAULT '',
  retryable BOOLEAN NOT NULL DEFAULT false,
  retry_after_ms INT NOT NULL DEFAULT 0,
  elapsed_ms INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_runs_account ON platform_runs(account_id, created_at DESC);
CREATE TABLE IF NOT EXISTS platform_submissions (
  id BIGSERIAL PRIMARY KEY,
  task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  platform_challenge_id BIGINT NOT NULL REFERENCES platform_challenges(id) ON DELETE RESTRICT,
  sub_flag_id TEXT NOT NULL DEFAULT '',
  flag_hmac TEXT NOT NULL,
  flag_enc TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL CHECK (state IN ('intent','approved','submitting','submitted','rejected','unknown','canceled')),
  source TEXT NOT NULL DEFAULT 'human' CHECK (source IN ('worker','human')),
  requested_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
  approved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
  approved_at TIMESTAMPTZ,
  idempotency_key TEXT NOT NULL,
  platform_submission_id TEXT NOT NULL DEFAULT '',
  attempt INT NOT NULL DEFAULT 0,
  accepted BOOLEAN NOT NULL DEFAULT false,
  is_solved BOOLEAN NOT NULL DEFAULT false,
  last_error_code TEXT NOT NULL DEFAULT '',
  fail_count INT NOT NULL DEFAULT 0,
  retry_after_ms INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_submissions_idem_active
  ON platform_submissions(idempotency_key)
  WHERE state IN ('intent','approved','submitting','submitted','unknown');
CREATE INDEX IF NOT EXISTS idx_platform_submissions_task ON platform_submissions(task_id, created_at DESC);
CREATE TABLE IF NOT EXISTS mcp_grants (
  id BIGSERIAL PRIMARY KEY,
  name TEXT NOT NULL,
  token_sha256 TEXT NOT NULL UNIQUE,
  owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  scopes TEXT[] NOT NULL DEFAULT '{}',
  expires_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ,
  last_used_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS mcp_grant_calls (
  id BIGSERIAL PRIMARY KEY,
  grant_id BIGINT NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
  tool TEXT NOT NULL,
  args_sha256 TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK (status IN ('ok','error')),
  error_code TEXT NOT NULL DEFAULT '',
  elapsed_ms INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_mcp_grant_calls_grant ON mcp_grant_calls(grant_id, created_at DESC);
CREATE TABLE IF NOT EXISTS platform_audit (
  id BIGSERIAL PRIMARY KEY,
  event TEXT NOT NULL CHECK (event IN ('flag_revealed','submission_result','submission_retry','manual_mark_submitted','manual_mark_failed','grant_revoked','account_disabled','circuit_break')),
  actor_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
  ref_type TEXT NOT NULL CHECK (ref_type IN ('submission','account','grant','challenge')),
  ref_id BIGINT NOT NULL,
  detail JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_platform_audit_ref ON platform_audit(ref_type, ref_id, created_at DESC);
```

触发器：照抄既有表的挂法（`grep -n 'set_updated_at' db/schema.sql` 取同样语句），给 `platform_accounts`/`platform_challenges`/`platform_submissions` 挂 `set_updated_at`；不要新建函数。

- [x] **Step 4: 写 `db/platform.go` 类型与最小 CRUD**

```go
package db

import "time"

const (
	SubStateIntent     = "intent"
	SubStateApproved   = "approved"
	SubStateSubmitting = "submitting"
	SubStateSubmitted  = "submitted"
	SubStateRejected   = "rejected"
	SubStateUnknown    = "unknown"
	SubStateCanceled   = "canceled"
)

type PlatformAccount struct {
	ID            int64     `json:"id"`
	Label         string    `json:"label"`
	IdentityKind  string    `json:"identity_kind"`
	CredentialEnc string    `json:"-"`
	CredentialRef string    `json:"-"`
	Status        string    `json:"status"`
	LastErrorCode string    `json:"last_error_code"`
	CreatedAt     time.Time `json:"created_at"`
}

type PlatformSubmission struct {
	ID                int64  `json:"id"`
	TaskID            int64  `json:"task_id"`
	PlatformChallenge int64  `json:"platform_challenge_id"`
	SubFlagID         string `json:"sub_flag_id"`
	FlagHMAC          string `json:"-"`
	FlagEnc           string `json:"-"`
	State             string `json:"state"`
	Source            string `json:"source"`
	RequestedBy       int64  `json:"requested_by"`
	ApprovedBy        int64  `json:"approved_by"`
	IdempotencyKey    string `json:"-"`
	FailCount         int    `json:"-"`
	RetryAfterMs      int    `json:"retry_after_ms"`
	LastErrorCode     string `json:"last_error_code"`
}

func (d *DB) CreatePlatformAccount(label, kind, enc, ref string, createdBy int64) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO platform_accounts(label,identity_kind,credential_enc,credential_ref,created_by)
		VALUES ($1,$2,$3,$4,$5) RETURNING id`, label, kind, enc, ref, createdBy).Scan(&id)
	return id, err
}

func (d *DB) PlatformAccountByID(id int64) (PlatformAccount, error) {
	var a PlatformAccount
	err := d.QueryRow(`SELECT id,label,identity_kind,credential_enc,credential_ref,status,last_error_code,created_at
		FROM platform_accounts WHERE id=$1`, id).
		Scan(&a.ID, &a.Label, &a.IdentityKind, &a.CredentialEnc, &a.CredentialRef, &a.Status, &a.LastErrorCode, &a.CreatedAt)
	return a, err
}

func (d *DB) InsertPlatformSubmission(s PlatformSubmission) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO platform_submissions(task_id,platform_challenge_id,sub_flag_id,flag_hmac,flag_enc,state,source,requested_by,idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		s.TaskID, s.PlatformChallenge, s.SubFlagID, s.FlagHMAC, s.FlagEnc, s.State, s.Source, s.RequestedBy, s.IdempotencyKey).Scan(&id)
	return id, err
}
```

- [x] **Step 5: 跑测试 + commit**

Run: `go test ./db/ -run 'TestPlatform|TestSubmissionPartial' -v` → PASS（test 库不可达时确认是 skip 而非 fail）。
`git add db/schema.sql db/platform.go db/platform_test.go && git commit -m "feat(platform): add 7 platform tables and base CRUD"`

### Task 2: `platform/credential` 加解密与 flag HMAC

**Files:**
- Create: `platform/credential/credential.go`、`platform/credential/credential_test.go`

**Interfaces:**
- Produces: `type Box struct{...}`；`LoadOrCreateBox(keyDir string, hasAccounts bool) (*Box, error)`；`(*Box).Encrypt(plain string) (string, error)`；`(*Box).Decrypt(enc string) (string, error)`；`(*Box).FlagHMAC(flag string) string`。密文格式 `v1:<base64(nonce||ciphertext)>`。

- [x] **Step 1: 写失败测试**

```go
package credential

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTripAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	box, err := LoadOrCreateBox(dir, false)
	if err != nil { t.Fatal(err) }
	enc, err := box.Encrypt("secret-token")
	if err != nil { t.Fatal(err) }
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "secret-token") { t.Fatalf("bad enc %q", enc) }
	got, err := box.Decrypt(enc)
	if err != nil || got != "secret-token" { t.Fatalf("roundtrip %q %v", got, err) }
	if _, err := box.Decrypt("v1:AAAA-corrupted"); err == nil { t.Fatal("corrupted ciphertext must fail closed") }
	if _, err := box.Decrypt("not-a-token"); err == nil { t.Fatal("bad format must fail") }
}

func TestMasterKeyLifecycle(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateBox(dir, false); err != nil { t.Fatal(err) }
	b, err := os.ReadFile(filepath.Join(dir, "secrets", "master.key"))
	if err != nil || len(b) == 0 { t.Fatalf("master key not written: %v", err) }
	// 已有 account 但 key 丢失 → 禁用平台（返回错误），不崩溃、不重新生成
	if err := os.Remove(filepath.Join(dir, "secrets", "master.key")); err != nil { t.Fatal(err) }
	if _, err := LoadOrCreateBox(dir, true); err == nil { t.Fatal("missing key with accounts must error") }
}

func TestFlagHMAC(t *testing.T) {
	box, _ := LoadOrCreateBox(t.TempDir(), false)
	h1, h2 := box.FlagHMAC("flag{x}"), box.FlagHMAC("flag{x}")
	if h1 != h2 || len(h1) != 64 { t.Fatalf("hmac unstable: %s %s", h1, h2) }
	if box.FlagHMAC("flag{y}") == h1 { t.Fatal("different flags must differ") }
}
```

- [x] **Step 2: 跑测试确认失败** `go test ./platform/credential/ -v` → 编译失败（包不存在）。

- [x] **Step 3: 实现**

```go
// Package credential 管理主密钥、AES-256-GCM 密文与 HKDF 派生的 flag HMAC。
// 不写日志；解密失败一律 fail closed。
package credential

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/hkdf"
)

type Box struct{ encKey, hmacKey []byte }

func LoadOrCreateBox(keyDir string, hasAccounts bool) (*Box, error) {
	path := filepath.Join(keyDir, "secrets", "master.key")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if hasAccounts {
			return nil, errors.New("master.key 丢失且存在平台账号：平台功能已禁用，请恢复密钥后重启")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { return nil, err }
		buf := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, buf); err != nil { return nil, err }
		if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(buf)), 0o600); err != nil { return nil, err }
		raw = []byte(base64.StdEncoding.EncodeToString(buf))
	} else if err != nil {
		return nil, err
	}
	master, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(master) != 32 {
		return nil, errors.New("master.key 格式错误（需要 32 字节 base64）")
	}
	return &Box{encKey: derive(master, "ctftutor-platform-enc"), hmacKey: derive(master, "ctftutor-platform-hmac")}, nil
}

func derive(master []byte, info string) []byte {
	r := hkdf.New(sha256.New, master, nil, []byte(info))
	out := make([]byte, 32)
	_, _ = io.ReadFull(r, out)
	return out
}

func (b *Box) aead() (cipher.AEAD, error) {
	blk, err := aes.NewCipher(b.encKey)
	if err != nil { return nil, err }
	return cipher.NewGCM(blk)
}

func (b *Box) Encrypt(plain string) (string, error) {
	a, err := b.aead()
	if err != nil { return "", err }
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil { return "", err }
	ct := a.Seal(nonce, nonce, []byte(plain), nil)
	return "v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

func (b *Box) Decrypt(enc string) (string, error) {
	if !strings.HasPrefix(enc, "v1:") { return "", errors.New("未知密文版本") }
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	if err != nil || len(raw) < 13 { return "", errors.New("密文格式错误") }
	a, err := b.aead()
	if err != nil { return "", err }
	pt, err := a.Open(nil, raw[:12], raw[12:], nil)
	if err != nil { return "", fmt.Errorf("解密失败: %w", err) }
	return string(pt), nil
}

func (b *Box) FlagHMAC(flag string) string {
	m := hmac.New(sha256.New, b.hmacKey)
	m.Write([]byte(flag))
	return hex.EncodeToString(m.Sum(nil))
}
```

`golang.org/x/crypto` 若未在 go.mod：先 `go get golang.org/x/crypto@latest`（本机已配代理；若 Go 1.26 标准库已含 `crypto/hkdf`，优先用标准库并去掉 x/crypto 依赖）。

- [x] **Step 4: 跑测试** `go test ./platform/credential/ -v` → PASS。
- [x] **Step 5: Commit** `git add platform/credential go.mod go.sum && git commit -m "feat(platform): add credential box (AES-GCM + HKDF flag HMAC)"`

### Task 3: `platform/ctf2` 类型化客户端

**Files:**
- Create: `platform/ctf2/types.go`、`platform/ctf2/client.go`、`platform/ctf2/client_test.go`

**Interfaces:**
- Produces: `type Client struct{...}`；`New(baseURL, token string, hc *http.Client) *Client`；方法 `AgentMe(ctx) (AgentMe, error)`、`UserProfile(ctx) error`、`PracticeList(ctx, limit int, search string) (PracticeList, error)`、`PracticeChallenges(ctx, ground string, q ChallengeQuery) (ChallengePage, error)`、`ChallengeDetail(ctx, ground, id string) (Challenge, error)`、`SubmitFlag(ctx, ground, id string, flag, subFlagID string) (SubmitResult, error)`、`EnvStart/EnvGet/EnvExtend/EnvStop`；`type APIError struct{HTTPStatus int; Code, Message string; Retryable bool; RetryAfterMs int}`。

- [x] **Step 1: 写失败测试（fake httptest.Server）**

```go
package ctf2

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAgentMeAndErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" { t.Errorf("missing bearer") }
		switch r.URL.Path {
		case "/api/open/v1/user/agent/me/":
			json.NewEncoder(w).Encode(map[string]any{"scopes": []string{"practice:read"}, "allowed_tools": []string{"submit"}, "quotas": map[string]any{"max_environments": 1}})
		case "/api/open/v1/user/practice/g/challenges/c/submit/":
			w.WriteHeader(429)
			json.NewEncoder(w).Encode(map[string]any{"code": "submission_cooldown", "message": "cool down", "retryable": true, "retry_after_ms": 30000})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	me, err := c.AgentMe(context.Background())
	if err != nil || len(me.Scopes) != 1 { t.Fatalf("me=%+v err=%v", me, err) }
	_, err = c.SubmitFlag(context.Background(), "g", "c", "flag{x}", "")
	var ae *APIError
	if err == nil || !errors.As(err, &ae) || ae.Code != "submission_cooldown" || !ae.Retryable || ae.RetryAfterMs != 30000 || ae.HTTPStatus != 429 {
		t.Fatalf("error mapping wrong: %#v", err)
	}
}

func TestSubmitSendsConfirmationConstTrue(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		json.NewEncoder(w).Encode(map[string]any{"accepted": true, "submission_id": "s1", "attempt": 1, "is_solved": true})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	res, err := c.SubmitFlag(context.Background(), "g", "c", "flag{x}", "sub1")
	if err != nil || !res.Accepted { t.Fatalf("%+v %v", res, err) }
	if body["confirmation"] != true || body["flag"] != "flag{x}" || body["sub_flag_id"] != "sub1" {
		t.Fatalf("submit body wrong: %v", body)
	}
}

// 测试文件顶部 import "errors" 后直接用 errors.As(err, &ae)，不要自写封装。
```

- [x] **Step 2: 跑测试确认失败** `go test ./platform/ctf2/ -v` → 编译失败。

- [x] **Step 3: 实现 types.go + client.go**（核心）

```go
package ctf2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type APIError struct {
	HTTPStatus   int
	Code         string
	Message      string
	Retryable    bool
	RetryAfterMs int
}

func (e *APIError) Error() string { return fmt.Sprintf("ctf2 %d %s", e.HTTPStatus, e.Code) }

type AgentMe struct {
	Scopes       []string       `json:"scopes"`
	AllowedTools []string       `json:"allowed_tools"`
	Quotas       map[string]any `json:"quotas"`
}

type Practice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type PracticeList struct {
	Items []Practice `json:"items"`
	Total int        `json:"total"`
}

type ChallengeQuery struct {
	Page, Limit  int
	UnsolvedOnly bool
	Category     string
	Difficulty   string
}

type SubFlag struct {
	ID       string `json:"id"`
	IsSolved bool   `json:"is_solved"`
}

type Challenge struct {
	ID                string    `json:"id"`
	Title             string    `json:"title"`
	Category          string    `json:"category"`
	Difficulty        string    `json:"difficulty"`
	SubmissionType    string    `json:"submission_type"`
	FlagCompletionMode string   `json:"flag_completion_mode"`
	SubFlags          []SubFlag `json:"sub_flags"`
	IsSolved          bool      `json:"is_solved"`
	HasContainer      bool      `json:"has_container"`
	RequiresRunningTargetForSubmit bool `json:"requires_running_target_for_submit"`
	Points            int       `json:"points"`
	MaxAttempts       int       `json:"max_attempts"`
}

type ChallengePage struct {
	Items     []Challenge `json:"items"`
	Page      int         `json:"page"`
	PageSize  int         `json:"page_size"`
	Total     int         `json:"total"`
	TotalPage int         `json:"total_page"`
}

type SubmitResult struct {
	Accepted     bool   `json:"accepted"`
	SubmissionID string `json:"submission_id"`
	Attempt      int    `json:"attempt"`
	IsSolved     bool   `json:"is_solved"`
}

type Environment struct {
	EnvironmentID string   `json:"environment_id"`
	Status        string   `json:"status"`
	AccessReady   bool     `json:"access_ready"`
	AccessURLs    []string `json:"access_urls"`
	ExpiresAt     string   `json:"expires_at"`
}

type Client struct {
	base  string
	token string
	hc    *http.Client
}

func New(baseURL, token string, hc *http.Client) *Client {
	if hc == nil { hc = &http.Client{Timeout: 30 * time.Second} }
	return &Client{base: baseURL, token: token, hc: hc}
}

// do 发出请求并做统一错误映射。请求/响应体绝不写日志（flag 在 submit body 里）。
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil { return err }
		rd = bytes.NewReader(buf)
	}
	u := c.base + path
	if len(q) > 0 { u += "?" + q.Encode() }
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil { return err }
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil { return err }
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil { return err }
	if resp.StatusCode >= 400 {
		ae := &APIError{HTTPStatus: resp.StatusCode}
		var p struct {
			Code         string `json:"code"`
			Message      string `json:"message"`
			Retryable    bool   `json:"retryable"`
			RetryAfterMs int    `json:"retry_after_ms"`
		}
		_ = json.Unmarshal(raw, &p)
		ae.Code, ae.Message, ae.Retryable, ae.RetryAfterMs = p.Code, p.Message, p.Retryable, p.RetryAfterMs
		return ae
	}
	if out != nil { return json.Unmarshal(raw, out) }
	return nil
}

func (c *Client) AgentMe(ctx context.Context) (AgentMe, error) {
	var me AgentMe
	err := c.do(ctx, "GET", "/api/open/v1/user/agent/me/", nil, nil, &me)
	return me, err
}

func (c *Client) UserProfile(ctx context.Context) error {
	return c.do(ctx, "GET", "/api/open/v1/user/profile/", nil, nil, nil)
}

func (c *Client) PracticeList(ctx context.Context, limit int, search string) (PracticeList, error) {
	var pl PracticeList
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if search != "" { q.Set("search", search) }
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/", q, nil, &pl)
	return pl, err
}

func (c *Client) PracticeChallenges(ctx context.Context, ground string, cq ChallengeQuery) (ChallengePage, error) {
	var cp ChallengePage
	q := url.Values{"page": {strconv.Itoa(cq.Page)}, "limit": {strconv.Itoa(cq.Limit)}}
	if cq.UnsolvedOnly { q.Set("unsolved_only", "true") }
	if cq.Category != "" { q.Set("category", cq.Category) }
	if cq.Difficulty != "" { q.Set("difficulty", cq.Difficulty) }
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/", q, nil, &cp)
	return cp, err
}

func (c *Client) ChallengeDetail(ctx context.Context, ground, id string) (Challenge, error) {
	var ch Challenge
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/", nil, nil, &ch)
	return ch, err
}

func (c *Client) SubmitFlag(ctx context.Context, ground, id, flag, subFlagID string) (SubmitResult, error) {
	var sr SubmitResult
	body := map[string]any{"flag": flag, "confirmation": true} // confirmation 恒为 true，不是可传参数
	if subFlagID != "" { body["sub_flag_id"] = subFlagID }
	err := c.do(ctx, "POST", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/submit/", nil, body, &sr)
	return sr, err
}
```

DTO 字段名以 `data/tasks/2071/i5264/user.json` 实际 schema 为准逐个核对（M0 事实验证的一部分），环境/附件接口同理补 `EnvStart/EnvGet/EnvExtend/EnvStop`（同 `do` 模式，M1 Task 9 使用前必须就位）。

- [x] **Step 4: 跑测试** `go test ./platform/ctf2/ -v` → PASS。
- [x] **Step 5: Commit** `git add platform/ctf2 && git commit -m "feat(platform): add typed ctf2 openapi client with error mapping"`

### Task 4: `platform/gateway` 限流/熔断/runs 记录

**Files:**
- Create: `platform/gateway/gateway.go`、`platform/gateway/gateway_test.go`

**Interfaces:**
- Consumes: `platform/ctf2.APIError`。
- Produces: `type Recorder interface { RecordRun(ctx context.Context, r RunRecord) }`；`type RunRecord struct{AccountID int64; Operation, RequestSHA string; HTTPStatus int; ErrorCode string; Retryable bool; RetryAfterMs, ElapsedMs int}`；`type Gateway struct{...}`；`New(rec Recorder, now func() time.Time) *Gateway`；`(*Gateway).Do(ctx context.Context, accountID int64, op string, fn func() error) error`（内部：熔断检查→执行→记录 runs→更新熔断计数）。

- [x] **Step 1: 写失败测试**

```go
package gateway

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeRec struct{ runs []RunRecord }
func (f *fakeRec) RecordRun(_ context.Context, r RunRecord) { f.runs = append(f.runs, r) }

func TestRecordsRunsAndOpensCircuit(t *testing.T) {
	rec := &fakeRec{}
	now := time.Now()
	g := New(rec, func() time.Time { return now })
	ctx := context.Background()
	// 连续 3 次 5xx → circuit_break
	for i := 0; i < 3; i++ {
		_ = g.Do(ctx, 1, "op", func() error {
			return &ctf2.APIError{HTTPStatus: 503, Code: "upstream", Retryable: true}
		})
	}
	if len(rec.runs) != 3 { t.Fatalf("runs=%d", len(rec.runs)) }
	err := g.Do(ctx, 1, "op", func() error { t.Fatal("circuit open must not call fn"); return nil })
	if !errors.Is(err, ErrCircuitOpen) { t.Fatalf("want ErrCircuitOpen, got %v", err) }
	// 60 秒后熔断半开，允许一次
	now = now.Add(61 * time.Second)
	called := false
	_ = g.Do(ctx, 1, "op", func() error { called = true; return nil })
	if !called { t.Fatal("half-open should allow one call") }
}
```

- [x] **Step 2: 跑测试确认失败** → 编译失败。
- [x] **Step 3: 实现**（核心逻辑）

```go
package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Autumn-27/artex/platform/ctf2"
)

var ErrCircuitOpen = errors.New("平台熔断中，请稍后重试")

type RunRecord struct {
	AccountID    int64
	Operation    string
	RequestSHA   string
	HTTPStatus   int
	ErrorCode    string
	Retryable    bool
	RetryAfterMs int
	ElapsedMs    int
}

type Recorder interface{ RecordRun(context.Context, RunRecord) }

type circuit struct{ fails int; openedAt time.Time }

type Gateway struct {
	rec Recorder
	now func() time.Time
	mu  sync.Mutex
	cs  map[int64]*circuit
}

func New(rec Recorder, now func() time.Time) *Gateway {
	return &Gateway{rec: rec, now: now, cs: map[int64]*circuit{}}
}

// Do 包装一次出站调用：连续 3 次 5xx 熔断 60 秒；每次调用记录 platform_runs。
func (g *Gateway) Do(ctx context.Context, accountID int64, op string, fn func() error) error {
	g.mu.Lock()
	c := g.cs[accountID]
	if c == nil { c = &circuit{}; g.cs[accountID] = c }
	if c.fails >= 3 && g.now().Sub(c.openedAt) < 60*time.Second {
		g.mu.Unlock()
		return ErrCircuitOpen
	}
	g.mu.Unlock()

	start := g.now()
	err := fn()
	rec := RunRecord{AccountID: accountID, Operation: op, ElapsedMs: int(g.now().Sub(start) / time.Millisecond)}
	var ae *ctf2.APIError
	if errors.As(err, &ae) {
		rec.HTTPStatus, rec.ErrorCode, rec.Retryable, rec.RetryAfterMs = ae.HTTPStatus, ae.Code, ae.Retryable, ae.RetryAfterMs
	} else if err != nil {
		rec.ErrorCode = "transport_error"
	}
	g.rec.RecordRun(ctx, rec)

	g.mu.Lock()
	defer g.mu.Unlock()
	if ae != nil && ae.HTTPStatus >= 500 {
		c.fails++
		c.openedAt = g.now()
	} else if err == nil {
		c.fails = 0
	}
	return err
}
```

- [x] **Step 4: 跑测试** `go test ./platform/gateway/ -v` → PASS。
- [x] **Step 5: Commit** `git add platform/gateway && git commit -m "feat(platform): add gateway circuit breaker and run recording"`

### Task 5: `platform/align` 对齐纯函数

**Files:**
- Create: `platform/align/align.go`、`platform/align/align_test.go`

**Interfaces:**
- Consumes: `platform/ctf2.Challenge`。
- Produces: `type FieldStatus string`（`aligned/pending`）；`type Field struct{Raw any; Mapped any; Status FieldStatus; Reason string}`；`type Result struct{Fields map[string]Field; SuiteMode, SubmissionType string; Status string}`；`func Evaluate(ch ctf2.Challenge) Result`；`func ApplyOverride(r Result, ov map[string]string) Result`；`func CanonicalCategory(raw string) (string, bool)`（六赛道严格版，与 `server/challenge_import.go:68 canonicalCategory` 同源取值，不 import server）。

- [x] **Step 1: 写失败测试**

```go
package align

import "testing"

func TestCategoryAndPending(t *testing.T) {
	cases := map[string]string{"Web": "web", "PWN": "pwn", "Reverse": "rev", "Crypto": "crypto", "Misc": "misc", "Forensics": "forensics"}
	for raw, want := range cases {
		if got, ok := CanonicalCategory(raw); !ok || got != want { t.Errorf("%s => %s %v", raw, got, ok) }
	}
	if _, ok := CanonicalCategory("Blockchain"); ok { t.Error("unknown category must not map") }
}

func TestEvaluatePendingAndOverride(t *testing.T) {
	r := Evaluate(challengeFixture("Blockchain", "简单"))
	if r.Status != "pending" || r.Fields["category"].Status != "pending" { t.Fatalf("%+v", r) }
	r2 := ApplyOverride(r, map[string]string{"category": "web"})
	if r2.Status != "aligned" || r2.Fields["category"].Mapped != "web" { t.Fatalf("%+v", r2) }
	// 非法 override 保持 pending
	r3 := ApplyOverride(r, map[string]string{"category": "blockchain"})
	if r3.Status != "pending" { t.Fatal("invalid override must stay pending") }
}

func TestSuiteModes(t *testing.T) {
	if got := Evaluate(challengeFixture("Web", "easy")).SuiteMode; got != "single" { t.Fatal(got) }
	anyCh := challengeFixture("Web", "easy")
	anyCh.FlagCompletionMode = "any"
	anyCh.SubFlags = []ctf2.SubFlag{{ID: "a"}, {ID: "b"}}
	if got := Evaluate(anyCh).SuiteMode; got != "any" { t.Fatal(got) }
	dup := anyCh
	dup.SubFlags = []ctf2.SubFlag{{ID: "a"}, {ID: "a"}}
	if got := Evaluate(dup); got.Status != "pending" { t.Fatal("duplicate sub_flag id must pend") }
}
```

`challengeFixture(cat, diff string) ctf2.Challenge` 在测试文件内定义（Title/ID 等最小字段）。

- [x] **Step 2: 跑测试确认失败** → 编译失败。
- [x] **Step 3: 实现**（核心）

```go
// Package align 是平台字段 → 本地字段的纯函数映射；未知值进 pending，绝不静默归 misc。
package align

import (
	"strings"

	"github.com/Autumn-27/artex/platform/ctf2"
)

type FieldStatus string

const (
	Aligned FieldStatus = "aligned"
	Pending FieldStatus = "pending"
)

type Field struct {
	Raw    any         `json:"raw"`
	Mapped any         `json:"mapped"`
	Status FieldStatus `json:"status"`
	Reason string      `json:"reason"`
}

type Result struct {
	Fields         map[string]Field `json:"fields"`
	SuiteMode      string           `json:"suite_mode"`
	SubmissionType string           `json:"submission_type"`
	Status         string           `json:"status"` // aligned | pending
}

var categories = map[string]string{
	"web": "web", "pwn": "pwn", "rev": "rev", "reverse": "rev", "re": "rev",
	"crypto": "crypto", "misc": "misc", "forensics": "forensics", "forensic": "forensics",
}

func CanonicalCategory(raw string) (string, bool) {
	v, ok := categories[strings.ToLower(strings.TrimSpace(raw))]
	return v, ok
}

var difficulties = map[string]string{
	"easy": "easy", "简单": "easy", "入门": "easy",
	"medium": "medium", "中等": "medium", "normal": "medium",
	"hard": "hard", "困难": "hard", "difficult": "hard",
}

func Evaluate(ch ctf2.Challenge) Result {
	r := Result{Fields: map[string]Field{}, SubmissionType: "unknown", SuiteMode: "unknown"}
	if cat, ok := CanonicalCategory(ch.Category); ok {
		r.Fields["category"] = Field{Raw: ch.Category, Mapped: cat, Status: Aligned}
	} else {
		r.Fields["category"] = Field{Raw: ch.Category, Status: Pending, Reason: "未知赛道，需人工 override"}
	}
	if diff, ok := difficulties[strings.ToLower(strings.TrimSpace(ch.Difficulty))]; ok {
		r.Fields["difficulty"] = Field{Raw: ch.Difficulty, Mapped: diff, Status: Aligned}
	} else {
		r.Fields["difficulty"] = Field{Raw: ch.Difficulty, Status: Pending, Reason: "未知难度，需人工 override"}
	}
	if ch.SubmissionType == "flag" {
		r.SubmissionType = "flag"
		r.Fields["submission"] = Field{Raw: ch.SubmissionType, Mapped: "flag", Status: Aligned}
	} else {
		r.Fields["submission"] = Field{Raw: ch.SubmissionType, Status: Pending, Reason: "v1 仅支持 flag 题"}
	}
	ids := map[string]bool{}
	dup := false
	for _, sf := range ch.SubFlags {
		if sf.ID == "" || ids[sf.ID] { dup = true }
		ids[sf.ID] = true
	}
	switch {
	case len(ch.SubFlags) == 0:
		r.SuiteMode = "single"
	case dup:
		r.Fields["suite"] = Field{Raw: len(ch.SubFlags), Status: Pending, Reason: "sub_flags id 缺失或重复"}
	case ch.FlagCompletionMode == "any":
		r.SuiteMode = "any"
	case ch.FlagCompletionMode == "all":
		r.SuiteMode = "all"
	default:
		r.Fields["suite"] = Field{Raw: ch.FlagCompletionMode, Status: Pending, Reason: "未知 flag_completion_mode"}
	}
	r.Status = "aligned"
	for _, f := range r.Fields {
		if f.Status == Pending { r.Status = "pending" }
	}
	return r
}

func ApplyOverride(r Result, ov map[string]string) Result {
	for key, val := range ov {
		f, ok := r.Fields[key]
		if !ok || f.Status != Pending { continue }
		switch key {
		case "category":
			if v, ok := CanonicalCategory(val); ok {
				f.Mapped, f.Status, f.Reason = v, Aligned, "人工 override"
				r.Fields[key] = f
			}
		case "difficulty":
			if v, ok := difficulties[strings.ToLower(strings.TrimSpace(val))]; ok {
				f.Mapped, f.Status, f.Reason = v, Aligned, "人工 override"
				r.Fields[key] = f
			}
		}
	}
	r.Status = "aligned"
	for _, f := range r.Fields {
		if f.Status == Pending { r.Status = "pending" }
	}
	return r
}
```

- [x] **Step 4: 跑测试** `go test ./platform/align/ -v` → PASS。
- [x] **Step 5: Commit** `git add platform/align && git commit -m "feat(platform): add pure alignment ledger evaluation"`

### Task 6: 账号 API + 功能开关 + 平台设置页

**Files:**
- Create: `server/platform_api.go`（本任务先放 account 部分）、`server/platform_api_test.go`
- Create: `web/src/app/(main)/ctf/platform/page.tsx`
- Modify: `server/server.go`（路由注册，挂在 JWT 保护区内）

**Interfaces:**
- Consumes: Task 1 CRUD、Task 2 `credential.Box`、Task 3 client、Task 4 gateway、`db.GetSetting`（`db/settings.go:9`）。
- Produces: `Server.platformDeps`（box/gateway 懒加载）、`Server.platformEnabled() bool`、路由 `GET/POST /api/platform/accounts`、`PUT /api/platform/accounts/{id}`、`POST .../test`、`POST .../disable`。

- [x] **Step 1: 写失败测试（server）**

```go
func TestPlatformDisabledByDefault(t *testing.T) {
	s := newTestServer(t) // 沿用 server 包既有测试 server 构造
	rec := doJSON(t, s, "GET", "/api/platform/accounts", nil, ownerToken(t, s))
	if rec.Code != 503 { t.Fatalf("platform.enabled default off must 503, got %d", rec.Code) }
}

func TestAccountCreateEncryptsAndNeverEchoes(t *testing.T) {
	s := newTestServer(t)
	enableSetting(t, s, "platform.enabled")
	rec := doJSON(t, s, "POST", "/api/platform/accounts", map[string]any{
		"label": "main", "identity_kind": "agent", "token": "tok-secret-123",
	}, ownerToken(t, s))
	if rec.Code != 200 { t.Fatalf("create: %d %s", rec.Code, rec.Body) }
	if strings.Contains(rec.Body.String(), "tok-secret-123") { t.Fatal("token echoed in response") }
	list := doJSON(t, s, "GET", "/api/platform/accounts", nil, ownerToken(t, s))
	if strings.Contains(list.Body.String(), "credential_enc") || strings.Contains(list.Body.String(), "tok-secret-123") {
		t.Fatal("list must not leak ciphertext or token")
	}
	var stored string
	if err := s.m.pg.QueryRow(`SELECT credential_enc FROM platform_accounts WHERE label='main'`).Scan(&stored); err != nil { t.Fatal(err) }
	if !strings.HasPrefix(stored, "v1:") || strings.Contains(stored, "tok-secret-123") { t.Fatal("not encrypted at rest") }
}
```

`doJSON`/`ownerToken`/`newTestServer`/`enableSetting` 参照 server 包既有测试 helper 风格补齐（无现成则在测试文件内实现最小版：httptest + `s.mux`、JWT 用 `s.issueToken` 既有函数）。

- [x] **Step 2: 跑测试确认失败** `go test ./server/ -run TestPlatform -v` → 404/编译失败。
- [x] **Step 3: 实现 account API 与开关**

```go
// server/platform_api.go（account 部分）
func (s *Server) platformEnabled() bool {
	if v := os.Getenv("ARTEX_PLATFORM_ENABLED"); v != "" { return v == "1" || v == "true" }
	v, ok, err := s.m.pg.GetSetting("platform.enabled")
	return err == nil && ok && (v == "1" || v == "true")
}

func (s *Server) requirePlatform(w http.ResponseWriter) bool {
	if !s.platformEnabled() { writeErr(w, 503, "平台功能未启用"); return false }
	return true
}

func (s *Server) pgListPlatformAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) { return }
	if !s.ensureOwner(w, r) { return } // 沿用 server/users.go 既有 owner 判定
	rows, err := s.m.pg.Query(`SELECT id,label,identity_kind,status,last_error_code FROM platform_accounts ORDER BY id`)
	if err != nil { writeErr(w, 500, err.Error()); return }
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64; var label, kind, status, lastErr string
		if err := rows.Scan(&id, &label, &kind, &status, &lastErr); err != nil { writeErr(w, 500, err.Error()); return }
		out = append(out, map[string]any{"id": id, "label": label, "identity_kind": kind, "status": status, "last_error_code": lastErr, "configured": true})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func (s *Server) pgCreatePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) { return }
	if !s.ensureOwner(w, r) { return }
	var req struct {
		Label        string `json:"label"`
		IdentityKind string `json:"identity_kind"`
		Token        string `json:"token"`
		CredentialRef string `json:"credential_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { writeErr(w, 400, "请求格式错误"); return }
	if req.IdentityKind != "agent" && req.IdentityKind != "pat" { writeErr(w, 400, "identity_kind 只能是 agent/pat"); return }
	enc, ref := "", strings.TrimSpace(req.CredentialRef)
	if ref == "" {
		if strings.TrimSpace(req.Token) == "" { writeErr(w, 400, "token 与 credential_ref 至少提供一个"); return }
		var err error
		enc, err = s.platformBox().Encrypt(req.Token) // platformBox 懒加载 LoadOrCreateBox(keyDir, hasAccounts)
		if err != nil { writeErr(w, 500, "凭据加密失败: "+err.Error()); return }
	}
	uid := ctxUserID(r) // server/auth.go 既有 context key
	id, err := s.m.pg.CreatePlatformAccount(req.Label, req.IdentityKind, enc, ref, uid)
	if err != nil { writeErr(w, 400, "创建失败: "+err.Error()); return }
	writeJSON(w, 200, map[string]any{"id": id, "configured": true})
}
```

`test` 探活 handler：`identity_kind=agent` → gateway 包 `AgentMe` 并保存 scopes/allowed_tools/quota；`pat` → `UserProfile` + `PracticeList(limit=1)` 探活，快照允许为空；成功 `status='ok'` 否则 `error`+`last_error_code`。`disable` 置 `status='disabled'` 并写 `platform_audit(event='account_disabled', ref_type='account')`。

路由注册（server.go JWT 区，与其他 `/api/...` 并列）：

```go
mux.HandleFunc("GET /api/platform/accounts", s.pgListPlatformAccounts)
mux.HandleFunc("POST /api/platform/accounts", s.pgCreatePlatformAccount)
mux.HandleFunc("PUT /api/platform/accounts/{id}", s.pgUpdatePlatformAccount)
mux.HandleFunc("POST /api/platform/accounts/{id}/test", s.pgTestPlatformAccount)
mux.HandleFunc("POST /api/platform/accounts/{id}/disable", s.pgDisablePlatformAccount)
```

- [x] **Step 4: 平台设置页 UI**（`web/src/app/(main)/ctf/platform/page.tsx`）：账号表格（label/kind/status/操作）、添加对话框（token `type="password"`）、测试/禁用按钮、grant 管理区占位（M3 Task 15 填）。导航入口加到 CTF 侧栏。`cd web && npm run check` 通过。
- [x] **Step 5: 跑测试 + UI 验收** `go test ./server/ -run TestPlatform -v` PASS；headless Edge 打开 `/ctf/platform` 截图确认无横向溢出、添加对话框可用。
- [x] **Step 6: Commit** `git add server/platform_api.go server/platform_api_test.go server/server.go web/src && git commit -m "feat(platform): add account api, feature switches and settings page"`

### Task 7: 拉题代理 + preview 对齐账本

**Files:**
- Modify: `server/platform_api.go`、`server/platform_api_test.go`
- Modify: `db/platform.go`（加 `UpsertPlatformChallenge`）

**Interfaces:**
- Consumes: Task 3 `PracticeList/PracticeChallenges/ChallengeDetail`、Task 5 `align.Evaluate/ApplyOverride`。
- Produces: `db.UpsertPlatformChallenge(accountID int64, ch ctf2.Challenge, ground string, raw []byte) (db.PlatformChallenge, error)`；路由 `GET /api/platform/accounts/{id}/practice`、`GET .../practice/{ground}/challenges`、`POST /api/platform/pull/preview`。

- [x] **Step 1: 写失败测试**

```go
func TestPreviewWritesLedgerAndPendsUnknown(t *testing.T) {
	s := newTestServer(t)
	enableSetting(t, s, "platform.enabled")
	seedAccount(t, s) // 直接 INSERT 一行 agent 账号（credential_enc 用测试 box 加密 "tok"）
	fake := fakeCTF2Server(t) // httptest：practice 列表 1 场、题目列表 1 题、detail 返回 category="Blockchain"
	defer fake.Close()
	pointAccountAt(t, s, fake.URL) // 测试用 base_url 注入点（见 Step 3）
	rec := doJSON(t, s, "POST", "/api/platform/pull/preview", map[string]any{
		"account_id": 1, "ground": "g1", "challenge_ids": []string{"c1"},
	}, ownerToken(t, s))
	if rec.Code != 200 { t.Fatalf("%d %s", rec.Code, rec.Body) }
	var status string
	if err := s.m.pg.QueryRow(`SELECT alignment_status FROM platform_challenges WHERE challenge_id='c1'`).Scan(&status); err != nil { t.Fatal(err) }
	if status != "pending" { t.Fatalf("unknown category must pend, got %s", status) }
	// 重复 preview 同 payload → 幂等返回既有行，不重复插
	rec2 := doJSON(t, s, "POST", "/api/platform/pull/preview", map[string]any{"account_id": 1, "ground": "g1", "challenge_ids": []string{"c1"}}, ownerToken(t, s))
	if rec2.Code != 200 { t.Fatal(rec2.Code) }
	var n int
	s.m.pg.QueryRow(`SELECT count(*) FROM platform_challenges WHERE challenge_id='c1'`).Scan(&n)
	if n != 1 { t.Fatalf("preview not idempotent: %d rows", n) }
}

func TestChallengeListPaginationPassthrough(t *testing.T) {
	// fake 返回 total=250/page_size=100 → 响应必须透传 total/total_page 且 items 不静默截断提示缺失
	// 断言 JSON 含 total=250 与 total_page=3
}
```

- [x] **Step 2: 跑测试确认失败** → 404。
- [x] **Step 3: 实现**

```go
// preview 主体（server/platform_api.go）
func (s *Server) pgPlatformPullPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) { return }
	if !s.ensureOwner(w, r) { return }
	var req struct {
		AccountID    int64    `json:"account_id"`
		Ground       string   `json:"ground"`
		ChallengeIDs []string `json:"challenge_ids"`
		Overrides    map[string]map[string]string `json:"overrides"` // remote_key -> {category,difficulty}
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { writeErr(w, 400, "请求格式错误"); return }
	client, acct, err := s.platformClient(req.AccountID) // 解密 token（或读 credential_ref），构造 ctf2.New(base, token, nil)
	if err != nil { writeErr(w, 400, err.Error()); return }
	type item struct {
		RemoteKey string `json:"remote_key"`
		Title string `json:"title"`
		Alignment any `json:"alignment"`
		Status string `json:"status"`
		LocalTaskID int64 `json:"local_task_id"`
		PendingFields []string `json:"pending_fields"`
	}
	items := []item{}
	for _, cid := range req.ChallengeIDs {
		ch, err := client.ChallengeDetail(r.Context(), req.Ground, cid)
		if err != nil { writeErr(w, 502, "拉取题目失败: "+platformErrCode(err)); return }
		raw, _ := json.Marshal(ch) // raw_payload 剥离 download_url/签名 URL：DTO 不含这些字段即天然满足
		remoteKey := fmt.Sprintf("ctf2:%d:practice:%s:%s", acct.ID, req.Ground, cid)
		res := align.Evaluate(ch)
		if ov, ok := req.Overrides[remoteKey]; ok { res = align.ApplyOverride(res, ov) }
		pc, err := s.m.pg.UpsertPlatformChallenge(acct.ID, req.Ground, ch, res, raw)
		if err != nil { writeErr(w, 500, err.Error()); return }
		items = append(items, item{RemoteKey: remoteKey, Title: ch.Title, Alignment: res, Status: pc.AlignmentStatus, LocalTaskID: pc.LocalTaskID})
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
```

`UpsertPlatformChallenge`：`remote_key` 冲突时比对 `payload_sha256`——相同则只更新 `last_seen_at` 返回既有行；不同且 `local_task_id` 非空 → `alignment_status='conflict'` 并返回差异（不自动改题）；本地任务已软删 → `degraded`（spec §7.2.5）。两个代理 GET 端点按 Task 3 query 透传并返回 `items/total/total_page`（练习场列表 `limit=100` + `total`，无 page——UI 显示「已取 M/共 N」）。

- [x] **Step 4: 跑测试** `go test ./server/ -run 'TestPreview|TestChallengeList' -v` → PASS。
- [x] **Step 5: 拉题弹窗 UI**：题库页「从 CTF2 拉题」按钮 → 练习场选择（含 M/N 提示）→ 题目勾选（分页）→ 对齐预览（pending 字段下拉 override）→ 确认（commit 在 Task 9 接线，本任务按钮 disabled 并标注）。`npm run check` + headless Edge 验收。
- [x] **Step 6: Commit** `git add server db web/src && git commit -m "feat(platform): add pull preview with alignment ledger and pagination"`

M0 出口：按 spec §14 用真实 CTF2 token 人工跑一次 whoami/拉题（用户在 UI 操作），失败走降级列。

---

## M1 建题与派发

### Task 8: `probe.platform_submission` 类型 + 纯函数评估

**Files:**
- Modify: `probe/probe.go:27-33`（常量）、`:74-81`（Validate）
- Create: `probe/platform_submission.go`、`probe/platform_submission_test.go`

**Interfaces:**
- Produces: `probe.TypePlatformSubmission = "platform_submission"`；`probe.EvaluatePlatformSubmission(mode string, states map[string]string) bool`（mode=single/any/all；states 为 sub_flag_id→state，single 用键 `""`；`submitted` 才计通过）。

- [x] **Step 1: 写失败测试**

```go
package probe

import "testing"

func TestValidateAcceptsPlatformSubmission(t *testing.T) {
	p := Probe{ID: "platform", Type: TypePlatformSubmission, Spec: map[string]any{"mode": "single"}}
	if err := p.Validate(); err != nil { t.Fatal(err) }
}

func TestEvaluatePlatformSubmission(t *testing.T) {
	cases := []struct {
		mode   string
		states map[string]string
		want   bool
	}{
		{"single", map[string]string{"": "submitted"}, true},
		{"single", map[string]string{"": "rejected"}, false},
		{"any", map[string]string{"a": "rejected", "b": "submitted"}, true},
		{"all", map[string]string{"a": "submitted", "b": "submitted"}, true},
		{"all", map[string]string{"a": "submitted", "b": "unknown"}, false},
		{"all", map[string]string{}, false},
		{"unknown", map[string]string{"": "submitted"}, false}, // 未知模式恒不通过
	}
	for _, c := range cases {
		if got := EvaluatePlatformSubmission(c.mode, c.states); got != c.want {
			t.Errorf("%s %v => %v want %v", c.mode, c.states, got, c.want)
		}
	}
}
```

- [x] **Step 2: 跑测试确认失败** `go test ./probe/ -run 'TestValidateAccepts|TestEvaluatePlatform' -v` → 编译失败。
- [x] **Step 3: 实现**

```go
// probe/platform_submission.go —— 纯函数，不查 DB、不联网；facts 由 server 层取好传入。
package probe

func EvaluatePlatformSubmission(mode string, states map[string]string) bool {
	switch mode {
	case "single":
		return states[""] == "submitted"
	case "any":
		for _, st := range states {
			if st == "submitted" { return true }
		}
		return false
	case "all":
		if len(states) == 0 { return false }
		for _, st := range states {
			if st != "submitted" { return false }
		}
		return true
	default:
		return false
	}
}
```

`probe.go` 加常量 `TypePlatformSubmission = "platform_submission"` 并加入 Validate 白名单（五类型 case 后追加）。

- [x] **Step 4: 跑测试** `go test ./probe/ -v` → 全绿（含既有探针回归）。
- [x] **Step 5: Commit** `git add probe && git commit -m "feat(probe): add platform_submission type and pure evaluator"`

### Task 9: commit 建题（含附件、回滚）+ 环境生命周期 + 派发前置校验

**Files:**
- Modify: `server/platform_api.go`、`server/platform_api_test.go`
- Modify: `server/challenge_dispatch.go:87-162`（startTask 前置校验）
- Modify: `server/challenge_card_api.go`（平台专用写卡路径——不动既有 409 守卫）

**Interfaces:**
- Consumes: `Manager.CreateTaskWithOptions/SetTaskChallengeMeta/DeleteTask/AddChallengeFile/ReplaceCheckpoints`（server 层编排）、Task 3 环境接口、Task 8 探针类型。
- Produces: `POST /api/platform/pull/commit`、`POST /api/platform/challenges/{id}/environment/start|extend`、`DELETE .../environment`、`s.writePlatformConnectionInfo(taskID int64, pc db.PlatformChallenge) error`（受控例外）。

- [x] **Step 1: 写失败测试**

```go
func TestCommitBuildsTaskAndRollsBackOnFailure(t *testing.T) {
	s := newTestServer(t)
	enableSetting(t, s, "platform.enabled")
	// 准备：aligned 的 platform_challenges 两行，第二行附件下载 fake 返回 500
	rec := doJSON(t, s, "POST", "/api/platform/pull/commit", map[string]any{"remote_keys": []string{key1, key2}}, ownerToken(t, s))
	if rec.Code == 200 { t.Fatal("attachment failure must fail whole commit") }
	var n int
	s.m.pg.QueryRow(`SELECT count(*) FROM tasks WHERE id > $1`, beforeMaxTaskID(t, s)).Scan(&n)
	if n != 0 { t.Fatalf("rollback left %d orphan tasks", n) }
}

func TestDispatchPrecheckRequiresCurrentEnv(t *testing.T) {
	// has_container=true 且 ConnectionInfo 空 → start 409
	// 环境 ready 后经平台路径写卡+登记 scope → start 成功，seed 含靶机地址
	// 环境 stop→start 换新地址且任务未派发 → 平台路径可重写；已派发 → 409
}

func TestScopeKindsOnlyIPOrSubdomain(t *testing.T) {
	// access_urls = ["http://10.0.0.5:8080", "nc target.example 1337"]
	// → task_scope 恰两行：ip/10.0.0.5 与 subdomain/target.example，source='manual'
	// access_urls 含 CIDR（如 10.0.0.0/24）→ 拒绝登记并返回错误
}
```

- [x] **Step 2: 跑测试确认失败** → 404/编译失败。
- [x] **Step 3: 实现 commit 编排**

```go
func (s *Server) pgPlatformPullCommit(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) { return }
	if !s.ensureOwner(w, r) { return }
	var req struct {
		RemoteKeys []string `json:"remote_keys"`
		Mode       string   `json:"mode"` // solve | coach
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { writeErr(w, 400, "请求格式错误"); return }
	if req.Mode != "solve" && req.Mode != "coach" { writeErr(w, 400, "平台题只支持 solve/coach"); return }
	created := []int64{}
	rollback := func() {
		for _, id := range created { _ = s.m.DeleteTask(id) } // 复用 commitChallengeImport 补偿模式
	}
	results := []map[string]any{}
	for _, key := range req.RemoteKeys {
		pc, err := s.m.pg.PlatformChallengeByRemoteKey(key)
		if err != nil { rollback(); writeErr(w, 404, "未知 remote_key"); return }
		if pc.AlignmentStatus != "aligned" { rollback(); writeErr(w, 422, "存在未对齐字段，请先 override"); return }
		if pc.SubmissionType != "flag" { rollback(); writeErr(w, 422, "v1 仅支持 flag 题"); return }
		if pc.LocalTaskID != 0 { results = append(results, map[string]any{"remote_key": key, "task_id": pc.LocalTaskID, "idempotent": true}); continue }
		task, err := s.m.CreateTaskWithOptions(pc.Description(), pc.Goal(), CreateTaskOptions{Name: pc.Title()})
		if err != nil { rollback(); writeErr(w, 500, err.Error()); return }
		created = append(created, taskID(task))
		card := pc.CardForCommit(req.Mode) // Category/Difficulty 取 alignment 映射值；Origin="ctf2"；ConnectionInfo=""；VerifyMode="manual"
		if err := s.m.SetTaskChallengeMeta(taskID(task), card, req.Mode, ctxUserID(r)); err != nil { rollback(); writeErr(w, 500, err.Error()); return }
		if err := s.downloadPlatformAttachments(taskID(task), pc); err != nil { rollback(); writeErr(w, 502, "附件下载失败，已回滚"); return }
		if err := s.m.ReplaceCheckpoints(taskID(task), []db.Checkpoint{pc.PlatformCheckpoint()}); err != nil { rollback(); writeErr(w, 500, err.Error()); return }
		if err := s.m.pg.LinkPlatformChallengeTask(pc.ID, taskID(task)); err != nil { rollback(); writeErr(w, 500, err.Error()); return }
		results = append(results, map[string]any{"remote_key": key, "task_id": taskID(task)})
	}
	writeJSON(w, 200, map[string]any{"items": results})
}
```

`pc.PlatformCheckpoint()` 产出 `{ID:"platform", Title:"平台提交", Probe:{Type:"platform_submission", Spec:{platform_challenge_id, mode, sub_flag_ids}}}`（spec §7.3.2）。

- [x] **Step 4: 实现环境接口与平台专用写卡**

```go
// 受控例外：仅平台题、未派发（card.DispatchedAt=="" 且引擎未启动）、写卡与 scope 登记同事务。
func (s *Server) writePlatformConnectionInfo(taskID int64, pc db.PlatformChallenge, card db.ChallengeCard, mainURL string, hosts []scopeHost) error {
	if card.DispatchedAt != "" { return errConflict("已派发任务不能改写靶机地址，请软删重建") }
	return s.m.pg.WithTx(func(tx *db.Tx) error {
		card.ConnectionInfo = mainURL
		if err := tx.SetTaskChallengeMeta(taskID, card); err != nil { return err }
		for _, h := range hosts {
			if err := tx.AddAgentScope(taskID, h.kind, h.value, "ctf2 env "+pc.EnvironmentID, "manual"); err != nil { return err }
		}
		return nil
	})
}
```

`WithTx`/`Tx` 若 db 包无现成事务封装，参照 `db` 既有事务代码（如归档恢复）实现；scope host 解析：`http/https` 取 host:port、`nc` 取 host+port，IP→`ip`、域名→`subdomain`，CIDR/通配直接拒绝。环境 start 后轮询 `access_ready`，保存 `environment_id/status/urls/expires_at`，再调上面的写卡路径。

`startTask` 前置校验（`challenge_dispatch.go` 开头）：

```go
if pc, ok, err := s.m.pg.PlatformChallengeByTask(taskID); err == nil && ok && pc.HasContainer() {
	if card.ConnectionInfo == "" || !pc.ConnectionInfoMatches(card.ConnectionInfo) {
		writeErr(w, 409, "平台容器题需先启动环境并写入最新靶机地址")
		return
	}
}
```

- [x] **Step 5: 跑测试** `go test ./server/ -run 'TestCommit|TestDispatchPrecheck|TestScopeKinds' -v` → PASS。
- [x] **Step 6: Commit** `git add server db && git commit -m "feat(platform): add commit builder, env lifecycle and dispatch precheck"`

### Task 10: 题目详情平台摘要卡（M1 UI）

- [x] **Step 1:** 详情页新增「平台」卡（owner/coach）：平台题名/赛道/难度/suite 进度、环境状态与启动/续期/停止按钮、commit 接线（Task 7 弹窗按钮启用）。trainee 不渲染（读 `/api/tasks/{id}/platform` 404 即隐藏）。
- [x] **Step 2:** `cd web && npm run check` + headless Edge 验收（含「共 N 题已取 M」提示、环境按钮状态）。
- [x] **Step 3: Commit** `git add web/src && git commit -m "feat(platform): wire challenge detail platform card"`

M1 出口：`go test ./platform/... ./probe/ ./db/ ./server/` 全绿；真实环境启动 1 题验证 access_urls 解析（spec §14）。

---

## M2 人工确认提交

### Task 11: intent 创建（worker 工具 + 人工 API）+ transcript 脱敏

**Files:**
- Modify: `db/platform.go`（submission 查询/创建）
- Modify: `server/platform_api.go`、`server/task_llm.go:553-620`（agentsForTask extra tools）
- Modify: transcript 落盘路径（`rg -n 'tool_use' server/ agent/ | rg -i 'transcript|jsonl'` 定位写入点）
- Test: `server/platform_submission_test.go`

**Interfaces:**
- Produces: `POST /api/tasks/{id}/platform/submit-intents`、`GET /api/tasks/{id}/platform/submissions`；worker 工具 `propose_platform_submit{value, sub_flag_id?, reason?}`（仅平台题 bundle 注入）；`db.IdempotentPropose(s PlatformSubmission) (row PlatformSubmission, created bool, err error)`。

- [x] **Step 1: 写失败测试**

```go
func TestProposeIdempotencyMatrix(t *testing.T) {
	// 同 flag 同 sub_flag：intent/approved/submitting/unknown → 200 返回既有行（created=false）
	// 仅 rejected/canceled → created=true 新行
	// 已 submitted → 409
}

func TestTraineeProposeOwnTaskOnly(t *testing.T) {
	// trainee token 对自己任务 propose → 200；对他人任务 → 404；列表只含 requested_by=自己且仅掩码
}

func TestTranscriptRedactsProposeValue(t *testing.T) {
	// 构造含 propose_platform_submit tool_use 的 assistant 消息走落盘路径，
	// 读回 jsonl 断言 input.value == "<redacted>"，submit_flag 同样
}
```

- [x] **Step 2: 跑测试确认失败** → 404/编译失败。
- [x] **Step 3: 实现幂等 propose（DB 层）**

```go
func (d *DB) IdempotentPropose(s PlatformSubmission) (PlatformSubmission, bool, error) {
	var existing PlatformSubmission
	err := d.QueryRow(`SELECT id,state FROM platform_submissions
		WHERE idempotency_key=$1 AND state IN ('intent','approved','submitting','unknown')
		ORDER BY id DESC LIMIT 1`, s.IdempotencyKey).Scan(&existing.ID, &existing.State)
	if err == nil { return existing, false, nil }
	if !errors.Is(err, sql.ErrNoRows) { return existing, false, err }
	var submittedID int64
	err = d.QueryRow(`SELECT id FROM platform_submissions WHERE idempotency_key=$1 AND state='submitted'`, s.IdempotencyKey).Scan(&submittedID)
	if err == nil { return existing, false, ErrAlreadySubmitted } // server 层映射 409
	if !errors.Is(err, sql.ErrNoRows) { return existing, false, err }
	id, err := d.InsertPlatformSubmission(s)
	if err != nil { // 并发撞 partial unique：重查既有行返回（幂等）
		if isUniqueViolation(err) {
			return d.ActiveSubmissionByKey(s.IdempotencyKey)
		}
		return existing, false, err
	}
	existing.ID, existing.State = id, s.State
	return existing, true, nil
}
```

server 层：`idempotency_key = sha256(task_id|challenge_id|sub_flag_id|flag_hmac)`（`flag_hmac` 用 Task 2 `Box.FlagHMAC`）；`flag_enc` 用 `Box.Encrypt`；source=worker/human、requested_by=viewer；trainee 仅自己任务（`canAccessTask`  trainee 分支 + owner 校验）。`IdempotentPropose` 的返回错误与测试矩阵逐条对齐。

- [x] **Step 4: worker 工具注入 + transcript 脱敏**

`task_llm.go` 在 `submit_flag`/`run_probe` 同列追加（仅当 `PlatformChallengeByTask` 命中）：工具 schema `{value:string, sub_flag_id?:string, reason?:string}`，handler 调上面的 server 层 propose 函数，返回 `{intent_id, state:"intent", message:"已记录，等待人工确认"}`，不回显 value。

transcript 落盘：在写入 jsonl 前按工具名脱敏——

```go
func redactToolInput(name string, input map[string]any) map[string]any {
	switch name {
	case "propose_platform_submit", "submit_flag":
		cp := maps.Clone(input)
		if _, ok := cp["value"]; ok { cp["value"] = "<redacted>" }
		return cp
	}
	return input
}
```

- [x] **Step 5: 跑测试** `go test ./server/ -run 'TestPropose|TestTraineePropose|TestTranscriptRedacts' -v` → PASS；再跑 `go test ./server/ ./db/` 全量回归。
- [x] **Step 6: Commit** `git add server db && git commit -m "feat(platform): add submission intents with idempotency and transcript redaction"`

### Task 12: reveal / approve / reject 状态机 + 审计

**Files:**
- Modify: `server/platform_api.go`、`db/platform.go`
- Test: `server/platform_submission_test.go`（fake platform 六分支矩阵）

**Interfaces:**
- Produces: `GET /api/platform/submissions/{id}/reveal`、`POST .../approve`、`POST .../reject`、`POST .../reconcile`；`db.TryTransitionSubmission(id int64, from []string, to string, mutate func(tx)) (PlatformSubmission, error)`（`UPDATE ... WHERE id=$1 AND state=ANY($2)` 原子守卫）。

- [x] **Step 1: 写失败测试——提交矩阵（spec §11.1）**

```go
func TestApproveMatrix(t *testing.T) {
	cases := []struct {
		name       string
		fakeStatus int
		fakeBody   string
		firstState string // 第 1 次 approve 后
		againState string // 再次 approve（重发）后，"" 表示不再 approve
		wantAudit  string
	}{
		{"accepted", 200, `{"accepted":true,"submission_id":"s1","attempt":1,"is_solved":true}`, "submitted", "", "submission_result"},
		{"rejected", 200, `{"accepted":false}`, "rejected", "", "submission_result"},
		{"cooldown", 429, `{"code":"submission_cooldown","retryable":true,"retry_after_ms":30000}`, "approved", "unknown", "submission_retry"},
		{"bad_request", 400, `{"code":"invalid_request"}`, "approved", "", ""},
		{"unauthorized", 401, `{"code":"unauthorized"}`, "approved", "", ""},
		{"upstream", 503, `{"code":"upstream"}`, "approved", "unknown", "submission_retry"},
	}
	// 每例：intent → approve → 断言 firstState；againState 非空则再 approve 断言；
	// 断言平台调用次数恰为预期、任何分支不自动重发；submitted/rejected 行 flag_enc=''；
	// wantAudit 非空时 platform_audit 有该 event 且 detail 无 flag 明文
}

func TestApproveSemantics(t *testing.T) {
	// 终态（submitted/rejected/canceled）再 approve → 200 既有状态、平台调用不增
	// unknown 再 approve → 409
	// 重发不写 approved_by；confirm!=true → 400；非 owner/coach → 403/404
}

func TestRevealGate(t *testing.T) {
	// intent 可 reveal（200 含明文、Cache-Control: no-store、写 flag_revealed 审计且 detail 无值）
	// submitted（flag_enc 已清）→ 409；trainee → 404/403
}
```

- [x] **Step 2: 跑测试确认失败** → 404。
- [x] **Step 3: 实现 approve 核心**

```go
func (s *Server) pgApproveSubmission(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) { return }
	if !s.submitEnabled() { writeErr(w, 503, "平台提交已关闭"); return }
	sub, ok := s.submissionForManager(w, r) // 加载 + task 访问权 + owner/coach
	if !ok { return }
	var req struct{ Confirm bool `json:"confirm"` }
	json.NewDecoder(r.Body).Decode(&req)
	if !req.Confirm { writeErr(w, 400, "需要 confirm=true"); return }
	switch sub.State {
	case db.SubStateSubmitted, db.SubStateRejected, db.SubStateCanceled:
		writeJSON(w, 200, sub.Masked()) // 幂等返回，不重发
		return
	case db.SubStateUnknown:
		writeErr(w, 409, "状态未知，请先对账或人工标记")
		return
	}
	first := sub.State == db.SubStateIntent
	if err := s.m.pg.MarkSubmitting(sub.ID, first, ctxUserID(r)); err != nil { writeErr(w, 409, "状态已变化，请刷新"); return }
	flag, err := s.platformBox().Decrypt(sub.FlagEnc)
	if err != nil { writeErr(w, 500, "flag 解密失败"); return }
	client, pc, err := s.platformClientForSubmission(sub)
	if err != nil { writeErr(w, 400, err.Error()); return }
	res, err := s.submitViaGateway(client, pc, flag, sub.SubFlagID) // gateway 记录 runs
	s.applySubmitOutcome(w, r, sub, res, err) // 按矩阵落状态/审计；清空 flag 局部变量后不再使用
}
```

`applySubmitOutcome` 实现 spec §7.5.4 全分支：accepted→submitted（写平台字段、清 `flag_enc`、写 `submission_result`）；false→rejected（清 enc、审计）；401/403→approved；429/cooldown/5xx/超时→approved+`retry_after_ms`+`fail_count++`，`fail_count>=2`→unknown（写 `submission_retry`）；400→approved+字段错误。状态迁移全部走 `UPDATE ... WHERE state=...` 原子守卫。

- [x] **Step 4: reveal/reject**：reveal 仅 `intent/approved/unknown` 且 `flag_enc` 非空（否则 409），`Cache-Control: no-store`，写 `flag_revealed` 审计（detail 只含 state，不含值）；reject 仅 intent/approved → canceled 清 enc。
- [x] **Step 5: 跑测试** `go test ./server/ -run 'TestApprove|TestReveal' -v` → PASS（矩阵 6 例 + 语义例）。
- [x] **Step 6: Commit** `git add server db && git commit -m "feat(platform): add approve state machine with audit and reveal gate"`

### Task 13: runCheckpoint 平台分支 + 对账

**Files:**
- Modify: `server/challenge_api.go:186`（runCheckpoint 平台分支）
- Modify: `server/platform_api.go`（reconcile + 人工标记）
- Test: `server/platform_reconcile_test.go`

- [x] **Step 1: 写失败测试**

```go
func TestRunCheckpointPlatformBranch(t *testing.T) {
	// platform_submission checkpoint：提交状态 submitted → probe_results pass=true 且不经过 probe.Run
	// rejected/unknown → pass=false；普通探针回归不受影响
}

func TestReconcile(t *testing.T) {
	// unknown + 题目重读 is_solved=true → submitted（清 flag_enc、写审计）
	// 明确未解出 → rejected(last_error_code=reconcile_not_solved)
	// 读取失败 → 保持 unknown，人工标记接口可置 submitted/failed 并写审计
	// reconcile 全程平台 submit 调用次数 == 0（不自动重发）
}
```

- [x] **Step 2: 跑测试确认失败**。
- [x] **Step 3: 实现**

`runCheckpoint` 在 `probe.Run` 调用之前拦截：

```go
if cp.Probe.Type == probe.TypePlatformSubmission {
	states, mode, err := s.m.pg.PlatformSubmissionFacts(taskID, cp.Probe.Spec) // map[sub_flag_id]state + suite mode
	if err != nil { writeErr(w, 500, err.Error()); return }
	res := probe.Result{ProbeID: cp.ID, Type: cp.Probe.Type,
		Pass: probe.EvaluatePlatformSubmission(mode, states), Observed: "平台提交状态判定"}
	// 沿用既有 probe_results 落库/fact 链路；不写 VerifiedFlag（flag 来源只属 flag_match）
	s.recordProbeResult(w, r, task, cp, res)
	return
}
```

`reconcile`：`unknown` → `ChallengeDetail` 重读 `is_solved`/`sub_flags[].is_solved` → 按 spec §7.6 落 submitted/rejected/保持 unknown；人工「标记已提交/标记失败」写 `manual_mark_submitted/manual_mark_failed` 审计。
- [x] **Step 4: 跑测试** `go test ./server/ -run 'TestRunCheckpointPlatform|TestReconcile' -v` → PASS。
- [x] **Step 5: Commit** `git add server db && git commit -m "feat(platform): checkpoint platform branch and reconciliation"`

### Task 14: 平台提交卡 UI + trainee「我的提交候选」

- [x] **Step 1:** 详情页平台卡：pending intents（掩码=长度+前缀）、reveal 按钮、批准（二次确认弹窗）/拒绝/对账、已提交记录（掩码/accepted/attempt）；trainee 渲染「我的提交候选」小列表（掩码/状态/时间，无审批按钮）；旧人工提交框对平台题隐藏并指向提交候选入口；`POST /api/probes/{id}/run` 对 platform_submission 显式 400（后端本任务补一行 + 测试）。
- [x] **Step 2:** `npm run check` + headless Edge 验收 owner/coach/trainee 三角色视图。
- [x] **Step 3: Commit** `git add web/src server && git commit -m "feat(platform): submission review ui and legacy probe-run rejection"`

M2 出口：真实 1 题 accepted（spec §11.2 #1）；若无法达成，按 spec §12 停扩张退回只读+手工提交。

---

## M3 入站只读 MCP

### Task 15: grants 管理 + grant 鉴权（viewer 合成）+ 精确路径豁免

**Files:**
- Create: `server/mcp_server.go`、`server/mcp_server_test.go`
- Modify: `db/platform.go`（grants CRUD）、`server/auth.go:180-209`（精确路径豁免）、`server/server.go`（路由）

**Interfaces:**
- Produces: `GET/POST /api/mcp/grants`、`POST /api/mcp/grants/{id}/revoke`、`POST /api/platform/mcp`；`s.authenticateGrant(r) (db.MCPGrant, error)`；`withGrantViewer(r, grant) *http.Request`（按 `grant.owner_id` 查 users 取 role，用 `ctxUserID/ctxRole` 注入）。

- [x] **Step 1: 写失败测试（含安全回归）**

```go
func TestLegacyMCPAdminRoutesStillRequireJWT(t *testing.T) {
	for _, tc := range []struct{ method, path string }{{"GET", "/api/mcp"}, {"POST", "/api/mcp"}, {"DELETE", "/api/mcp/1"}} {
		rec := doRaw(t, s, tc.method, tc.path, nil, "")
		if rec.Code != 401 { t.Fatalf("%s %s = %d, want 401", tc.method, tc.path, rec.Code) }
	}
}

func TestGrantAuthAndViewerScoping(t *testing.T) {
	// 无 Authorization → 401；伪造 token → 401；过期/ revoked → 401
	// A owner 的 grant 调 list_tasks 只见 A 的任务；get_challenge 传 B 的 task_id → 404
	// trainee grant 只见自己任务（scopeOwnerIDs/canAccessTask 必须在有 viewer 的 context 上调用）
	// mcp.inbound_enabled=false → 503，且 revoked_at 仍为 NULL（开关可逆）
}
```

- [x] **Step 2: 跑测试确认失败** → 404/401 断言失败。
- [x] **Step 3: 实现**

```go
// server/auth.go requireAuth 豁免段：精确路径，禁止 HasPrefix
if p == "/api/platform/mcp" { return next } // 其余 /api/mcp* 管理路由不受影响

// server/mcp_server.go
func (s *Server) authenticateGrant(r *http.Request) (db.MCPGrant, error) {
	if !s.inboundEnabled() { return db.MCPGrant{}, errInboundDisabled } // → 503，绝不写 revoked_at
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ctfg_") { return db.MCPGrant{}, errUnauthorized }
	sum := sha256.Sum256([]byte(strings.TrimPrefix(h, "Bearer ")))
	g, err := s.m.pg.GrantByTokenHash(hex.EncodeToString(sum[:]))
	if err != nil || g.RevokedAt != nil || (g.ExpiresAt != nil && g.ExpiresAt.Before(time.Now())) {
		return db.MCPGrant{}, errUnauthorized
	}
	if !s.grantRateAllow(g.ID) { return db.MCPGrant{}, errRateLimited } // 60/min/grant，内存滑动窗口
	return g, nil
}

func (s *Server) withGrantViewer(r *http.Request, g db.MCPGrant) *http.Request {
	u, err := s.m.pg.UserByID(g.OwnerID)
	if err != nil { return r } // 调用方随后 mustHaveViewer 检查，宁缺毋滥
	ctx := context.WithValue(r.Context(), ctxUserID, u.ID)
	ctx = context.WithValue(ctx, ctxRole, u.Role)
	return r.WithContext(ctx)
}
```

grant 创建：`crypto/rand` 32B → `ctfg_<base64url>`，明文只在创建响应出现一次；scopes 限 `tasks:read/challenges:read/probes:read/writeups:read`；`expires_at` 默认 30 天最长 90 天。revoke 写 `revoked_at` + `grant_revoked` 审计。

- [x] **Step 4: 跑测试** `go test ./server/ -run 'TestLegacyMCP|TestGrantAuth' -v` → PASS。
- [x] **Step 5: 平台设置页 grant 管理区**（Task 6 占位处填）：创建弹窗一次性显示明文（复制按钮）、列表前缀+sha256 前 8、撤销按钮。`npm run check`。
- [x] **Step 6: Commit** `git add server db web/src && git commit -m "feat(platform): add inbound mcp grants with viewer synthesis"`

### Task 16: JSON-RPC 子集 + 5 只读工具 + 审计

**Files:**
- Modify: `server/mcp_server.go`、`server/mcp_server_test.go`

**Interfaces:**
- Consumes: Task 15 鉴权/viewer、`challenge_redact.go` 脱敏、`server/users.go` 可见性。
- Produces: `ctftutor_whoami/list_tasks/get_challenge/get_probe_status/export_writeup`（scope 见 spec §8.3）。

- [x] **Step 1: 写失败测试**

```go
func TestMCPProtocolSubset(t *testing.T) {
	// initialize → protocolVersion 回显/默认 2025-06-18、capabilities.tools.listChanged=false
	// tools/list → 恰 5 个工具名；未知方法 → -32601；参数错误 → -32602
	// GET /api/platform/mcp → 405；scope 不足 → 403
}

func TestMCPToolOutputsAreRedacted(t *testing.T) {
	// list_tasks/get_challenge/get_probe_status/export_writeup 响应不含
	// flag、credential、probe spec 原文、observed、平台账号字段
	// export_writeup 仅已完成/已发布任务；平台题 writeup 无 flag（flagFromVerifiedProbe 只认 flag_match）
	// 每次调用 mcp_grant_calls 落一行（tool/args_sha256/status/elapsed）且 args_sha256 非明文
}
```

- [x] **Step 2: 跑测试确认失败**。
- [x] **Step 3: 实现 JSON-RPC 骨架与工具分发**

```go
func (s *Server) pgPlatformMCP(w http.ResponseWriter, r *http.Request) {
	g, err := s.authenticateGrant(r)
	if err != nil { writeMCPAuthError(w, err); return }
	r = s.withGrantViewer(r, g) // 必须先合成 viewer 再进任何查询
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { writeErr(w, 400, "bad json"); return }
	start := time.Now()
	result, rpcErr := s.dispatchMCP(r, g, req.Method, req.Params)
	s.m.pg.RecordGrantCall(g.ID, req.Method, sha256Hex(string(req.Params)), rpcErr == nil, mcpErrCode(rpcErr), int(time.Since(start)/time.Millisecond))
	writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result, "error": rpcErr})
}
```

`dispatchMCP`：`initialize`/`notifications/initialized`(202)/`ping`/`tools/list`/`tools/call`；工具实现复用 `scopeOwnerIDs`/`canAccessTask` 与既有 redact 函数，输出结构按 spec §8.3 表；业务失败 → `content:[{type:"text",text:...}], isError:true`（HTTP 200）。
- [x] **Step 4: 跑测试** `go test ./server/ -run TestMCP -v` → PASS；`go test ./server/` 全量回归。
- [x] **Step 5: Commit** `git add server db && git commit -m "feat(platform): inbound read-only mcp json-rpc with five tools"`

### Task 17: 端到端验收与文档收尾

- [x] **Step 1: 全量测试与静态检查**

```bash
go test ./platform/... ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/
cd web && npm run check
```

- [x] **Step 2: 泄漏扫描（spec §11.2 #5 原样命令，含 transcript grep 与 psql 三查）**

```bash
rg -n --no-ignore -g '!**/node_modules/**' -g '!web/src/lib/mock/**' -g '!web/src/app/(main)/system/notify/**' -g '!data/tasks/**' -g '!data/transcripts/**' -g '!data/pg-backup*' -g '!server/webui/dist/**' -g '!server/notify_api_test.go' -g '!docs/**' -e 'ctfg_[A-Za-z0-9_-]{20,}' -e 'Bearer [A-Za-z0-9._~+/=-]{40,}' -e 'access_token' -e 'refresh_token' data/ server/ platform/ web/src/
rg -n "<本轮测试用高熵 flag>" data/transcripts/
```

两条都必须 0 命中（exit=1）；psql 查 `credential_enc` 不含明文、`flag_enc` 终态为空、`platform_audit.detail` 无 flag/token。
- [ ] **Step 3: E2E（spec §11.2 #1-#4、#7）**：fake 连续 2 次超时对账、重复 approve/propose 幂等、入站 5 工具与跨 owner 404、容器题派发顺序 409/放行均已自动化覆盖；**真实 CTF2 一题闭环待用户 token 与人工确认（计划执行提示约定由用户完成）**。
- [x] **Step 4: 视觉验收**：headless Edge 平台设置页/拉题预览/详情平台卡三视角截图。
- [x] **Step 5: 文档**：更新 `.context/PROJECT_STATE.md`、`AGENTS.md`「实现进度与关键落点」表（加平台接入行）、`docs/index.md`（如需要）；勾选 spec §18 验收清单。
- [x] **Step 6: Commit** `git add .context AGENTS.md docs web/src server && git commit -m "feat(platform): ctf2 integration acceptance and docs"`

---

## 执行提示

- 每个 Task 完成后跑受影响包测试再 commit；Task 间接口以各 Task 的 Interfaces 块为准，签名不一致先停下对齐再写。
- M0/M1/M2 的真实平台验证步骤需要用户提供 CTF2 token 并人工操作，执行者不得自行索取或记录 token 到任何文件。

---

## 执行记录（2026-11-14）

**状态：17/17 Task 已实现并提交**，分支 `feat/ctf2-integration`（base `12c259e`）。

| Task | commit | 备注 |
|---|---|---|
| T1 7 表 DDL | e31056d | 全新库实测 partial unique 与幂等迁移 |
| T2 credential | f02e6ab | AES-GCM+HKDF，密钥丢失 fail closed |
| T3 ctf2 client | f1dfb67 | DTO 按 `user_openapi.json` 实测修正（`name` 字段、`{data,success}` 信封、无 `submission_type`） |
| T4 gateway | 321dc5b | 熔断 60s、runs 记录 |
| T5 align | 87bcb02 | 修复 override 共享 map 别名缺陷 |
| T6 account API | 28fe771 | 开关 settings 直读；npm shim 失效改用 biome 直跑 |
| T7 pull preview | 4c2aee7 | 修复同 payload override 不落账本 |
| T8 probe 类型 | 8f3945a | Validate 白名单+纯函数 |
| T9 commit/env | 2b98caa | probe JSON 需 `spec` 层（T13 修复）；先 scope 后写卡（R7） |
| T10 详情卡 | 6f069f9 | 拉题弹窗接建题 |
| T11 intent | cbb1621 | transcript post-append 脱敏（R8） |
| T12 状态机 | 3918dc5 | 六分支矩阵、终态幂等/unknown 409 实测 |
| T13 checkpoint/对账 | 9abd8ea | 平台分支不写 VerifiedFlag；旧通道 400 |
| T14 审核 UI | 8e548b3 | trainee 只见自己的候选 |
| T15/T16 入站 MCP | e1502c9 | 精确路径豁免回归、viewer 合成、5 工具、审计 |
| T17 验收/文档 | 8de6fb1 + b2c37ae | 见下方验证结果 |

**验证结果（实测）**

- `go test ./platform/... ./probe/`：全绿；`server` 平台定向用例（账号/预览/commit/提交/审批/对账/MCP/grant/脱敏/派发 409）在全新库 `artex_test2` 全绿（22s）。
- `server` 全量在全新库：6 个既有 Windows/证据文件用例失败（finding traffic ×5 `Access is denied`、`TestSkillRelPath`），与本改动无关。
- 泄漏扫描（spec §11.2 #5 原样命令，含 `platform/`）：0 命中。
- `go vet`、`tsc --noEmit`：通过。全量 `biome check` 受既有配置版本不兼容影响（CLI 2.6.7 vs schema 2.5.1），非本次引入。
- 视觉与真实平台闭环：见收尾说明（视觉用静态导出+无头 Edge 验证；真实 CTF2 需用户 token）。

**计划外裁定（已记入 SDD ledger）**：无 subagent 环境（串行执行）；`requireOwner` 新helper；`GetUser` 替代 `UserByID`；不新增 `platform.base_url` 设置键；`submission_type` 缺省按 flag；写卡与 scope 改为「先 scope 后写卡」；transcript 用工具返回前原子重写脱敏。

**2026-11-15 用户验收反馈后的阶段移交**：用户已接手并执行 M0 探活、token 录入、拉题 override 决策（R3 选择）。当前阻塞：本地 8787 被 compose 旧镜像容器占用导致新 API 404（代码无缺陷）；已提供 8797/5274 隔离联调环境，用户在 5274 完成 M0 后回填问卷 Q2。
