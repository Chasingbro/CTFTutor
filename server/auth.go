package server

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	jwtKeyFilename = "jwt.key"
	authPassKey    = "auth.password_hash"
	jwtTTL         = 7 * 24 * time.Hour
	keyChars       = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	// 下限与 setup 页的前端校验一致——校验只放在前端等于没放，直接打 API 就能
	// 绕过。上限是 bcrypt 的硬限制：超过 72 字节 GenerateFromPassword 会返回
	// ErrPasswordTooLong，提前挡掉好过让用户收到一句含义不明的「密码加密失败」。
	minPasswordRunes = 8
	maxPasswordBytes = 72
)

// errDataSourceUnavailable 是密码相关读操作失败时统一的回复。这些 handler 绝不能
// 把"读不到"当成"没有设置"：authInit 曾因此在数据库报错时放行，让未认证请求覆盖
// 掉已有的管理员密码。
const errDataSourceUnavailable = "数据源暂时不可用，请稍后重试"

// Claims 是多用户 JWT 载荷（计划书 §12.2）。Subject 仍是 userID 的十进制
// 字符串，UID/Role 是便捷副本。没有 UID 的旧版 token 一律视为无效。
type Claims struct {
	UID  int64  `json:"uid"`
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// ctxKey 是鉴权上下文的键类型；私有类型避免与其他包冲突。
type ctxKey int

const (
	ctxUserID ctxKey = iota
	ctxRole
)

// viewer 是当前请求的调用者身份。
type viewer struct {
	ID   int64
	Role string
}

func (v viewer) isOwner() bool { return v.Role == db.RoleOwner }

// viewerFrom 取当前请求的调用者；第二返回值表示是否已鉴权。
func viewerFrom(r *http.Request) (viewer, bool) {
	return viewerFromContext(r.Context())
}

// viewerFromContext 是 viewerFrom 的 ctx 版本：把鉴权结果交给只拿得到 context
// 的内部函数（如建题核心），让它们能自己做角色判定而不必回到 HTTP 层。
func viewerFromContext(ctx context.Context) (viewer, bool) {
	id, ok := ctx.Value(ctxUserID).(int64)
	if !ok || id <= 0 {
		return viewer{}, false
	}
	role, _ := ctx.Value(ctxRole).(string)
	return viewer{ID: id, Role: role}, true
}

// validatePassword 返回空串表示通过，否则返回可直接展示给用户的中文原因。
func validatePassword(pw string) string {
	if utf8.RuneCountInString(pw) < minPasswordRunes {
		return fmt.Sprintf("密码长度至少 %d 位", minPasswordRunes)
	}
	if len(pw) > maxPasswordBytes {
		return fmt.Sprintf("密码长度不能超过 %d 字节", maxPasswordBytes)
	}
	return ""
}

// loadOrCreateJWTKey reads the 32-byte signing key from keyDir/jwt.key. keyDir is
// the project base dir (next to the executable), NOT the browsable workspace root
// (dataDir) — the signing key must never be listable/downloadable via the file
// manager. Legacy installs kept it at dataDir/jwt.key; if present there and not yet
// at the new location, it is migrated (key preserved, so sessions stay valid) and
// the old file removed so it disappears from the workspace. On first run a random
// key is generated and persisted.
func loadOrCreateJWTKey(keyDir, dataDir string) ([]byte, error) {
	path := filepath.Join(keyDir, jwtKeyFilename)
	// one-time migration out of the old in-workspace location.
	if legacy := filepath.Join(dataDir, jwtKeyFilename); legacy != path {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if data, rerr := os.ReadFile(legacy); rerr == nil {
				if werr := os.WriteFile(path, data, 0o600); werr == nil {
					_ = os.Remove(legacy)
					log.Printf("[auth] JWT key 已从 %s 迁移到 %s（移出可浏览工作区）", legacy, path)
				}
			}
		}
	}
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) >= 32 {
		return []byte(strings.TrimSpace(string(data))), nil
	}
	buf := make([]byte, 32)
	for i := range buf {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(keyChars))))
		if err != nil {
			return nil, fmt.Errorf("generate jwt key: %w", err)
		}
		buf[i] = keyChars[n.Int64()]
	}
	if err := os.WriteFile(path, buf, 0600); err != nil {
		return nil, fmt.Errorf("write jwt key: %w", err)
	}
	log.Printf("[auth] 新 JWT key 已写入 %s", path)
	return buf, nil
}

