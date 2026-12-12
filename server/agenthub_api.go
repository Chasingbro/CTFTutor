package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub"
	"github.com/Chasingbro/ctftutor/agenthub/cli"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/gateway"
)

// ---------- 功能开关 ----------

// agentHubEnabled 控制线上 agent 平台接入枢纽；默认开启，仅显式置 0/false 时关闭。
func (s *Server) agentHubEnabled() bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("CTF_AGENT_HUB_ENABLED"))); v != "" {
		return v != "0" && v != "false"
	}
	pg := s.settingsDB()
	if pg == nil {
		return true
	}
	v, ok, err := pg.GetSetting("agent_platforms.enabled")
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return true
	}
	lv := strings.TrimSpace(strings.ToLower(v))
	return lv != "0" && lv != "false"
}

func (s *Server) requireAgentHub(w http.ResponseWriter) bool {
	if !s.agentHubEnabled() {
		writeErr(w, 503, "agent 平台接入未启用")
		return false
	}
	return true
}

// ---------- 凭据与网关 ----------

// agentHubToken 解出连接凭据：credential_enc 优先，否则 credential_ref
// （env:NAME / file:/abs）。不套用 CTF2 的 normalizeToken 前缀截取逻辑。
func (s *Server) agentHubToken(c db.AgentConnection) (string, error) {
	if strings.TrimSpace(c.CredentialEnc) != "" {
		box, err := s.platformBox()
		if err != nil {
			return "", err
		}
		return box.Decrypt(c.CredentialEnc)
	}
	ref := strings.TrimSpace(c.CredentialRef)
	switch {
	case strings.HasPrefix(ref, "env:"):
		return strings.TrimSpace(os.Getenv(strings.TrimPrefix(ref, "env:"))), nil
	case strings.HasPrefix(ref, "file:"):
		b, err := os.ReadFile(strings.TrimPrefix(ref, "file:"))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	default:
		return "", errPlatformNoCredential
	}
}

// agentHubConn 解密凭据并组装 adapter 内存态连接。
func (s *Server) agentHubConn(id int64) (agenthub.Connection, db.AgentConnection, error) {
	c, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		return agenthub.Connection{}, c, err
	}
	if c.Status == "disabled" {
		return agenthub.Connection{}, c, errPlatformDisabled
	}
	tok, err := s.agentHubToken(c)
	if err != nil {
		return agenthub.Connection{}, c, err
	}
	return agenthub.Connection{
		ID: c.ID, Label: c.Label, AdapterKind: c.AdapterKind,
		BaseURL: c.BaseURL, Model: c.Model,
		CredentialPlain: tok, IsLocalEndpoint: c.IsLocalEndpoint,
		TemplateRaw: c.Template,
	}, c, nil
}

type agentHubRunRecorder struct{ pg *db.DB }

func (r agentHubRunRecorder) RecordRun(_ context.Context, rec gateway.RunRecord) {
	_ = r.pg.InsertAgentConnectionRun(rec.AccountID, rec.Operation, rec.HTTPStatus, rec.ErrorCode, rec.Retryable, rec.RetryAfterMs, rec.ElapsedMs)
}

// agentHubGateway 与 CTF2 网关分开实例化：熔断按连接 id 隔离，流水落
// agent_connection_runs 而不是 platform_runs。
func (s *Server) agentHubGateway() *gateway.Gateway {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.agentHubGWVal == nil {
		s.agentHubGWVal = gateway.New(agentHubRunRecorder{pg: s.m.pg}, nil)
	}
	return s.agentHubGWVal
}

func agentHubErrCode(err error) string {
	var ae *agenthub.APIError
	if errors.As(err, &ae) {
		return ae.ErrCode()
	}
	return "transport_error"
}

// ---------- 校验 ----------

