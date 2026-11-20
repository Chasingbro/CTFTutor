package connector

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateBaseURL(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		allowPlain  bool
		wantErr     bool
		wantPlainEr bool
	}{
		{"https ok", "https://ctf.example.com", false, false, false},
		{"https loopback ok", "https://127.0.0.1:9787", false, false, false},
		{"http loopback explicit", "http://127.0.0.1:9787", true, false, false},
		{"http localhost explicit", "http://localhost:9787", true, false, false},
		{"http loopback silent", "http://127.0.0.1:9787", false, true, false},
		{"http remote", "http://ctf.example.com", true, true, true},
		{"ftp", "ftp://ctf.example.com", false, true, false},
		{"userinfo", "https://user:pass@ctf.example.com", false, true, false},
		{"query", "https://ctf.example.com/?token=abc", false, true, false},
		{"no host", "https://", false, true, false},
	}
	for _, c := range cases {
		u, err := ValidateBaseURL(c.raw, c.allowPlain)
		if c.wantErr {
			if err == nil {
				t.Fatalf("%s: expected error", c.name)
			}
			if c.wantPlainEr && !errors.Is(err, ErrPlaintextNonLoopback) {
				t.Fatalf("%s: expected plaintext error, got %v", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error %v", c.name, err)
		}
		if u == nil || u.Host == "" {
			t.Fatalf("%s: parsed url invalid: %+v", c.name, u)
		}
	}
}

func TestNewClientKeepsTLSVerification(t *testing.T) {
	c, err := NewClient(ClientOptions{BaseURL: "https://127.0.0.1:9787"})
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("transport missing: %T", c.http.Transport)
	}
	// U2 要求不关闭证书校验：这里显式断言，防止后续「图省事」的改动。
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS verification must stay on")
	}
}

func TestNewClientRejectsInsecureTLS(t *testing.T) {
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if _, err := NewClient(ClientOptions{BaseURL: "https://127.0.0.1:9787", HTTPClient: hc}); !errors.Is(err, ErrInsecureTLS) {
		t.Fatalf("expected ErrInsecureTLS, got %v", err)
	}
}

func TestClientRejectsUntrustedTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request must not reach handler without trusted certificate")
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Heartbeat(context.Background()); err == nil {
		t.Fatal("self-signed certificate must be rejected")
	} else if !strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Fatalf("expected certificate error, got %v", err)
	}
}

func TestCrossHostRedirectDoesNotForwardToken(t *testing.T) {
	var leaked int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked++
		}
		_, _ = io.WriteString(w, `{"protocol_version":1}`)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/agenthub/connector/heartbeat", http.StatusFound)
	}))
	defer source.Close()

	c, err := NewClient(ClientOptions{
		BaseURL: source.URL, Token: "tok-secret", AllowPlaintextLoopback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Heartbeat(context.Background())
	if !errors.Is(err, ErrCrossHostRedirect) {
		t.Fatalf("expected cross-host redirect rejection, got %v", err)
	}
	if leaked != 0 {
		t.Fatalf("token forwarded to other host %d times", leaked)
	}
}

func TestSameHostRedirectKeepsToken(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if r.URL.Query().Get("r") == "" {
			http.Redirect(w, r, "/api/agenthub/connector/heartbeat?r=1", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HeartbeatResponse{ProtocolVersion: ProtocolVersion, ConnectorID: 9})
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "tok-same", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Heartbeat(context.Background())
	if err != nil {
		t.Fatalf("same-host redirect should work: %v", err)
	}
	if resp.ConnectorID != 9 {
		t.Fatalf("response mismatch: %+v", resp)
	}
	if len(seen) != 2 || seen[1] != "Bearer tok-same" {
		t.Fatalf("same-host redirect lost credentials: %v", seen)
	}
}

func TestHeartbeatRequestShape(t *testing.T) {
	var gotAuth, gotProto, gotQuery string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotProto = r.Header.Get("X-CTF-Connector-Protocol")
		gotQuery = r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HeartbeatResponse{ProtocolVersion: ProtocolVersion, ConnectorID: 5, NextPollMS: 25000})
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "tok-1234", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok-1234" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if gotProto != "1" {
		t.Fatalf("protocol header = %q", gotProto)
	}
	if gotQuery != "" {
		t.Fatalf("token must not travel in query: %q", gotQuery)
	}
	if v, _ := body["protocol_version"].(float64); int(v) != ProtocolVersion {
		t.Fatalf("protocol_version body = %v", body["protocol_version"])
	}
	if c.TokenHint() != "1234" {
		t.Fatalf("token hint = %q", c.TokenHint())
	}
}

func TestPairingCodeTravelsInBodyNotQuery(t *testing.T) {
	var query, method string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		method = r.Method
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PairRedeemResponse{ProtocolVersion: ProtocolVersion, ConnectorID: 1, ConnectorToken: "tok"})
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RedeemPairing(context.Background(), PairRedeemRequest{
		Code: "ABCDE-FGHJK", DeploymentFingerprint: "fp1-x",
	}); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost {
		t.Fatalf("method = %s", method)
	}
	if query != "" {
		t.Fatalf("pairing code must not travel in query: %q", query)
	}
	if body["code"] != "ABCDE-FGHJK" || body["deployment_fingerprint"] != "fp1-x" {
		t.Fatalf("body = %v", body)
	}
}

func TestClientErrorDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"连接器已撤销，请重新配对","code":"connector_revoked"}`)
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "tok-super-secret", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Heartbeat(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "tok-super-secret") {
		t.Fatalf("error leaks token: %v", err)
	}
	var pe *PlatformError
	if !errors.As(err, &pe) || pe.Code != "connector_revoked" {
		t.Fatalf("expected platform error with code, got %v", err)
	}
	if !IsConnectorRevoked(err) {
		t.Fatalf("revoked error should be classified: %v", err)
	}
}

func TestControlClampsWaitAndCarriesCursor(t *testing.T) {
	var req ControlRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ControlResponse{ProtocolVersion: ProtocolVersion, TimedOut: true})
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "tok", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Control(context.Background(), 42, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.TimedOut {
		t.Fatal("expected timed out response")
	}
	if req.WaitMS != int(MaxControlWait/time.Millisecond) {
		t.Fatalf("wait_ms not clamped: %d", req.WaitMS)
	}
	if req.AfterID != 42 {
		t.Fatalf("cursor lost: %d", req.AfterID)
	}
}

func TestRedeemPairingValidatesLocally(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{BaseURL: srv.URL, AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RedeemPairing(context.Background(), PairRedeemRequest{ProtocolVersion: ProtocolVersion}); err == nil {
		t.Fatal("empty code must fail before request")
	}
	if called {
		t.Fatal("invalid request must not reach platform")
	}
}
