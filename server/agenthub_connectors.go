package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// Windows 本机连接器：平台侧配对、设备鉴权与受控控制通道（计划 2026-11-20 U2）。
//
// 两类接口的信任边界严格分开：
//   - /api/agenthub/connectors/* 走普通 JWT + owner 角色，按 viewer 过滤资源；
//   - /api/agenthub/connector/*  是设备端，只认 DPAPI 保存的长期 token 摘要，
//     在 requireAuth 里按精确前缀豁免（见 auth.go），因此这里必须自己验票，
//     且不接受 JWT（JWT 形状的 token 直接按无效设备令牌拒绝）。
//
// 配对码与 token 明文只在创建/兑换响应里出现一次，不落库、不进列表、不进日志。

const (
	connectorPairingTTL = 10 * time.Minute
	connectorOnlineFor  = 90 * time.Second
	// 配对码字符集去掉 I/O/0/1，降低人工抄写歧义。
	connectorCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	connectorCodeLen      = 10
)

func newPairingCode() (string, error) {
	buf := make([]byte, connectorCodeLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, v := range buf {
		if i == connectorCodeLen/2 {
			b.WriteByte('-')
		}
		b.WriteByte(connectorCodeAlphabet[int(v)%len(connectorCodeAlphabet)])
	}
	return b.String(), nil
}

func newConnectorToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// normalizePairingCode 去掉分隔符与空白并转大写；不做其它猜测。
func normalizePairingCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		switch r {
		case '-', ' ', '\t', '\r', '\n':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// connectorDeploymentFingerprint 是本部署的稳定指纹：由 jwt.key 派生，重启不变，
// 换部署即变。它只用于本机人工比对，不是凭据（HMAC 不可逆）。
func (s *Server) connectorDeploymentFingerprint() string {
	mac := hmac.New(sha256.New, s.jwtKey)
	mac.Write([]byte("ctftutor.connector.deployment.v1"))
	return "fp1-" + hex.EncodeToString(mac.Sum(nil))[:16]
}

func (s *Server) connectorUsername(ownerID int64) string {
	u, err := s.m.pg.GetUser(ownerID)
	if err != nil || u == nil {
		return ""
	}
	return u.Username
}

// ---------- 设备端鉴权 ----------

func writeConnectorAuthErr(w http.ResponseWriter, code, msg string) {
	writeJSON(w, http.StatusUnauthorized, map[string]any{"error": msg, "code": code})
}

// authenticateConnector 只认设备 token（sha256 摘要比对）；JWT 形状直接拒绝，
// 避免「用户令牌被当成设备令牌」的路径混淆。
func (s *Server) authenticateConnector(w http.ResponseWriter, r *http.Request) *db.AgentConnector {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		writeConnectorAuthErr(w, "connector_token_missing", "缺少设备令牌")
		return nil
	}
	tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	if tok == "" || strings.Count(tok, ".") == 2 {
		writeConnectorAuthErr(w, "connector_token_invalid", "设备令牌无效")
		return nil
	}
	c, err := s.m.pg.AgentConnectorByTokenSHA256(db.HashConnectorSecret(tok))
	if err != nil {
		writeErr(w, 500, "读取设备失败")
		return nil
	}
	if c == nil {
		writeConnectorAuthErr(w, "connector_token_invalid", "设备令牌无效")
		return nil
	}
	if c.Status != "active" {
		writeConnectorAuthErr(w, "connector_revoked", "连接器已撤销，请重新配对")
		return nil
	}
	return c
}

func (s *Server) requireConnectorProtocol(w http.ResponseWriter, version int) bool {
	if version == connector.ProtocolVersion {
		return true
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":            "协议版本不支持",
		"code":             "protocol_version_unsupported",
		"protocol_version": connector.ProtocolVersion,
	})
	return false
}

// ---------- 配对（owner 创建，设备兑换） ----------