// validateAgentHubBaseURL 强制 base_url 可解析且 scheme 受限；http 明文或
// 回环/内网 host 必须显式勾选 is_local_endpoint（设计稿 §8.6）。
func validateAgentHubBaseURL(raw string, isLocal bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("base_url 需要可解析的 scheme 与 host")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("base_url 仅支持 http/https")
	}
	host := u.Hostname()
	sensitive := false
	if ip := net.ParseIP(host); ip != nil {
		sensitive = ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	} else {
		sensitive = host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")
	}
	if u.Scheme == "http" || sensitive {
		if !isLocal {
			return errors.New("http 明文或本地/内网端点必须勾选 is_local_endpoint")
		}
	}
	return nil
}

// credentialHint 只暴露尾 4 位；ref 凭据不产生 hint。
func credentialHint(token string) string {
	t := strings.TrimSpace(token)
	if t == "" {
		return ""
	}
	if len(t) > 4 {
		return t[len(t)-4:]
	}
	return "****"
}

// ---------- connection API ----------

// agentConnectionForRequest 读连接并做归属校验：windows_connector 连接只对 owner 可见，
// 其它 owner 与其他不存在 id 一样回 404，不泄露他机连接的存在性。
func (s *Server) agentConnectionForRequest(w http.ResponseWriter, r *http.Request, id int64) (db.AgentConnection, bool) {
	c, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "连接不存在")
		return db.AgentConnection{}, false
	}
	v, _ := viewerFrom(r)
	if !db.AgentConnectionVisibleTo(c, v.ID) {
		writeErr(w, 404, "连接不存在")
		return db.AgentConnection{}, false
	}
	return c, true
}

func (s *Server) ahListConnections(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	list, err := s.m.pg.ListAgentConnections(v.ID)
	if err != nil {
		writeErr(w, 500, "读取连接失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": list})
}

