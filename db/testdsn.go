package db

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// testDBName extracts the database name from either a URL DSN
// (postgres://.../artex_test?...) or a keyword DSN (... dbname=artex_test ...).
// Only the database name is inspected: other fields (e.g. a password containing
// "test") must not affect the isolation check.
func testDBName(dsn string) string {
	if u, err := url.Parse(dsn); err == nil {
		if name := strings.TrimPrefix(u.Path, "/"); name != "" && strings.HasPrefix(u.Path, "/") {
			return name
		}
	}
	for _, field := range strings.Fields(dsn) {
		if name, ok := strings.CutPrefix(field, "dbname="); ok {
			return name
		}
	}
	return ""
}

// TestDSN resolves the DSN exactly like DSN, then refuses any database whose
// name does not look like a test database. Test suites must never run against
// the development database: the manager claims real tasks and several tests
// clean up rows by predicate.
func TestDSN() (string, error) {
	dsn, _, err := DSN()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(os.Getenv("ARTEX_ALLOW_DEV_DB_TESTS")) == "1" {
		return dsn, nil
	}
	name := strings.ToLower(testDBName(dsn))
	if name == "" || (!strings.Contains(name, "test") && !strings.Contains(name, "e2e")) {
		return "", fmt.Errorf("测试库隔离：当前数据库是 %q；测试只允许库名含 test 或 e2e（如 artex_test），或设置 ARTEX_ALLOW_DEV_DB_TESTS=1 强制放行", name)
	}
	return dsn, nil
}