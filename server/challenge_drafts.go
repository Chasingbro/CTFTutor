package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/db"
)

// 草稿是「预览 → 建题 → 指派」的第一步：本文件只做 CRUD 与纯预览，预览
// 不写任务、不建会话、不动 task_scope、不调平台接口或 LLM。所有读写都先过
// owner 校验；越权与不存在统一 404，不泄漏他人草稿的存在性。

const (
	draftNameMaxRunes        = 200
	draftDescriptionMaxRunes = 10000
	draftDefaultGoal         = "拿到 flag"
	draftBodyLimit           = 1 << 20
)

// ChallengeDraftInput 与前端 `ChallengeDraftInput` 逐字段对应（snake_case）。
// Checkpoints 直接复用 db.Checkpoint，probe 保持原文交给探针解析。
type ChallengeDraftInput struct {
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	Goal              string            `json:"goal"`
	Mode              string            `json:"mode"`
	Category          string            `json:"category"`
	Difficulty        string            `json:"difficulty"`
	ConnectionInfo    string            `json:"connection_info"`
	VerifyMode        string            `json:"verify_mode"`
	AttachmentIDs     []string          `json:"attachment_ids"`
	Checkpoints       []db.Checkpoint   `json:"checkpoints"`
	Source            string                  `json:"source"`
	PlatformRemoteKey string                  `json:"platform_remote_key,omitempty"`
	Origins           map[string]string       `json:"origins"`
	Benchmark         *db.BenchmarkEvalConfig `json:"benchmark,omitempty"`
}

// DraftIssue 是预览里的一条阻塞项或警告；field 用草稿字段名，便于前端定位。
type DraftIssue struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// DraftFieldRule 是建题表单的字段约束，供前端标注必填与本地前置校验。
// 这里不是第二套真值：required 同时被 validateChallengeDraft 读取，最终裁决仍在服务端。
type DraftFieldRule struct {
	Field    string   `json:"field"`
	Label    string   `json:"label"`
	Required bool     `json:"required"`
	Kind     string   `json:"kind"`
	Options  []string `json:"options,omitempty"`
	MaxRunes int      `json:"max_runes,omitempty"`
	Hint     string   `json:"hint,omitempty"`
}

func challengeDraftFieldRules() []DraftFieldRule {
	return []DraftFieldRule{
		{Field: "name", Label: "题目名称", Required: true, Kind: "text", MaxRunes: draftNameMaxRunes},
		{Field: "description", Label: "题面", Required: false, Kind: "textarea", MaxRunes: draftDescriptionMaxRunes},
		{Field: "category", Label: "赛道", Kind: "enum", Options: []string{"web", "pwn", "rev", "crypto", "forensics", "misc"}},
		{Field: "difficulty", Label: "难度", Kind: "text", Hint: "可留空"},
		{Field: "goal", Label: "目标", Kind: "text", Hint: "留空时按拿到 flag 建题"},
		{Field: "connection_info", Label: "容器 / 靶机地址", Kind: "text", Hint: "离线附件题可留空；填写时必须可解析"},
		{Field: "mode", Label: "任务模式", Kind: "enum", Options: []string{challengeModeSolve, challengeModeCoach}},
		{Field: "verify_mode", Label: "checkpoint 验证方式", Kind: "enum", Options: []string{verifyModeManual, verifyModeAuto}, Hint: "coach 只能人工提交"},
		{Field: "checkpoints", Label: "checkpoints", Kind: "list", Hint: "probe 必须是 JSON 对象"},
	}
}

func draftFieldRequired(field string) bool {
	for _, rule := range challengeDraftFieldRules() {
		if rule.Field == field {
			return rule.Required
		}
	}
	return false
}

type draftPreviewTarget struct {
	Host               string `json:"host"`
	Loopback           bool   `json:"loopback"`
	NeedsAuthorization bool   `json:"needs_authorization"`
}

type draftPreviewConnection struct {
	ID          int64  `json:"id"`
	Label       string `json:"label"`
	AdapterKind string `json:"adapter_kind"`
	Available   bool   `json:"available"`
}

type challengeDraftPreview struct {
	DraftID        string                  `json:"draft_id"`
	Revision       int64                   `json:"revision"`
	BlockingErrors []DraftIssue            `json:"blocking_errors"`
	Warnings       []DraftIssue            `json:"warnings"`
	Origins        map[string]string       `json:"origins"`
	Target         draftPreviewTarget      `json:"target"`
	Connection     *draftPreviewConnection `json:"connection,omitempty"`
}

