package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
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

func (s *Server) platformEnabled() bool {
	return platformSwitch("CTF_PLATFORM_ENABLED", "platform.enabled", s.m.pg)
}

func (s *Server) pullEnabled() bool {
	return platformSwitch("CTF_PLATFORM_PULL_ENABLED", "platform.pull_enabled", s.m.pg)
}

func (s *Server) submitEnabled() bool {
	return platformSwitch("CTF_PLATFORM_SUBMIT_ENABLED", "platform.submit_enabled", s.m.pg)
}

func (s *Server) inboundEnabled() bool {
	return platformSwitch("CTF_MCP_INBOUND_ENABLED", "mcp.inbound_enabled", s.m.pg)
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
	var tok string
	if strings.TrimSpace(a.CredentialEnc) != "" {
		creds, err := s.credsForAccount(a)
		if err != nil {
			return "", err
		}
		tok = strings.TrimSpace(creds["api_token"])
		if tok == "" {
			return "", errPlatformNoCredential
		}
	} else {
		ref := strings.TrimSpace(a.CredentialRef)
		switch {
		case strings.HasPrefix(ref, "env:"):
			tok = os.Getenv(strings.TrimPrefix(ref, "env:"))
		case strings.HasPrefix(ref, "file:"):
			b, err := os.ReadFile(strings.TrimPrefix(ref, "file:"))
			if err != nil {
				return "", err
			}
			tok = string(b)
		default:
			return "", errPlatformNoCredential
		}
	}
	return normalizeToken(tok), nil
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
			"id": a.ID, "label": a.Label, "platform": a.Platform, "identity_kind": a.IdentityKind,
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
		Label         string            `json:"label"`
		AdapterKey    string            `json:"adapter_key"`
		IdentityKind  string            `json:"identity_kind"`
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
	ad, err := s.m.pg.PlatformAdapterByKey(req.AdapterKey)
	if err != nil {
		writeErr(w, 422, "未知适配器: "+req.AdapterKey)
		return
	}
	enc, ref := "", strings.TrimSpace(req.CredentialRef)
	if ref == "" {
		creds := req.Credentials
		if len(creds) == 0 && strings.TrimSpace(req.Token) != "" {
			// 存量单 token 入口：保持原存储形态（密文解出来就是 token），
			// D2 的既有账号与测试依赖这个格式。
			box, err := s.platformBox()
			if err != nil {
				writeErr(w, 500, "凭据加密失败: "+err.Error())
				return
			}
			if enc, err = box.Encrypt(strings.TrimSpace(req.Token)); err != nil {
				writeErr(w, 500, "凭据加密失败: "+err.Error())
				return
			}
		} else if len(creds) > 0 {
			if sp, perr := spec.Parse(ad.Spec); perr == nil {
				for _, f := range sp.Auth.CredentialFields {
					if f.RequiredWhen != "" {
						continue // 条件必填由认证器在使用时校验
					}
					if strings.TrimSpace(creds[f.Name]) == "" {
						writeErr(w, 422, "缺少凭据字段: "+f.Name)
						return
					}
				}
			}
			if enc, err = s.encodeCredentials(creds); err != nil {
				writeErr(w, 500, "凭据加密失败: "+err.Error())
				return
			}
		} else {
			writeErr(w, 400, "credentials 与 credential_ref 至少提供一个")
			return
		}
	}
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreatePlatformAccount(req.Label, req.IdentityKind, enc, ref, ad.ID, v.ID)
	if err != nil {
		writeErr(w, 400, "创建失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "adapter_key": req.AdapterKey, "configured": true})
}

// pgDeletePlatformAccount 删账号；账本非空时拒绝，避免级联删掉对齐记录。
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
	n, err := s.m.pg.CountPlatformChallengesByAccount(id)
	if err != nil {
		writeErr(w, 500, "检查账本失败: "+err.Error())
		return
	}
	if n > 0 {
		writeErr(w, 409, "该账号下仍有 "+strconv.Itoa(n)+" 条题目账本记录，请先处理后再删账号")
		return
	}
	if err := s.m.pg.DeletePlatformAccount(id); err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	// 事件枚举暂无 account_deleted：用 account_disabled + detail 标明是删除。
	_ = s.m.pg.InsertPlatformAudit("account_disabled", v.ID, "account", id, `{"deleted":true}`)
	writeJSON(w, 200, map[string]any{"ok": true})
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
		Label         string            `json:"label"`
		IdentityKind  string            `json:"identity_kind"`
		Token         string            `json:"token"`
		Credentials   map[string]string `json:"credentials"`
		CredentialRef string            `json:"credential_ref"`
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
		switch req.IdentityKind {
		case "agent", "pat", "api_token", "cookie", "signed_key":
			kind = req.IdentityKind
		default:
			writeErr(w, 400, "identity_kind 不支持: "+req.IdentityKind)
			return
		}
	}
	if len(req.Credentials) > 0 {
		// 凭据轮换：按账号所属适配器的必填字段校验后整体重加密。
		if ad, aerr := s.m.pg.PlatformAdapterByKey(old.Platform); aerr == nil {
			if sp, perr := spec.Parse(ad.Spec); perr == nil {
				for _, f := range sp.Auth.CredentialFields {
					if f.RequiredWhen != "" {
						continue
					}
					if strings.TrimSpace(req.Credentials[f.Name]) == "" {
						writeErr(w, 422, "缺少凭据字段: "+f.Name)
						return
					}
				}
			}
		}
		if enc, err = s.encodeCredentials(req.Credentials); err != nil {
			writeErr(w, 500, "凭据加密失败: "+err.Error())
			return
		}
		// 新凭据写回后重置体检状态，避免旧的 http_401 一直挂着；disabled 保持不变。
		_, _ = s.m.pg.Exec(`UPDATE platform_accounts
			SET status = CASE WHEN status='disabled' THEN 'disabled' ELSE 'unverified' END,
			    last_error_code = ''
			WHERE id=$1`, id)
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
	if s.adapterKeyFor(acct) != "ctf2" {
		writeErr(w, 422, "该适配器不支持 agent 探活")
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
	// spec.Client 的错误实现 gateway.StatusError：不认它，401/429 会退化成 transport_error。
	var se gateway.StatusError
	if errors.As(err, &se) {
		if code := se.ErrCode(); code != "" {
			return code
		}
		return "http_" + strconv.Itoa(se.HTTPStatus())
	}
	return "transport_error"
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
	cli, _, err := s.platformClientFor(id)
	if err != nil {
		writeErr(w, 400, err.Error())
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
	mux.HandleFunc("POST /mcp/worker", s.workerMCP)
	mux.HandleFunc("POST /worker/model", s.workerModelRelay)
	registerPlatformAdapterRoutes(mux, s)
	registerPlatformVPNRoutes(mux, s)
}

// 平台模块错误（不来自平台 API 的本地错误）。
var (
	errPlatformNoCredential = platformLocalErr("账号未配置凭据")
	errPlatformDisabled     = platformLocalErr("账号已禁用")
)

type platformLocalErr string

func (e platformLocalErr) Error() string { return string(e) }
