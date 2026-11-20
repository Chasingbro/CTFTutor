package connector

import (
	"context"
	"time"
)

// 运行生命周期的设备端调用（计划 2026-11-20 U5）。
//
// 只复用 client.go 的长期设备 token 通道与重定向守卫；路径固定在构造时确定，
// 不接受调用方传 URL。停止命令本身仍从控制长轮询领取（cancel_run）。

// ClaimRun 领取一次性启动授权；没有待运行授权时返回 (nil, nil)。
func (c *Client) ClaimRun(ctx context.Context) (*RunStartPayload, error) {
	var out RunClaimResponse
	err := c.post(ctx, "/api/agenthub/connector/runs/claim",
		RunClaimRequest{ProtocolVersion: ProtocolVersion}, &out, 15*time.Second)
	if err != nil {
		return nil, err
	}
	if out.Run == nil {
		return nil, nil
	}
	if err := out.Run.Validate(); err != nil {
		return nil, err
	}
	return out.Run, nil
}

// SendRunEvents 上报一批输出事件；平台按 seq 去重并以 session+epoch 校验归属。
func (c *Client) SendRunEvents(ctx context.Context, req RunEventsRequest) (*RunEventsResponse, error) {
	if req.ProtocolVersion == 0 {
		req.ProtocolVersion = ProtocolVersion
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var out RunEventsResponse
	if err := c.post(ctx, "/api/agenthub/connector/runs/events", req, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckRunLease 校验运行是否仍被授权：Valid=false 时 Stop 为真，连接器必须停止进程树。
func (c *Client) CheckRunLease(ctx context.Context, req RunLeaseRequest) (*RunLeaseResponse, error) {
	if req.ProtocolVersion == 0 {
		req.ProtocolVersion = ProtocolVersion
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var out RunLeaseResponse
	if err := c.post(ctx, "/api/agenthub/connector/runs/lease", req, &out, 10*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

// AckRunStop 确认已停止并回报退出码；平台在此之后落终态。
func (c *Client) AckRunStop(ctx context.Context, req RunStopRequest) (*RunStopResponse, error) {
	if req.ProtocolVersion == 0 {
		req.ProtocolVersion = ProtocolVersion
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var out RunStopResponse
	if err := c.post(ctx, "/api/agenthub/connector/runs/stop", req, &out, 10*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}
