package db

import (
	"database/sql"
	"errors"
	"strings"
)

var (
	ErrExecutionInvalid        = errors.New("invalid execution environment")
	ErrExecutionFenced         = errors.New("execution environment owner or epoch fenced")
	ErrExecutionConflict       = errors.New("execution environment replay conflicts")
	ErrExecutionTransition     = errors.New("invalid execution environment transition")
	ErrExecutionBackendBlocked = errors.New("execution backend blocked by cleanup failure")
)

// ExecutionResources contains hard per-run limits, not measured resource usage.
type ExecutionResources struct {
	VCPUs         int   `json:"vcpus"`
	MemoryBytes   int64 `json:"memory_bytes"`
	DiskBytes     int64 `json:"disk_bytes"`
	ArtifactBytes int64 `json:"artifact_bytes"`
}

type ExecutionEnvironmentRequest struct {
	SessionID    int64
	Epoch        int64
	UserID       int64
	ManagerOwner string
	Backend      string
	Resources    ExecutionResources
	PolicyDigest string
}

func (r ExecutionEnvironmentRequest) Validate() error {
	if r.SessionID <= 0 || r.Epoch <= 0 || r.UserID <= 0 || strings.TrimSpace(r.ManagerOwner) == "" ||
		(r.Backend != "container" && r.Backend != "linux_vm") || strings.TrimSpace(r.PolicyDigest) == "" ||
		r.Resources.VCPUs <= 0 || r.Resources.MemoryBytes <= 0 || r.Resources.DiskBytes <= 0 || r.Resources.ArtifactBytes <= 0 {
		return ErrExecutionInvalid
	}
	return nil
}

// ExecutionEnvironment tracks infrastructure only; task/session remain the result ledger.
type ExecutionEnvironment struct {
	ID                 int64
	SessionID          int64
	Epoch              int64
	UserID             int64
	ManagerOwner       string
	Backend            string
	InstanceID         string
	Resources          ExecutionResources
	PolicyDigest       string
	State              string
	CleanupEvidenceRef string
}

type ExecutionEnvironmentUpdate struct {
	ID                 int64
	UserID             int64
	Epoch              int64
	ManagerOwner       string
	State              string
	InstanceID         string
	CleanupEvidenceRef string
}

const executionEnvironmentCols = `id,session_id,epoch,user_id,manager_owner,backend,instance_id,
 vcpus,memory_bytes,disk_bytes,artifact_bytes,policy_digest,state,cleanup_evidence_ref`

