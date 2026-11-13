package db

import (
	"strings"
	"testing"
)

func TestTestDSN(t *testing.T) {
	t.Run("rejects development database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex?sslmode=disable")
		_, err := TestDSN()
		if err == nil || !strings.Contains(err.Error(), "测试库隔离") {
			t.Fatalf("want isolation error, got %v", err)
		}
	})
	t.Run("allows test database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex_test?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want ok, got %v", err)
		}
	})
	t.Run("allows e2e database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex_e2e?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want ok, got %v", err)
		}
	})
	t.Run("allows keyword dsn", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "host=127.0.0.1 port=5433 user=u dbname=artex_test sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("keyword DSN with test dbname must pass, got %v", err)
		}
	})
	t.Run("keyword dsn ignores non-dbname text", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "host=127.0.0.1 port=5433 user=u password=test dbname=artex sslmode=disable")
		_, err := TestDSN()
		if err == nil || !strings.Contains(err.Error(), "测试库隔离") {
			t.Fatalf("dbname artex must be rejected regardless of other fields, got %v", err)
		}
	})
	t.Run("override allows development database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "1")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want override ok, got %v", err)
		}
	})
}