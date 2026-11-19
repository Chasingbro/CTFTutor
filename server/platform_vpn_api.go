package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/vpn"
)

// ---------- VPN 连接治理 API（计划书 §5 / §8 P1-3） ----------
//
// 全部 owner-only + requirePlatform。凭据治理：wg 配置正文只写 secrets/vpn/<id>/wg0.conf
// （0600，目录 0700），库里只存 config_ref 文件名；正文永不入库、永不回显、永不进日志。
// 审计落 platform_audit(vpn_connection_changed, ref_type=connection)，生命周期计时/错误
// 落 platform_runs.operation=vpn_connect/vpn_stop/vpn_health。

const vpnConfigFilename = "wg0.conf" // wireguard 默认文件名（openvpn 见 vpnConfigFilenameFor）

// vpnKindSupported 报告 kind 是否受支持。host 是外部管理兜底（P3）：
// 用户自管专有客户端，后端只登记网段 + 可达性探针，不控制启停。
func vpnKindSupported(kind string) bool {
	return kind == "wireguard" || kind == "openvpn" || kind == "host"
}

// vpnConfigFilenameFor 按 kind 给服务端固定配置文件名（非用户输入，杜绝路径穿越）。
func vpnConfigFilenameFor(kind string) string {
	if kind == "openvpn" {
		return "client.ovpn"
	}
	return vpnConfigFilename
}

// vpnConfigLooksValid 按 kind 做最小配置形态校验（不解析正文细节，正文永不回显）。
func vpnConfigLooksValid(kind, cfg string) bool {
	low := strings.ToLower(cfg)
	if kind == "openvpn" {
		return strings.Contains(low, "remote ")
	}
	return strings.Contains(low, "[interface]")
}

// writeVPNConfig 把配置正文写进连接专属 secrets 目录。filename 由服务端按 kind 给定。
func (sup *vpnSupervisor) writeVPNConfig(id int64, filename, content string) error {
	dir := sup.configDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600)
}

func (sup *vpnSupervisor) removeVPNConfigDir(id int64) error {
	return os.RemoveAll(sup.configDir(id))
}

// vpnAudit 记一条连接治理审计；detail 只含动作与非敏感元数据，绝不含配置正文。
func (s *Server) vpnAudit(action string, actorID, connID int64, extra map[string]any) {
	detail := map[string]any{"action": action}
	for k, v := range extra {
		detail[k] = v
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte(`{"action":"` + action + `"}`)
	}
	_ = s.m.pg.InsertPlatformAudit("vpn_connection_changed", actorID, "connection", connID, string(raw))
}

func (s *Server) vpnRun(accountID int64, op string, started time.Time, errCode string) {
	elapsed := int(time.Since(started).Milliseconds())
	retryable := errCode != ""
	_ = s.m.pg.InsertPlatformRun(accountID, op, 0, errCode, retryable, 0, elapsed)
}

// vpnConnView 直接序列化 db.VPNConnection：ConfigRef/ContainerName 带 json:"-"，
// 不会泄漏配置引用与容器名；其余字段已是 snake_case。
func writeVPNConn(w http.ResponseWriter, code int, c db.VPNConnection) {
	writeJSON(w, code, c)
}

func (s *Server) pgListVPNConnections(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	list, err := s.m.pg.ListVPNConnections()
	if err != nil {
		writeErr(w, 500, "读取 VPN 连接失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": list})
}