// signJWTFor 为指定用户签发 7 天 HS256 token。
func signJWTFor(key []byte, u *db.User) (string, error) {
	now := time.Now()
	claims := Claims{
		UID:  u.ID,
		Role: u.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   strconv.FormatInt(u.ID, 10),
			ExpiresAt: jwt.NewNumericDate(now.Add(jwtTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
}

// signJWT 为「本部署的 owner」签发 token，供测试与运维脚本使用。
// 生产请求路径一律走 signJWTFor(当前登录用户)。
func signJWT(key []byte) (string, error) {
	return signJWTFor(key, &db.User{ID: 1, Role: db.RoleOwner})
}

// parseJWT 校验签名和有效期并返回载荷。
func parseJWT(tokenStr string, key []byte) (*Claims, bool) {
	if tokenStr == "" {
		return nil, false
	}
	claims := &Claims{}
	t, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return key, nil
	})
	if err != nil || !t.Valid || claims.UID <= 0 {
		return nil, false
	}
	return claims, true
}

// verifyJWT returns true when tokenStr is a valid, non-expired HS256 token.
func verifyJWT(tokenStr string, key []byte) bool {
	_, ok := parseJWT(tokenStr, key)
	return ok
}

// extractToken reads the JWT from Authorization: Bearer header,
// artex_token cookie, or ?token= only for SSE GETs (EventSource cannot set headers).
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("artex_token"); err == nil && c.Value != "" {
		return c.Value
	}
	if r.Method == http.MethodGet && isSSEPath(r.URL.Path) {
		return r.URL.Query().Get("token")
	}
	return ""
}

func isSSEPath(p string) bool {
	switch p {
	case "/api/logs/stream", "/api/exploration/activity/stream":
		return true
	}
	id := strings.TrimPrefix(p, "/api/side-questions/")
	if id == p || !strings.HasSuffix(id, "/events") {
		return false
	}
	id = strings.TrimSuffix(id, "/events")
	return id != "" && !strings.Contains(id, "/")
}

// requireAuth wraps h with JWT validation and injects the caller identity.
// /api/auth/* and /api/health are exempt.
func (s *Server) requireAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		// Windows 连接器的设备端路径只认设备 token 摘要，由 handler 自己验票；
		// 这里按精确路径豁免（不使用前缀），用户 JWT 不会被注入 viewer，
		// 也就无法借用 user 身份调用设备接口。owner 管理接口是 /api/agenthub/connectors/*。
		if strings.HasPrefix(p, "/api/auth/") || p == "/api/health" || p == "/api/platform/mcp" || p == "/mcp" || p == "/mcp/worker" || p == "/worker/model" {
			h.ServeHTTP(w, r)
			return
		}
		if isConnectorDevicePath(p) {
			h.ServeHTTP(w, r)
			return
		}
		tok := extractToken(r)
		if tok == "" {
			writeErr(w, 401, "未授权")
			return
		}
		claims, ok := parseJWT(tok, s.jwtKey)
		if !ok {
			writeErr(w, 401, "token 无效或已过期")
			return
		}
		// disabled 与角色变更必须在下一请求生效，而不是等 token 过期。
		role := claims.Role
		if s.m != nil && s.m.pg != nil {
			u, err := s.m.pg.GetUser(claims.UID)
			if err != nil || u == nil || u.Disabled {
				writeErr(w, 401, "账号不存在或已停用")
				return
			}
			role = u.Role
		}
		ctx := context.WithValue(r.Context(), ctxUserID, claims.UID)
		ctx = context.WithValue(ctx, ctxRole, role)
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ownerOnly 仅允许 owner 角色调用；已认证但非 owner 返回 403。
// 必须挂在 requireAuth 内层使用（路由级别），否则拿不到 viewer。
func (s *Server) ownerOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, ok := viewerFrom(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "未授权")
			return
		}
		if !v.isOwner() {
			writeErr(w, http.StatusForbidden, "仅管理员可执行此操作")
			return
		}
		h(w, r)
	}
}

// GET /api/auth/status — reports whether the admin password has been initialised.
// 读失败必须回 503 而不是 initialized:false：前端在 initialized:false 时会把用户
// 送到 /setup 去设置密码（login/page.tsx），把数据库故障包装成 200 等于把用户往
// 覆盖已有密码的路上推。
func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	if n, err := pg.CountUsers(); err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	} else if n > 0 {
		writeJSON(w, 200, map[string]any{"initialized": true})
		return
	}
	hash, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{"initialized": hash != ""})
}

