package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/jackc/pgx/v5/pgconn"
)

// Windows 快速添加与发现（计划 2026-11-20 U3/U6 平台侧接线）。
//
// 边界：网页只能引用「本机已登记的发现项」和「已存在的 LLM profile」，
// 不能下发 command / env / workdir / 任意路径；argv 只从 discovered_client 读取。
// 所有接口 owner-only 且逐资源校验归属，跨 owner 一律 404（不区分「无权」）。
//
// 授权状态机：创建即 pending（网页的确认框不是授权凭据），必须由同一 owner 调
// authorize 才置 authorized 并记录 authorized_by/at；派题前由 ConnectorDispatchGate 把关。

// windowsRuntimeAdapter 把本机发现结果里的运行时映射成连接的 adapter_kind。
// 只接受首版验证过的两种客户端；其它运行时留在连接器本机，不进平台。
func windowsRuntimeAdapter(runtimeKind string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(runtimeKind)) {
	case connector.ClientKindClaude:
		return "claude-cli", true
	case connector.ClientKindPi:
		return "pi-cli", true
	default:
		return "", false
	}
}

// pgUniqueViolation 判断唯一约束冲突（23505），用于把同名连接映射成可读的 409。
func pgUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ownerConnectorForRequest 读设备并校验 owner；不属于本 owner 或已不存在都回 404。
func (s *Server) ownerConnectorForRequest(w http.ResponseWriter, r *http.Request, id int64) (*db.AgentConnector, bool) {
	v, _ := viewerFrom(r)
	c, err := s.m.pg.AgentConnectorByID(id)
	if err != nil {
		writeErr(w, 500, "读取连接器失败")
		return nil, false
	}
	if c == nil || c.OwnerID != v.ID {
		writeErr(w, 404, "连接器不存在")
		return nil, false
	}
	return c, true
}

type windowsConnectionReq struct {
	ConnectorID            int64  `json:"connector_id"`
	DiscoveredClientID     int64  `json:"discovered_client_id"`
	Label                  string `json:"label"`
	ConfigSource           string `json:"config_source"`
	LLMProfileID           *int64 `json:"llm_profile_id"`
	BypassPerms            bool   `json:"bypass_perms"`
	AuthorizationConfirmed bool   `json:"authorization_confirmed"`
}

// POST /api/agenthub/connections/windows — 由本机发现项生成一条 Windows 连接。
// 幂等：同一 (connector_id, discovered_client_id) 重复提交返回已有连接，不再新建。
func (s *Server) ahCreateWindowsConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	var req windowsConnectionReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.ConnectorID <= 0 || req.DiscoveredClientID <= 0 {
		writeErr(w, 400, "connector_id 与 discovered_client_id 必填")
		return
	}
	if req.BypassPerms {
		// Windows 连接默认不绕过权限；开启需要连接级显式确认，不在本接口开放。
		writeErr(w, 400, "Windows 连接不接受 bypass_perms=true")
		return
	}
	if !req.AuthorizationConfirmed {
		writeErr(w, 400, "需要先确认该连接在 Windows 宿主上执行")
		return
	}
	conn, err := s.m.pg.AgentConnectorByID(req.ConnectorID)
	if err != nil {
		writeErr(w, 500, "读取连接器失败")
		return
	}
	if conn == nil || conn.OwnerID != v.ID || conn.Status != "active" {
		writeErr(w, 404, "电脑不存在或未配对")
		return
	}
	discovery, err := s.m.pg.AgentDiscoveredClientByID(req.DiscoveredClientID)
	if err != nil {
		writeErr(w, 500, "读取发现项失败")
		return
	}
	if discovery == nil || discovery.ConnectorID != conn.ID || discovery.OwnerID != v.ID {
		writeErr(w, 404, "发现项不存在")
		return
	}
	if discovery.Status != "discovered" {
		// 二进制/包变化后旧发现项必须先重新检查，不能拿过期身份去跑。
		writeErr(w, 409, "发现项需要重新检查")
		return
	}
	if discovery.State != "" && discovery.State != "discovered" {
		// state 是可运行性（unsupported/version_unavailable），与生命周期 status 分开。
		writeErr(w, 409, "发现项尚不可用，请先重新检查")
		return
	}
	adapterKind, ok := windowsRuntimeAdapter(discovery.RuntimeKind)
	if !ok {
		writeErr(w, 400, "该运行时不在首版支持范围")
		return
	}
	source := strings.TrimSpace(req.ConfigSource)
	if source == "" {
		source = connector.ConfigSourceClient
	}
	var profileID *int64
	switch source {
	case connector.ConfigSourceClient:
		if req.LLMProfileID != nil && *req.LLMProfileID > 0 {
			writeErr(w, 400, "沿用客户端配置时不能绑定 profile")
			return
		}
		source = "client"
	case "llm_profile":
		if req.LLMProfileID == nil || *req.LLMProfileID <= 0 {
			writeErr(w, 400, "config_source=llm_profile 时必须提供 llm_profile_id")
			return
		}
		profile, perr := s.m.pg.ProfileByID(*req.LLMProfileID)
		if perr != nil {
			writeErr(w, 500, "读取 LLM 配置失败")
			return
		}
		if profile == nil {
			writeErr(w, 400, "LLM 配置不存在")
			return
		}
		id := *req.LLMProfileID
		profileID = &id
		source = "llm_profile"
	default:
		writeErr(w, 400, "config_source 只能是 client 或 llm_profile")
		return
	}
	if existing, found, ferr := s.m.pg.FindWindowsAgentConnection(conn.ID, discovery.ID, v.ID); ferr != nil {
		writeErr(w, 500, "读取连接失败")
		return
	} else if found {
		writeJSON(w, 200, map[string]any{
			"id": existing.ID, "connection_id": existing.ID, "reused": true,
			"authorization_status": existing.AuthorizationStatus, "authorized": existing.Authorized,
			"execution_location": existing.ExecutionLocation,
		})
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = strings.TrimSpace(discovery.Label)
	}
	if label == "" {
		label = strings.TrimSpace(discovery.RuntimeKind) + " @ " + conn.Label
	}
	bypass := false
	id, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: label, AdapterKind: adapterKind, CreatedBy: v.ID,
		BypassPerms:         &bypass,
		ExecutionLocation:   "windows_connector",
		ConnectorID:         &conn.ID,
		DiscoveredClientID:  &discovery.ID,
		ConfigSource:        source,
		LLMProfileID:        profileID,
		AuthorizationStatus: db.ConnectionAuthPending,
	})
	if err != nil {
		if pgUniqueViolation(err) {
			writeErr(w, 409, "该电脑上已有同名连接")
			return
		}
		writeErr(w, 400, "创建失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"id": id, "connection_id": id, "reused": false,
		"authorization_status": db.ConnectionAuthPending, "authorized": false,
		"execution_location": "windows_connector",
	})
}