// validateChallengeDraft 把「能否进入建题」拆成阻塞项与提示项。空名称/空题面
// 允许先存草稿，只有预览或建题时才拦；类别未知、模式非法、coach 用 auto
// 验证属于必然出错，直接阻塞。
func validateChallengeDraft(in ChallengeDraftInput) (blocking []DraftIssue, warnings []DraftIssue) {
	blocking = []DraftIssue{}
	warnings = []DraftIssue{}

	name := strings.TrimSpace(in.Name)
	switch {
	case name == "" && draftFieldRequired("name"):
		blocking = append(blocking, DraftIssue{Field: "name", Code: "required", Message: "题目名称不能为空"})
	case utf8.RuneCountInString(name) > draftNameMaxRunes:
		blocking = append(blocking, DraftIssue{Field: "name", Code: "too_long",
			Message: fmt.Sprintf("题目名称不能超过 %d 个字符", draftNameMaxRunes)})
	}

	desc := strings.TrimSpace(in.Description)
	switch {
	case desc == "" && draftFieldRequired("description"):
		blocking = append(blocking, DraftIssue{Field: "description", Code: "required", Message: "题面描述不能为空"})
	case utf8.RuneCountInString(desc) > draftDescriptionMaxRunes:
		blocking = append(blocking, DraftIssue{Field: "description", Code: "too_long",
			Message: fmt.Sprintf("题面描述不能超过 %d 个字符", draftDescriptionMaxRunes)})
	}

	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = challengeModeSolve
	}
	modeValid := mode == challengeModeSolve || mode == challengeModeCoach
	if !modeValid {
		blocking = append(blocking, DraftIssue{Field: "mode", Code: "invalid", Message: "mode 只能是 solve / coach"})
	}

	vm := strings.TrimSpace(in.VerifyMode)
	if vm == "" {
		vm = verifyModeManual
	}
	if vm != verifyModeManual && vm != verifyModeAuto {
		blocking = append(blocking, DraftIssue{Field: "verify_mode", Code: "invalid",
			Message: "verify_mode 只能是 manual / auto"})
	} else if vm == verifyModeAuto && modeValid && mode != challengeModeSolve {
		blocking = append(blocking, DraftIssue{Field: "verify_mode", Code: "auto_requires_solve",
			Message: "自动验证仅 solve 模式可用"})
	}

	if raw := strings.TrimSpace(in.Category); raw != "" {
		if _, ok := canonicalCategory(raw); !ok {
			blocking = append(blocking, DraftIssue{Field: "category", Code: "invalid",
				Message: "未知赛道，可选 web / pwn / rev / crypto / forensics / misc"})
		}
	}

	if err := validateCheckpoints(in.Checkpoints); err != nil {
		blocking = append(blocking, DraftIssue{Field: "checkpoints", Code: "invalid", Message: err.Error()})
	}

	if _, _, err := connectionTarget(in.ConnectionInfo); err != nil {
		blocking = append(blocking, DraftIssue{Field: "connection_info", Code: "invalid", Message: err.Error()})
	}

	if in.Benchmark != nil && in.Benchmark.Enabled {
		if in.Benchmark.AdapterID <= 0 {
			blocking = append(blocking, DraftIssue{
				Field: "benchmark", Code: "required", Message: "Agent 无人评测模式必须选择一个平台适配器（如 tsecbench-prompt）",
			})
		}
		if in.Benchmark.AccountID <= 0 {
			warnings = append(warnings, DraftIssue{
				Field: "benchmark", Code: "no_account", Message: "未绑定平台账号：运行时将依赖宿主机已有环境变量（推荐绑定账号由平台加密注入）",
			})
		}
	}
	return blocking, warnings
}

// ---------- 请求体 ----------

func readDraftBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, errors.New("缺少请求体")
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, draftBodyLimit+1))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败: %w", err)
	}
	if int64(len(buf)) > draftBodyLimit {
		return nil, fmt.Errorf("草稿内容超过上限 %d 字节", draftBodyLimit)
	}
	return buf, nil
}

func decodeDraftPayload(w http.ResponseWriter, r *http.Request, into any) bool {
	body, err := readDraftBody(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return false
	}
	if !json.Valid(body) {
		writeErr(w, 400, "请求体不是合法 JSON")
		return false
	}
	if err := json.Unmarshal(body, into); err != nil {
		writeErr(w, 400, "请求格式错误: "+err.Error())
		return false
	}
	return true
}

