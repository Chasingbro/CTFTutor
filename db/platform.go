package db

import "time"

// 平台提交状态（D2 spec §5.4）。
const (
	SubStateIntent     = "intent"
	SubStateApproved   = "approved"
	SubStateSubmitting = "submitting"
	SubStateSubmitted  = "submitted"
	SubStateRejected   = "rejected"
	SubStateUnknown    = "unknown"
	SubStateCanceled   = "canceled"
)

// PlatformAccount 是 platform_accounts 的一行；凭据字段永不序列化。
type PlatformAccount struct {
	ID            int64     `json:"id"`
	Platform      string    `json:"platform"`
	AdapterID     int64     `json:"adapter_id"`
	Label         string    `json:"label"`
	IdentityKind  string    `json:"identity_kind"`
	CredentialEnc string    `json:"-"`
	CredentialRef string    `json:"-"`
	Status        string    `json:"status"`
	LastErrorCode string    `json:"last_error_code"`
	CreatedAt     time.Time `json:"created_at"`
}

// PlatformChallenge 是 platform_challenges 的一行（对齐账本）。
type PlatformChallenge struct {
	ID                   int64
	AccountID            int64
	AdapterKey           string
	PracticeGroundID     string
	ChallengeID          string
	RemoteKey            string
	RawPayload           []byte
	PayloadSHA256        string
	LocalTaskID          int64
	AlignmentStatus      string
	Alignment            []byte
	SuiteMode            string
	SubmissionType       string
	EnvironmentID        string
	EnvironmentStatus    string
	EnvironmentURLs      []byte
	EnvironmentExpiresAt *time.Time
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

func (d *DB) CreatePlatformAccount(label, kind, enc, ref string, adapterID, createdBy int64) (int64, error) {
	var id int64
	// platform 列由适配器反查得到（ctf2 兜底），保证与 adapter_id 一致。
	err := d.QueryRow(`INSERT INTO platform_accounts(label, identity_kind, credential_enc, credential_ref, adapter_id, platform, created_by)
		VALUES ($1,$2,$3,$4,NULLIF($5,0),
		        COALESCE((SELECT key FROM platform_adapters WHERE id=NULLIF($5,0)), 'ctf2'),
		        NULLIF($6,0)) RETURNING id`, label, kind, enc, ref, adapterID, createdBy).Scan(&id)
	return id, err
}

func (d *DB) PlatformAccountByID(id int64) (PlatformAccount, error) {
	var a PlatformAccount
	err := d.QueryRow(`SELECT id,platform,COALESCE(adapter_id,0),label,identity_kind,credential_enc,credential_ref,status,last_error_code,created_at
		FROM platform_accounts WHERE id=$1`, id).
		Scan(&a.ID, &a.Platform, &a.AdapterID, &a.Label, &a.IdentityKind, &a.CredentialEnc, &a.CredentialRef, &a.Status, &a.LastErrorCode, &a.CreatedAt)
	return a, err
}

func (d *DB) PlatformAccountCount() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM platform_accounts`).Scan(&n)
	return n, err
}

type PlatformAccountRow struct {
	ID            int64  `json:"id"`
	Platform      string `json:"platform"`
	Label         string `json:"label"`
	IdentityKind  string `json:"identity_kind"`
	Status        string `json:"status"`
	LastErrorCode string `json:"last_error_code"`
}

func (d *DB) ListPlatformAccounts() ([]PlatformAccountRow, error) {
	rows, err := d.Query(`SELECT id,platform,label,identity_kind,status,last_error_code FROM platform_accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlatformAccountRow{}
	for rows.Next() {
		var r PlatformAccountRow
		if err := rows.Scan(&r.ID, &r.Platform, &r.Label, &r.IdentityKind, &r.Status, &r.LastErrorCode); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) UpdatePlatformAccount(id int64, label, kind, enc, ref string) error {
	_, err := d.Exec(`UPDATE platform_accounts SET label=$2, identity_kind=$3, credential_enc=$4, credential_ref=$5 WHERE id=$1`,
		id, label, kind, enc, ref)
	return err
}

func (d *DB) SetPlatformAccountCheck(id int64, status string, scopes, tools []string, quota string, errCode string) error {
	if scopes == nil {
		scopes = []string{}
	}
	if tools == nil {
		tools = []string{}
	}
	if quota == "" {
		quota = "{}"
	}
	_, err := d.Exec(`UPDATE platform_accounts SET status=$2, scopes=$3, allowed_tools=$4, quota=$5, last_error_code=$6, last_check_at=now() WHERE id=$1`,
		id, status, scopes, tools, quota, errCode)
	return err
}

func (d *DB) SetPlatformAccountStatus(id int64, status string) error {
	_, err := d.Exec(`UPDATE platform_accounts SET status=$2 WHERE id=$1`, id, status)
	return err
}

func (d *DB) InsertPlatformAudit(event string, actor int64, refType string, refID int64, detail string) error {
	if detail == "" {
		detail = "{}"
	}
	_, err := d.Exec(`INSERT INTO platform_audit(event, actor_user_id, ref_type, ref_id, detail)
		VALUES ($1,NULLIF($2,0),$3,$4,$5)`, event, actor, refType, refID, detail)
	return err
}

func (d *DB) InsertPlatformRun(accountID int64, operation string, httpStatus int, errorCode string, retryable bool, retryAfterMs, elapsedMs int) error {
	_, err := d.Exec(`INSERT INTO platform_runs(account_id, operation, http_status, error_code, retryable, retry_after_ms, elapsed_ms)
		VALUES (NULLIF($1,0),$2,$3,$4,$5,$6,$7)`, accountID, operation, httpStatus, errorCode, retryable, retryAfterMs, elapsedMs)
	return err
}

func (d *DB) InsertPlatformSubmission(s PlatformSubmission) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO platform_submissions(task_id,platform_challenge_id,sub_flag_id,flag_hmac,flag_enc,state,source,requested_by,idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,0),$9) RETURNING id`,
		s.TaskID, s.PlatformChallenge, s.SubFlagID, s.FlagHMAC, s.FlagEnc, s.State, s.Source, s.RequestedBy, s.IdempotencyKey).Scan(&id)
	return id, err
}

func (d *DB) PlatformSubmissionByID(id int64) (PlatformSubmission, error) {
	var s PlatformSubmission
	err := d.QueryRow(`SELECT id,task_id,platform_challenge_id,sub_flag_id,flag_hmac,flag_enc,state,source,
		COALESCE(requested_by,0),COALESCE(approved_by,0),idempotency_key,fail_count,retry_after_ms,last_error_code
		FROM platform_submissions WHERE id=$1`, id).
		Scan(&s.ID, &s.TaskID, &s.PlatformChallenge, &s.SubFlagID, &s.FlagHMAC, &s.FlagEnc, &s.State, &s.Source,
			&s.RequestedBy, &s.ApprovedBy, &s.IdempotencyKey, &s.FailCount, &s.RetryAfterMs, &s.LastErrorCode)
	return s, err
}