func scanExecutionEnvironment(row interface{ Scan(...any) error }) (*ExecutionEnvironment, error) {
	var e ExecutionEnvironment
	err := row.Scan(&e.ID, &e.SessionID, &e.Epoch, &e.UserID, &e.ManagerOwner, &e.Backend, &e.InstanceID,
		&e.Resources.VCPUs, &e.Resources.MemoryBytes, &e.Resources.DiskBytes, &e.Resources.ArtifactBytes, &e.PolicyDigest, &e.State, &e.CleanupEvidenceRef)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// ExecutionEnvironmentByID deliberately returns sql.ErrNoRows for both absent and foreign resources.
func (d *DB) ExecutionEnvironmentByID(id, userID int64) (*ExecutionEnvironment, error) {
	return scanExecutionEnvironment(d.QueryRow(`SELECT `+executionEnvironmentCols+` FROM execution_environments WHERE id=$1 AND user_id=$2`, id, userID))
}

// ExecutionEnvironmentForSession 按 session+epoch 取环境，user_id 不匹配时与不存在同样返回
// sql.ErrNoRows：设备端只能用自己 owner 名下的运行查环境。
func (d *DB) ExecutionEnvironmentForSession(sessionID, epoch, userID int64) (*ExecutionEnvironment, error) {
	return scanExecutionEnvironment(d.QueryRow(`SELECT `+executionEnvironmentCols+`
		FROM execution_environments WHERE session_id=$1 AND epoch=$2 AND user_id=$3`, sessionID, epoch, userID))
}

// CreateExecutionEnvironment serializes backend health and session fencing with creation.
// The ledger is reserved before any manager is allowed to create an instance.
func (d *DB) CreateExecutionEnvironment(r ExecutionEnvironmentRequest) (*ExecutionEnvironment, error) {
	// Resolve ownership before validation so foreign sessions cannot be probed through errors.
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var owner string
	var epoch int64
	var active bool
	err = tx.QueryRow(`SELECT s.execution_owner,s.lease_epoch,
  s.status IN ('open','awaiting_reply') AND COALESCE(s.lease_expires_at>now(),false)
  FROM agent_sessions s JOIN tasks t ON t.id=s.task_id
  WHERE s.id=$1 AND t.owner_id=$2 AND t.deleted_at IS NULL FOR UPDATE OF s`, r.SessionID, r.UserID).Scan(&owner, &epoch, &active)
	if err != nil {
		return nil, err
	}
	if err = r.Validate(); err != nil {
		return nil, err
	}
	if owner != r.ManagerOwner || epoch != r.Epoch {
		return nil, ErrExecutionFenced
	}
	// Shared with cleanup reports: a failed cleanup cannot race a new backend reservation.
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(733774102,CASE WHEN $1='container' THEN 1 ELSE 2 END)`, r.Backend); err != nil {
		return nil, err
	}
	existing, err := scanExecutionEnvironment(tx.QueryRow(`SELECT `+executionEnvironmentCols+` FROM execution_environments WHERE session_id=$1 AND epoch=$2`, r.SessionID, r.Epoch))
	if err == nil {
		if existing.UserID != r.UserID {
			return nil, sql.ErrNoRows
		}
		if existing.ManagerOwner != r.ManagerOwner || existing.Backend != r.Backend || existing.Resources != r.Resources || existing.PolicyDigest != r.PolicyDigest {
			return nil, ErrExecutionConflict
		}
		return existing, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !active {
		return nil, ErrExecutionFenced
	}
	var blocked bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM execution_environments WHERE backend=$1 AND state='cleanup_failed')`, r.Backend).Scan(&blocked); err != nil {
		return nil, err
	}
	if blocked {
		return nil, ErrExecutionBackendBlocked
	}
	e, err := scanExecutionEnvironment(tx.QueryRow(`INSERT INTO execution_environments
  (session_id,epoch,user_id,manager_owner,backend,vcpus,memory_bytes,disk_bytes,artifact_bytes,policy_digest)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+executionEnvironmentCols,
		r.SessionID, r.Epoch, r.UserID, r.ManagerOwner, r.Backend, r.Resources.VCPUs, r.Resources.MemoryBytes, r.Resources.DiskBytes, r.Resources.ArtifactBytes, r.PolicyDigest))
	if err != nil {
		return nil, err
	}
	return e, tx.Commit()
}

func executionTransitionAllowed(from, to string) bool {
	switch from {
	case "preparing":
		return to == "starting" || to == "stopping" || to == "blocked" || to == "cleanup_failed"
	case "starting":
		return to == "running" || to == "stopping" || to == "cleanup_failed"
	case "running":
		return to == "stopping" || to == "cleanup_failed"
	case "stopping":
		return to == "closed" || to == "cleanup_failed"
	// Manual remediation still needs the same owner+epoch and fresh cleanup evidence.
	case "cleanup_failed":
		return to == "closed"
	}
	return false
}

func (d *DB) UpdateExecutionEnvironment(u ExecutionEnvironmentUpdate) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var sessionID int64
	if err = tx.QueryRow(`SELECT session_id FROM execution_environments WHERE id=$1 AND user_id=$2`, u.ID, u.UserID).Scan(&sessionID); err != nil {
		return err
	}
	var owner string
	var epoch int64
	var active bool
	// Same lock order as creation. Cleanup may be reported after session termination.
	if err = tx.QueryRow(`SELECT execution_owner,lease_epoch,
  status IN ('open','awaiting_reply') AND COALESCE(lease_expires_at>now(),false)
  FROM agent_sessions WHERE id=$1 FOR UPDATE`, sessionID).Scan(&owner, &epoch, &active); err != nil {
		return err
	}
	e, err := scanExecutionEnvironment(tx.QueryRow(`SELECT `+executionEnvironmentCols+` FROM execution_environments WHERE id=$1 AND user_id=$2`, u.ID, u.UserID))
	if err != nil {
		return err
	}
	if owner != u.ManagerOwner || epoch != u.Epoch || e.ManagerOwner != u.ManagerOwner || e.Epoch != u.Epoch {
		return ErrExecutionFenced
	}
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(733774102,CASE WHEN $1='container' THEN 1 ELSE 2 END)`, e.Backend); err != nil {
		return err
	}
	if u.InstanceID != "" && e.InstanceID != "" && u.InstanceID != e.InstanceID {
		return ErrExecutionConflict
	}
	instance := e.InstanceID
	if u.InstanceID != "" {
		instance = u.InstanceID
	}
	if u.State == e.State {
		if instance != e.InstanceID || u.CleanupEvidenceRef != e.CleanupEvidenceRef {
			return ErrExecutionConflict
		}
		return tx.Commit()
	}
	if !executionTransitionAllowed(e.State, u.State) {
		return ErrExecutionTransition
	}
	if (u.State == "starting" || u.State == "running") && !active {
		return ErrExecutionFenced
	}
	if (u.State == "starting" || u.State == "running") && strings.TrimSpace(instance) == "" {
		return ErrExecutionInvalid
	}
	if u.State == "blocked" && instance != "" {
		return ErrExecutionInvalid
	}
	if (u.State == "closed" || u.State == "cleanup_failed") && strings.TrimSpace(u.CleanupEvidenceRef) == "" {
		return ErrExecutionInvalid
	}
	if e.State == "cleanup_failed" && u.State == "closed" && u.CleanupEvidenceRef == e.CleanupEvidenceRef {
		return ErrExecutionInvalid
	}
	_, err = tx.Exec(`UPDATE execution_environments SET state=$2,instance_id=$3,cleanup_evidence_ref=$4,updated_at=now() WHERE id=$1`, u.ID, u.State, instance, u.CleanupEvidenceRef)
	if err != nil {
		return err
	}
	return tx.Commit()
}
