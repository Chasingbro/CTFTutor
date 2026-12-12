package server

import (
	"context"
	"errors"
	"io"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/platform/gateway"
)

// arenaGatewayClient 给 *arena.Client 的出站调用包平台网关（熔断 + platform_runs
// 流水），补齐 Task 5 遗留：arena typed 客户端此前与 ctf2 不同待遇，所有远端
// 错误都记成 transport_error、不进熔断。方法集由内嵌的 *arena.Client 提供，
// 这里只覆盖 server 侧实际调用的出站方法；未被覆盖的方法（如 GetAttempt、
// ListEnvironments、Handouts）server 不调用，走内嵌原方法不进网关。
//
// 与 withPlatformGateway 的关系：ctf2 的 spec/typed 客户端由调用点经
// withPlatformGateway 包裹；arena 客户端在构造点（arenaClientForAccount）整体
// 包一层，调用点不再重复包——双层包裹会让熔断阈值减半、流水翻倍。
type arenaGatewayClient struct {
	*arena.Client
	s         *Server
	accountID int64
}

func (c *arenaGatewayClient) do(ctx context.Context, op string, fn func() error) error {
	return c.s.platformGateway().Do(ctx, c.accountID, op, fn)
}

func (c *arenaGatewayClient) RegisterParticipant(ctx context.Context, competitionID string,
	req platform.ParticipantRequest) (platform.Participant, error) {
	var out platform.Participant
	err := c.do(ctx, "arena_register_participant", func() error {
		var e error
		out, e = c.Client.RegisterParticipant(ctx, competitionID, req)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) CreateAttempt(ctx context.Context, competitionID string,
	req platform.CreateAttemptRequest) (platform.Attempt, error) {
	var out platform.Attempt
	err := c.do(ctx, "arena_create_attempt", func() error {
		var e error
		out, e = c.Client.CreateAttempt(ctx, competitionID, req)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) GetAttemptAccess(ctx context.Context, attemptID string) (platform.AttemptAccess, error) {
	var out platform.AttemptAccess
	err := c.do(ctx, "arena_get_attempt_access", func() error {
		var e error
		out, e = c.Client.GetAttemptAccess(ctx, attemptID)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) ControlEnvironment(ctx context.Context, attemptID, challengeID, action string) (platform.Environment, error) {
	var out platform.Environment
	err := c.do(ctx, "arena_control_environment", func() error {
		var e error
		out, e = c.Client.ControlEnvironment(ctx, attemptID, challengeID, action)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) CloseAttempt(ctx context.Context, attemptID string) error {
	return c.do(ctx, "arena_close_attempt", func() error {
		return c.Client.CloseAttempt(ctx, attemptID)
	})
}

func (c *arenaGatewayClient) GetAttemptReport(ctx context.Context, attemptID string) (platform.AttemptReport, error) {
	var out platform.AttemptReport
	err := c.do(ctx, "arena_get_attempt_report", func() error {
		var e error
		out, e = c.Client.GetAttemptReport(ctx, attemptID)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) SubmitFlag(ctx context.Context, attemptID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	var out platform.SubmitResult
	err := c.do(ctx, "arena_submit_flag", func() error {
		var e error
		out, e = c.Client.SubmitFlag(ctx, attemptID, challengeID, flag, subFlagID)
		return e
	})
	return out, err
}

// DryRun 走 DryRunProbe 拿结构化错误：内层 DryRun 恒返回 nil error，直接委托
// 会让远端 401/429/503 被网关记成成功并清零熔断计数。对外契约不变：结果折进
// ProbeReport，error 恒 nil；熔断打开时没有打远端，报告显式失败。
func (c *arenaGatewayClient) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	var out platform.ProbeReport
	err := c.do(ctx, "arena_dry_run", func() error {
		var e error
		out, e = c.Client.DryRunProbe(ctx)
		return e
	})
	if errors.Is(err, gateway.ErrCircuitOpen) {
		rep := platform.ProbeReport{AdapterKey: arena.AdapterKey, OK: false}
		rep.Steps = append(rep.Steps, platform.ProbeStep{Capability: "list_collections", Err: err.Error()})
		return rep, nil
	}
	return out, nil
}

func (c *arenaGatewayClient) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	var out []platform.Collection
	err := c.do(ctx, "arena_list_collections", func() error {
		var e error
		out, e = c.Client.ListCollections(ctx, limit, search)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) ListChallenges(ctx context.Context, collectionID string, cq platform.ChallengeQuery) (platform.ChallengePage, error) {
	var out platform.ChallengePage
	err := c.do(ctx, "arena_list_challenges", func() error {
		var e error
		out, e = c.Client.ListChallenges(ctx, collectionID, cq)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	var out platform.Challenge
	err := c.do(ctx, "arena_challenge_detail", func() error {
		var e error
		out, e = c.Client.ChallengeDetail(ctx, collectionID, challengeID)
		return e
	})
	return out, err
}

func (c *arenaGatewayClient) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	var rc io.ReadCloser
	var meta platform.AttachmentMeta
	err := c.do(ctx, "arena_open_attachment", func() error {
		var e error
		rc, meta, e = c.Client.OpenAttachment(ctx, ref)
		return e
	})
	return rc, meta, err
}