func (s *Server) pgCreateVPNConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		AccountID          int64    `json:"account_id"`
		Kind               string   `json:"kind"`
		Label              string   `json:"label"`
		AllowedCIDRs       []string `json:"allowed_cidrs"`
		Config             string   `json:"config"`               // wg/ovpn 配置正文：只落盘，不入库；host 不接受
		SplitTunnel        *bool    `json:"split_tunnel"`         // host：客户端是否 split-tunnel（缺省 true）
		ConfirmGlobalRoute bool     `json:"confirm_global_route"` // host：全局路由客户端的显式确认
		ProbeTarget        string   `json:"probe_target"`         // host：登记网段内的可达性探针 IP:port
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.AccountID <= 0 {
		writeErr(w, 400, "account_id 无效")
		return
	}
	if _, err := s.m.pg.PlatformAccountByID(req.AccountID); err != nil {
		writeErr(w, 404, "平台账号不存在")
		return
	}
	if existing, err := s.m.pg.VPNConnectionByAccount(req.AccountID); err == nil {
		writeErr(w, 409, fmt.Sprintf("该账号已绑定 VPN 连接 %d", existing.ID))
		return
	} else if !errors.Is(err, db.ErrNotFound) {
		writeErr(w, 500, "检查账号绑定失败: "+err.Error())
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "wireguard"
	}
	if !vpnKindSupported(kind) {
		writeErr(w, 422, "仅支持 wireguard/openvpn/host")
		return
	}
	if len(req.AllowedCIDRs) == 0 {
		writeErr(w, 422, "allowed_cidrs 不能为空：必须显式登记隧道承载网段")
		return
	}
	if err := vpn.ValidCIDRs(req.AllowedCIDRs); err != nil {
		writeErr(w, 422, "网段格式错误: "+err.Error())
		return
	}
	cfg := strings.TrimSpace(req.Config)
	splitTunnel := req.SplitTunnel == nil || *req.SplitTunnel
	if kind == "host" {
		if cfg != "" {
			writeErr(w, 422, "host 模式由外部客户端管理，不接受服务端配置")
			return
		}
		if !splitTunnel && !req.ConfirmGlobalRoute {
			writeErr(w, 422, "客户端强制全局路由（split_tunnel=false）：必须 confirm_global_route=true 显式确认后才允许登记")
			return
		}
		if err := vpnHostProbeTarget(req.ProbeTarget, req.AllowedCIDRs); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
	} else if cfg == "" || !vpnConfigLooksValid(kind, cfg) {
		writeErr(w, 422, "config 形态无效：wireguard 需含 [Interface] 段，openvpn 需含 remote 行")
		return
	}
	filename := vpnConfigFilenameFor(kind)
	if kind == "host" {
		filename = ""
	}
	v, _ := viewerFrom(r)
	sup := s.vpnSup()
	id, err := s.m.pg.CreateVPNConnection(req.AccountID, kind, strings.TrimSpace(req.Label), "", req.AllowedCIDRs, v.ID)
	if err != nil {
		writeErr(w, 400, "创建连接失败: "+err.Error())
		return
	}
	if kind != "host" {
		if err := sup.writeVPNConfig(id, filename, req.Config); err != nil {
			_ = s.m.pg.DeleteVPNConnection(id) // 落盘失败回滚行，避免悬空连接
			writeErr(w, 500, "写入 VPN 配置失败: "+err.Error())
			return
		}
	}
	if err := s.m.pg.UpdateVPNConnection(id, kind, strings.TrimSpace(req.Label), filename, req.AllowedCIDRs); err != nil {
		writeErr(w, 500, "保存配置引用失败: "+err.Error())
		return
	}
	if kind == "host" {
		if err := s.m.pg.UpdateVPNHostMeta(id, splitTunnel, strings.TrimSpace(req.ProbeTarget)); err != nil {
			writeErr(w, 500, "保存 host 登记元数据失败: "+err.Error())
			return
		}
	}
	s.vpnAudit("created", v.ID, id, map[string]any{"account_id": req.AccountID, "kind": kind, "allowed_cidrs": req.AllowedCIDRs})
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 500, "读取连接失败: "+err.Error())
		return
	}
	writeVPNConn(w, 200, conn)
}