// POST /api/agenthub/connections/{id}/authorize — owner 一次性确认 Windows 连接授权。
// 重复确认幂等（不重写 authorized_at）；已撤销的连接不允许静默复活。
func (s *Server) ahAuthorizeWindowsConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, changed, err := s.m.pg.AuthorizeAgentConnection(id, v.ID)
	if errors.Is(err, db.ErrAgentConnectionNotFound) {
		writeErr(w, 404, "连接不存在")
		return
	}
	if err != nil {
		writeErr(w, 500, "确认授权失败")
		return
	}
	if conn.ExecutionLocation != "windows_connector" {
		writeErr(w, 400, "只有 Windows 连接需要确认授权")
		return
	}
	if conn.AuthorizationStatus == db.ConnectionAuthRevoked {
		writeErr(w, 409, "该连接的授权已撤销，请重新添加连接")
		return
	}
	writeJSON(w, 200, map[string]any{
		"id": conn.ID, "authorization_status": conn.AuthorizationStatus,
		"authorized": conn.Authorized, "authorized_at": conn.AuthorizedAt, "changed": changed,
	})
}

// POST /api/agenthub/connectors/{id}/discover — 入队一次发现请求（不执行模型）。
// 已有未 ack 的同 kind 命令时复用同一行，重复点击不会堆队列。
func (s *Server) ahDiscoverConnector(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接器 id 无效")
		return
	}
	conn, ok := s.ownerConnectorForRequest(w, r, id)
	if !ok {
		return
	}
	if conn.Status != "active" {
		writeErr(w, 409, "连接器已撤销，请重新配对")
		return
	}
	pending, err := s.m.pg.FindPendingAgentConnectorCommand(conn.ID, v.ID, connector.DiscoveryCommandKind)
	if err != nil {
		writeErr(w, 500, "读取命令队列失败")
		return
	}
	if pending != nil {
		writeJSON(w, 200, map[string]any{
			"id": pending.ID, "kind": pending.Kind, "reused": true,
			"payload": pending.Payload, "queued": true,
		})
		return
	}
	requestID, err := newDiscoveryRequestID()
	if err != nil {
		writeErr(w, 500, "生成请求 id 失败")
		return
	}
	payload, _ := json.Marshal(map[string]any{"request_id": requestID})
	cmd, err := s.m.pg.EnqueueAgentConnectorCommand(conn.ID, v.ID, connector.DiscoveryCommandKind, string(payload))
	if errors.Is(err, db.ErrConnectorNotFound) {
		writeErr(w, 404, "连接器不存在")
		return
	}
	if err != nil {
		writeErr(w, 500, "下发发现请求失败")
		return
	}
	writeJSON(w, 200, map[string]any{
		"id": cmd.ID, "kind": cmd.Kind, "reused": false,
		"payload": cmd.Payload, "queued": true,
	})
}

