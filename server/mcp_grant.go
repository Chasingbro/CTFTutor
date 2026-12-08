package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

var (
	errGrantUnauthorized = errors.New("grant 无效")
	errGrantRateLimited  = errors.New("grant 调用频率超限")
	errInboundDisabled   = errors.New("入站 MCP 未启用")
)

// ---------- grants 管理（owner only） ----------

func (s *Server) pgListMCPGrants(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	list, err := s.m.pg.ListMCPGrants()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, g := range list {
		revoked := g.RevokedAt != nil
		out = append(out, map[string]any{
			"id": g.ID, "name": g.Name, "owner_id": g.OwnerID, "scopes": g.Scopes,
			"prefix": "ctfg_" + g.TokenSHA256[:8], "revoked": revoked,
			"expires_at": g.ExpiresAt, "created_at": nil,
		})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

var validGrantScopes = map[string]bool{
	"tasks:read":       true,
	"challenges:read":  true,
	"probes:read":      true,
	"writeups:read":    true,
	"flags:write":      true,
	"hints:read":       true,
	"containers:write": true,
}

func (s *Server) pgCreateMCPGrant(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
		Days   int      `json:"days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Scopes) == 0 {
		writeErr(w, 400, "name 与 scopes 不能为空")
		return
	}
	for _, sc := range req.Scopes {
		if !validGrantScopes[sc] {
			writeErr(w, 400, "未知 scope: "+sc)
			return
		}
	}
	days := req.Days
	if days <= 0 {
		days = 30
	}
	if days > 90 {
		days = 90
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeErr(w, 500, "生成 token 失败")
		return
	}
	token := "ctfg_" + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	expires := time.Now().Add(time.Duration(days) * 24 * time.Hour)
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreateMCPGrant(req.Name, hex.EncodeToString(sum[:]), v.ID, req.Scopes, &expires)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 明文只在此响应出现一次。
	writeJSON(w, 200, map[string]any{"id": id, "token": token, "expires_at": expires})
}

func (s *Server) pgRevokeMCPGrant(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "grant id 无效")
		return
	}
	changed, err := s.m.pg.RevokeMCPGrant(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if changed {
		v, _ := viewerFrom(r)
		_ = s.m.pg.InsertPlatformAudit("grant_revoked", v.ID, "grant", id, "{}")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "changed": changed})
}

// ---------- grant 鉴权（入站 MCP） ----------

// authenticateGrant 校验静态 token。开关关闭时返回 errInboundDisabled——
// 只拒绝鉴权、绝不写 revoked_at（spec §15 可逆开关）。
func (s *Server) authenticateGrant(r *http.Request) (db.MCPGrant, error) {
	if !s.inboundEnabled() {
		return db.MCPGrant{}, errInboundDisabled
	}
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ctfg_") {
		return db.MCPGrant{}, errGrantUnauthorized
	}
	token := strings.TrimPrefix(h, "Bearer ")
	sum := sha256.Sum256([]byte(token))
	g, err := s.m.pg.GrantByTokenHash(hex.EncodeToString(sum[:]))
	if err != nil || g.RevokedAt != nil || (g.ExpiresAt != nil && g.ExpiresAt.Before(time.Now())) {
		return db.MCPGrant{}, errGrantUnauthorized
	}
	if !s.grantRateAllow(g.ID) {
		return db.MCPGrant{}, errGrantRateLimited
	}
	return g, nil
}

func (s *Server) grantRateAllow(id int64) bool {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.grantRate == nil {
		s.grantRate = map[int64]*rateWindow{}
	}
	wnd := s.grantRate[id]
	now := time.Now()
	if wnd == nil || now.Sub(wnd.start) >= time.Minute {
		s.grantRate[id] = &rateWindow{start: now, count: 1}
		return true
	}
	wnd.count++
	return wnd.count <= 60
}

type rateWindow struct {
	start time.Time
	count int
}

// withGrantViewer 按 grant.owner_id 合成 viewer 注入请求上下文：入站路径被
// requireAuth 豁免，没有 viewer 时 scopeOwnerIDs 会退化为全量视角（横向越权）。
func (s *Server) withGrantViewer(r *http.Request, g db.MCPGrant) (*http.Request, bool) {
	u, err := s.m.pg.GetUser(g.OwnerID)
	if err != nil || u == nil || u.Disabled {
		return r, false
	}
	ctx := context.WithValue(r.Context(), ctxUserID, u.ID)
	ctx = context.WithValue(ctx, ctxRole, u.Role)
	return r.WithContext(ctx), true
}

func (s *Server) grantHasScope(g db.MCPGrant, scope string) bool {
	for _, sc := range g.Scopes {
		if sc == scope {
			return true
		}
	}
	return false
}

func writeMCPAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInboundDisabled):
		writeErr(w, 503, "入站 MCP 未启用")
	case errors.Is(err, errGrantRateLimited):
		w.Header().Set("Retry-After", "60")
		writeErr(w, 429, "调用频率超限")
	default:
		w.Header().Set("WWW-Authenticate", `Bearer realm="ctftutor"`)
		writeErr(w, 401, "grant 无效")
	}
}
