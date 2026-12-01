package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/platform/spec"
)

func (s *Server) adaptersEnabled() bool {
	return platformSwitch("CTF_PLATFORM_ADAPTERS_ENABLED", "platform.adapters_enabled", s.m.pg)
}

// requireAdapters 是适配器路由的统一门槛：平台开关关回 503（与 D2 一致），
// 适配器开关关回 404（不向未启用的人暴露「这里有个功能」）。
func (s *Server) requireAdapters(w http.ResponseWriter) bool {
	if !s.requirePlatform(w) {
		return false
	}
	if !s.adaptersEnabled() {
		writeErr(w, 404, "适配器功能未启用")
		return false
	}
	return true
}

func (s *Server) pgListPlatformAdapters(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	list, err := s.m.pg.ListPlatformAdapters()
	if err != nil {
		writeErr(w, 500, "读取适配器失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": list})
}

func (s *Server) pgGetPlatformAdapter(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "适配器 id 无效")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(id)
	if err != nil {
		writeErr(w, 404, "适配器不存在")
		return
	}
	writeJSON(w, 200, map[string]any{"adapter": ad, "spec": json.RawMessage(ad.Spec)})
}

func (s *Server) pgCreatePlatformAdapter(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Key        string          `json:"key"`
		Label      string          `json:"label"`
		Kind       string          `json:"kind"`
		Provenance string          `json:"provenance"`
		Spec       json.RawMessage `json:"spec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	req.Key = strings.TrimSpace(req.Key)
	if req.Key == "" {
		writeErr(w, 422, "key 必填")
		return
	}
	if !spec.ValidKey(req.Key) {
		writeErr(w, 422, "key 只能是小写字母/数字/连字符，长度 2–41")
		return
	}
	if req.Kind == "" {
		req.Kind = "custom"
	}
	if req.Kind != "custom" {
		writeErr(w, 422, "只能新建 custom 适配器；预设请用「复制为自定义」")
		return
	}
	if req.Provenance == "" {
		req.Provenance = "custom"
	}
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreatePlatformAdapter(req.Key, req.Label, req.Kind, req.Provenance, req.Spec, v.ID)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			writeErr(w, 409, "适配器 key 已存在")
			return
		}
		writeErr(w, 422, err.Error())
		return
	}
	if detail, err := json.Marshal(map[string]string{"key": req.Key}); err == nil {
		_ = s.m.pg.InsertPlatformAudit("adapter_created", v.ID, "adapter", id, string(detail))
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

// adapterTargetChange 比较新旧 spec 的出站目标：base_url、任一能力的 URL 或
// 附件下载地址。新增或改址都算目标变更（凭据可能被发往新地址）；移除能力
// 不新增发送目标，不算变更。能力名排序保证拒绝消息稳定。
func adapterTargetChange(oldSpec, newSpec *spec.Spec) (what string, changed bool) {
	if strings.TrimSpace(oldSpec.BaseURL) != strings.TrimSpace(newSpec.BaseURL) {
		return "base_url", true
	}
	names := make([]string, 0, len(oldSpec.CapabilitiesOps)+len(newSpec.CapabilitiesOps))
	for name := range oldSpec.CapabilitiesOps {
		names = append(names, name)
	}
	for name := range newSpec.CapabilitiesOps {
		if _, dup := oldSpec.CapabilitiesOps[name]; !dup {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		o := oldSpec.CapabilitiesOps[name]
		n := newSpec.CapabilitiesOps[name]
		var oOpURL, nOpURL string
		if o != nil {
			oOpURL = strings.TrimSpace(o.URL)
		}
		if n != nil {
			nOpURL = strings.TrimSpace(n.URL)
		}
		if oOpURL != nOpURL {
			return "能力 " + name + " 的目标地址", true
		}
	}
	var oURL, nURL string
	if oldSpec.Attachments != nil && oldSpec.Attachments.Op != nil {
		oURL = strings.TrimSpace(oldSpec.Attachments.Op.URL)
	}
	if newSpec.Attachments != nil && newSpec.Attachments.Op != nil {
		nURL = strings.TrimSpace(newSpec.Attachments.Op.URL)
	}
	if oURL != nURL {
		return "附件下载地址", true
	}
	return "", false
}

func (s *Server) pgUpdatePlatformAdapter(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "适配器 id 无效")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(id)
	if err != nil {
		writeErr(w, 404, "适配器不存在")
		return
	}
	if ad.Kind == "preset" {
		writeErr(w, 409, "预设不可修改，请复制为自定义适配器")
		return
	}
	var req struct {
		Label string          `json:"label"`
		Spec  json.RawMessage `json:"spec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	if len(req.Spec) == 0 {
		req.Spec = json.RawMessage(ad.Spec)
	}
	if strings.TrimSpace(req.Label) == "" {
		req.Label = ad.Label
	}
	n, err := s.m.pg.CountAccountsByAdapter(id)
	if err != nil {
		writeErr(w, 500, "检查账号引用失败: "+err.Error())
		return
	}
	if n > 0 {
		oldSpec, err := spec.Parse(ad.Spec)
		if err != nil {
			writeErr(w, 500, "现有适配器配置无法解析: "+err.Error())
			return
		}
		newSpec, err := spec.Parse(req.Spec)
		if err != nil {
			writeErr(w, 422, "新配置解析失败: "+err.Error())
			return
		}
		if what, changed := adapterTargetChange(oldSpec, newSpec); changed {
			writeErr(w, 409, "该适配器仍有 "+strconv.Itoa(n)+" 个账号，不能修改"+what+
				"（会改变已有凭据的发送目标）；如需迁移请新建模板并重新提供凭据")
			return
		}
	}
	if err := s.m.pg.UpdatePlatformAdapter(id, req.Label, req.Spec); err != nil {
		writeErr(w, 422, err.Error())
		return
	}
	v, _ := viewerFrom(r)
	if detail, err := json.Marshal(map[string]string{"key": ad.Key}); err == nil {
		_ = s.m.pg.InsertPlatformAudit("adapter_updated", v.ID, "adapter", id, string(detail))
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}


