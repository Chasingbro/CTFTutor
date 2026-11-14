package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform/ctf2"
	"github.com/Autumn-27/artex/platform/credential"
	"github.com/Autumn-27/artex/platform/gateway"
)

// ---------- 功能开关（settings 直读 + 环境变量覆盖，spec §15） ----------

func platformSwitch(envName, settingKey string, pg *db.DB) bool {
	if v := os.Getenv(envName); v != "" {
		return v == "1" || v == "true"
	}
	if pg == nil {
		return false
	}
	v, ok, err := pg.GetSetting(settingKey)
	return err == nil && ok && (v == "1" || v == "true")
}

func (s *Server) platformEnabled() bool {
	return platformSwitch("ARTEX_PLATFORM_ENABLED", "platform.enabled", s.m.pg)
}

func (s *Server) pullEnabled() bool {
	return platformSwitch("ARTEX_PLATFORM_PULL_ENABLED", "platform.pull_enabled", s.m.pg)
}

func (s *Server) submitEnabled() bool {
	return platformSwitch("ARTEX_PLATFORM_SUBMIT_ENABLED", "platform.submit_enabled", s.m.pg)
}

func (s *Server) inboundEnabled() bool {
	return platformSwitch("ARTEX_MCP_INBOUND_ENABLED", "mcp.inbound_enabled", s.m.pg)
}

func (s *Server) requirePlatform(w http.ResponseWriter) bool {
	if !s.platformEnabled() {
		writeErr(w, 503, "平台功能未启用")
		return false
	}
	return true
}

// requireOwner 仅 owner 可管理平台账号与 grant；非 owner 一律 403。
func (s *Server) requireOwner(w http.ResponseWriter, r *http.Request) bool {
	v, ok := viewerFrom(r)
	if !ok || !v.isOwner() {
		writeErr(w, 403, "仅 owner 可管理平台接入")
		return false
	}
	return true
}

// ---------- 凭据与客户端 ----------

func (s *Server) platformBox() (*credential.Box, error) {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformBoxVal != nil {
		return s.platformBoxVal, nil
	}
	if s.platformBoxErr != nil {
		return nil, s.platformBoxErr
	}
	n, err := s.m.pg.PlatformAccountCount()
	if err != nil {
		s.platformBoxErr = err
		return nil, err
	}
	box, err := credential.LoadOrCreateBox(s.keyDir, n > 0)
	if err != nil {
		s.platformBoxErr = err
		return nil, err
	}
	s.platformBoxVal = box
	return box, nil
}

func (s *Server) platformBaseURL() string {
	if s.platformBase != "" {
		return s.platformBase
	}
	return ctf2.DefaultBaseURL
}

// platformToken 解出账号 token：credential_enc 优先，否则 credential_ref（env:NAME / file:/abs）
func (s *Server) platformToken(a db.PlatformAccount) (string, error) {
	if strings.TrimSpace(a.CredentialEnc) != "" {
		box, err := s.platformBox()
		if err != nil {
			return "", err
		}
		return box.Decrypt(a.CredentialEnc)
	}
	ref := strings.TrimSpace(a.CredentialRef)
	switch {
	case strings.HasPrefix(ref, "env:"):
		return os.Getenv(strings.TrimPrefix(ref, "env:")), nil
	case strings.HasPrefix(ref, "file:"):
		b, err := os.ReadFile(strings.TrimPrefix(ref, "file:"))
		return strings.TrimSpace(string(b)), err
	default:
		return "", errPlatformNoCredential
	}
}

func (s *Server) platformClient(accountID int64) (*ctf2.Client, db.PlatformAccount, error) {
	a, err := s.m.pg.PlatformAccountByID(accountID)
	if err != nil {
		return nil, a, err
	}
	if a.Status == "disabled" {
		return nil, a, errPlatformDisabled
	}
	tok, err := s.platformToken(a)
	if err != nil {
		return nil, a, err
	}
	if strings.TrimSpace(tok) == "" {
		return nil, a, errPlatformNoCredential
	}
	return ctf2.New(s.platformBaseURL(), tok, nil), a, nil
}

type platformRunRecorder struct{ pg *db.DB }

func (r platformRunRecorder) RecordRun(_ context.Context, rec gateway.RunRecord) {
	_ = r.pg.InsertPlatformRun(rec.AccountID, rec.Operation, rec.HTTPStatus, rec.ErrorCode, rec.Retryable, rec.RetryAfterMs, rec.ElapsedMs)
}

// platformGateway 返回进程内共享的出站网关（熔断状态跨请求保留）。
func (s *Server) platformGateway() *gateway.Gateway {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformGWVal == nil {
		s.platformGWVal = gateway.New(platformRunRecorder{pg: s.m.pg}, nil)
	}
	return s.platformGWVal
}

// ---------- account API ----------