func (s *Server) pgUpdateVPNConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	old, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "VPN 连接不存在")
		return
	}
	// 运行中禁止改白名单/kind/配置：sidecar 已加载旧网段，热改会造成隧道与裁决不一致。
	if old.Status == db.VPNStateRunning || old.Status == db.VPNStateStarting {
		writeErr(w, 409, "连接运行中，请先停止再修改")
		return
	}
	var req struct {
		Kind               string   `json:"kind"`
		Label              string   `json:"label"`
		AllowedCIDRs       []string `json:"allowed_cidrs"`
		Config             string   `json:"config"`
		SplitTunnel        *bool    `json:"split_tunnel"`
		ConfirmGlobalRoute bool     `json:"confirm_global_route"`
		ProbeTarget        string   `json:"probe_target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	kind, label, cidrs := old.Kind, old.Label, old.AllowedCIDRs
	if strings.TrimSpace(req.Kind) != "" {
		kind = strings.TrimSpace(req.Kind)
	}
	if !vpnKindSupported(kind) {
		writeErr(w, 422, "仅支持 wireguard/openvpn/host")
		return
	}
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	if req.AllowedCIDRs != nil {
		if len(req.AllowedCIDRs) == 0 {
			writeErr(w, 422, "allowed_cidrs 不能清空")
			return
		}
		if err := vpn.ValidCIDRs(req.AllowedCIDRs); err != nil {
			writeErr(w, 422, "网段格式错误: "+err.Error())
			return
		}
		cidrs = req.AllowedCIDRs
	}
	sup := s.vpnSup()
	if kind == "host" {
		if strings.TrimSpace(req.Config) != "" {
			writeErr(w, 422, "host 模式由外部客户端管理，不接受服务端配置")
			return
		}
		probeTarget := old.ProbeTarget
		if strings.TrimSpace(req.ProbeTarget) != "" {
			probeTarget = strings.TrimSpace(req.ProbeTarget)
		}
		splitTunnel := old.SplitTunnel
		if req.SplitTunnel != nil {
			splitTunnel = *req.SplitTunnel
		}
		if !splitTunnel && !req.ConfirmGlobalRoute {
			writeErr(w, 422, "客户端强制全局路由（split_tunnel=false）：必须 confirm_global_route=true 显式确认")
			return
		}
		if err := vpnHostProbeTarget(probeTarget, cidrs); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
		if err := s.m.pg.UpdateVPNConnection(id, kind, label, "", cidrs); err != nil {
			writeErr(w, 500, "更新连接失败: "+err.Error())
			return
		}
		if err := s.m.pg.UpdateVPNHostMeta(id, splitTunnel, probeTarget); err != nil {
			writeErr(w, 500, "保存 host 登记元数据失败: "+err.Error())
			return
		}
	} else {
		filename := vpnConfigFilenameFor(kind)
		if strings.TrimSpace(req.Config) != "" {
			cfg := strings.TrimSpace(req.Config)
			if !vpnConfigLooksValid(kind, cfg) {
				writeErr(w, 422, "config 形态无效：wireguard 需含 [Interface] 段，openvpn 需含 remote 行")
				return
			}
			if err := sup.writeVPNConfig(id, filename, req.Config); err != nil {
				writeErr(w, 500, "写入 VPN 配置失败: "+err.Error())
				return
			}
		} else if old.Kind == "host" {
			writeErr(w, 422, "从 host 切换到 sidecar 模式必须提供 config")
			return
		}
		if err := s.m.pg.UpdateVPNConnection(id, kind, label, filename, cidrs); err != nil {
			writeErr(w, 500, "更新连接失败: "+err.Error())
			return
		}
	}
	v, _ := viewerFrom(r)
	s.vpnAudit("updated", v.ID, id, map[string]any{"kind": kind, "allowed_cidrs": cidrs})
	conn, _ := s.m.pg.VPNConnectionByID(id)
	writeVPNConn(w, 200, conn)
}

func (s *Server) pgDeleteVPNConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "VPN 连接不存在")
		return
	}
	sup := s.vpnSup()
	_ = sup.Stop(r.Context(), conn) // 先停容器，幂等
	if err := sup.removeVPNConfigDir(id); err != nil {
		writeErr(w, 500, "清理 VPN 配置失败: "+err.Error())
		return
	}
	if err := s.m.pg.DeleteVPNConnection(id); err != nil {
		writeErr(w, 500, "删除连接失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	s.vpnAudit("deleted", v.ID, id, map[string]any{"account_id": conn.AccountID})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) pgStartVPNConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "VPN 连接不存在")
		return
	}
	started := time.Now()
	updated, err := s.vpnSup().Start(r.Context(), conn)
	v, _ := viewerFrom(r)
	if err != nil {
		s.vpnRun(conn.AccountID, "vpn_connect", started, "start_failed")
		s.vpnAudit("start_failed", v.ID, id, map[string]any{"error": err.Error()})
		writeErr(w, 422, "启动失败: "+err.Error())
		return
	}
	s.vpnRun(conn.AccountID, "vpn_connect", started, "")
	s.vpnAudit("started", v.ID, id, map[string]any{"socks_addr": updated.SocksAddr})
	writeVPNConn(w, 200, updated)
}

func (s *Server) pgStopVPNConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "VPN 连接不存在")
		return
	}
	started := time.Now()
	if err := s.vpnSup().Stop(r.Context(), conn); err != nil {
		s.vpnRun(conn.AccountID, "vpn_stop", started, "stop_failed")
		writeErr(w, 500, "停止失败: "+err.Error())
		return
	}
	s.vpnRun(conn.AccountID, "vpn_stop", started, "")
	v, _ := viewerFrom(r)
	s.vpnAudit("stopped", v.ID, id, nil)
	updated, _ := s.m.pg.VPNConnectionByID(id)
	writeVPNConn(w, 200, updated)
}

func (s *Server) pgVPNConnectionHealth(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		writeErr(w, 404, "VPN 连接不存在")
		return
	}
	started := time.Now()
	status := s.vpnSup().Health(r.Context(), conn)
	if status != conn.Status {
		_ = s.m.pg.SetVPNConnectionStatus(id, status, conn.SocksAddr, conn.ContainerName, conn.LastErrorCode)
	}
	s.vpnRun(conn.AccountID, "vpn_health", started, "")
	updated, _ := s.m.pg.VPNConnectionByID(id)
	writeVPNConn(w, 200, updated)
}

func registerPlatformVPNRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/platform/vpn/connections", s.pgListVPNConnections)
	mux.HandleFunc("POST /api/platform/vpn/connections", s.pgCreateVPNConnection)
	mux.HandleFunc("PUT /api/platform/vpn/connections/{id}", s.pgUpdateVPNConnection)
	mux.HandleFunc("DELETE /api/platform/vpn/connections/{id}", s.pgDeleteVPNConnection)
	mux.HandleFunc("POST /api/platform/vpn/connections/{id}/start", s.pgStartVPNConnection)
	mux.HandleFunc("POST /api/platform/vpn/connections/{id}/stop", s.pgStopVPNConnection)
	mux.HandleFunc("GET /api/platform/vpn/connections/{id}/health", s.pgVPNConnectionHealth)
}
