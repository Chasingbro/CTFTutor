package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
)

// payloadHash 用规范化 JSON（Go map 的 key 排序）做 sha256，避免字段顺序造成假变更。
func payloadHash(raw []byte) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	canon, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:]), nil
}

// tasks 软删状态。
func (d *DB) taskDeleted(taskID int64) (bool, error) {
	var deleted *string
	err := d.QueryRow(`SELECT deleted_at::text FROM tasks WHERE id=$1`, taskID).Scan(&deleted)
	if err != nil {
		return false, err
	}
	return deleted != nil, nil
}

// RemoteKey 拼装账本主键。<adapter_key>:<account_id>:<source_kind>:<collection_id>:<challenge_id>
// ——ctf2 存量格式（ctf2:3:practice:ground-7:42）是该式在 adapter=ctf2、source=practice 下的特例。
func RemoteKey(adapterKey string, accountID int64, sourceKind, collectionID, challengeID string) string {
	return fmt.Sprintf("%s:%d:%s:%s:%s", adapterKey, accountID, sourceKind, collectionID, challengeID)
}

// UpsertPlatformChallenge 写/更新对齐账本（spec §7.2.5）：
// payload 相同 → 幂等返回既有行；不同且已 commit → conflict；本地任务已软删 → degraded。
func (d *DB) UpsertPlatformChallenge(adapterKey string, accountID int64, sourceKind, collectionID string,
	ch platform.Challenge, res align.Result, raw []byte) (PlatformChallenge, error) {
	hash, err := payloadHash(raw)
	if err != nil {
		return PlatformChallenge{}, fmt.Errorf("payload 哈希: %w", err)
	}
	remoteKey := RemoteKey(adapterKey, accountID, sourceKind, collectionID, ch.ID)
	alignJSON, err := json.Marshal(res)
	if err != nil {
		return PlatformChallenge{}, err
	}
	existing, found, err := d.platformChallengeByKey(remoteKey)
	if err != nil {
		return PlatformChallenge{}, err
	}
	if found {
		if existing.PayloadSHA256 == hash {
			// payload 未变：已 commit 的行只刷新 last_seen；未 commit 允许 override 更新对齐结果。
			if existing.LocalTaskID == 0 {
				if _, err := d.Exec(`UPDATE platform_challenges SET alignment=$2, suite_mode=$3, submission_type=$4,
					alignment_status=$5, last_seen_at=now() WHERE id=$1 AND (local_task_id IS NULL OR local_task_id=0)`,
					existing.ID, alignJSON, res.SuiteMode, res.SubmissionType, res.Status); err != nil {
					return PlatformChallenge{}, err
				}
			} else {
				if _, err := d.Exec(`UPDATE platform_challenges SET last_seen_at=now() WHERE id=$1`, existing.ID); err != nil {
					return PlatformChallenge{}, err
				}
			}
			return d.PlatformChallengeByRemoteKey(remoteKey)
		}
		if existing.LocalTaskID == 0 {
			// 未 commit：允许预览刷新账本。
			updated, err := d.Exec(`UPDATE platform_challenges SET raw_payload=$2, payload_sha256=$3, alignment=$4, suite_mode=$5,
				submission_type=$6, alignment_status=$7, last_seen_at=now()
				WHERE id=$1 AND (local_task_id IS NULL OR local_task_id=0)`,
				existing.ID, raw, hash, alignJSON, res.SuiteMode, res.SubmissionType, res.Status)
			if err != nil {
				return PlatformChallenge{}, err
			}
			n, err := updated.RowsAffected()
			if err != nil {
				return PlatformChallenge{}, err
			}
			if n > 0 {
				return d.PlatformChallengeByRemoteKey(remoteKey)
			}
			// 等待行锁期间可能已有提交者认领；按当前关联处理冲突，不覆写题面。
			existing, err = d.PlatformChallengeByRemoteKey(remoteKey)
			if err != nil {
				return PlatformChallenge{}, err
			}
		}
		deleted, err := d.taskDeleted(existing.LocalTaskID)
		if err != nil {
			return PlatformChallenge{}, err
		}
		status := "conflict"
		if deleted {
			status = "degraded"
		}
		if _, err := d.Exec(`UPDATE platform_challenges SET alignment_status=$2, last_seen_at=now() WHERE id=$1`, existing.ID, status); err != nil {
			return PlatformChallenge{}, err
		}
		existing.AlignmentStatus = status
		return existing, nil
	}
	var id int64
	err = d.QueryRow(`INSERT INTO platform_challenges(account_id, platform, practice_ground_id, challenge_id, remote_key,
		raw_payload, payload_sha256, alignment, suite_mode, submission_type, alignment_status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING id`,
		accountID, adapterKey, collectionID, ch.ID, remoteKey, raw, hash, alignJSON, res.SuiteMode, res.SubmissionType, res.Status).Scan(&id)
	if err != nil {
		return PlatformChallenge{}, err
	}
	return d.PlatformChallengeByRemoteKey(remoteKey)
}

