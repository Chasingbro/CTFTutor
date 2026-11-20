//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
)

// pair 子命令的本机确认与 token 落盘（计划 2026-11-20 U2）。
// 注意：这份文件是 U3/U4 接线时的重建版本——原 main_test.go 在本线实施时被误覆盖，
// 覆盖前的断言无法恢复；这里按 pairWith/confirmPairing 的合同补齐等价覆盖：
// 只有明确输入 yes 才兑换、token 不明文落盘、DPAPI 往返可读。
// 运行只在 Windows 主机有效（DPAPI），其他平台由构建标签排除。

type fakePairClient struct {
	preview      *connector.PairingPreview
	redeem       *connector.PairRedeemResponse
	redeemCalls  int
	redeemReq    connector.PairRedeemRequest
	previewError error
	redeemError  error
}

func (f *fakePairClient) PairingPreview(context.Context, string) (*connector.PairingPreview, error) {
	if f.previewError != nil {
		return nil, f.previewError
	}
	return f.preview, nil
}

func (f *fakePairClient) RedeemPairing(_ context.Context, req connector.PairRedeemRequest) (*connector.PairRedeemResponse, error) {
	f.redeemCalls++
	f.redeemReq = req
	if f.redeemError != nil {
		return nil, f.redeemError
	}
	return f.redeem, nil
}

func fakePairFlow() *fakePairClient {
	return &fakePairClient{
		preview: &connector.PairingPreview{
			ProtocolVersion:       connector.ProtocolVersion,
			OwnerUsername:         "owner-a",
			DeploymentFingerprint: "fp1-abc",
			ExpiresAt:             time.Now().Add(10 * time.Minute),
		},
		redeem: &connector.PairRedeemResponse{
			ProtocolVersion:       connector.ProtocolVersion,
			ConnectorID:           42,
			OwnerID:               7,
			OwnerUsername:         "owner-a",
			DeploymentFingerprint: "fp1-abc",
			ConnectorToken:        "device-token-plain-1234",
		},
	}
}

func TestConfirmPairingRequiresExplicitYes(t *testing.T) {
	pv := fakePairFlow().preview
	for _, in := range []string{"y\n", "\n", "no\n", "sure\n"} {
		var out bytes.Buffer
		ok, err := confirmPairing(bufio.NewReader(strings.NewReader(in)), &out, pv)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if ok {
			t.Fatalf("%q must not confirm pairing", in)
		}
		if !strings.Contains(out.String(), "fp1-abc") || !strings.Contains(out.String(), "owner-a") {
			t.Fatalf("%q: fingerprint/account not shown: %q", in, out.String())
		}
	}
	for _, in := range []string{"yes\n", " YES \n"} {
		var out bytes.Buffer
		ok, err := confirmPairing(bufio.NewReader(strings.NewReader(in)), &out, pv)
		if err != nil || !ok {
			t.Fatalf("%q: ok=%v err=%v", in, ok, err)
		}
	}
}

func TestPairWithSavesEncryptedToken(t *testing.T) {
	client := fakePairFlow()
	path := filepath.Join(t.TempDir(), "connector-token.bin")
	var out bytes.Buffer
	err := pairWith(context.Background(), client, pairRequest{
		platform: "https://127.0.0.1:9787", code: "ABCDE-FGHJK", tokenPath: path, hostname: "WIN-TEST",
	}, bufio.NewReader(strings.NewReader("yes\n")), &out)
	if err != nil {
		t.Fatalf("pairWith: %v", err)
	}
	if client.redeemCalls != 1 {
		t.Fatalf("redeem calls = %d", client.redeemCalls)
	}
	// 兑换请求必须带上终端确认过的部署指纹，而不是空串。
	if client.redeemReq.DeploymentFingerprint != "fp1-abc" || client.redeemReq.Code != "ABCDE-FGHJK" {
		t.Fatalf("redeem request = %+v", client.redeemReq)
	}
	if strings.Contains(out.String(), "device-token-plain-1234") {
		t.Fatalf("token printed to terminal: %q", out.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file missing: %v", err)
	}
	if bytes.Contains(raw, []byte("device-token-plain-1234")) {
		t.Fatal("token stored in plaintext")
	}
	got, err := connector.LoadTokenFile(path)
	if err != nil {
		t.Fatalf("load token: %v", err)
	}
	if got != "device-token-plain-1234" {
		t.Fatalf("token roundtrip = %q", got)
	}
}

func TestPairWithAbortsWhenNotConfirmed(t *testing.T) {
	client := fakePairFlow()
	path := filepath.Join(t.TempDir(), "connector-token.bin")
	var out bytes.Buffer
	err := pairWith(context.Background(), client, pairRequest{
		platform: "https://127.0.0.1:9787", code: "ABCDE-FGHJK", tokenPath: path,
	}, bufio.NewReader(strings.NewReader("no\n")), &out)
	if err == nil {
		t.Fatal("unconfirmed pairing must fail")
	}
	if client.redeemCalls != 0 {
		t.Fatalf("redeem must not run before confirmation: %d", client.redeemCalls)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("token file written without confirmation: %v", statErr)
	}
}

func TestNormalizeInputCode(t *testing.T) {
	if got := normalizeInputCode("  abcd-efgh \r\n"); got != "ABCDEFGH" {
		t.Fatalf("normalizeInputCode = %q", got)
	}
}