// POST /api/auth/init — sets the password for the first time; rejected if already set.
// 多用户后它只在「一个用户都没有」时生效，首个账号即 owner。
func (s *Server) authInit(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	if n, err := pg.CountUsers(); err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	} else if n > 0 {
		writeErr(w, 403, "密码已设置")
		return
	}
	existing, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if existing != "" {
		writeErr(w, 403, "密码已设置")
		return
	}
	var req struct {
		Password string `json:"password"`
		Username string `json:"username"`
	}
	if err := decode(r, &req); err != nil || req.Password == "" {
		writeErr(w, 400, "密码不能为空")
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = db.LegacyAdminUsername
	}
	u, err := pg.CreateUser(db.User{
		Username: username, DisplayName: username, PassHash: string(hash), Role: db.RoleOwner,
	})
	if err != nil {
		writeErr(w, 403, err.Error())
		return
	}
	// 双写 auth.password_hash：旧 login 路径与 reset-password.sh 仍以它为来源。
	if err := pg.SetSetting(authPassKey, string(hash)); err != nil {
		log.Printf("[auth] 写回 auth.password_hash 失败: %v", err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		writeErr(w, 500, "token 生成失败")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "user": u})
}

// POST /api/auth/change-password — changes the caller's password. 本路由在
// /api/auth/* 下被 requireAuth 放过，所以这里自己验 token。
func (s *Server) authChangePassword(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	claims, ok := parseJWT(extractToken(r), s.jwtKey)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	u, err := pg.GetUser(claims.UID)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u == nil || u.Disabled {
		writeErr(w, 401, "账号不存在或已停用")
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.NewPassword == "" {
		writeErr(w, 400, "新密码不能为空")
		return
	}
	if msg := validatePassword(req.NewPassword); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	// 迁移而来的 owner 行可能没有 pass_hash（旧库只有 settings 键），回退到
	// settings 校验，避免老部署改不了密码。
	hash := u.PassHash
	if hash == "" {
		hash, _, err = pg.GetSetting(authPassKey)
		if err != nil {
			writeErr(w, 503, errDataSourceUnavailable)
			return
		}
	}
	if hash == "" {
		writeErr(w, 403, "密码未初始化，请先设置密码")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.OldPassword)); err != nil {
		writeErr(w, 401, "当前密码错误")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	newHashStr := string(newHash)
	if _, err := pg.UpdateUser(u.ID, db.UserPatch{PassHash: &newHashStr}); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	if u.Role == db.RoleOwner {
		if err := pg.SetSetting(authPassKey, newHashStr); err != nil {
			log.Printf("[auth] 同步 owner 哈希失败: %v", err)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/auth/login — validates username/password and returns a JWT.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = db.LegacyAdminUsername
	}
	u, err := pg.GetUserByUsername(username)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u != nil {
		if u.Disabled {
			writeErr(w, 401, "用户名或密码错误")
			return
		}
		hash := u.PassHash
		// 迁移来的 owner 行可能有空哈希，回退到 settings 键。
		if hash == "" && u.Role == db.RoleOwner {
			hash, _, _ = pg.GetSetting(authPassKey)
		}
		if hash == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
			writeErr(w, 401, "用户名或密码错误")
			return
		}
	} else {
		// 尚未迁移的旧部署：只有 settings 键、没有 users 行。按单管理员语义
		// 放行，并在首次成功登录时惰性建档为 owner。
		if username != db.LegacyAdminUsername {
			writeErr(w, 401, "用户名或密码错误")
			return
		}
		legacy, ok, err := pg.GetSetting(authPassKey)
		if err != nil {
			writeErr(w, 503, errDataSourceUnavailable)
			return
		}
		if !ok || legacy == "" {
			writeErr(w, 403, "密码未初始化，请先设置密码")
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(legacy), []byte(req.Password)); err != nil {
			writeErr(w, 401, "用户名或密码错误")
			return
		}
		u, err = pg.CreateUser(db.User{
			Username: db.LegacyAdminUsername, DisplayName: db.LegacyAdminUsername,
			PassHash: legacy, Role: db.RoleOwner,
		})
		if err != nil {
			writeErr(w, 500, "创建管理员账号失败: "+err.Error())
			return
		}
		log.Printf("[auth] 已由历史设置迁移首个 owner（id=%d）", u.ID)
	}
	if err := pg.TouchUserLogin(u.ID); err != nil {
		log.Printf("[auth] 更新登录时间失败: %v", err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		writeErr(w, 500, "token 生成失败")
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "user": u})
}

// GET /api/auth/me — 返回当前登录用户，前端用它渲染角色与偏好。
// 本路由在 /api/auth/* 下，requireAuth 会放过它（不会注入 viewer），所以这里
// 自己解析 token——与 change-password 同一套做法。
func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	claims, ok := parseJWT(extractToken(r), s.jwtKey)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	// pg 的通用 accessor 只检查 store；这里还需防止 nil manager。
	if s.m == nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	u, err := pg.GetUser(claims.UID)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if u == nil || u.Disabled {
		writeErr(w, 401, "账号不存在或已停用")
		return
	}
	writeJSON(w, 200, map[string]any{"user": u})
}