func (s *Server) ahCreateConnectorPairing(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	code, err := newPairingCode()
	if err != nil {
		writeErr(w, 500, "生成配对码失败")
		return
	}
	p, err := s.m.pg.CreateAgentPairingRequest(v.ID, db.HashConnectorSecret(normalizePairingCode(code)), s.connectorDeploymentFingerprint(), connectorPairingTTL)
	if err != nil {
		writeErr(w, 500, "创建配对请求失败")
		return
	}
	writeJSON(w, 200, map[string]any{
		"pairing_id":             p.ID,
		"code":                   code, // 只在这里出现一次
		"owner_username":         s.connectorUsername(v.ID),
		"deployment_fingerprint": p.DeploymentFingerprint,
		"expires_at":             p.ExpiresAt,
		"protocol_version":       connector.ProtocolVersion,
	})
}

func (s *Server) ahConnectorPairPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	var req connector.PairingPreviewRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	code := normalizePairingCode(req.Code)
	if code == "" {
		writeErr(w, 400, "配对码不能为空")
		return
	}
	pv, err := s.m.pg.AgentPairingPreviewByCode(db.HashConnectorSecret(code))
	if err != nil {
		writeErr(w, 500, "读取配对请求失败")
		return
	}
	if pv == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "配对请求无效或已过期", "code": "pairing_invalid"})
		return
	}
	writeJSON(w, 200, connector.PairingPreview{
		ProtocolVersion:       connector.ProtocolVersion,
		OwnerUsername:         pv.OwnerUsername,
		DeploymentFingerprint: pv.DeploymentFingerprint,
		ExpiresAt:             pv.ExpiresAt,
	})
}

func (s *Server) ahConnectorPairRedeem(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	var req connector.PairRedeemRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	token, err := newConnectorToken()
	if err != nil {
		writeErr(w, 500, "生成设备令牌失败")
		return
	}
	conn, err := s.m.pg.RedeemAgentPairingRequest(db.PairingRedeemInput{
		CodeSHA256:            db.HashConnectorSecret(normalizePairingCode(req.Code)),
		DeploymentFingerprint: strings.TrimSpace(req.DeploymentFingerprint),
		Label:                 strings.TrimSpace(req.Label),
		Hostname:              strings.TrimSpace(req.Hostname),
		OS:                    strings.TrimSpace(req.OS),
		Version:               strings.TrimSpace(req.Version),
		TokenSHA256:           db.HashConnectorSecret(token),
		TokenHint:             db.SecretHint(token),
	})
	switch {
	case err == nil:
	case errors.Is(err, db.ErrPairingInvalid):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "配对请求无效或已过期", "code": "pairing_invalid"})
		return
	case errors.Is(err, db.ErrPairingConsumed):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "配对请求已被兑换", "code": "pairing_consumed"})
		return
	case errors.Is(err, db.ErrPairingFingerprint):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "部署指纹不匹配", "code": "fingerprint_mismatch"})
		return
	default:
		writeErr(w, 500, "兑换配对请求失败")
		return
	}
	writeJSON(w, 200, connector.PairRedeemResponse{
		ProtocolVersion:       connector.ProtocolVersion,
		ConnectorID:           conn.ID,
		OwnerID:               conn.OwnerID,
		OwnerUsername:         s.connectorUsername(conn.OwnerID),
		DeploymentFingerprint: conn.DeploymentFingerprint,
		ConnectorToken:        token, // 一次性返回，服务端只留摘要
	})
}

// ---------- 心跳与控制长轮询（设备端） ----------

func (s *Server) ahConnectorHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	conn := s.authenticateConnector(w, r)
	if conn == nil {
		return
	}
	var req connector.HeartbeatRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := s.m.pg.TouchAgentConnector(conn.ID); err != nil {
		writeErr(w, 500, "更新设备状态失败")
		return
	}
	writeJSON(w, 200, connector.HeartbeatResponse{
		ProtocolVersion: connector.ProtocolVersion,
		ConnectorID:     conn.ID,
		ServerTime:      time.Now().UTC(),
		NextPollMS:      int(connector.MaxControlWait / time.Millisecond),
	})
}