func (d *DB) platformChallengeByKey(remoteKey string) (PlatformChallenge, bool, error) {
	pc, err := d.PlatformChallengeByRemoteKey(remoteKey)
	if errors.Is(err, ErrNotFound) {
		return PlatformChallenge{}, false, nil
	}
	return pc, err == nil, err
}

// ErrNotFound 供跨包判断「无此记录」。
var ErrNotFound = errors.New("not found")

func (d *DB) PlatformChallengeByRemoteKey(remoteKey string) (PlatformChallenge, error) {
	pc, err := d.scanPlatformChallenge(d.QueryRow(`SELECT id, account_id, practice_ground_id, challenge_id, remote_key,
		raw_payload, payload_sha256, COALESCE(local_task_id,0), alignment_status, alignment, suite_mode, submission_type,
		environment_id, environment_status, environment_urls, environment_expires_at
		FROM platform_challenges WHERE remote_key=$1`, remoteKey))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return pc, ErrNotFound
		}
		return pc, err
	}
	return pc, nil
}

func (d *DB) scanPlatformChallenge(row interface{ Scan(...any) error }) (PlatformChallenge, error) {
	var pc PlatformChallenge
	err := row.Scan(&pc.ID, &pc.AccountID, &pc.PracticeGroundID, &pc.ChallengeID, &pc.RemoteKey,
		&pc.RawPayload, &pc.PayloadSHA256, &pc.LocalTaskID, &pc.AlignmentStatus, &pc.Alignment, &pc.SuiteMode,
		&pc.SubmissionType, &pc.EnvironmentID, &pc.EnvironmentStatus, &pc.EnvironmentURLs, &pc.EnvironmentExpiresAt)
	pc.AdapterKey = remoteKeyAdapter(pc.RemoteKey)
	return pc, err
}

// remoteKeyAdapter 从账本主键前缀取适配器名；存量行恒为 ctf2。
func remoteKeyAdapter(remoteKey string) string {
	if k, _, ok := strings.Cut(remoteKey, ":"); ok && k != "" {
		return k
	}
	return "ctf2"
}

func (d *DB) LinkPlatformChallengeTask(pcID, taskID int64) error {
	_, err := d.Exec(`UPDATE platform_challenges SET local_task_id=$2 WHERE id=$1`, pcID, taskID)
	return err
}

// ClaimPlatformChallengeTask 只在账本尚未关联任务时写入并返回 true；
// 并发提交同一平台题的多个草稿只有一方认领成功。
func (d *DB) ClaimPlatformChallengeTask(pcID, taskID int64) (bool, error) {
	res, err := d.Exec(`UPDATE platform_challenges SET local_task_id=$2
		WHERE id=$1 AND (local_task_id IS NULL OR local_task_id=0)`, pcID, taskID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PlatformChallengeByTask 按本地任务反查账本（仅未软删的映射有意义）。
func (d *DB) PlatformChallengeByTask(taskID int64) (PlatformChallenge, bool, error) {
	pc, err := d.scanPlatformChallenge(d.QueryRow(`SELECT id, account_id, practice_ground_id, challenge_id, remote_key,
		raw_payload, payload_sha256, COALESCE(local_task_id,0), alignment_status, alignment, suite_mode, submission_type,
		environment_id, environment_status, environment_urls, environment_expires_at
		FROM platform_challenges WHERE local_task_id=$1 ORDER BY id DESC LIMIT 1`, taskID))
	if err != nil {
		return PlatformChallenge{}, false, nil
	}
	return pc, true, nil
}