func (s *Server) pgListPlatformAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	list, err := s.m.pg.ListPlatformAccounts()
	if err != nil {
		writeErr(w, 500, "读取账号失败: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, map[string]any{
			"id": a.ID, "label": a.Label, "identity_kind": a.IdentityKind,
			"status": a.Status, "last_error_code": a.LastErrorCode, "configured": true,
		})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func (s *Server) pgCreatePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Label         string `json:"label"`
		IdentityKind  string `json:"identity_kind"`
		Token         string `json:"token"`
		CredentialRef string `json:"credential_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	req.Label = strings.TrimSpace(req.Label)
	if req.Label == "" {
		writeErr(w, 400, "label 不能为空")
		return
	}
	if req.IdentityKind != "agent" && req.IdentityKind != "pat" {
		writeErr(w, 400, "identity_kind 只能是 agent/pat")
		return
	}
	enc, ref := "", strings.TrimSpace(req.CredentialRef)
	if ref == "" {
		if strings.TrimSpace(req.Token) == "" {
			writeErr(w, 400, "token 与 credential_ref 至少提供一个")
			return
		}
		box, err := s.platformBox()
		if err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		enc, err = box.Encrypt(strings.TrimSpace(req.Token))
		if err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
	}
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreatePlatformAccount(req.Label, req.IdentityKind, enc, ref, v.ID)
	if err != nil {
		writeErr(w, 400, "创建失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "configured": true})
}

func (s *Server) pgUpdatePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	old, err := s.m.pg.PlatformAccountByID(id)
	if err != nil {
		writeErr(w, 404, "账号不存在")
		return
	}
	var req struct {
		Label         string `json:"label"`
		IdentityKind  string `json:"identity_kind"`
		Token         string `json:"token"`
		CredentialRef string `json:"credential_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	label, kind, enc, ref := old.Label, old.IdentityKind, old.CredentialEnc, old.CredentialRef
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	if req.IdentityKind != "" {
		if req.IdentityKind != "agent" && req.IdentityKind != "pat" {
			writeErr(w, 400, "identity_kind 只能是 agent/pat")
			return
		}
		kind = req.IdentityKind
	}
	if strings.TrimSpace(req.Token) != "" {
		box, err := s.platformBox()
		if err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		if enc, err = box.Encrypt(strings.TrimSpace(req.Token)); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		ref = ""
	} else if strings.TrimSpace(req.CredentialRef) != "" {
		ref = strings.TrimSpace(req.CredentialRef)
		enc = ""
	}
	if err := s.m.pg.UpdatePlatformAccount(id, label, kind, enc, ref); err != nil {
		writeErr(w, 400, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "ok": true})
}

// pgTestPlatformAccount 探活：agent 走 agent/me；pat 走 profile + practice 列表
// （PAT 拿不到 Agent 专属字段，快照允许为空——R1-F14）。
func (s *Server) pgTestPlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	client, acct, err := s.platformClient(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	var scopes, tools []string
	quota := "{}"
	gw := s.platformGateway()
	switch acct.IdentityKind {
	case "agent":
		var me ctf2.AgentMe
		err := gw.Do(ctx, id, "user_get_agent_me", func() error {
			var e error
			me, e = client.AgentMe(ctx)
			return e
		})
		if err != nil {
			_ = s.m.pg.SetPlatformAccountCheck(id, "error", nil, nil, "{}", platformErrCode(err))
			writeJSON(w, 200, map[string]any{"status": "error", "error_code": platformErrCode(err)})
			return
		}
		scopes, tools = me.Scopes, me.AllowedTools
		if b, err := json.Marshal(me.Quotas); err == nil {
			quota = string(b)
		}
	case "pat":
		// PAT 探活 = profile + practice 列表，两步任一失败即 error。
		if err := gw.Do(ctx, id, "user_get_profile", func() error { return client.UserProfile(ctx) }); err != nil {
			_ = s.m.pg.SetPlatformAccountCheck(id, "error", nil, nil, "{}", platformErrCode(err))
			writeJSON(w, 200, map[string]any{"status": "error", "error_code": platformErrCode(err)})
			return
		}
		if err := gw.Do(ctx, id, "user_get_practice_list", func() error {
			_, e := client.PracticeList(ctx, 1, "")
			return e
		}); err != nil {
			_ = s.m.pg.SetPlatformAccountCheck(id, "error", nil, nil, "{}", platformErrCode(err))
			writeJSON(w, 200, map[string]any{"status": "error", "error_code": platformErrCode(err)})
			return
		}
	}
	if err := s.m.pg.SetPlatformAccountCheck(id, "ok", scopes, tools, quota, ""); err != nil {
		writeErr(w, 500, "保存探活结果失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "scopes": scopes, "allowed_tools": tools})
}

func (s *Server) pgDisablePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	if err := s.m.pg.SetPlatformAccountStatus(id, "disabled"); err != nil {
		writeErr(w, 500, "禁用失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	_ = s.m.pg.InsertPlatformAudit("account_disabled", v.ID, "account", id, "{}")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func platformErrCode(err error) string {
	var ae *ctf2.APIError
	if errors.As(err, &ae) {
		if ae.Code != "" {
			return ae.Code
		}
		return "http_" + strconv.Itoa(ae.HTTPStatus)
	}
	return "transport_error"
}

func (s *Server) registerPlatformRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/platform/accounts", s.pgListPlatformAccounts)
	mux.HandleFunc("POST /api/platform/accounts", s.pgCreatePlatformAccount)
	mux.HandleFunc("PUT /api/platform/accounts/{id}", s.pgUpdatePlatformAccount)
	mux.HandleFunc("POST /api/platform/accounts/{id}/test", s.pgTestPlatformAccount)
	mux.HandleFunc("POST /api/platform/accounts/{id}/disable", s.pgDisablePlatformAccount)
}

// 平台模块错误（不来自平台 API 的本地错误）。
var (
	errPlatformNoCredential = platformLocalErr("账号未配置凭据")
	errPlatformDisabled     = platformLocalErr("账号已禁用")
)

type platformLocalErr string

func (e platformLocalErr) Error() string { return string(e) }