func (s *Server) ahConnectorControl(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	conn := s.authenticateConnector(w, r)
	if conn == nil {
		return
	}
	var req connector.ControlRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait > connector.MaxControlWait {
		wait = connector.MaxControlWait
	}
	var cmds []db.AgentConnectorCommand
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var err error
		cmds, err = s.m.pg.ListAgentConnectorCommands(conn.ID, req.AfterID, 50)
		if err != nil {
			writeErr(w, 500, "读取命令失败")
			return
		}
		if len(cmds) > 0 || wait <= 0 {
			break
		}
		select {
		case <-r.Context().Done():
			// 连接断开：不写响应也不改命令状态，重连后用同一游标继续领取。
			return
		case <-deadline.C:
			cmds = nil
		case <-ticker.C:
			continue
		}
		break
	}
	out := connector.ControlResponse{
		ProtocolVersion: connector.ProtocolVersion,
		Commands:        make([]connector.Command, 0, len(cmds)),
		TimedOut:        len(cmds) == 0,
		ServerTime:      time.Now().UTC(),
	}
	ids := make([]int64, 0, len(cmds))
	for _, c := range cmds {
		out.Commands = append(out.Commands, connector.Command{ID: c.ID, Kind: c.Kind, Payload: c.Payload})
		ids = append(ids, c.ID)
	}
	// 投递标记失败不影响正确性：未 ack 的命令会在下次轮询再次返回。
	_ = s.m.pg.MarkAgentConnectorCommandsDelivered(ids)
	writeJSON(w, 200, out)
}

func (s *Server) ahConnectorAck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	conn := s.authenticateConnector(w, r)
	if conn == nil {
		return
	}
	var req connector.AckRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(req.CommandIDs) > 200 {
		writeErr(w, 400, "命令数量超出上限")
		return
	}
	acked := 0
	for _, id := range req.CommandIDs {
		ok, err := s.m.pg.AckAgentConnectorCommand(conn.ID, id)
		if err != nil {
			writeErr(w, 500, "确认命令失败")
			return
		}
		if ok {
			acked++
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "acked": acked})
}

// ---------- 设备管理（owner，逐资源归属） ----------

type connectorView struct {
	db.AgentConnector
	Online bool `json:"online"`
}

func (s *Server) ahListConnectors(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	items, err := s.m.pg.ListAgentConnectorsByOwner(v.ID)
	if err != nil {
		writeErr(w, 500, "读取连接器失败")
		return
	}
	now := time.Now()
	out := make([]connectorView, 0, len(items))
	for _, c := range items {
		online := c.Status == "active" && c.LastSeenAt != nil && now.Sub(*c.LastSeenAt) < connectorOnlineFor
		out = append(out, connectorView{AgentConnector: c, Online: online})
	}
	writeJSON(w, 200, map[string]any{"items": out, "protocol_version": connector.ProtocolVersion})
}

