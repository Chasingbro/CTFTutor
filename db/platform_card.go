package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Chasingbro/ctftutor/platform/align"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

// 平台题的卡片/checkpoint 派生（D2 spec §7.3.2）。

func (pc PlatformChallenge) challenge() ctf2.Challenge {
	var ch ctf2.Challenge
	_ = json.Unmarshal(pc.RawPayload, &ch)
	return ch
}

func (pc PlatformChallenge) Title() string {
	if ch := pc.challenge(); ch.Name != "" {
		return ch.Name
	}
	return "平台题 " + pc.ChallengeID
}

func (pc PlatformChallenge) DescriptionText() string {
	ch := pc.challenge()
	var s string
	if len(ch.Description) > 0 {
		_ = json.Unmarshal(ch.Description, &s)
	}
	if strings.TrimSpace(s) == "" {
		return pc.Title()
	}
	return s
}

func (pc PlatformChallenge) Goal() string { return "拿到 flag" }

// RawPayloadFiles 返回题目详情里的 files 原始 JSON（自由形态，由调用方解析）。
func (pc PlatformChallenge) RawPayloadFiles() json.RawMessage {
	if f := pc.challenge().Files; len(f) > 0 {
		return f
	}
	// spec 适配器的中立 payload 把附件放在 attachments 字段。
	var neutral struct {
		Attachments json.RawMessage `json:"attachments"`
	}
	_ = json.Unmarshal(pc.RawPayload, &neutral)
	return neutral.Attachments
}

func (pc PlatformChallenge) HasContainer() bool { return pc.challenge().HasContainer }

// ConnectionInfoMatches 表示卡上地址与账本登记的环境主地址一致（用于派发前置校验）。
func (pc PlatformChallenge) ConnectionInfoMatches(info string) bool {
	var urls []string
	_ = json.Unmarshal(pc.EnvironmentURLs, &urls)
	main := ""
	for _, u := range urls {
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			main = u
			break
		}
	}
	if main == "" && len(urls) > 0 {
		main = urls[0]
	}
	return main != "" && strings.TrimSpace(info) == main
}

func (pc PlatformChallenge) alignmentResult() align.Result {
	var res align.Result
	_ = json.Unmarshal(pc.Alignment, &res)
	return res
}

// CardForCommit 生成建题时的卡片：只写本地字段；平台来源/远端 id 留在账本。
func (pc PlatformChallenge) CardForCommit(mode string) ChallengeCard {
	res := pc.alignmentResult()
	card := ChallengeCard{
		Origin:     pc.AdapterKey,
		HintBudget: 5,
		VerifyMode: "manual",
	}
	if v, ok := res.Fields["category"].Mapped.(string); ok {
		card.Category = v
	}
	if v, ok := res.Fields["difficulty"].Mapped.(string); ok {
		card.Difficulty = v
	}
	if mode == "coach" {
		card.HintMode = "teaching"
	}
	return card
}

// PlatformCheckpoint 生成唯一的平台提交 checkpoint（probe 只读本地 DB facts）。
func (pc PlatformChallenge) PlatformCheckpoint() Checkpoint {
	subFlagIDs := []string{}
	if ch := pc.challenge(); len(ch.SubFlags) > 0 {
		for _, sf := range ch.SubFlags {
			subFlagIDs = append(subFlagIDs, sf.ID)
		}
	}
	probeJSON, _ := json.Marshal(map[string]any{
		"id":   "platform",
		"type": "platform_submission",
		"spec": map[string]any{
			"platform_challenge_id": pc.ID,
			"mode":                  pc.SuiteMode,
			"sub_flag_ids":          subFlagIDs,
		},
	})
	return Checkpoint{ID: "platform", Title: "平台提交", Weight: 1, Probe: probeJSON}
}

func (d *DB) PlatformChallengeByID(id int64) (PlatformChallenge, error) {
	pc, err := d.scanPlatformChallenge(d.QueryRow(`SELECT id, account_id, practice_ground_id, challenge_id, remote_key,
		raw_payload, payload_sha256, COALESCE(local_task_id,0), alignment_status, alignment, suite_mode, submission_type,
		environment_id, environment_status, environment_urls, environment_expires_at
		FROM platform_challenges WHERE id=$1`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return pc, ErrNotFound
		}
		return pc, err
	}
	return pc, nil
}

func (d *DB) UpdatePlatformEnvironment(id int64, envID, status string, urls []string, expiresAt *string) error {
	urlsJSON, err := json.Marshal(urls)
	if err != nil {
		return err
	}
	_, err = d.Exec(`UPDATE platform_challenges SET environment_id=$2, environment_status=$3,
		environment_urls=$4, environment_expires_at=NULLIF($5,'')::timestamptz WHERE id=$1`,
		id, envID, status, urlsJSON, derefOr(expiresAt))
	return err
}

func derefOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
