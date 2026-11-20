package db

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
)

func executionFixture(t *testing.T, d *DB) ExecutionEnvironmentRequest {
	t.Helper()
	u, err := d.CreateUser(User{Username: "execution-" + uniqueSuffix(), Role: RoleOwner})
	if err != nil {
		t.Fatal(err)
	}
	var task, conn, session, exp int64
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('fixture') RETURNING id`).Scan(&exp); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,owner_id) VALUES ('execution fixture','','fixture',$2,$1) RETURNING id`, u.ID, exp).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command) VALUES ($1,'custom-cli','fixture-no-spawn') RETURNING id`, "execution-"+uniqueSuffix()).Scan(&conn); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO agent_sessions(connection_id,task_id,kind,execution_owner,lease_epoch,lease_expires_at) VALUES ($1,$2,'cli','manager:test',1,now()+interval '5 minutes') RETURNING id`, conn, task).Scan(&session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM execution_environments WHERE session_id=$1`, session)
		_, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, conn)
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, exp)
		_, _ = d.Exec(`DELETE FROM users WHERE id=$1`, u.ID)
	})
	return ExecutionEnvironmentRequest{SessionID: session, Epoch: 1, UserID: u.ID, ManagerOwner: "manager:test", Backend: "container", Resources: ExecutionResources{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 8 << 30, ArtifactBytes: 1 << 20}, PolicyDigest: "sha256:fixture"}
}

func TestExecutionEnvironmentIdempotentAndOwned(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { _ = d.Close() })
	req := executionFixture(t, d)
	var wg sync.WaitGroup
	ids := make(chan int64, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := d.CreateExecutionEnvironment(req)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- e.ID
		}()
	}
	wg.Wait()
	close(ids)
	var id int64
	for got := range ids {
		if id != 0 && id != got {
			t.Fatal("duplicate environment")
		}
		id = got
	}
	if id == 0 {
		t.Fatal("no environment")
	}
	for _, user := range []int64{req.UserID + 1000000, 0} {
		if _, err := d.ExecutionEnvironmentByID(id, user); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("ownership: %v", err)
		}
		other := req
		other.UserID = user
		if _, err := d.CreateExecutionEnvironment(other); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("create ownership: %v", err)
		}
	}
	replay := req
	replay.Backend = "linux_vm"
	if _, err := d.CreateExecutionEnvironment(replay); !errors.Is(err, ErrExecutionConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	// Reapplying the actual migration must preserve the ledger.
	if _, err := d.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if e, err := d.ExecutionEnvironmentByID(id, req.UserID); err != nil || e.ID != id {
		t.Fatalf("migration: %v", err)
	}
}

func TestExecutionEnvironmentFencingAndCleanup(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { _ = d.Close() })
	req := executionFixture(t, d)
	e, err := d.CreateExecutionEnvironment(req)
	if err != nil {
		t.Fatal(err)
	}
	update := ExecutionEnvironmentUpdate{ID: e.ID, UserID: req.UserID, ManagerOwner: req.ManagerOwner, Epoch: 1, State: "starting", InstanceID: "instance-one"}
	if err := d.UpdateExecutionEnvironment(update); err != nil {
		t.Fatal(err)
	}
	update.State = "running"
	if err := d.UpdateExecutionEnvironment(update); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_sessions SET lease_epoch=2 WHERE id=$1`, req.SessionID); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"running", "stopping", "closed", "cleanup_failed"} {
		update.State = state
		update.CleanupEvidenceRef = "evidence:old"
		if err := d.UpdateExecutionEnvironment(update); !errors.Is(err, ErrExecutionFenced) {
			t.Fatalf("stale %s: %v", state, err)
		}
	}
	if _, err := d.CreateExecutionEnvironment(req); !errors.Is(err, ErrExecutionFenced) {
		t.Fatalf("stale create: %v", err)
	}
	req.Epoch = 2
	next, err := d.CreateExecutionEnvironment(req)
	if err != nil || next.ID == e.ID {
		t.Fatalf("new epoch: %v", err)
	}
	update.ID = next.ID
	update.Epoch = 2
	update.State = "stopping"
	update.CleanupEvidenceRef = ""
	update.ManagerOwner = "manager:other"
	if err := d.UpdateExecutionEnvironment(update); !errors.Is(err, ErrExecutionFenced) {
		t.Fatalf("manager fence: %v", err)
	}
	update.ManagerOwner = req.ManagerOwner
	if err := d.UpdateExecutionEnvironment(update); err != nil {
		t.Fatal(err)
	}
	update.State = "closed"
	if err := d.UpdateExecutionEnvironment(update); !errors.Is(err, ErrExecutionInvalid) {
		t.Fatalf("missing proof: %v", err)
	}
	update.CleanupEvidenceRef = "evidence:stopped-and-destroyed"
	// Cleanup may complete after the session ends or loses its lease.
	if _, err := d.Exec(`UPDATE agent_sessions SET status='interrupted',lease_expires_at=NULL WHERE id=$1`, req.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateExecutionEnvironment(update); err != nil {
		t.Fatal(err)
	}
	update.State = "running"
	if err := d.UpdateExecutionEnvironment(update); !errors.Is(err, ErrExecutionTransition) {
		t.Fatalf("reopen: %v", err)
	}
	old, _ := d.ExecutionEnvironmentByID(e.ID, req.UserID)
	if old.State != "running" {
		t.Fatal("old epoch modified")
	}
}