func (s *Server) ahRevokeConnector(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接器 id 无效")
		return
	}
	c, err := s.m.pg.AgentConnectorByID(id)
	if err != nil {
		writeErr(w, 500, "读取连接器失败")
		return
	}
	if c == nil || c.OwnerID != v.ID {
		writeErr(w, 404, "连接器不存在")
		return
	}
	if _, err := s.m.pg.RevokeAgentConnector(id, v.ID); err != nil {
		writeErr(w, 500, "撤销连接器失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "status": "revoked"})
}

func (s *Server) ahConnectorCommand(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接器 id 无效")
		return
	}
	var req struct {
		Kind    string          `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "discovery_request"
	}
	// 本单元只开放「请求发现」；运行取消等命令属于 U5，未实现前不放行。
	if kind != "discovery_request" {
		writeErr(w, 400, "当前只支持 discovery_request 命令")
		return
	}
	payload := "{}"
	if len(req.Payload) > 0 {
		if !json.Valid(req.Payload) {
			writeErr(w, 400, "payload 不是合法 JSON")
			return
		}
		payload = string(req.Payload)
	}
	cmd, err := s.m.pg.EnqueueAgentConnectorCommand(id, v.ID, kind, payload)
	if errors.Is(err, db.ErrConnectorNotFound) {
		writeErr(w, 404, "连接器不存在")
		return
	}
	if err != nil {
		writeErr(w, 500, "下发命令失败")
		return
	}
	writeJSON(w, 200, map[string]any{"id": cmd.ID, "kind": cmd.Kind})
}

// ---------- 发现结果回传（设备端） ----------

// ahConnectorDiscoveryReport 收下连接器上报的静态发现结果。归属来自设备行 OwnerID，
// 不读请求体里的任何 owner/connector 字段；重复上报按 (connector_id, client_key) upsert，
// 断线重投同一命令只会刷新同一批行（含 state/reason），不产生重复发现项。
func (s *Server) ahConnectorDiscoveryReport(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	conn := s.authenticateConnector(w, r)
	if conn == nil {
		return
	}
	var req connector.DiscoveryReportRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// state 先整批校验再落库：未知状态既不写入新行，也不刷新同批已有行。
	states := make([]string, len(req.Clients))
	for i, c := range req.Clients {
		state, ok := connector.NormalizeDiscoveryState(c.State)
		if !ok {
			writeErr(w, 400, "发现项 state 不在允许范围")
			return
		}
		states[i] = state
	}
	stored := 0
	for i, c := range req.Clients {
		// reason 只保留非 discovered 项，并压平截断；连接器只发固定短提示，
		// 平台侧不接受自由诊断正文，凭据/权限信息没有入口进这里。
		state := states[i]
		argv, err := json.Marshal(c.Argv)
		if err != nil {
			writeErr(w, 400, "argv 格式错误")
			return
		}
		if _, err := s.m.pg.UpsertAgentDiscoveredClient(db.AgentDiscoveredClientUpsert{
			ConnectorID:    conn.ID,
			OwnerID:        conn.OwnerID,
			ClientKey:      strings.TrimSpace(c.ClientKey),
			RuntimeKind:    strings.ToLower(strings.TrimSpace(c.RuntimeKind)),
			Label:          strings.TrimSpace(c.Label),
			Version:        strings.TrimSpace(c.Version),
			IdentitySHA256: strings.TrimSpace(c.IdentitySHA256),
			Argv:           string(argv),
			State:          state,
			Reason:         connector.SanitizeDiscoveryReason(state, c.Reason),
		}); err != nil {
			writeErr(w, 500, "保存发现结果失败")
			return
		}
		stored++
	}
	writeJSON(w, 200, connector.DiscoveryReportResponse{
		ProtocolVersion: connector.ProtocolVersion,
		RequestID:       req.RequestID,
		Stored:          stored,
	})
}

// connectorDevicePaths 是 requireAuth 精确豁免的设备端路径集合。用精确匹配而不是
// 前缀，避免 /api/agenthub/connector/../connectors 之类的路径清理歧义。
// 后续单元新增设备端路径时必须先登记到这张表，否则会被 JWT 中间件拦下。
var connectorDevicePaths = map[string]struct{}{
	"/api/agenthub/connector/pair/preview": {},
	"/api/agenthub/connector/pair":         {},
	"/api/agenthub/connector/heartbeat":    {},
	"/api/agenthub/connector/control":      {},
	"/api/agenthub/connector/ack":          {},
	"/api/agenthub/connector/discovery":    {},
}

func isConnectorDevicePath(p string) bool {
	if !strings.HasPrefix(p, "/api/agenthub/connector/") {
		return false
	}
	_, ok := connectorDevicePaths[p]
	return ok
}

func (s *Server) registerAgentConnectorRoutes(mux *http.ServeMux) {
	// owner 侧：管理本 owner 的设备与命令。
	mux.HandleFunc("POST /api/agenthub/connectors/pairings", s.ahCreateConnectorPairing)
	mux.HandleFunc("GET /api/agenthub/connectors", s.ahListConnectors)
	mux.HandleFunc("POST /api/agenthub/connectors/{id}/revoke", s.ahRevokeConnector)
	mux.HandleFunc("POST /api/agenthub/connectors/{id}/commands", s.ahConnectorCommand)
	// 设备侧：只认长期 token（在 requireAuth 里按 /api/agenthub/connector/ 前缀豁免）。
	mux.HandleFunc("POST /api/agenthub/connector/pair/preview", s.ahConnectorPairPreview)
	mux.HandleFunc("POST /api/agenthub/connector/pair", s.ahConnectorPairRedeem)
	mux.HandleFunc("POST /api/agenthub/connector/heartbeat", s.ahConnectorHeartbeat)
	mux.HandleFunc("POST /api/agenthub/connector/control", s.ahConnectorControl)
	mux.HandleFunc("POST /api/agenthub/connector/ack", s.ahConnectorAck)
	mux.HandleFunc("POST /api/agenthub/connector/discovery", s.ahConnectorDiscoveryReport)
}
