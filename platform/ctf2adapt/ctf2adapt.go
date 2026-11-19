// Package ctf2adapt 让既有 typed 客户端 ctf2.Client 满足 platform.PlatformClient。
// ctf2 包本体不改：所有平台专名（Practice / ground / FlexString）在这里翻译成中立 DTO。
package ctf2adapt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

type Client struct {
	platform *ctf2.Client
}

func New(c *ctf2.Client) *Client { return &Client{platform: c} }

func (c *Client) AdapterKey() string { return "ctf2" }

func (c *Client) Capabilities() []string {
	return []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}
}

func (c *Client) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	pl, err := c.platform.PracticeList(ctx, limit, search)
	if err != nil {
		return nil, err
	}
	out := make([]platform.Collection, 0, len(pl.Items))
	for _, p := range pl.Items {
		out = append(out, platform.Collection{ID: p.ID, Name: p.Name.String()})
	}
	return out, nil
}

func (c *Client) ListChallenges(ctx context.Context, collectionID string, q platform.ChallengeQuery) (platform.ChallengePage, error) {
	page, err := c.platform.PracticeChallenges(ctx, collectionID, ToQuery(q))
	if err != nil {
		return platform.ChallengePage{}, err
	}
	return ToPage(page, collectionID), nil
}

func (c *Client) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	ch, err := c.platform.ChallengeDetail(ctx, collectionID, challengeID)
	if err != nil {
		return platform.Challenge{}, err
	}
	return ToChallenge(ch, collectionID), nil
}

func (c *Client) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	// CTF2 是 signed_url 模式：先换短时签名 URL，再无 Authorization 下载。
	// 两步都需要 ground/challenge id，走 server 层既有的 FileDownload 路径。
	return nil, platform.AttachmentMeta{}, fmt.Errorf("%w: ctf2 附件走 FileDownload 换取签名 URL，由 server 层调用", platform.ErrCapabilityUnsupported)
}

func (c *Client) SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	res, err := c.platform.SubmitFlag(ctx, collectionID, challengeID, flag, subFlagID)
	if err != nil {
		return platform.SubmitResult{}, err
	}
	return platform.SubmitResult{
		Accepted: res.Accepted, SubmissionID: res.SubmissionID,
		Attempt: res.Attempt, IsSolved: res.IsSolved,
	}, nil
}

func (c *Client) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	rep := platform.ProbeReport{AdapterKey: "ctf2"}
	_, err := c.platform.PracticeList(ctx, 1, "")
	step := platform.ProbeStep{Capability: "list_collections", Method: "GET", URL: "/api/user/practice"}
	if err != nil {
		step.Err = err.Error()
	} else {
		step.HTTPStatus = 200
	}
	rep.Steps = append(rep.Steps, step)
	rep.OK = step.Err == ""
	return rep, nil
}

func ToQuery(q platform.ChallengeQuery) ctf2.ChallengeQuery {
	return ctf2.ChallengeQuery{
		Page: q.Page, Limit: q.Limit, UnsolvedOnly: q.UnsolvedOnly,
		Category: q.Category, Difficulty: q.Difficulty,
	}
}

func ToPage(p ctf2.ChallengePage, collectionID string) platform.ChallengePage {
	out := platform.ChallengePage{
		Page: p.Page, PageSize: p.PageSize, Total: p.Total, TotalPage: p.TotalPage,
	}
	for _, ch := range p.Items {
		out.Items = append(out.Items, ToChallenge(ch, collectionID))
	}
	return out
}

func ToChallenge(ch ctf2.Challenge, collectionID string) platform.Challenge {
	raw, _ := json.Marshal(ch)
	out := platform.Challenge{
		ID: ch.ID, Name: ch.Name,
		Description:        platform.RawToString(ch.Description),
		Category:           ch.Category.String(),
		Difficulty:         ch.Difficulty.String(),
		SubmissionType:     ch.EffectiveSubmissionType(),
		FlagCompletionMode: ch.FlagCompletionMode,
		CollectionID:       collectionID,
		Points:             ch.Points, MaxAttempts: ch.MaxAttempts,
		IsSolved: ch.IsSolved, RequiresTarget: ch.RequiresRunningTargetForSubmit,
		Raw: raw,
	}
	for _, sf := range ch.SubFlags {
		out.SubFlags = append(out.SubFlags, platform.SubFlag{
			ID: sf.ID, Index: sf.Index, Points: sf.Points, IsSolved: sf.IsSolved,
		})
	}
	var files []platform.AttachmentRef
	if len(ch.Files) > 0 {
		_ = json.Unmarshal(ch.Files, &files) // 非法 files 忽略：附件缺失不该让整题拉不下来
	}
	out.Attachments = files
	return out
}

var _ platform.PlatformClient = (*Client)(nil)