// draftWriteAllowed：建立题草稿与现有建题入口同一门槛——owner 或教练。
func draftWriteAllowed(w http.ResponseWriter, v viewer) bool {
	if v.isOwner() || v.Role == db.RoleCoach {
		return true
	}
	writeErr(w, 403, "仅 owner / 教练可创建或修改 CTF 草稿")
	return false
}

func writeDraftStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrDraftNotFound):
		writeErr(w, 404, "草稿不存在")
	case errors.Is(err, db.ErrDraftRevisionConflict):
		writeErr(w, 409, "草稿版本已过期，请重新读取后再提交")
	case errors.Is(err, db.ErrDraftCommitted):
		writeErr(w, 409, "草稿已建题，不能再修改")
	case errors.Is(err, db.ErrDraftImageNotFound):
		writeErr(w, 404, "图片不存在")
	default:
		writeErr(w, 500, "草稿读写失败: "+err.Error())
	}
}

// ---------- handlers ----------

// GET /api/ctf/drafts/field-rules — 建题表单字段约束（只读、不含用户数据）。
// 前端据此标注必填并在提交前做同一套前置检查；服务端校验仍是最终裁决。
func (s *Server) challengeDraftFieldRulesHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": challengeDraftFieldRules()})
}

// POST /api/ctf/drafts — 创建当前用户草稿。请求体就是 ChallengeDraftInput，
// 允许字段不全：预览阶段才判定阻塞项。
func (s *Server) createChallengeDraft(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	if !draftWriteAllowed(w, v) {
		return
	}
	body, err := readDraftBody(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !json.Valid(body) {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	draft, err := s.m.pg.CreateChallengeDraft(v.ID, body)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 201, draft)
}

// GET /api/ctf/drafts/{id} — 只有 owner 能读自己的草稿。
func (s *Server) getChallengeDraft(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	draft, err := s.m.pg.ChallengeDraftForOwner(r.PathValue("id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, draft)
}

type updateChallengeDraftReq struct {
	Revision int64           `json:"revision"`
	Input    json.RawMessage `json:"input"`
	// ConnectionID 用 RawMessage 区分「省略=保留现有绑定」与「null=解绑」。
	ConnectionID json.RawMessage `json:"connection_id"`
}

// PUT /api/ctf/drafts/{id} — 携 revision 全量替换 input，成功后 revision+1。
func (s *Server) updateChallengeDraft(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	if !draftWriteAllowed(w, v) {
		return
	}
	var req updateChallengeDraftReq
	if !decodeDraftPayload(w, r, &req) {
		return
	}
	if req.Revision <= 0 {
		writeErr(w, 400, "revision 必须是正整数")
		return
	}
	if len(bytes.TrimSpace(req.Input)) == 0 {
		writeErr(w, 400, "input 不能为空")
		return
	}

	id := r.PathValue("id")
	// 先按 owner 读一次：省略 connection_id 时要保留已有绑定，且他人草稿必须
	// 在写之前就 404，而不是靠 UPDATE 未命中再区分。
	cur, err := s.m.pg.ChallengeDraftForOwner(id, v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	connID := cur.ConnectionID
	if raw := bytes.TrimSpace(req.ConnectionID); len(raw) > 0 && string(raw) != "null" {
		var parsed int64
		if err := json.Unmarshal(raw, &parsed); err != nil || parsed <= 0 {
			writeErr(w, 400, "connection_id 无效")
			return
		}
		conn, err := s.m.pg.AgentConnectionByID(parsed)
		if err != nil {
			writeErr(w, 400, "智能体连接不存在")
			return
		}
		// 连接可能带本机命令与凭据：非 owner 只能绑定自己创建的连接。
		if !v.isOwner() && conn.CreatedBy != v.ID {
			writeErr(w, 403, "无权绑定他人创建的智能体连接")
			return
		}
		if conn.Status == "disabled" {
			writeErr(w, 400, "连接已禁用，无法绑定")
			return
		}
		connID = &parsed
	} else if len(raw) > 0 {
		connID = nil
	}

	draft, err := s.m.pg.UpdateChallengeDraft(id, v.ID, req.Revision, req.Input, connID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	writeJSON(w, 200, draft)
}

// POST /api/ctf/drafts/{id}/preview — 只读预览。校验 revision、组装阻塞项/
// 警告与执行目标；不建任务、不建会话、不写 scope、不启动环境、不调平台。
func (s *Server) previewChallengeDraft(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未登录")
		return
	}
	var req struct {
		Revision int64 `json:"revision"`
	}
	if !decodeDraftPayload(w, r, &req) {
		return
	}
	if req.Revision <= 0 {
		writeErr(w, 400, "revision 必须是正整数")
		return
	}

	draft, err := s.m.pg.ChallengeDraftForOwner(r.PathValue("id"), v.ID)
	if err != nil {
		writeDraftStoreErr(w, err)
		return
	}
	if draft.Revision != req.Revision {
		writeErr(w, 409, "草稿版本已过期，请重新读取后再预览")
		return
	}

	var in ChallengeDraftInput
	if len(bytes.TrimSpace(draft.Input)) > 0 {
		if err := json.Unmarshal(draft.Input, &in); err != nil {
			writeErr(w, 500, "草稿内容损坏: "+err.Error())
			return
		}
	}

	blocking, warnings := validateChallengeDraft(in)
	origins := in.Origins
	if origins == nil {
		origins = map[string]string{}
	}

	host, loopback, _ := connectionTarget(in.ConnectionInfo) // 解析失败已进 blocking
	if host == "" && in.Benchmark != nil && in.Benchmark.Enabled && strings.TrimSpace(in.Benchmark.PreflightURL) != "" {
		host, loopback, _ = connectionTarget(in.Benchmark.PreflightURL)
	}
	needsAuth := host != "" && !loopback
	if needsAuth {
		warnings = append(warnings, DraftIssue{
			Field: "connection_info", Code: "needs_authorization",
			Message: "远程靶机/VPN 预检地址需人工确认授权后才能登记 scope 或启动环境",
		})
	}

	var connection *draftPreviewConnection
	if draft.ConnectionID != nil {
		conn := draftPreviewConnection{ID: *draft.ConnectionID}
		c, cerr := s.m.pg.AgentConnectionByID(*draft.ConnectionID)
		switch {
		case cerr != nil:
			blocking = append(blocking, DraftIssue{
				Field: "connection_id", Code: "connection_unavailable",
				Message: "绑定的智能体连接不存在，请重新选择",
			})
		default:
			conn.Label = c.Label
			conn.AdapterKind = c.AdapterKind
			conn.Available = c.Status != "disabled" && (v.isOwner() || c.CreatedBy == v.ID)
			if !conn.Available {
				blocking = append(blocking, DraftIssue{
					Field: "connection_id", Code: "connection_unavailable",
					Message: "绑定的智能体连接不可用（已禁用或不属于你），指派前需重新绑定",
				})
			}
		}
		connection = &conn
	}

	writeJSON(w, 200, challengeDraftPreview{
		DraftID:        draft.ID,
		Revision:       draft.Revision,
		BlockingErrors: blocking,
		Warnings:       warnings,
		Origins:        origins,
		Target: draftPreviewTarget{
			Host:               host,
			Loopback:           loopback,
			NeedsAuthorization: needsAuth,
		},
		Connection: connection,
	})
}

// registerChallengeDraftRoutes 挂在 /api 的鉴权 mux 上；/api 前缀由外层服务。
func (s *Server) registerChallengeDraftRoutes(mux *http.ServeMux) {
	// 字面路径比 {id} 更具体，Go 1.22 mux 会优先匹配它。
	mux.HandleFunc("GET /api/ctf/drafts/field-rules", s.challengeDraftFieldRulesHandler)
	mux.HandleFunc("POST /api/ctf/drafts", s.createChallengeDraft)
	mux.HandleFunc("GET /api/ctf/drafts/{id}", s.getChallengeDraft)
	mux.HandleFunc("PUT /api/ctf/drafts/{id}", s.updateChallengeDraft)
	mux.HandleFunc("POST /api/ctf/drafts/{id}/preview", s.previewChallengeDraft)
	mux.HandleFunc("POST /api/ctf/drafts/{id}/commit", s.commitChallengeDraft)
	mux.HandleFunc("GET /api/ctf/drafts/{id}/messages", s.listChallengeDraftMessages)
	mux.HandleFunc("POST /api/ctf/drafts/{id}/messages", s.sendChallengeDraftMessage)
	mux.HandleFunc("POST /api/ctf/drafts/{id}/images", s.uploadChallengeDraftImage)
	mux.HandleFunc("GET /api/ctf/drafts/{id}/images", s.listChallengeDraftImages)
	mux.HandleFunc("GET /api/ctf/drafts/{id}/images/{image_id}", s.getChallengeDraftImage)
	mux.HandleFunc("DELETE /api/ctf/drafts/{id}/images/{image_id}", s.deleteChallengeDraftImage)
}
