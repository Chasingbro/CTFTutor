package evidence

import (
	"context"
	"os"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// Initialize an explicitly configured fresh database before taking the same
// suite lock as db, agent and server. Hold it on one pinned connection.
func TestMain(m *testing.M) {
	dsn, err := db.TestDSN()
	if err != nil {
		os.Exit(m.Run())
	}
	os.Exit(runEvidenceSuite(m, dsn))
}
func runEvidenceSuite(m *testing.M, dsn string) int {
	pg, err := db.Open(dsn)
	if err != nil {
		panic(err)
	}
	defer pg.Close()
	conn, err := pg.Conn(context.Background())
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), `SELECT pg_advisory_lock(7337741002)`); err != nil {
		panic(err)
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(7337741002)`)
	return m.Run()
}