// GET /api/agenthub/connectors/{id}/discoveries — 列本 owner 该电脑的发现结果。
func (s *Server) ahListConnectorDiscoveries(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接器 id 无效")
		return
	}
	conn, ok := s.ownerConnectorForRequest(w, r, id)
	if !ok {
		return
	}
	items, err := s.m.pg.ListAgentDiscoveredClients(conn.ID, v.ID)
	if err != nil {
		writeErr(w, 500, "读取发现结果失败")
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "protocol_version": connector.ProtocolVersion})
}

func newDiscoveryRequestID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// updateWindowsConnection 处理 Windows 连接的更新：只允许改显示名与 risk ack 之外的
// 元信息；command/workdir/env/凭据/端点一律拒绝，因为它们必须来自本机发现结果或
// profile 绑定，不能让网页覆盖成任意命令。
func (s *Server) updateWindowsConnection(w http.ResponseWriter, r *http.Request, old db.AgentConnection, req agentHubConnReq) {
	forbidden := []struct {
		name  string
		value string
	}{
		{"command", strings.TrimSpace(req.Command)},
		{"workdir", strings.TrimSpace(req.Workdir)},
		{"env_json", strings.TrimSpace(req.EnvJSON)},
		{"token", strings.TrimSpace(req.Token)},
		{"credential_ref", strings.TrimSpace(req.CredentialRef)},
		{"base_url", strings.TrimSpace(req.BaseURL)},
		{"model", strings.TrimSpace(req.Model)},
		{"template", strings.TrimSpace(string(req.Template))},
	}
	for _, f := range forbidden {
		if f.value != "" {
			writeErr(w, 400, "Windows 连接不接受网页下发的 "+f.name)
			return
		}
	}
	if req.AdapterKind != "" && req.AdapterKind != old.AdapterKind {
		writeErr(w, 400, "Windows 连接的类型来自本机发现结果，不能手工改")
		return
	}
	if req.IsLocalEndpoint {
		writeErr(w, 400, "Windows 连接不参与平台端点判定")
		return
	}
	label := old.Label
	if v := strings.TrimSpace(req.Label); v != "" {
		label = v
	}
	if label != old.Label {
		// UpdateAgentConnection 的合并语义只覆盖少数可空字段；Windows 连接必须
		// 带上原 adapter_kind/base_url/model，否则空串会撞 adapter_kind CHECK。
		if err := s.m.pg.UpdateAgentConnection(old.ID, db.AgentConnUpsert{
			Label: label, AdapterKind: old.AdapterKind, BaseURL: old.BaseURL, Model: old.Model,
			IsLocalEndpoint: old.IsLocalEndpoint,
		}); err != nil {
			if pgUniqueViolation(err) {
				writeErr(w, 409, "该电脑上已有同名连接")
				return
			}
			writeErr(w, 400, "保存失败: "+err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"id": old.ID, "ok": true, "label": label})
}

// ConnectorDispatchGate 是派题前的平台侧闸门（计划 R14 / AE5）：
// Windows 连接必须对本 owner 可见、已绑定电脑且 connection 级授权为 authorized。
// 返回 status=0 表示放行；否则 status/code/message 可直接写回调用方。
//
// 归属与授权的检查放在这里是因为 ahDispatch 由 U5 独占（同一 handler 还要接运行生命周期）。
// U5 接线位置：读到 conn 之后、建会话/启动之前调用：
//
//	if status, code, msg := ConnectorDispatchGate(conn, viewerID); status != 0 {
//	    writeJSON(w, status, map[string]any{"error": msg, "code": code})
//	    return
//	}
func ConnectorDispatchGate(conn db.AgentConnection, viewerID int64) (status int, code, message string) {
	if conn.ExecutionLocation != "windows_connector" {
		return 0, "", ""
	}
	if !db.AgentConnectionVisibleTo(conn, viewerID) {
		return http.StatusNotFound, "connection_not_found", "连接不存在"
	}
	if conn.ConnectorID == nil {
		return http.StatusConflict, "connector_unbound", "Windows 连接未绑定电脑，请重新添加"
	}
	if conn.AuthorizationStatus != db.ConnectionAuthAuthorized {
		return http.StatusConflict, "authorization_required", "该 Windows 连接尚未确认授权，不能派发"
	}
	return 0, "", ""
}

// registerAgentConnectorQuicksetupRoutes 注册快速添加相关路由；全部 owner-only，
// 与设备端 /api/agenthub/connector/* 精确路径分开，不共用 JWT 豁免。
func (s *Server) registerAgentConnectorQuicksetupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/agenthub/connections/windows", s.ahCreateWindowsConnection)
	mux.HandleFunc("POST /api/agenthub/connections/{id}/authorize", s.ahAuthorizeWindowsConnection)
	mux.HandleFunc("POST /api/agenthub/connectors/{id}/discover", s.ahDiscoverConnector)
	mux.HandleFunc("GET /api/agenthub/connectors/{id}/discoveries", s.ahListConnectorDiscoveries)
}