func (s *Server) pgDeletePlatformAdapter(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "适配器 id 无效")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(id)
	if err != nil {
		writeErr(w, 404, "适配器不存在")
		return
	}
	if ad.Kind == "preset" {
		writeErr(w, 409, "预设不可删除")
		return
	}
	n, err := s.m.pg.CountAccountsByAdapter(id)
	if err != nil {
		writeErr(w, 500, "检查引用失败: "+err.Error())
		return
	}
	if n > 0 {
		writeErr(w, 409, "该适配器仍被 "+strconv.Itoa(n)+" 个账号引用，请先删除账号")
		return
	}
	if err := s.m.pg.DeletePlatformAdapter(id); err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	if detail, err := json.Marshal(map[string]string{"key": ad.Key}); err == nil {
		_ = s.m.pg.InsertPlatformAudit("adapter_deleted", v.ID, "adapter", id, string(detail))
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgValidatePlatformAdapter 只校验不落库：前端工作台每次编辑都能拿到完整错误清单。
func (s *Server) pgValidatePlatformAdapter(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	sp, err := spec.Parse(req.Spec)
	if err != nil {
		writeJSON(w, 200, map[string]any{"errors": []string{err.Error()}})
		return
	}
	errs := sp.Validate()
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		msgs = append(msgs, e.Error())
	}
	writeJSON(w, 200, map[string]any{"errors": msgs, "capabilities": sp.CapabilitiesList()})
}

// pgPlatformAdapterProbe 用真实凭据打一次只读体检；凭据只进内存，不落库不写日志。
func (s *Server) pgPlatformAdapterProbe(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdapters(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "适配器 id 无效")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(id)
	if err != nil {
		writeErr(w, 404, "适配器不存在")
		return
	}
	var body struct {
		BaseURL     string            `json:"base_url"`
		Credentials map[string]string `json:"credentials"`
		AccountID   int64             `json:"account_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	if body.AccountID > 0 && strings.TrimSpace(body.BaseURL) != "" {
		// 用存量账号凭据体检时，目标地址必须来自适配器配置，
		// 否则等于把解出来的 token 送向调用方指定的任意主机。
		writeErr(w, 422, "带 account_id 体检时 base_url 取自适配器配置，不接受覆盖")
		return
	}
	creds := body.Credentials
	baseURL := strings.TrimSpace(body.BaseURL)
	if body.AccountID > 0 {
		acct, err := s.m.pg.PlatformAccountByID(body.AccountID)
		if err != nil {
			writeErr(w, 404, "账号不存在")
			return
		}
		// disabled 是明确的管理结果：带账号体检同样不得越过禁用出站。
		if acct.Status == "disabled" {
			writeErr(w, 409, "账号已禁用，不能体检")
			return
		}
		if acct.AdapterID != 0 {
			if acct.AdapterID != ad.ID {
				writeErr(w, 422, "账号不属于该适配器，不能跨适配器使用其凭据")
				return
			}
		} else if acct.Platform != "" && acct.Platform != ad.Key {
			writeErr(w, 422, "账号不属于该适配器，不能跨适配器使用其凭据")
			return
		}
		if creds, err = s.credsForAccount(acct); err != nil {
			writeErr(w, 500, "凭据解密失败")
			return
		}
		// 目标地址取账号保存的 base_url：同适配器下两个账号可指向不同实例，
		// 凭据只能发往各自保存的地址（覆盖模板地址，而不是沿用 body/base_url）。
		baseURL = strings.TrimSpace(acct.BaseURL)
	}
	cli, err := s.specClientForAdapter(ad, creds, baseURL, body.AccountID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	rep, err := cli.DryRun(r.Context())
	if err != nil {
		writeErr(w, 502, "体检失败: "+platformErrCode(err))
		return
	}
	code := ""
	if !rep.OK {
		code = "probe_failed"
	}
	if err := s.m.pg.SetPlatformAdapterProbe(id, rep.OK, code); err != nil {
		writeErr(w, 500, "保存体检结果失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	// 审计只记 ok 与否：platform_runs 不得新增 URL/查询串明文列。
	_ = s.m.pg.InsertPlatformAudit("adapter_probed", v.ID, "adapter", id,
		`{"ok":`+strconv.FormatBool(rep.OK)+`}`)
	writeJSON(w, 200, map[string]any{"report": rep})
}

func registerPlatformAdapterRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/platform/adapters", s.pgListPlatformAdapters)
	mux.HandleFunc("POST /api/platform/adapters", s.pgCreatePlatformAdapter)
	mux.HandleFunc("POST /api/platform/adapters/validate", s.pgValidatePlatformAdapter)
	mux.HandleFunc("POST /api/platform/adapters/suggest", s.pgSuggestPlatformAdapter)
	mux.HandleFunc("GET /api/platform/adapters/{id}", s.pgGetPlatformAdapter)
	mux.HandleFunc("PUT /api/platform/adapters/{id}", s.pgUpdatePlatformAdapter)
	mux.HandleFunc("DELETE /api/platform/adapters/{id}", s.pgDeletePlatformAdapter)
	mux.HandleFunc("POST /api/platform/adapters/{id}/probe", s.pgPlatformAdapterProbe)
}