func TestExecutionEnvironmentCleanupFailureBlocksBackend(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { _ = d.Close() })
	req := executionFixture(t, d)
	e, err := d.CreateExecutionEnvironment(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateExecutionEnvironment(ExecutionEnvironmentUpdate{ID: e.ID, UserID: req.UserID, Epoch: 1, ManagerOwner: req.ManagerOwner, State: "cleanup_failed", CleanupEvidenceRef: "evidence:destroy-failed"}); err != nil {
		t.Fatal(err)
	}
	other := executionFixture(t, d)
	other.ManagerOwner = "manager:second"
	if _, err := d.Exec(`UPDATE agent_sessions SET execution_owner=$2 WHERE id=$1`, other.SessionID, other.ManagerOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateExecutionEnvironment(other); !errors.Is(err, ErrExecutionBackendBlocked) {
		t.Fatalf("must block all managers: %v", err)
	}
	// A failure report is not proof of successful remediation.
	remedy := ExecutionEnvironmentUpdate{ID: e.ID, UserID: req.UserID, Epoch: 1, ManagerOwner: req.ManagerOwner, State: "closed", CleanupEvidenceRef: "evidence:destroy-failed"}
	if err := d.UpdateExecutionEnvironment(remedy); !errors.Is(err, ErrExecutionInvalid) {
		t.Fatalf("reused failed evidence: %v", err)
	}
	if err := d.UpdateExecutionEnvironment(ExecutionEnvironmentUpdate{ID: e.ID, UserID: req.UserID, Epoch: 1, ManagerOwner: req.ManagerOwner, State: "stopping"}); !errors.Is(err, ErrExecutionTransition) {
		t.Fatalf("must remain blocked during remediation: %v", err)
	}
	other.Backend = "linux_vm"
	if _, err := d.CreateExecutionEnvironment(other); err != nil {
		t.Fatalf("unrelated backend: %v", err)
	}
	if got, err := d.ExecutionEnvironmentByID(e.ID, req.UserID); err != nil || got.State != "cleanup_failed" {
		t.Fatalf("history: %v", err)
	}
}

func TestExecutionEnvironmentValidation(t *testing.T) {
	valid := ExecutionEnvironmentRequest{SessionID: 1, Epoch: 1, UserID: 1, ManagerOwner: "manager:test", Backend: "container", Resources: ExecutionResources{VCPUs: 2, MemoryBytes: 1, DiskBytes: 1, ArtifactBytes: 1}, PolicyDigest: "sha256:test"}
	for _, field := range []string{"backend", "cpu", "memory", "disk", "artifacts", "policy", "owner", "epoch"} {
		t.Run(field, func(t *testing.T) {
			r := valid
			switch field {
			case "backend":
				r.Backend = "server_local"
			case "cpu":
				r.Resources.VCPUs = 0
			case "memory":
				r.Resources.MemoryBytes = 0
			case "disk":
				r.Resources.DiskBytes = 0
			case "artifacts":
				r.Resources.ArtifactBytes = 0
			case "policy":
				r.PolicyDigest = ""
			case "owner":
				r.ManagerOwner = ""
			case "epoch":
				r.Epoch = 0
			}
			if !errors.Is(r.Validate(), ErrExecutionInvalid) {
				t.Fatal("accepted invalid request")
			}
		})
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
}
