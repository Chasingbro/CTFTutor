package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const MaxClientResponseBytes = 2 << 20

// Client is the device-side platform boundary; runtimes receive only RunStartPayload.
type Client interface {
	Claim(context.Context) (RunClaimResponse, error)
	Events(context.Context, RunEventsRequest) (RunEventsResponse, error)
	Lease(context.Context, RunLeaseRequest) (RunLeaseResponse, error)
	Stop(context.Context, RunStopRequest) (RunStopResponse, error)
	Cleanup(context.Context, RunCleanupRequest) (RunCleanupResponse, error)
}

type HTTPClient struct {
	base  string
	token string
	http  *http.Client
}

func (c *HTTPClient) String() string   { return "executor.HTTPClient{credentials:redacted}" }
func (c *HTTPClient) GoString() string { return c.String() }

func NewClient(base, deviceToken string) (*HTTPClient, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, errors.New("invalid platform URL")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && ip.IsLoopback())
	if u.Hostname() == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopback)) || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") || (u.Path != "" && u.Path != "/") || u.Opaque != "" {
		return nil, errors.New("platform URL must be an HTTPS or loopback HTTP origin without credentials, query or fragment")
	}
	if strings.TrimSpace(deviceToken) == "" || strings.ContainsAny(deviceToken, "\r\n") {
		return nil, errors.New("invalid device credential")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &HTTPClient{base: strings.TrimRight(base, "/"), token: deviceToken, http: &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *HTTPClient) post(ctx context.Context, action string, req, resp any) error {
	b, err := json.Marshal(req)
	if err != nil {
		return errors.New("encode executor request failed")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/agenthub/executor/runs/"+action, bytes.NewReader(b))
	if err != nil {
		return errors.New("create executor request failed")
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(r)
	if err != nil {
		return errors.New("executor transport failed")
	}
	defer res.Body.Close()
	b, err = io.ReadAll(io.LimitReader(res.Body, MaxClientResponseBytes+1))
	if err != nil || len(b) > MaxClientResponseBytes {
		return errors.New("executor response unreadable or oversized")
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("executor HTTP status %d", res.StatusCode)
	}
	if err = DecodeRunRequest(bytes.NewReader(b), resp); err != nil {
		return errors.New("invalid executor response")
	}
	var header struct {
		ProtocolVersion int `json:"protocol_version"`
	}
	if json.Unmarshal(b, &header) != nil || header.ProtocolVersion != RunProtocolVersion {
		return errors.New("executor response version mismatch")
	}
	return nil
}

func (c *HTTPClient) Claim(ctx context.Context) (v RunClaimResponse, err error) {
	err = c.post(ctx, "claim", RunClaimRequest{RunProtocolVersion}, &v)
	return
}
func (c *HTTPClient) Events(ctx context.Context, r RunEventsRequest) (v RunEventsResponse, err error) {
	if err = r.Validate(); err == nil {
		err = c.post(ctx, "events", r, &v)
	}
	return
}
func (c *HTTPClient) Lease(ctx context.Context, r RunLeaseRequest) (v RunLeaseResponse, err error) {
	if err = r.Validate(); err == nil {
		err = c.post(ctx, "lease", r, &v)
	}
	return
}
func (c *HTTPClient) Stop(ctx context.Context, r RunStopRequest) (v RunStopResponse, err error) {
	if err = r.Validate(); err == nil {
		err = c.post(ctx, "stop", r, &v)
	}
	return
}
func (c *HTTPClient) Cleanup(ctx context.Context, r RunCleanupRequest) (v RunCleanupResponse, err error) {
	if err = r.Validate(); err == nil {
		err = c.post(ctx, "cleanup", r, &v)
	}
	return
}
