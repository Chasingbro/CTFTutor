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
	ID                int64
	AccountID         int64
	PracticeGroundID  string
	ChallengeID       string
	RemoteKey         string
	RawPayload        []byte
	PayloadSHA256     string
	LocalTaskID       int64
	AlignmentStatus   string
	Alignment         []byte
	SuiteMode         string
	SubmissionType    string
	EnvironmentID     string
	EnvironmentStatus string
	EnvironmentURLs   []byte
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
	err := d.QueryRow(`INSERT INTO platform_accounts(label, identity_kind, credential_enc, credential_ref, created_by)
		VALUES ($1,$2,$3,$4,NULLIF($5,0)) RETURNING id`, label, kind, enc, ref, createdBy).Scan(&id)
	return id, err
}

func (d *DB) PlatformAccountByID(id int64) (PlatformAccount, error) {
	var a PlatformAccount
	err := d.QueryRow(`SELECT id,label,identity_kind,credential_enc,credential_ref,status,last_error_code,created_at
		FROM platform_accounts WHERE id=$1`, id).
		Scan(&a.ID, &a.Label, &a.IdentityKind, &a.CredentialEnc, &a.CredentialRef, &a.Status, &a.LastErrorCode, &a.CreatedAt)
	return a, err
}

func (d *DB) PlatformAccountCount() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM platform_accounts`).Scan(&n)
	return n, err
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