func (s *Server) ahDefaultConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	key := fmt.Sprintf("agenthub.default_connection.%d", v.ID)
	if r.Method == http.MethodGet {
		value, ok, err := s.m.pg.GetSetting(key)
		if err != nil {
			writeErr(w, 500, "读取默认连接失败")
			return
		}
		if ok {
			id, err := strconv.ParseInt(value, 10, 64)
			if err == nil {
				conn, cErr := s.m.pg.AgentConnectionByID(id)
				v, _ := viewerFrom(r)
				if cErr == nil && conn.Status != "disabled" && db.AgentConnectionVisibleTo(conn, v.ID) {
					writeJSON(w, 200, map[string]any{"connection_id": id})
					return
				}
			}
		}
		writeJSON(w, 200, map[string]any{"connection_id": nil})
		return
	}
	var req struct {
		ConnectionID *int64 `json:"connection_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.ConnectionID != nil {
		if *req.ConnectionID < 0 {
			writeErr(w, 400, "connection_id 无效")
			return
		}
		if *req.ConnectionID == 0 {
			req.ConnectionID = nil
		} else {
			conn, ok := s.agentConnectionForRequest(w, r, *req.ConnectionID)
			if !ok {
				return
			}
			if conn.Status == "disabled" {
				writeErr(w, 409, "连接已禁用")
				return
			}
		}
	}
	value := ""
	if req.ConnectionID != nil {
		value = strconv.FormatInt(*req.ConnectionID, 10)
	}
	if err := s.m.pg.SetSetting(key, value); err != nil {
		writeErr(w, 500, "保存默认连接失败")
		return
	}
	writeJSON(w, 200, map[string]any{"connection_id": req.ConnectionID})
}

type agentHubConnReq struct {
	Label           string          `json:"label"`
	AdapterKind     string          `json:"adapter_kind"`
	BaseURL         string          `json:"base_url"`
	Model           string          `json:"model"`
	Token           string          `json:"token"`
	CredentialRef   string          `json:"credential_ref"`
	IsLocalEndpoint bool            `json:"is_local_endpoint"`
	Template        json.RawMessage `json:"template"`
	Command         string          `json:"command"`
	Workdir         string          `json:"workdir"`
	EnvJSON         string          `json:"env_json"`
	TimeoutMs       int             `json:"timeout_ms"`
	BypassPerms     *bool           `json:"bypass_perms"`
}

// validateCLIConnReq 校验 CLI 型连接：command 空格分词后 argv 直构（不经
// shell），所以引号与带空格参数一律拒绝；可执行性在注册期就验（LookPath）。
func validateCLIConnReq(command, envJSON string, timeoutMs int) error {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return errors.New("CLI 型必须填 command")
	}
	if strings.ContainsAny(cmd, "\"'") {
		return errors.New("command 不支持引号参数（空格分词、argv 直构）")
	}
	fields := strings.Fields(cmd)
	if _, err := exec.LookPath(fields[0]); err != nil {
		return fmt.Errorf("命令不可执行: %s", fields[0])
	}
	if strings.TrimSpace(envJSON) != "" {
		var env map[string]string
		if err := json.Unmarshal([]byte(envJSON), &env); err != nil {
			return errors.New("env_json 必须是字符串键值对象")
		}
		for k, v := range env {
			if len(v) > 512 {
				return fmt.Errorf("env_json 值过长: %s", k)
			}
		}
	}
	if timeoutMs < 0 || timeoutMs > 86400000 {
		return errors.New("timeout_ms 超出范围（0–86400000）")
	}
	return nil
}

func (s *Server) ahCreateConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req agentHubConnReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		writeErr(w, 400, "label 不能为空")
		return
	}
	isCLI := cli.IsCLIKind(req.AdapterKind)
	if !agenthub.KnownKind(req.AdapterKind) && !isCLI {
		writeErr(w, 400, "adapter_kind 只能是 openai-chat/anthropic/http-template/claude-cli/pi-cli/custom-cli")
		return
	}
	if isCLI {
		if err := validateCLIConnReq(req.Command, req.EnvJSON, req.TimeoutMs); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		v, _ := viewerFrom(r)
		timeout := req.TimeoutMs
		id, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
			Label: label, AdapterKind: req.AdapterKind, Command: strings.TrimSpace(req.Command),
			Workdir: strings.TrimSpace(req.Workdir), EnvJSON: strings.TrimSpace(req.EnvJSON),
			TimeoutMs: &timeout, BypassPerms: req.BypassPerms, CreatedBy: v.ID,
		})
		if err != nil {
			writeErr(w, 400, "创建失败: "+err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"id": id})
		return
	}
	if err := validateAgentHubBaseURL(req.BaseURL, req.IsLocalEndpoint); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	enc, hint := "", ""
	ref := strings.TrimSpace(req.CredentialRef)
	if ref == "" {
		tok := strings.TrimSpace(req.Token)
		if tok == "" {
			writeErr(w, 400, "token 与 credential_ref 至少提供一个")
			return
		}
		box, err := s.platformBox()
		if err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		if enc, err = box.Encrypt(tok); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		hint = credentialHint(tok)
	}
	template := "{}"
	if len(req.Template) > 0 {
		if !json.Valid(req.Template) {
			writeErr(w, 400, "template 不是合法 JSON")
			return
		}
		template = string(req.Template)
	}
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: label, AdapterKind: req.AdapterKind, BaseURL: strings.TrimSpace(req.BaseURL),
		Model: strings.TrimSpace(req.Model), CredentialEnc: enc, CredentialRef: ref, CredentialHint: hint,
		IsLocalEndpoint: req.IsLocalEndpoint, Template: template, CreatedBy: v.ID,
	})
	if err != nil {
		writeErr(w, 400, "创建失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (s *Server) ahUpdateConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	old, ok := s.agentConnectionForRequest(w, r, id)
	if !ok {
		return
	}
	var req agentHubConnReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	// Windows 连接的命令行/凭据/路径来自本机发现结果与连接器，网页只能改名。
	if old.ExecutionLocation == "windows_connector" {
		s.updateWindowsConnection(w, r, old, req)
		return
	}
	label, kind := old.Label, old.AdapterKind
	baseURL, model := old.BaseURL, old.Model
	isLocal := old.IsLocalEndpoint
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	if req.AdapterKind != "" {
		if !agenthub.KnownKind(req.AdapterKind) && !cli.IsCLIKind(req.AdapterKind) {
			writeErr(w, 400, "adapter_kind 只能是 openai-chat/anthropic/http-template/claude-cli/pi-cli/custom-cli")
			return
		}
		kind = req.AdapterKind
	}
	if cli.IsCLIKind(kind) {
		command, workdir, envJSON := old.Command, old.Workdir, old.EnvJSON
		if strings.TrimSpace(req.Command) != "" {
			command = strings.TrimSpace(req.Command)
		}
		if strings.TrimSpace(req.Workdir) != "" {
			workdir = strings.TrimSpace(req.Workdir)
		}
		if strings.TrimSpace(req.EnvJSON) != "" {
			envJSON = strings.TrimSpace(req.EnvJSON)
		}
		timeout := old.TimeoutMs
		var timeoutPtr *int
		if req.TimeoutMs != 0 {
			timeout = req.TimeoutMs
			timeoutPtr = &req.TimeoutMs
		}
		if err := validateCLIConnReq(command, envJSON, timeout); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := s.m.pg.UpdateAgentConnection(id, db.AgentConnUpsert{
			Label: label, AdapterKind: kind, Command: command, Workdir: workdir,
			EnvJSON: envJSON, TimeoutMs: timeoutPtr, BypassPerms: req.BypassPerms,
		}); err != nil {
			writeErr(w, 400, "保存失败: "+err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "ok": true})
		return
	}
	if strings.TrimSpace(req.BaseURL) != "" {
		baseURL = strings.TrimSpace(req.BaseURL)
	}
	if strings.TrimSpace(req.Model) != "" {
		model = strings.TrimSpace(req.Model)
	}
	if len(req.Template) > 0 {
		if !json.Valid(req.Template) {
			writeErr(w, 400, "template 不是合法 JSON")
			return
		}
	}
	enc, ref, hint := old.CredentialEnc, old.CredentialRef, old.CredentialHint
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
		ref, hint = "", credentialHint(strings.TrimSpace(req.Token))
	} else if strings.TrimSpace(req.CredentialRef) != "" {
		ref = strings.TrimSpace(req.CredentialRef)
		enc, hint = "", ""
	}
	if err := validateAgentHubBaseURL(baseURL, req.IsLocalEndpoint || isLocal); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	template := ""
	if len(req.Template) > 0 {
		template = string(req.Template)
	}
	if err := s.m.pg.UpdateAgentConnection(id, db.AgentConnUpsert{
		Label: label, AdapterKind: kind, BaseURL: baseURL, Model: model,
		CredentialEnc: enc, CredentialRef: ref, CredentialHint: hint,
		IsLocalEndpoint: req.IsLocalEndpoint || isLocal, Template: template,
	}); err != nil {
		writeErr(w, 400, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "ok": true})
}

// ahTestConnection 探活：CLI 型 spawn 一次自测；API 型经 gateway 熔断调
// adapter.Test。结果都回写连接状态。
func (s *Server) ahTestConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	raw, ok := s.agentConnectionForRequest(w, r, id)
	if !ok {
		return
	}
	if raw.Status == "disabled" {
		writeErr(w, 400, "连接已禁用")
		return
	}
	if raw.ExecutionLocation == "windows_connector" {
		// 执行在本机连接器：平台没有可 spawn 的 argv，也不该冒充验过本机可用性。
		writeErr(w, 409, "Windows 连接的可用性由本机连接器验证，平台侧不代为启动进程")
		return
	}
	if db.IsIsolatedExecutionLocation(raw.ExecutionLocation) || (raw.ExecutionLocation != "" && raw.ExecutionLocation != "server_local") {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "隔离或未知执行位置的可用性必须由受信执行器验证，平台侧不代为启动进程",
			"code":  "isolated_selftest_requires_executor",
		})
		return
	}
	if cli.IsCLIKind(raw.AdapterKind) {
		argv, err := cli.ParseCommand(raw.Command)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := cli.RunSelfTest(r.Context(), argv, 90*time.Second); err != nil {
			_ = s.m.pg.SetAgentConnectionCheck(id, "error", "cli_selftest")
			writeJSON(w, 200, map[string]any{"status": "error", "error_code": "cli_selftest"})
			return
		}
		if err := s.m.pg.SetAgentConnectionCheck(id, "ok", ""); err != nil {
			writeErr(w, 500, "保存探活结果失败: "+err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"status": "ok"})
		return
	}
	conn, _, err := s.agentHubConn(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ad := agenthub.ForKind(conn.AdapterKind)
	if ad == nil {
		writeErr(w, 400, "该 adapter 尚未实现")
		return
	}
	testConn := conn
	testConn.CredentialPlain = conn.CredentialPlain
	if err := s.agentHubGateway().Do(r.Context(), id, "test", func() error {
		return ad.Test(r.Context(), testConn)
	}); err != nil {
		code := agentHubErrCode(err)
		_ = s.m.pg.SetAgentConnectionCheck(id, "error", code)
		writeJSON(w, 200, map[string]any{"status": "error", "error_code": code})
		return
	}
	if err := s.m.pg.SetAgentConnectionCheck(id, "ok", ""); err != nil {
		writeErr(w, 500, "保存探活结果失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok"})
}

func (s *Server) ahDisableConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, ok := s.agentConnectionForRequest(w, r, id)
	if !ok {
		return
	}
	// 先收容在跑的 CLI 会话：只改库状态停不住已经 spawn 的进程，
	// 也会让它的令牌继续可用（consumeAgentToken 的 disabled 检查在写库后才生效）。
	if rows, lerr := s.m.pg.ListAgentSessionsByConnection(conn.ID); lerr == nil {
		for _, row := range rows {
			if row.Kind != "cli" || (row.Status != "open" && row.Status != "awaiting_reply") {
				continue
			}
			s.cliSup().Cancel(row.ID)
			s.revokeAgentToken(row.ID)
		}
	}
	if err := s.m.pg.SetAgentConnectionStatus(id, "disabled"); err != nil {
		writeErr(w, 500, "禁用失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	_ = s.m.pg.InsertPlatformAudit("agenthub_connection_disabled", v.ID, "connection", id, "{}")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) registerAgentHubRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/agenthub/default-connection", s.ahDefaultConnection)
	mux.HandleFunc("PUT /api/agenthub/default-connection", s.ahDefaultConnection)
	mux.HandleFunc("GET /api/agenthub/connections", s.ahListConnections)
	mux.HandleFunc("POST /api/agenthub/connections", s.ahCreateConnection)
	mux.HandleFunc("PUT /api/agenthub/connections/{id}", s.ahUpdateConnection)
	mux.HandleFunc("POST /api/agenthub/connections/{id}/test", s.ahTestConnection)
	mux.HandleFunc("POST /api/agenthub/connections/{id}/self-check", s.ahConnectionSelfCheck)
	mux.HandleFunc("GET /api/agenthub/connections/{id}/runtime-config", s.ahGetConnectionRuntimeConfig)
	mux.HandleFunc("PUT /api/agenthub/connections/{id}/runtime-config", s.ahPutConnectionRuntimeConfig)
	mux.HandleFunc("POST /api/agenthub/connections/{id}/disable", s.ahDisableConnection)
	mux.HandleFunc("GET /api/agenthub/connections/{id}/sessions", s.ahListSessions)
	mux.HandleFunc("POST /api/agenthub/sessions", s.ahCreateSession)
	mux.HandleFunc("GET /api/agenthub/sessions/{id}/turns", s.ahListTurns)
	mux.HandleFunc("POST /api/agenthub/sessions/{id}/messages", s.ahSendMessage)
	mux.HandleFunc("POST /api/agenthub/sessions/{id}/cancel", s.ahCancelSession)
	mux.HandleFunc("POST /api/agenthub/dispatch", s.ahDispatch)
	mux.HandleFunc("GET /api/tasks/{id}/agenthub", s.ahTaskSessions)
	mux.HandleFunc("POST /api/agenthub/suggest", s.ahSuggest)
}
