package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/platform/credential"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
	"github.com/Chasingbro/ctftutor/platform/gateway"
	"github.com/Chasingbro/ctftutor/platform/spec"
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

// settingsDB 返回可用的设置存储；没有 Manager（自检的「未装配」态）时为 nil，
// 交给 platformSwitch 落到「开关关闭」而不是空指针。
func (s *Server) settingsDB() *db.DB {
	if s.m == nil {
		return nil
	}
	return s.m.pg
}

func (s *Server) platformEnabled() bool {
	return platformSwitch("CTF_PLATFORM_ENABLED", "platform.enabled", s.settingsDB())
}

func (s *Server) pullEnabled() bool {
	return platformSwitch("CTF_PLATFORM_PULL_ENABLED", "platform.pull_enabled", s.settingsDB())
}

func (s *Server) submitEnabled() bool {
	return platformSwitch("CTF_PLATFORM_SUBMIT_ENABLED", "platform.submit_enabled", s.settingsDB())
}

func (s *Server) inboundEnabled() bool {
	return platformSwitch("CTF_MCP_INBOUND_ENABLED", "mcp.inbound_enabled", s.settingsDB())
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
	// agenthub 连接与 CTF2 账号共用同一 master.key，任一方已有凭据就禁止静默重建。
	hubN, err := s.m.pg.AgentConnectionCount()
	if err != nil {
		s.platformBoxErr = err
		return nil, err
	}
	box, err := credential.LoadOrCreateBox(s.keyDir, n > 0 || hubN > 0)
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
// 兼容用户从平台页面整段粘贴的 "Bearer xxx" / 引号包裹形态。
func (s *Server) platformToken(a db.PlatformAccount) (string, error) {
	raw, err := s.platformTokenRaw(a)
	if err != nil {
		return "", err
	}
	return normalizeToken(raw), nil
}

// platformTokenRaw 返回凭据原文，不做 ctf2 的「首个空白截断」归一：Arena 的 PAT
// 需要另一套归一（剥掉全部空白），由调用方决定（见 normalizeArenaToken）。
func (s *Server) platformTokenRaw(a db.PlatformAccount) (string, error) {
	if strings.TrimSpace(a.CredentialEnc) != "" {
		creds, err := s.credsForAccount(a)
		if err != nil {
			return "", err
		}
		tok := strings.TrimSpace(creds["api_token"])
		if tok == "" {
			return "", errPlatformNoCredential
		}
		return tok, nil
	}
	ref := strings.TrimSpace(a.CredentialRef)
	switch {
	case strings.HasPrefix(ref, "env:"):
		return os.Getenv(strings.TrimPrefix(ref, "env:")), nil
	case strings.HasPrefix(ref, "file:"):
		b, err := os.ReadFile(strings.TrimPrefix(ref, "file:"))
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return "", errPlatformNoCredential
}

const credentialRefHint = "只支持 env:NAME 或 file:路径，凭据正文不入库"

// validateCredentialRefFormat 是凭据引用的通用安全层：只接受 env:NAME（变量名非空
// 且不含空白）与 file:路径（路径非空）。裸 PAT、未知 scheme、空引用目标一律拒绝——
// 字段叫 ref 并不阻止正文被原样落库，解析端再拒绝就太晚了。只看引用字符串本身，
// 不读取、不回显引用目标的内容。
func validateCredentialRefFormat(ref string) error {
	if name, ok := strings.CutPrefix(ref, "env:"); ok {
		switch {
		case name == "":
			return fmt.Errorf("env: 后缺少变量名（%s）", credentialRefHint)
		case strings.ContainsAny(name, " \t\r\n"):
			return fmt.Errorf("env: 变量名不能含空白（%s）", credentialRefHint)
		}
		return nil
	}
	if p, ok := strings.CutPrefix(ref, "file:"); ok {
		if p == "" {
			return fmt.Errorf("file: 后缺少路径（%s）", credentialRefHint)
		}
		return nil
	}
	return errors.New(credentialRefHint)
}

// validateArenaCredentialRef 在通用层之上追加 Arena 专属约束：file: 必须是当前运行
// 平台意义上的绝对路径（Windows 上 D:\ 与 D:/ 都算，POSIX 上以 / 开头）。
// ctf2 的解析器历来直接把后缀交给 os.ReadFile，相对路径可用，因此不施加这条限制。
func validateArenaCredentialRef(ref string) error {
	if err := validateCredentialRefFormat(ref); err != nil {
		return err
	}
	if p, ok := strings.CutPrefix(ref, "file:"); ok && !filepath.IsAbs(p) {
		return fmt.Errorf("file: 后必须是绝对路径（%s）", credentialRefHint)
	}
	return nil
}

// validateAccountCredentialRef 按适配器分派引用校验：Arena 走加严层，其余（ctf2）
// 只过通用安全层，保留其历史可用的 file: 形态。
func validateAccountCredentialRef(adapterKey, ref string) error {
	if adapterKey == arena.AdapterKey {
		return validateArenaCredentialRef(ref)
	}
	return validateCredentialRefFormat(ref)
}

// normalizeToken 兼容从平台页面整段粘贴的形态：
// "Bearer xxx" / "CTF2_AGENT_TOKEN: xxx" / 引号包裹 / 多余换行。
func normalizeToken(raw string) string {
	tok := strings.TrimSpace(raw)
	tok = strings.Trim(tok, `"'`)
	if len(tok) > 7 && strings.EqualFold(tok[:7], "Bearer ") {
		tok = strings.TrimSpace(tok[7:])
	}
	// 平台 token 固定以 ctf2_ 开头；整行粘贴时从该前缀截取到第一个空白。
	if i := strings.Index(tok, "ctf2_"); i > 0 {
		tok = tok[i:]
	}
	if fields := strings.Fields(tok); len(fields) > 0 {
		tok = fields[0]
	}
	return tok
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
	hc, err := s.vpnClientForAccount(accountID)
	if err != nil {
		return nil, a, err
	}
	c := ctf2.New(s.platformBaseURL(), tok, hc)
	if a.IdentityKind == "pat" {
		c = c.AsPAT()
	}
	return c, a, nil
}

type platformRunRecorder struct{ pg *db.DB }

func (r platformRunRecorder) RecordRun(_ context.Context, rec gateway.RunRecord) {
	// 远端 code 可被恶意构造（回显 token/查询串），落库前必须收敛到白名单。
	code := rec.ErrorCode
	if strings.TrimSpace(code) != "" {
		code = normalizePlatformErrorCode(code, rec.HTTPStatus)
	}
	_ = r.pg.InsertPlatformRun(rec.AccountID, rec.Operation, rec.HTTPStatus, code, rec.Retryable, rec.RetryAfterMs, rec.ElapsedMs)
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

// validateAccountBaseURL 校验账号级地址覆盖（R5）：不得夹带 userinfo/query/fragment；
// scheme、主机形态与私网/回环策略交给 spec.ValidateBaseURL。
func validateAccountBaseURL(raw string, allowLocal bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		// 固定文案：url.Parse 的错误会回显原始串（可能夹带 token/查询串）。
		return errors.New("base_url 格式无效")
	}
	if u.User != nil {
		return errors.New("地址不得包含用户名密码等用户信息")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return errors.New("地址不得包含查询参数")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return errors.New("地址不得包含 fragment")
	}
	return spec.ValidateBaseURL(raw, allowLocal)
}

// checkCredentialFields 校验整套凭据：无条件必填字段 + 命中当前认证器的条件必填字段。
// required_when 记录认证 mode 名（如 cookie-csrf / signed-query），族名前缀
// （cookie → cookie-csrf）算命中；其余条件不适用、漏填留给认证器使用时报错，
// 不把 required_when 当「永远可省略」；secret=false 的字段（签名 key）同样必填。
func checkCredentialFields(sp *spec.Spec, creds map[string]string) error {
	for _, f := range sp.Auth.CredentialFields {
		if f.RequiredWhen != "" && sp.Auth.Mode != f.RequiredWhen && !strings.HasPrefix(sp.Auth.Mode, f.RequiredWhen+"-") {
			continue
		}
		if strings.TrimSpace(creds[f.Name]) == "" {
			return fmt.Errorf("缺少凭据字段: %s", f.Name)
		}
	}
	// 认证器实际消费的字段：ApplyAuth/SignParams 在请求构造期仍会 pick 它们，
	// 即便 required_when 未命中也不能省；否则连接期才失败，等于放行了残缺凭据。
	for _, name := range authRequiredCredNames(sp.Auth) {
		if strings.TrimSpace(creds[name]) == "" {
			return fmt.Errorf("缺少凭据字段: %s", name)
		}
	}
	return nil
}

// authRequiredCredNames 按认证 mode 返回 ApplyAuth/SignParams 必用的字段名，
// 与 platform/spec/auth.go 的实现保持一致（bearer 取首个 secret 字段）。
func authRequiredCredNames(a spec.Auth) []string {
	switch a.Mode {
	case "bearer", "token-prefix", "custom-header":
		if f, err := spec.BearerField(a); err == nil {
			return []string{f.Name}
		}
		return nil
	case "cookie-csrf":
		return []string{"cookie", "csrf_token"}
	case "signed-query":
		return []string{"key", "secret"}
	}
	return nil
}

// tokenAsCredentialMap 把非 ctf2 的单个 token 落到多字段凭据模型：适配器只有一个
// 凭据字段时映射到该字段名（如 nssctf-arena 的 agent_token），多字段适配器直接用
// token 会缺其余必填字段，必须在持久化前拒绝而不是让 token 绕过 spec 校验。
func tokenAsCredentialMap(sp *spec.Spec, token string) (map[string]string, error) {
	if len(sp.Auth.CredentialFields) != 1 {
		return nil, errors.New("该适配器需要多字段凭据，请改用 credentials 提供完整集合")
	}
	return map[string]string{sp.Auth.CredentialFields[0].Name: token}, nil
}

// adapterForAccount 解析账号所属适配器行：优先 adapter_id，存量行按 platform key 兜底。
func (s *Server) adapterForAccount(a db.PlatformAccount) (db.PlatformAdapter, error) {
	if a.AdapterID > 0 {
		return s.m.pg.PlatformAdapterByID(a.AdapterID)
	}
	return s.m.pg.PlatformAdapterByKey(s.adapterKeyFor(a))
}

// effectiveBaseURLFor 解析有效出站地址（KTD1）：账号覆盖 → 模板地址 → 空。
func effectiveBaseURLFor(a db.PlatformAccount, specBaseURL string) string {
	if u := strings.TrimSpace(a.BaseURL); u != "" {
		return u
	}
	return specBaseURL
}

func specBaseURLFor(ad db.PlatformAdapter) string {
	sp, err := spec.Parse(ad.Spec)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(sp.BaseURL)
}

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
	// 模板地址按 (adapter_id, platform) 缓存：列表查询已带 adapter_id / configured /
	// credential_source，避免逐行 PlatformAccountByID 的 N+1 回表。
	specBaseCache := map[string]string{}
	specBaseFor := func(row db.PlatformAccountRow) string {
		ck := strconv.FormatInt(row.AdapterID, 10) + "|" + row.Platform
		if v, ok := specBaseCache[ck]; ok {
			return v
		}
		base := ""
		if ad, aerr := s.adapterForAccount(db.PlatformAccount{AdapterID: row.AdapterID, Platform: row.Platform}); aerr == nil {
			base = specBaseURLFor(ad)
		}
		specBaseCache[ck] = base
		return base
	}
	out := make([]map[string]any, 0, len(list))
	for _, row := range list {
		baseURL := strings.TrimSpace(row.BaseURL)
		effective := baseURL
		if effective == "" {
			switch row.Platform {
			case "ctf2", "":
				// ctf2 的模板地址不在 spec 里，实际出站地址是 platformBaseURL()。
				effective = s.platformBaseURL()
			case arena.AdapterKey:
				// arena 同样没有 spec 适配器行，模板地址就是它自己的线上基址。
				effective = arena.DefaultBaseURL
			default:
				effective = specBaseFor(row)
			}
		}
		out = append(out, map[string]any{
			"id": row.ID, "label": row.Label, "platform": row.Platform, "adapter_id": row.AdapterID,
			"identity_kind": row.IdentityKind, "status": row.Status, "last_error_code": row.LastErrorCode,
			"configured": row.Configured,
			"base_url":   baseURL, "effective_base_url": effective,
			"credential_source": row.CredentialSource,
		})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

// pgCreatePlatformAccount 凭据单一来源（KTD3）：token / credentials / credential_ref
// 至多一种；credential_ref 仅 ctf2（KTD5）；地址覆盖仅 spec 适配器（KTD1/KTD2）。
func (s *Server) pgCreatePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Label         string            `json:"label"`
		AdapterKey    string            `json:"adapter_key"`
		IdentityKind  string            `json:"identity_kind"`
		BaseURL       string            `json:"base_url"`
		Token         string            `json:"token"`
		Credentials   map[string]string `json:"credentials"`
		CredentialRef string            `json:"credential_ref"`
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
	if req.AdapterKey == "" {
		req.AdapterKey = "ctf2"
	}
	if req.IdentityKind == "" {
		req.IdentityKind = "agent"
	}
	switch req.IdentityKind {
	case "agent", "pat", "api_token", "cookie", "signed_key":
	default:
		writeErr(w, 400, "identity_kind 不支持: "+req.IdentityKind)
		return
	}
	var ad db.PlatformAdapter
	var err error
	if req.AdapterKey != arena.AdapterKey {
		ad, err = s.m.pg.PlatformAdapterByKey(req.AdapterKey)
		if err != nil {
			writeErr(w, 422, "未知适配器: "+req.AdapterKey)
			return
		}
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL != "" {
		if req.AdapterKey == "ctf2" {
			writeErr(w, 422, "ctf2 账号不支持账号级地址覆盖")
			return
		}
		if err := validateAccountBaseURL(baseURL, platformAllowLocalBase()); err != nil {
			writeErr(w, 422, "base_url 不合法: "+err.Error())
			return
		}
	}
	token := strings.TrimSpace(req.Token)
	ref := strings.TrimSpace(req.CredentialRef)
	// Arena 的 PAT 只走 credential_ref（file:/env:），凭据正文不入库；token/credentials
	// 入口在这里显式拒绝，而不是让空 spec 报「适配器配置无效」。
	if req.AdapterKey == arena.AdapterKey && (token != "" || len(req.Credentials) > 0) {
		writeErr(w, 422, "arena 账号请用 credential_ref 提供 PAT（如 env:ARENA_PAT 或 file:/abs/path）")
		return
	}
	sources := 0
	if token != "" {
		sources++
	}
	if len(req.Credentials) > 0 {
		sources++
	}
	if ref != "" {
		sources++
	}
	if sources > 1 {
		writeErr(w, 422, "token、credentials 与 credential_ref 只能提供一个")
		return
	}
	enc := ""
	switch {
	case ref != "":
		if !refCredentialAllowed(req.AdapterKey) {
			writeErr(w, 422, "仅 ctf2/arena 账号支持凭据引用，其他平台请直接粘贴凭据")
			return
		}
		if err := validateAccountCredentialRef(req.AdapterKey, ref); err != nil {
			writeErr(w, 422, "credential_ref 不合法: "+err.Error())
			return
		}
	case token != "":
		if req.AdapterKey == "ctf2" {
			// ctf2 保留单 token 入口：密文解出来就是 token 本体（D2 既有格式）。
			box, err := s.platformBox()
			if err != nil {
				writeErr(w, 500, "凭据加密失败: "+err.Error())
				return
			}
			if enc, err = box.Encrypt(token); err != nil {
				writeErr(w, 500, "凭据加密失败: "+err.Error())
				return
			}
			break
		}
		// 非 ctf2 的 token 不能绕过 spec：单字段适配器按字段名落成多字段凭据，
		// 多字段适配器直接拒绝，避免缺字段却拿 token 蒙混过关。
		sp, perr := spec.Parse(ad.Spec)
		if perr != nil {
			writeErr(w, 422, "适配器配置无效，无法校验凭据")
			return
		}
		mapped, merr := tokenAsCredentialMap(sp, token)
		if merr != nil {
			writeErr(w, 422, merr.Error())
			return
		}
		if err := checkCredentialFields(sp, mapped); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
		if enc, err = s.encodeCredentials(mapped); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
	case len(req.Credentials) > 0:
		// 存量单 token 入口之外的多字段凭据：必填集合由 spec 校验，缺字段在持久化前拒绝。
		sp, perr := spec.Parse(ad.Spec)
		if perr != nil {
			writeErr(w, 422, "适配器配置无效，无法校验凭据")
			return
		}
		if err := checkCredentialFields(sp, req.Credentials); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
		if enc, err = s.encodeCredentials(req.Credentials); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
	default:
		writeErr(w, 400, "token、credentials 与 credential_ref 至少提供一个")
		return
	}
	v, _ := viewerFrom(r)
	// arena 没有 platform_adapters 行，platform 列必须显式给（否则反查落到 ctf2 兜底，
	// 出站客户端分派会把 Arena 端点当 spec 适配器处理）。
	platformKey := ""
	if req.AdapterKey == arena.AdapterKey {
		platformKey = arena.AdapterKey
	}
	id, err := s.m.pg.CreatePlatformAccountFor(platformKey, req.Label, req.IdentityKind, enc, ref, baseURL, ad.ID, v.ID)
	if err != nil {
		writeErr(w, 400, "创建失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "adapter_key": req.AdapterKey, "configured": true})
}

// refCredentialAllowed：允许用 credential_ref（file:/env:）提供凭据的适配器。
// 这两类账号的凭据正文不落库；spec 适配器仍要求直接粘贴字段集合。
func refCredentialAllowed(key string) bool {
	return key == "ctf2" || key == arena.AdapterKey
}

type accountLinkedTask struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Mode   string `json:"mode"`
}

// listTasksLinkedToPlatformAccount 查出绑定到该平台账号的全部本地任务（含平台拉题与无人评测任务）。
func (s *Server) listTasksLinkedToPlatformAccount(accountID int64) ([]accountLinkedTask, error) {
	rows, err := s.m.pg.Query(`
		SELECT DISTINCT t.id, COALESCE(t.name, ''), COALESCE(t.status, ''), COALESCE(t.mode, '')
		FROM tasks t
		WHERE t.id IN (
			SELECT local_task_id FROM platform_challenges WHERE account_id=$1 AND local_task_id > 0
			UNION
			SELECT t2.id FROM tasks t2
			WHERE COALESCE(t2.challenge_card->'benchmark'->>'enabled', '') = 'true'
			  AND (
				(CASE WHEN (t2.challenge_card->'benchmark'->>'account_id') ~ '^[0-9]+$'
				      THEN (t2.challenge_card->'benchmark'->>'account_id')::bigint ELSE 0 END) = $1
				OR (CASE WHEN (t2.challenge_card->'benchmark'->>'vpn_connection_id') ~ '^[0-9]+$'
				         THEN (t2.challenge_card->'benchmark'->>'vpn_connection_id')::bigint ELSE 0 END)
				   IN (SELECT id FROM vpn_connections WHERE account_id=$1)
			  )
		)
		ORDER BY t.id DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []accountLinkedTask{}
	for rows.Next() {
		var item accountLinkedTask
		if err := rows.Scan(&item.ID, &item.Name, &item.Status, &item.Mode); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// deleteTaskInternal 在服务端内部安全删除单个任务（复刻 pgDeleteTask 的静默等待与清理顺序）。
func (s *Server) deleteTaskInternal(ctx context.Context, taskID int64) error {
	id := strconv.FormatInt(taskID, 10)
	if !s.beginTaskDelete(id) {
		return fmt.Errorf("任务 #%d 正在删除中", taskID)
	}
	deleted := false
	defer func() {
		if !deleted {
			s.abortTaskDelete(id)
		}
	}()
	s.cancelTaskChat(id, agent.AbortTaskDeleted)
	drainCtx, cancelDrain := context.WithTimeout(ctx, taskDeleteDrainTimeout)
	defer cancelDrain()
	if err := s.waitTaskQuiescent(drainCtx, id); err != nil {
		return fmt.Errorf("任务 #%d 仍有运行中的 Agent，无法删除", taskID)
	}
	if err := s.drainTaskSideQuestions(drainCtx, id); err != nil {
		return fmt.Errorf("任务 #%d 侧边提问排空失败: %w", taskID, err)
	}
	_, err := s.m.DeleteTask(id, DeleteTaskOptions{})
	if err != nil {
		var committed *taskDeleteCommittedError
		if !errors.As(err, &committed) {
			return err
		}
	}
	s.engine.StopTask(id)
	s.taskAgentMu.Lock()
	delete(s.taskAgents, id)
	s.taskAgentMu.Unlock()
	go cleanupBenchmarkWorkerContainer(taskID)
	deleted = true
	return nil
}

// GET /api/platform/accounts/{id}/delete-preview — 删除账号前预览关联任务、账本与 VPN 数量。
func (s *Server) pgPreviewDeletePlatformAccount(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	if _, err := s.m.pg.PlatformAccountByID(id); err != nil {
		writeErr(w, 404, "账号不存在")
		return
	}
	tasks, err := s.listTasksLinkedToPlatformAccount(id)
	if err != nil {
		writeErr(w, 500, "查询关联任务失败: "+err.Error())
		return
	}
	chalCount, err := s.m.pg.CountPlatformChallengesByAccount(id)
	if err != nil {
		writeErr(w, 500, "查询题目账本失败: "+err.Error())
		return
	}
	hasVPN := false
	if vc, verr := s.m.pg.VPNConnectionByAccount(id); verr == nil && vc.ID > 0 {
		hasVPN = true
	}
	writeJSON(w, 200, map[string]any{
		"account_id":      id,
		"tasks":           tasks,
		"challenge_count": chalCount,
		"has_vpn":         hasVPN,
	})
}

// pgDeletePlatformAccount 删账号；默认账本非空时拒绝（兼容既有合同），
// 显式传 ?delete_tasks=true 时顺带清理关联任务、题目账本与 VPN sidecar 容器。
func (s *Server) pgDeletePlatformAccount(w http.ResponseWriter, r *http.Request) {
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
	if _, err := s.m.pg.PlatformAccountByID(id); err != nil {
		writeErr(w, 404, "账号不存在")
		return
	}
	deleteTasks := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("delete_tasks")), "true")
	if !deleteTasks && r.Body != nil {
		var body struct {
			DeleteTasks bool `json:"delete_tasks"`
		}
		if json.NewDecoder(r.Body).Decode(&body) == nil && body.DeleteTasks {
			deleteTasks = true
		}
	}

	deletedTasks := 0
	if deleteTasks {
		// 先停止并移除该账号绑定的 VPN sidecar（若有），避免残留运行中容器。
		if vc, verr := s.m.pg.VPNConnectionByAccount(id); verr == nil && vc.ID > 0 {
			_ = s.vpnSup().Stop(r.Context(), vc)
			_ = s.vpnSup().removeVPNConfigDir(vc.ID)
		}
		linked, lerr := s.listTasksLinkedToPlatformAccount(id)
		if lerr != nil {
			writeErr(w, 500, "查询关联任务失败: "+lerr.Error())
			return
		}
		for _, t := range linked {
			if err := s.deleteTaskInternal(r.Context(), t.ID); err != nil {
				writeErr(w, 409, "清理关联任务失败: "+err.Error())
				return
			}
			deletedTasks++
		}
		if _, err := s.m.pg.Exec(`DELETE FROM platform_challenges WHERE account_id=$1`, id); err != nil {
			writeErr(w, 500, "清理题目账本失败: "+err.Error())
			return
		}
	} else {
		n, err := s.m.pg.CountPlatformChallengesByAccount(id)
		if err != nil {
			writeErr(w, 500, "检查账本失败: "+err.Error())
			return
		}
		if n > 0 {
			writeErr(w, 409, "该账号下仍有 "+strconv.Itoa(n)+" 条题目账本记录，请先处理后再删账号")
			return
		}
	}
	if err := s.m.pg.DeletePlatformAccount(id); err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	// 事件枚举暂无 account_deleted：用 account_disabled + detail 标明是删除。
	auditDetail, _ := json.Marshal(map[string]any{"deleted": true, "deleted_tasks": deletedTasks})
	_ = s.m.pg.InsertPlatformAudit("account_disabled", v.ID, "account", id, string(auditDetail))
	writeJSON(w, 200, map[string]any{"ok": true, "deleted_tasks": deletedTasks})
}

// pgUpdatePlatformAccount 实施显式整套替换（KTD2/KTD3）：
// base_url 缺省=不变、空串=清除、非空=设置；有效地址变更必须 confirm_address_change
// 且同一请求重新提供完整凭据；所有校验通过后才做唯一一次持久化写入。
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
		Label                string            `json:"label"`
		IdentityKind         string            `json:"identity_kind"`
		BaseURL              *string           `json:"base_url"`
		ConfirmAddressChange bool              `json:"confirm_address_change"`
		Token                string            `json:"token"`
		Credentials          map[string]string `json:"credentials"`
		CredentialRef        string            `json:"credential_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	key := s.adapterKeyFor(old)
	label, kind := old.Label, old.IdentityKind
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	if req.IdentityKind != "" {
		switch req.IdentityKind {
		case "agent", "pat", "api_token", "cookie", "signed_key":
			kind = req.IdentityKind
		default:
			writeErr(w, 400, "identity_kind 不支持: "+req.IdentityKind)
			return
		}
	}
	baseURL := old.BaseURL
	if req.BaseURL != nil {
		trimmed := strings.TrimSpace(*req.BaseURL)
		if key == "ctf2" && trimmed != "" {
			writeErr(w, 422, "ctf2 账号不支持账号级地址覆盖")
			return
		}
		if trimmed != "" {
			if err := validateAccountBaseURL(trimmed, platformAllowLocalBase()); err != nil {
				writeErr(w, 422, "base_url 不合法: "+err.Error())
				return
			}
		}
		baseURL = trimmed
	}
	// 凭据单一来源（KTD3）：一次请求至多一种非空来源，冲突返回字段错误。
	token := strings.TrimSpace(req.Token)
	requestedRef := strings.TrimSpace(req.CredentialRef)
	creds := req.Credentials
	sources := 0
	if token != "" {
		sources++
	}
	if len(creds) > 0 {
		sources++
	}
	if requestedRef != "" {
		sources++
	}
	if sources > 1 {
		writeErr(w, 422, "token、credentials 与 credential_ref 只能提供一个")
		return
	}
	// 仅在显式替换凭据时改写来源；缺省（改名等）必须原样保留既有
	// credential_enc/ref，否则 ref 账号改个名字就会把 credential_ref 清空。
	enc := old.CredentialEnc
	ref := old.CredentialRef
	ad, adErr := s.adapterForAccount(old)
	if key == arena.AdapterKey && (token != "" || len(creds) > 0) {
		writeErr(w, 422, "arena 账号请用 credential_ref 提供 PAT（如 env:ARENA_PAT 或 file:/abs/path）")
		return
	}
	switch {
	case token != "":
		if key == "ctf2" {
			// 存量单 token 入口：密文解出来就是 token 本体，D2 的既有账号与测试依赖这个格式。
			box, berr := s.platformBox()
			if berr != nil {
				writeErr(w, 500, "凭据加密失败: "+berr.Error())
				return
			}
			if enc, berr = box.Encrypt(token); berr != nil {
				writeErr(w, 500, "凭据加密失败: "+berr.Error())
				return
			}
			ref = ""
			break
		}
		// 非 ctf2 的 token 不能绕过 spec：单字段映射到字段名，多字段拒绝。
		if adErr != nil {
			writeErr(w, 422, "账号所属适配器不可用，无法校验凭据")
			return
		}
		sp, perr := spec.Parse(ad.Spec)
		if perr != nil {
			writeErr(w, 422, "适配器配置无效，无法校验凭据")
			return
		}
		mapped, merr := tokenAsCredentialMap(sp, token)
		if merr != nil {
			writeErr(w, 422, merr.Error())
			return
		}
		if err := checkCredentialFields(sp, mapped); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
		if enc, err = s.encodeCredentials(mapped); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		ref = ""
	case len(creds) > 0:
		// 整体替换前按账号所属适配器校验必填集合，失败不触碰旧凭据。
		if adErr != nil {
			writeErr(w, 422, "账号所属适配器不可用，无法校验凭据")
			return
		}
		sp, perr := spec.Parse(ad.Spec)
		if perr != nil {
			writeErr(w, 422, "适配器配置无效，无法校验凭据")
			return
		}
		if err := checkCredentialFields(sp, creds); err != nil {
			writeErr(w, 422, err.Error())
			return
		}
		if enc, err = s.encodeCredentials(creds); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		ref = ""
	case requestedRef != "":
		if !refCredentialAllowed(key) {
			writeErr(w, 422, "仅 ctf2/arena 账号支持凭据引用，其他平台请直接粘贴凭据")
			return
		}
		if err := validateAccountCredentialRef(key, requestedRef); err != nil {
			writeErr(w, 422, "credential_ref 不合法: "+err.Error())
			return
		}
		ref = requestedRef
		enc = ""
	}
	// 有效地址变更与凭据重输绑定（KTD2）：体检等测试入口不允许临时换址，
	// 所以这里必须显式确认 + 完整凭据，旧凭据不会发往新目标。
	specBase := ""
	if adErr == nil {
		specBase = specBaseURLFor(ad)
	}
	proposed := old
	proposed.BaseURL = baseURL
	addressChanged := effectiveBaseURLFor(old, specBase) != effectiveBaseURLFor(proposed, specBase)
	if addressChanged {
		if !req.ConfirmAddressChange {
			writeErr(w, 422, "修改有效地址需要同时确认（confirm_address_change）并重新提供完整凭据")
			return
		}
		if sources == 0 {
			writeErr(w, 422, "修改有效地址必须在同一请求中重新提供完整凭据")
			return
		}
	}
	// 凭据/身份/地址变更与状态重置在同一次写入完成，失败不留半程态；
	// disabled 是明确的管理结果，编辑或换凭据不能偷偷启用（R9）。
	status, errCode := old.Status, old.LastErrorCode
	if enc != old.CredentialEnc || ref != old.CredentialRef || kind != old.IdentityKind || addressChanged {
		errCode = ""
		if status != "disabled" {
			status = "unverified"
		}
	}
	if err := s.m.pg.UpdatePlatformAccount(id, label, kind, baseURL, enc, ref, status, errCode); err != nil {
		writeErr(w, 400, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "ok": true})
}

// pgTestPlatformAccount 探活：ctf2 保留 agent/pat 的只读检查；spec 适配器统一走
// DryRun（只打只读能力）。探活不接受临时 base_url——凭据只能发往账号保存的目标。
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
	if !rejectTestBaseURLOverride(w, r) {
		return
	}
	acct, err := s.m.pg.PlatformAccountByID(id)
	if err != nil {
		writeErr(w, 404, "账号不存在")
		return
	}
	// disabled 是明确的管理结果：探活既不改状态，也不越过禁用去出站（R9）。
	if acct.Status == "disabled" {
		writeErr(w, 409, "账号已禁用，不能探活")
		return
	}
	if s.adapterKeyFor(acct) == "ctf2" {
		s.testCTF2PlatformAccount(w, r, acct)
		return
	}
	s.testSpecPlatformAccount(w, r, acct)
}

// rejectTestBaseURLOverride 只允许空请求体；临时换址等于把解密后的凭据
// 送往调用方指定的主机，必须拒绝（KTD2）。
func rejectTestBaseURLOverride(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	var req struct {
		BaseURL *string `json:"base_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		writeErr(w, 400, "请求格式错误")
		return false
	}
	if req.BaseURL != nil && strings.TrimSpace(*req.BaseURL) != "" {
		writeErr(w, 422, "探活不接受临时 base_url 覆盖，请使用账号保存的地址")
		return false
	}
	return true
}

// testCTF2PlatformAccount 的 agent 走 agent/me；pat 走 profile + practice 列表
// （PAT 拿不到 Agent 专属字段，快照允许为空——R1-F14）。其他身份类型直接拒绝，
// 不伪造成功。
func (s *Server) testCTF2PlatformAccount(w http.ResponseWriter, r *http.Request, acct db.PlatformAccount) {
	if acct.IdentityKind != "agent" && acct.IdentityKind != "pat" {
		writeErr(w, 422, "ctf2 不支持的身份类型: "+acct.IdentityKind)
		return
	}
	id := acct.ID
	client, _, err := s.platformClient(id)
	if err != nil {
		code := sanitizePlatformErrorCode(platformErrCode(err))
		s.savePlatformTestResult(w, id, "error", code, "{}", nil, nil, nil)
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
			s.savePlatformTestResult(w, id, "error", sanitizePlatformErrorCode(platformErrCode(err)), "{}", nil, nil, nil)
			return
		}
		scopes, tools = me.Scopes, me.AllowedTools
		if b, err := json.Marshal(me.Quotas); err == nil {
			quota = string(b)
		}
	case "pat":
		// PAT 探活 = profile + practice 列表，两步任一失败即 error。
		if err := gw.Do(ctx, id, "user_get_profile", func() error { return client.UserProfile(ctx) }); err != nil {
			s.savePlatformTestResult(w, id, "error", sanitizePlatformErrorCode(platformErrCode(err)), "{}", nil, nil, nil)
			return
		}
		if err := gw.Do(ctx, id, "user_get_practice_list", func() error {
			_, e := client.PracticeList(ctx, 1, "")
			return e
		}); err != nil {
			s.savePlatformTestResult(w, id, "error", sanitizePlatformErrorCode(platformErrCode(err)), "{}", nil, nil, nil)
			return
		}
	}
	s.savePlatformTestResult(w, id, "ok", "", quota, scopes, tools, nil)
}

// testSpecPlatformAccount 只调用 DryRun：不发写请求、不提交 flag，也不改适配器状态。
func (s *Server) testSpecPlatformAccount(w http.ResponseWriter, r *http.Request, acct db.PlatformAccount) {
	cli, _, err := s.platformClientFor(acct.ID)
	if err != nil {
		code := sanitizePlatformErrorCode(platformErrCode(err))
		if errors.Is(err, errVPNNotRunning) {
			code = "vpn_not_running"
		}
		s.savePlatformTestResult(w, acct.ID, "error", code, "{}", nil, nil, nil)
		return
	}
	rep, err := cli.DryRun(r.Context())
	if err != nil {
		s.savePlatformTestResult(w, acct.ID, "error", sanitizePlatformErrorCode(platformErrCode(err)), "{}", nil, nil, nil)
		return
	}
	code, unverifiable := platformProbeFailureCode(rep)
	if unverifiable {
		s.savePlatformTestResult(w, acct.ID, "error", "unverifiable", "{}", nil, nil,
			map[string]any{"unverifiable": true})
		return
	}
	if code != "" {
		s.savePlatformTestResult(w, acct.ID, "error", code, "{}", nil, nil, nil)
		return
	}
	s.savePlatformTestResult(w, acct.ID, "ok", "", "{}", nil, nil, nil)
}

// platformProbeFailureCode 把 DryRun 结果归一成错误码；ok 返回空串。
// 只读能力缺失或声明了写方法时统一 unverifiable——不能拿「没发请求」当成功。
func platformProbeFailureCode(rep platform.ProbeReport) (string, bool) {
	if len(rep.Steps) == 0 {
		return "unverifiable", true
	}
	for _, st := range rep.Steps {
		if strings.Contains(st.Err, "写方法") {
			return "unverifiable", true
		}
	}
	if rep.OK {
		return "", false
	}
	step := rep.Steps[0]
	for _, st := range rep.Steps {
		if st.Err != "" {
			step = st
			break
		}
	}
	switch {
	case step.HTTPStatus >= 400:
		return "http_" + strconv.Itoa(step.HTTPStatus), false
	case step.HTTPStatus == 0:
		return "transport_error", false
	default:
		return "mapping_error", false
	}
}

// sanitizePlatformErrorCode 限制错误码字符集与长度：平台返回的 code 可能被恶意回显，
// 不能原样写进响应或 last_error_code。
func sanitizePlatformErrorCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return "unknown_error"
	}
	var b strings.Builder
	for _, r := range code {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown_error"
	}
	return b.String()
}

// platformProbeSummary 只按归一后的错误码给固定文案，绝不回显原始错误、URL 或响应片段。
func platformProbeSummary(code string) string {
	switch {
	case code == "unverifiable":
		return "该平台暂无只读验证能力，无法验证"
	case code == "vpn_not_running":
		return "VPN 连接未运行，未发起直连；请先启动连接或解除账号绑定"
	case code == "transport_error":
		return "连接失败或超时，请检查平台地址与网络"
	case code == "mapping_error":
		return "平台响应无法解析，请检查适配器配置"
	case strings.HasPrefix(code, "http_401"), code == "credential_invalid":
		return "认证失败（HTTP 401），请检查凭据"
	case strings.HasPrefix(code, "http_403"):
		return "无访问权限（HTTP 403）"
	case strings.HasPrefix(code, "http_404"):
		return "接口不存在（HTTP 404），请检查适配器地址"
	case strings.HasPrefix(code, "http_429"):
		return "请求过于频繁（HTTP 429），请稍后重试"
	case strings.HasPrefix(code, "http_5"):
		return "平台服务异常（" + code + "）"
	default:
		return "探活失败，请检查凭据与适配器配置"
	}
}

// savePlatformTestResult 写入目标账号的状态与错误码，并返回脱敏结果。
func (s *Server) savePlatformTestResult(w http.ResponseWriter, id int64, status, code, quota string,
	scopes, tools []string, extra map[string]any) {
	if err := s.m.pg.SetPlatformAccountCheck(id, status, scopes, tools, quota, code); err != nil {
		writeErr(w, 500, "保存探活结果失败: "+err.Error())
		return
	}
	summary := "探活通过：只读接口可访问"
	if status != "ok" {
		summary = platformProbeSummary(code)
	}
	out := map[string]any{"status": status, "error_code": code, "summary": summary}
	for k, v := range extra {
		out[k] = v
	}
	if len(scopes) > 0 {
		out["scopes"] = scopes
	}
	if len(tools) > 0 {
		out["allowed_tools"] = tools
	}
	writeJSON(w, 200, out)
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
		return normalizePlatformErrorCode(ae.Code, ae.HTTPStatus)
	}
	// spec.Client 的错误实现 gateway.StatusError：不认它，401/429 会退化成 transport_error。
	var se gateway.StatusError
	if errors.As(err, &se) {
		return normalizePlatformErrorCode(se.ErrCode(), se.HTTPStatus())
	}
	return "transport_error"
}

// platformErrorCodeAllowlist 是唯一允许落库/回传的错误码集合：远端 code 字段可能
// 被恶意构造，先归一到本表；未收录的码按 HTTP 状态兜底为 http_<status>。
var platformErrorCodeAllowlist = map[string]bool{
	"unauthorized":       true,
	"forbidden":          true,
	"not_found":          true,
	"rate_limited":       true,
	"timeout":            true,
	"network_error":      true,
	"vpn_not_running":    true,
	"unverifiable":       true,
	"mapping_error":      true,
	"transport_error":    true,
	"probe_failed":       true,
	"token_expired":      true,
	"invalid_token":      true,
	"credential_invalid": true, // spec.Client 内部 401/403 归一
	"platform_rejected":  true, // spec.Client 内部 ok_path 判定为否
	"platform_error":     true,
	"unknown":            true,
}

func isAllowlistedHTTPErrorCode(code string) bool {
	if !strings.HasPrefix(code, "http_") {
		return false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(code, "http_"))
	return err == nil && n >= 400 && n <= 599
}

// normalizePlatformErrorCode 把任意来源的错误码收敛到固定白名单并统一小写：
// 未收录的远端 code 按 HTTP 状态映射为 http_<status>，否则归为 unknown。
// 原始 code 永不写入响应、last_error_code 或 platform_runs.error_code。
func normalizePlatformErrorCode(code string, httpStatus int) string {
	c := strings.ToLower(strings.TrimSpace(code))
	if isAllowlistedHTTPErrorCode(c) || platformErrorCodeAllowlist[c] {
		return c
	}
	if httpStatus >= 400 && httpStatus <= 599 {
		return "http_" + strconv.Itoa(httpStatus)
	}
	return "unknown"
}

// ---------- 拉题与对齐预览（spec §7.2） ----------

func (s *Server) pgPlatformPracticeList(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	if !s.pullEnabled() {
		writeErr(w, 503, "拉题功能未启用")
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	cli, _, err := s.platformClientFor(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 100)
	if limit < 1 || limit > 100 {
		limit = 100
	}
	var cols []platform.Collection
	if err := s.withPlatformGateway(r.Context(), id, "user_get_practice_list", cli, func() error {
		var e error
		cols, e = cli.ListCollections(r.Context(), limit, r.URL.Query().Get("search"))
		return e
	}); err != nil {
		writeErr(w, 502, "拉取练习场失败: "+platformErrCode(err))
		return
	}
	writeJSON(w, 200, map[string]any{"items": cols, "total": len(cols)})
}

func (s *Server) pgPlatformChallengeList(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	if !s.pullEnabled() {
		writeErr(w, 503, "拉题功能未启用")
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "账号 id 无效")
		return
	}
	ground := r.PathValue("ground")
	cli, acct, err := s.platformClientFor(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Arena 的题单挂在比赛下：缺 ground 拼出来的路径打不到平台端点，
	// 直接按参数错误回，而不是让平台 404 变成 502。
	if s.adapterKeyFor(acct) == arena.AdapterKey && strings.TrimSpace(ground) == "" {
		writeErr(w, 400, "arena 需要提供比赛 id（ground）")
		return
	}
	q := r.URL.Query()
	limit := atoiDefault(q.Get("limit"), 100)
	if limit < 1 || limit > 100 {
		limit = 100
	}
	cq := platform.ChallengeQuery{
		Page: atoiDefault(q.Get("page"), 1), Limit: limit,
		UnsolvedOnly: q.Get("unsolved_only") == "true" || q.Get("unsolved_only") == "1",
		Category:     q.Get("category"), Difficulty: q.Get("difficulty"),
		Search: q.Get("search"),
	}
	var page platform.ChallengePage
	if err := s.withPlatformGateway(r.Context(), id, "user_get_practice_challenges", cli, func() error {
		var e error
		page, e = cli.ListChallenges(r.Context(), ground, cq)
		return e
	}); err != nil {
		writeErr(w, 502, "拉取题目列表失败: "+platformErrCode(err))
		return
	}
	writeJSON(w, 200, map[string]any{
		"items": page.Items, "page": page.Page, "page_size": page.PageSize,
		"total": page.Total, "total_page": page.TotalPage,
	})
}

func (s *Server) pgPlatformPullPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) || !s.requireOwner(w, r) {
		return
	}
	if !s.pullEnabled() {
		writeErr(w, 503, "拉题功能未启用")
		return
	}
	var req struct {
		AccountID    int64                        `json:"account_id"`
		Ground       string                       `json:"ground"`
		ChallengeIDs []string                     `json:"challenge_ids"`
		Overrides    map[string]map[string]string `json:"overrides"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.AccountID <= 0 || len(req.ChallengeIDs) == 0 {
		writeErr(w, 400, "account_id / challenge_ids 不能为空")
		return
	}
	cli, acct, err := s.platformClientFor(req.AccountID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	adapterKey := s.adapterKeyFor(acct)
	sourceKind := "practice"
	if adapterKey != "ctf2" {
		sourceKind = "collection"
	}
	// 没有集合概念的适配器（如 NSSCTF Arena）允许 ground 为空；ctf2 仍必须给练习场。
	if req.Ground == "" && sourceKind != "collection" {
		writeErr(w, 400, "该适配器需要提供 ground（练习场/集合 id）")
		return
	}
	items := []map[string]any{}
	for _, cid := range req.ChallengeIDs {
		var neutral platform.Challenge
		if err := s.withPlatformGateway(r.Context(), req.AccountID, "user_get_practice_challenge", cli, func() error {
			var e error
			neutral, e = cli.ChallengeDetail(r.Context(), req.Ground, cid)
			return e
		}); err != nil {
			writeErr(w, 502, "拉取题目失败: "+platformErrCode(err))
			return
		}
		raw := neutral.Raw
		if len(raw) == 0 {
			if b, err := json.Marshal(neutral); err == nil {
				raw = b
			}
		}
		res := align.Evaluate(neutral)
		remoteKey := db.RemoteKey(adapterKey, req.AccountID, sourceKind, req.Ground, cid)
		if ov, ok := req.Overrides[remoteKey]; ok {
			res = align.ApplyOverride(res, ov)
		}
		pc, err := s.m.pg.UpsertPlatformChallenge(adapterKey, req.AccountID, sourceKind, req.Ground, neutral, res, raw)
		if err != nil {
			writeErr(w, 500, "写对齐账本失败: "+err.Error())
			return
		}
		items = append(items, map[string]any{
			"remote_key": remoteKey, "title": neutral.Name, "alignment": res,
			"status": pc.AlignmentStatus, "local_task_id": pc.LocalTaskID,
			"submission_type": res.SubmissionType, "suite_mode": res.SuiteMode,
		})
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) registerPlatformRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/platform/accounts", s.pgListPlatformAccounts)
	mux.HandleFunc("POST /api/platform/accounts", s.pgCreatePlatformAccount)
	mux.HandleFunc("PUT /api/platform/accounts/{id}", s.pgUpdatePlatformAccount)
	mux.HandleFunc("GET /api/platform/accounts/{id}/delete-preview", s.pgPreviewDeletePlatformAccount)
	mux.HandleFunc("DELETE /api/platform/accounts/{id}", s.pgDeletePlatformAccount)
	mux.HandleFunc("POST /api/platform/accounts/{id}/test", s.pgTestPlatformAccount)
	mux.HandleFunc("POST /api/platform/accounts/{id}/disable", s.pgDisablePlatformAccount)
	mux.HandleFunc("GET /api/platform/accounts/{id}/practice", s.pgPlatformPracticeList)
	mux.HandleFunc("GET /api/platform/accounts/{id}/practice/{ground}/challenges", s.pgPlatformChallengeList)
	// 无集合概念的适配器不能拼出 ".../practice//challenges"（Go mux 会清洗重复斜杠→404）。
	mux.HandleFunc("GET /api/platform/accounts/{id}/challenges", s.pgPlatformChallengeList)
	mux.HandleFunc("POST /api/platform/pull/preview", s.pgPlatformPullPreview)
	mux.HandleFunc("POST /api/platform/challenges/suggest", s.pgPlatformChallengeSuggest)
	mux.HandleFunc("POST /api/platform/pull/commit", s.pgPlatformPullCommit)
	mux.HandleFunc("GET /api/tasks/{id}/platform", s.pgPlatformTaskSummary)
	mux.HandleFunc("POST /api/platform/challenges/{id}/environment/start", s.pgPlatformEnvStart)
	mux.HandleFunc("POST /api/platform/challenges/{id}/environment/extend", s.pgPlatformEnvExtend)
	mux.HandleFunc("DELETE /api/platform/challenges/{id}/environment", s.pgPlatformEnvStop)
	mux.HandleFunc("POST /api/tasks/{id}/platform/submit-intents", s.pgPlatformSubmitIntent)
	mux.HandleFunc("GET /api/tasks/{id}/platform/submissions", s.pgPlatformSubmissionList)
	mux.HandleFunc("GET /api/platform/submissions/{id}/reveal", s.pgPlatformReveal)
	mux.HandleFunc("POST /api/platform/submissions/{id}/approve", s.pgPlatformApprove)
	mux.HandleFunc("POST /api/platform/submissions/{id}/reject", s.pgPlatformReject)
	mux.HandleFunc("POST /api/platform/submissions/{id}/reconcile", s.pgPlatformReconcile)
	mux.HandleFunc("POST /api/platform/submissions/{id}/manual-mark", s.pgPlatformManualMark)
	mux.HandleFunc("GET /api/mcp/grants", s.pgListMCPGrants)
	mux.HandleFunc("POST /api/mcp/grants", s.pgCreateMCPGrant)
	mux.HandleFunc("POST /api/mcp/grants/{id}/revoke", s.pgRevokeMCPGrant)
	mux.HandleFunc("POST /api/platform/mcp", s.pgPlatformMCP)
	mux.HandleFunc("POST /mcp", s.agentMCP)
	registerPlatformAdapterRoutes(mux, s)
	registerPlatformVPNRoutes(mux, s)
	registerArenaAttemptRoutes(mux, s)
}

// 平台模块错误（不来自平台 API 的本地错误）。
var (
	errPlatformNoCredential = platformLocalErr("账号未配置凭据")
	errPlatformDisabled     = platformLocalErr("账号已禁用")
)

type platformLocalErr string

func (e platformLocalErr) Error() string { return string(e) }
