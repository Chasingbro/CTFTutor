package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

// encodeCredentials 把多字段凭据整体 JSON 化后加密，存进既有 credential_enc 列。
func (s *Server) encodeCredentials(creds map[string]string) (string, error) {
	raw, err := json.Marshal(creds)
	if err != nil {
		return "", err
	}
	box, err := s.platformBox()
	if err != nil {
		return "", err
	}
	return box.Encrypt(string(raw))
}

// credsForAccount 解密账号凭据：JSON 对象 → 多字段；其余 → 存量单 token。
func (s *Server) credsForAccount(a db.PlatformAccount) (map[string]string, error) {
	box, err := s.platformBox()
	if err != nil {
		return nil, err
	}
	plain, err := box.Decrypt(a.CredentialEnc)
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(plain), &m); err == nil && len(m) > 0 {
		return m, nil
	}
	return map[string]string{"api_token": plain}, nil // 存量单 token 账号
}

func platformAllowLocalBase() bool {
	v := strings.TrimSpace(os.Getenv("CTF_PLATFORM_ALLOW_LOCAL_BASE"))
	return v == "1" || strings.EqualFold(v, "true")
}

// specClientForAdapter 用适配器行 + 解密后的凭据构造 spec.Client；不落库、不写日志。
func (s *Server) specClientForAdapter(ad db.PlatformAdapter, creds map[string]string, baseURL string, accountID int64) (platform.PlatformClient, error) {
	if ad.Status == "disabled" {
		return nil, fmt.Errorf("适配器 %s 已停用", ad.Key)
	}
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseURL) != "" {
		sp.BaseURL = strings.TrimSpace(baseURL)
	}
	if err := spec.ValidateBaseURL(sp.BaseURL, platformAllowLocalBase()); err != nil {
		return nil, err
	}
	if errs := sp.Validate(); len(errs) != 0 {
		return nil, errs[0]
	}
	// 账号绑定 VPN 时经 sidecar SOCKS 出口出站；未绑定走直连（hc=nil）。
	// 连接存在但未 running 会在此报错，绝不静默直连本应走 VPN 的目标。
	hc, err := s.vpnClientForAccount(accountID)
	if err != nil {
		return nil, err
	}
	return spec.New(sp, creds, s.platformGateway(), accountID, hc), nil
}
