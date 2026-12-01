package server

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestMain acquires a PostgreSQL advisory lock (7337741002) for the entire
// server test suite so cross-package DELETE cleanup races with db/agent
// packages are avoided when running `go test ./...`.
func TestMain(m *testing.M) {
	// 启动恢复会清理遗留的一次性 Python 容器；单测不得调用真实 Docker。
	sidebarStartupCleanup = func(context.Context) (int, error) { return 0, nil }
	dsn, err := db.TestDSN()
	if err != nil {
		os.Exit(m.Run())
	}
	// 先用 db.Open 跑一遍幂等 schema 迁移，再建 owner 行。直接 sql.Open 会
	// 在全新库上拿不到 users 表——测试用 signJWT 固定签发 uid=1 的 owner token，
	// requireAuth 会因此全部 401。
	if bootstrap, err := db.Open(dsn); err == nil {
		_ = bootstrap.Close()
	} else {
		os.Exit(m.Run())
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741002)`); err != nil {
		os.Exit(m.Run())
	}
	defer conn.Exec(`SELECT pg_advisory_unlock(7337741002)`) //nolint:errcheck
	// CTF 多用户后 requireAuth 会校验 token 对应的 users 行是否存在。测试用
	// signJWT 固定签发 uid=1 的 owner token，所以这里保证该行存在——生产
	// 环境由 db.ensureOwnerUser / 首次登录惰性建档完成同一件事。
	// id 显式指定为 1；若该 id 已被别的用户名占用（脏测试库），退回按用户名建行，
	// 测试里所有 signJWT token 仍能被 requireAuth 找到。
	if _, err := conn.Exec(`
INSERT INTO users(id, username, display_name, pass_hash, role, level)
VALUES (1, 'ARTEX', 'ARTEX', '', 'owner', 'intermediate')
ON CONFLICT (username) DO NOTHING`); err != nil {
		_, _ = conn.Exec(`
INSERT INTO users(username, display_name, pass_hash, role, level)
VALUES ('ARTEX', 'ARTEX', '', 'owner', 'intermediate')
ON CONFLICT (username) DO NOTHING`)
	}
	// 显式插入 id=1 不会推进 users_id_seq；全新库上首个 CreateUser 会拿到
	// id=1 撞 users_pkey。把序列抬到当前最大 id。
	if _, err := conn.Exec(`SELECT setval(pg_get_serial_sequence('users','id')::regclass, GREATEST((SELECT COALESCE(MAX(id), 1) FROM users), 1))`); err != nil {
		os.Exit(m.Run())
	}
	os.Exit(m.Run())
}
