package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// ---------- 会话级 MCP 令牌（P2） ----------
//
// 令牌只在内存 map 与 spawn 的 --mcp-config 临时文件里存在；不落库、
// 不进 turns/audit/日志。绑定 session→task：consume 时再查一次会话状态，
// 终态（done/failed/canceled/interrupted）后令牌立即失效。

const agentTokenTTL = 24 * time.Hour

type agentTokenEntry struct {
	sessionID int64
	expires   time.Time
	owner     string
	epoch     int64
}

// issueAgentToken 生成 32B 随机令牌（hex），登记到内存表。
// 同一会话只保留一条有效令牌；顺带清扫已过期条目（表随会话增长，不扫会单调膨胀）。
func (s *Server) issueAgentToken(sessionID int64) string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	now := time.Now()
	s.revokeAgentToken(sessionID)
	s.agentTokensMu.Lock()
	if s.agentTokens == nil {
		s.agentTokens = map[string]agentTokenEntry{}
	}
	for k, e := range s.agentTokens {
		if now.After(e.expires) {
			delete(s.agentTokens, k)
		}
	}
	s.agentTokens[tok] = agentTokenEntry{sessionID: sessionID, expires: now.Add(agentTokenTTL)}
	s.agentTokensMu.Unlock()
	return tok
}

// issueIsolatedAgentToken binds the capability even when no epoch header is supplied.
func (s *Server) issueIsolatedAgentToken(run *db.ExecutorRunSession, deadline time.Time) (string, error) {
	if run.LeaseExpiresAt == nil || run.Epoch <= 0 || deadline.IsZero() {
		return "", errors.New("隔离运行缺少有效租约或截止时间")
	}
	now := time.Now()
	if !now.Before(*run.LeaseExpiresAt) || !now.Before(deadline) {
		return "", errors.New("隔离运行授权已过期")
	}
	tok := s.issueAgentToken(run.SessionID)
	s.agentTokensMu.Lock()
	s.agentTokens[tok] = agentTokenEntry{sessionID: run.SessionID, expires: deadline, owner: run.ExecutionOwner, epoch: run.Epoch}
	s.agentTokensMu.Unlock()
	return tok, nil
}

// revokeAgentToken 让某会话的全部令牌立即失效（取消/收尾/孤儿处置）。
func (s *Server) revokeAgentToken(sessionID int64) {
	s.agentTokensMu.Lock()
	defer s.agentTokensMu.Unlock()
	for tok, e := range s.agentTokens {
		if e.sessionID == sessionID {
			delete(s.agentTokens, tok)
		}
	}
}

// consumeAgentToken 校验令牌存在、未过期，且对应会话仍处于活跃态。
func (s *Server) consumeAgentToken(tok string) (int64, bool) {
	s.agentTokensMu.Lock()
	e, ok := s.agentTokens[tok]
	if ok && time.Now().After(e.expires) {
		delete(s.agentTokens, tok)
		ok = false
	}
	s.agentTokensMu.Unlock()
	if !ok {
		return 0, false
	}
	sess, err := s.m.pg.AgentSessionByID(e.sessionID)
	if err != nil {
		return 0, false
	}
	switch sess.Status {
	case "open", "awaiting_reply":
	default:
		return 0, false
	}
	// 租约过期说明执行权已失效（实例崩溃/被新运行取代），在途令牌必须立即停用。
	if sess.LeaseExpiresAt != nil && time.Now().After(*sess.LeaseExpiresAt) {
		return 0, false
	}
	if e.owner != "" || isExecutorRunSession(sess) {
		if e.owner == "" || sess.ExecutionOwner != e.owner || sess.LeaseEpoch != e.epoch || sess.LeaseExpiresAt == nil {
			return 0, false
		}
		connectorID, valid := db.ParseExecutorExecutionOwner(e.owner)
		if !valid {
			return 0, false
		}
		dev, err := s.m.pg.AgentConnectorByID(connectorID)
		if err != nil || dev == nil || dev.Status != "active" {
			return 0, false
		}
		pending, err := s.m.pg.PendingExecutorRunStop(connectorID, sess.ID, e.epoch)
		if err != nil || pending != nil {
			return 0, false
		}
		env, err := s.m.pg.ExecutionEnvironmentForSession(sess.ID, e.epoch, dev.OwnerID)
		if err != nil || env == nil || env.ManagerOwner != e.owner ||
			(env.State != "preparing" && env.State != "starting" && env.State != "running") {
			return 0, false
		}
	}
	// 连接被停用时，在途会话的令牌也必须立即失效（否则禁用智能体停不住它）。
	conn, err := s.m.pg.AgentConnectionByID(sess.ConnectionID)
	if err != nil || conn.Status == "disabled" {
		return 0, false
	}
	return sess.ID, true
}

// agentMCPToolDefs 返回七工具 schema（实现在 Task 6/7）。
func agentMCPToolDefs() []map[string]any {
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str := map[string]any{"type": "string"}
	return []map[string]any{
		{"name": "get_task_brief", "description": "读取当前指派的题卡摘要、checkpoint 列表、scope 与附件名（不含 expected flag）。",
			"inputSchema": obj(map[string]any{})},
		{"name": "list_scope", "description": "列出本任务登记的允许出站目标（host/CIDR 与用途）。",
			"inputSchema": obj(map[string]any{})},
		{"name": "probe", "description": "运行本题一个 checkpoint 的确定性探针；scope 强制取本任务登记值，flag 类结论必须走这里或 submit_flag。",
			"inputSchema": obj(map[string]any{"probe_id": str, "value": str}, "probe_id")},
		{"name": "submit_flag", "description": "提交 flag 候选；裁决只由本平台探针完成，返回 matched/rejected/error。",
			"inputSchema": obj(map[string]any{"flag": str}, "flag")},
		{"name": "report_progress", "description": "上报当前解题阶段与一句话说明，供会话视图展示。",
			"inputSchema": obj(map[string]any{"phase": str, "note": str}, "phase")},
		{"name": "extend_env", "description": "平台题环境即将到期时续期；返回新的到期时间。",
			"inputSchema": obj(map[string]any{})},
		{"name": "get_attachment", "description": "按文件名读取题目附件内容（base64，仅限 brief 列出的附件）。",
			"inputSchema": obj(map[string]any{"name": str}, "name")},
		{"name": "intel_graph_summary", "description": "只读获取本题实时情报链摘要（含人类活跃批注、置顶焦点、有效主干与已证伪死路）；可选 focus_node_id 查看 2-hop 邻域。",
			"inputSchema": obj(map[string]any{"focus_node_id": map[string]any{"type": "integer"}, "max_nodes": map[string]any{"type": "integer"}})},
		{"name": "kb_search", "description": "只读检索已发布跨题知识库节点与通用步骤（严格脱敏白名单投影）。",
			"inputSchema": obj(map[string]any{"category": str, "query": str, "limit": map[string]any{"type": "integer"}})},
		{"name": "kb_node_neighbors", "description": "只读查询已发布知识库节点的 1-hop 邻接手法与前置依赖。",
			"inputSchema": obj(map[string]any{"node_id": str}, "node_id")},
	}
}

// agentMCP 是入站 MCP 端点：会话令牌 → JSON-RPC 子集。端点已在 requireAuth
// 按精确路径豁免（见 auth.go）。
//
// 角色假设：cli 会话只能由 owner 创建（ahDispatch/ahCreateSession 都走
// requireOwner），所以 probe 的 observed/error 按管理者视图返回是安全的。
// 将来若向教练/学员开放 CLI 派题，必须在这里按角色裁剪 observed。
func (s *Server) agentMCP(w http.ResponseWriter, r *http.Request) {
	if !s.agentHubEnabled() {
		writeErr(w, 503, "agent 平台接入未启用")
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if tok == "" {
		writeErr(w, 401, "缺少会话令牌")
		return
	}
	sessID, ok := s.consumeAgentToken(tok)
	if !ok {
		writeErr(w, 404, "会话令牌无效或已失效")
		return
	}
	// Windows 运行的令牌由连接器中继转发，必须带本次运行的 epoch：旧 epoch 的迟到
	// 中继不能再代表新运行调用工具（R15）。本机 CLI 不带该头，保持既有行为。
	if raw := strings.TrimSpace(r.Header.Get("X-CTF-Run-Epoch")); raw != "" {
		epoch, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil {
			writeErr(w, 404, "会话令牌无效或已失效")
			return
		}
		sess, serr := s.m.pg.AgentSessionByID(sessID)
		if serr != nil || sess.LeaseEpoch != epoch {
			writeErr(w, 404, "会话令牌无效或已失效")
			return
		}
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	// JSON-RPC 通知没有响应体；未识别的通知同样只回 202。
	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(202)
		return
	}
	result, rpcErr := s.dispatchAgentMCP(sessID, req.Method, req.Params)
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	writeJSON(w, 200, resp)
}

func (s *Server) dispatchAgentMCP(sessID int64, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "ctftutor-agent", "version": BuildVersion},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": agentMCPToolDefs()}, nil
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil || call.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call 参数错误"}
		}
		sess, err := s.m.pg.AgentSessionByID(sessID)
		if err != nil {
			return nil, &rpcError{Code: -32001, Message: "会话不存在"}
		}
		text, isErr := s.agentMCPCallTool(sess, call.Name, call.Arguments)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "未知方法"}
	}
}

// agentMCPCallTool 实现读侧三工具；写/裁决工具在 Task 7 接入。
// 纪律：brief 永不含 expected flag / probe 原文 / answer 角色附件。
func (s *Server) agentMCPCallTool(sess db.AgentSession, name string, args json.RawMessage) (string, bool) {
	switch name {
	case "get_task_brief":
		return s.agentBrief(sess)
	case "list_scope":
		return s.agentListScope(sess)
	case "get_attachment":
		var in struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Name) == "" {
			return "name 必填", true
		}
		return s.agentAttachment(sess, strings.TrimSpace(in.Name))
	case "submit_flag":
		return s.agentSubmitFlag(sess, args)
	case "probe":
		return s.agentProbe(sess, args)
	case "report_progress":
		return s.agentReportProgress(sess, args)
	case "extend_env":
		return s.agentExtendEnv(sess)
	case "intel_graph_summary":
		return s.agentIntelSummary(sess, args)
	case "kb_search":
		return s.agentKBSearch(args)
	case "kb_node_neighbors":
		return s.agentKBNeighbors(args)
	default:
		return "未知工具: " + name, true
	}
}

const agentGuidance = "flag 必须经 submit_flag 工具提交（由本地探针裁决）；" +
	"出站目标只限 brief 与 list_scope 列出的地址；开题或接力时先调用 intel_graph_summary 读取本题情报链、人工批注与已证伪死路，卡壳时可用 kb_search / kb_node_neighbors 检索已发布知识库；阶段进展可用 report_progress 上报。"

func (s *Server) agentBrief(sess db.AgentSession) (string, bool) {
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	task, err := s.m.pg.GetTask(*sess.TaskID)
	if err != nil || task == nil {
		return "任务不存在", true
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(*sess.TaskID)
	if err != nil {
		return "读取题卡失败", true
	}
	cps, _ := s.m.pg.ListCheckpoints(*sess.TaskID)
	cpOut := []map[string]any{}
	for _, cp := range cps {
		kind := probeKind(cp.Probe)
		cpOut = append(cpOut, map[string]any{"id": cp.ID, "title": cp.Title, "probe_kind": kind})
	}
	files, _ := s.m.pg.ListChallengeFiles(*sess.TaskID, "material")
	attachments := []map[string]any{}
	for _, f := range files {
		attachments = append(attachments, map[string]any{"name": f.Filename, "size_bytes": f.SizeBytes})
	}
	scopes, _ := s.m.pg.ListTaskScopes(*sess.TaskID)
	scopeOut := []map[string]any{}
	for _, sc := range scopes {
		scopeOut = append(scopeOut, scopeLine(sc))
	}
	name := task.Name
	if name == "" {
		name = task.Description
	}
	return jsonText(map[string]any{
		"task_id": task.ID, "name": name, "goal": task.Goal, "mode": mode,
		"category": card.Category, "difficulty": card.Difficulty,
		"connection_info": card.ConnectionInfo, "notes": card.Notes,
		"checkpoints": cpOut, "attachments": attachments, "scope": scopeOut,
		"guidance": agentGuidance,
	}), false
}

// probeKind 只取 probe 的 kind，不回传 spec 原文（可能含 expected_sha256）。
func probeKind(raw json.RawMessage) string {
	var v struct {
		Type string `json:"type"`
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(raw, &v)
	if v.Type != "" {
		return v.Type
	}
	return v.Kind
}

func scopeLine(sc db.TaskScope) map[string]any {
	out := map[string]any{"kind": sc.Kind, "reason": sc.Reason}
	switch sc.Kind {
	case "root_domain", "subdomain":
		out["value"] = sc.Domain
	case "ip", "cidr":
		out["value"] = sc.Net
	}
	return out
}

func (s *Server) agentListScope(sess db.AgentSession) (string, bool) {
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	scopes, err := s.m.pg.ListTaskScopes(*sess.TaskID)
	if err != nil {
		return "读取 scope 失败", true
	}
	out := []map[string]any{}
	for _, sc := range scopes {
		out = append(out, scopeLine(sc))
	}
	return jsonText(map[string]any{"items": out,
		"note": "未登记任何 scope 时只允许 127.0.0.1/localhost"}), false
}

// agentAttachment 只允许 brief 中列出的 material 附件；role=answer 永不外发。
func (s *Server) agentAttachment(sess db.AgentSession, name string) (string, bool) {
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	files, err := s.m.pg.ListChallengeFiles(*sess.TaskID, "material")
	if err != nil {
		return "读取附件失败", true
	}
	var target *db.ChallengeFile
	for _, f := range files {
		if f.Filename == name {
			target = f
			break
		}
	}
	if target == nil {
		return "附件不在白名单内: " + name, true
	}
	fullPath, err := s.resolveChallengeFilePath(target.StoredPath)
	if err != nil {
		return "附件路径非法", true
	}
	fh, err := os.Open(fullPath)
	if err != nil {
		return "附件不可读", true
	}
	defer fh.Close()
	const maxAttachment = 64 << 20
	data, err := io.ReadAll(io.LimitReader(fh, maxAttachment))
	if err != nil {
		return "附件读取失败", true
	}
	if int64(len(data)) >= maxAttachment {
		return "附件超过 64MB 上限，无法通过 MCP 传输", true
	}
	return jsonText(map[string]any{"name": target.Filename, "mime": target.Mime,
		"size_bytes": len(data), "base64": base64.StdEncoding.EncodeToString(data)}), false
}

// resolveChallengeFilePath 与 HTTP 附件下载同源：相对路径以 <data>/files 为根，
// 绝对路径（平台导入写入）必须仍落在该根内。任何逃逸都拒绝。
func (s *Server) resolveChallengeFilePath(stored string) (string, error) {
	root, err := filepath.Abs(filepath.Join(s.m.dir, "files"))
	if err != nil {
		return "", err
	}
	p := filepath.Clean(stored)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("附件路径越出数据目录")
	}
	return p, nil
}

// agentSubmitFlag 是 flag 唯一裁决通道：候选只进本地探针，响应不回显明文。
func (s *Server) agentSubmitFlag(sess db.AgentSession, args json.RawMessage) (string, bool) {
	var in struct {
		Flag string `json:"flag"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "参数格式错误", true
	}
	cand := strings.TrimSpace(in.Flag)
	if cand == "" || len(cand) > 512 {
		return "flag 必填且不超过 512 字符", true
	}
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	task, err := s.ahTaskForProbe(*sess.TaskID)
	if err != nil || task == nil {
		return "任务不存在", true
	}
	cps, err := s.m.pg.ListCheckpoints(*sess.TaskID)
	if err != nil {
		return "读取 checkpoint 失败", true
	}
	res := s.judgeFlagCandidate(sess, task, cps, cand)
	if res.Matched {
		_ = s.m.pg.SetAgentSessionStatus(sess.ID, "done", "")
		// 裁决已定，运行无需再跑：本地 CLI 杀进程树；Windows 运行必须下发停止命令
		// 并等设备 ack（KTD6），不能只做本地 Cancel。
		s.stopAgentRunAfterTerminal(sess, connector.RunFinalStatusDone, "flag_matched")
	}
	// 候选一律登记待人工平台验证，命中与否都不例外：本地探针只是辅助信号，
	// 只有平台结论能把任务落 done。mode 过滤在登记函数内部完成。
	if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceSubmitFlag, cand, nil); regErr != nil &&
		!errors.Is(regErr, db.ErrFlagReviewPending) {
		log.Printf("[flag-review] 会话 %d 登记 submit_flag 候选失败: %v", sess.ID, regErr)
	}
	if res.Matched {
		return `{"verdict":"matched"}`, false
	}
	return `{"verdict":"rejected"}`, false
}

// agentProbe 复用 runCheckpoint（其内部强制注入本任务 task_scope）。
func (s *Server) agentProbe(sess db.AgentSession, args json.RawMessage) (string, bool) {
	var in struct {
		ProbeID string `json:"probe_id"`
		Value   string `json:"value"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.ProbeID) == "" {
		return "probe_id 必填", true
	}
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	taskID := *sess.TaskID
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return "读取 checkpoint 失败", true
	}
	var cp *db.Checkpoint
	for i := range cps {
		if cps[i].ID == in.ProbeID {
			cp = &cps[i]
			break
		}
	}
	if cp == nil {
		return "checkpoint 不存在: " + in.ProbeID, true
	}
	if checkpointProbeType(*cp) == probe.TypeFlagMatch {
		return "flag_match 只能用 submit_flag 提交（唯一裁决通道）", true
	}
	task, err := s.ahTaskForProbe(taskID)
	if err != nil || task == nil {
		return "任务不存在", true
	}
	run, err := s.runCheckpoint(context.Background(), task, cp, strings.TrimSpace(in.Value))
	if err != nil {
		return "探针执行失败", true
	}
	return jsonText(map[string]any{"probe_id": in.ProbeID, "pass": run.Pass,
		"elapsed_ms": run.ElapsedMs, "observed": run.Observed, "error": run.Error}), false
}

func (s *Server) agentReportProgress(sess db.AgentSession, args json.RawMessage) (string, bool) {
	var in struct {
		Phase string `json:"phase"`
		Note  string `json:"note"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Phase) == "" {
		return "phase 必填", true
	}
	note := strings.TrimSpace(in.Note)
	if runes := []rune(note); len(runes) > 1000 {
		note = string(runes[:1000])
	}
	events, _ := json.Marshal([]map[string]any{{"name": "progress", "input": strings.TrimSpace(in.Phase)}})
	if _, err := s.m.pg.InsertAgentTurn(sess.ID, "system", note, events, 0); err != nil {
		return "写入进展失败", true
	}
	return `{"ok":true}`, false
}

func (s *Server) agentExtendEnv(sess db.AgentSession) (string, bool) {
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	pc, ok, err := s.m.pg.PlatformChallengeByTask(*sess.TaskID)
	if err != nil || !ok {
		return "本题不是平台题，无法续期", true
	}
	env, err := s.extendPlatformEnvironment(context.Background(), pc)
	if err != nil {
		return "续期失败: " + platformErrCode(err), true
	}
	return jsonText(map[string]any{"expires_at": strings.TrimSpace(env.ExpiresAt), "status": env.Status}), false
}

func (s *Server) agentIntelSummary(sess db.AgentSession, args json.RawMessage) (string, bool) {
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return "本会话未绑定题目", true
	}
	task, err := s.m.pg.GetTask(*sess.TaskID)
	if err != nil || task == nil {
		return "任务不存在", true
	}
	if task.ExplorationID <= 0 {
		return jsonText(map[string]any{"active_guidance": []any{}, "pinned_focus": []any{}, "active_facts": []any{}, "findings": []any{}, "dead_ends": []any{}, "truncated": false}), false
	}
	var in struct {
		FocusNodeID int64 `json:"focus_node_id"`
		MaxNodes    int   `json:"max_nodes"`
	}
	_ = json.Unmarshal(args, &in)
	sum, err := s.m.pg.Exploration(task.ExplorationID).IntelGraphSummary(in.FocusNodeID, in.MaxNodes)
	if err != nil {
		return "读取情报图失败", true
	}
	return jsonText(sum), false
}

func (s *Server) agentKBSearch(args json.RawMessage) (string, bool) {
	var in struct {
		Category string `json:"category"`
		Query    string `json:"query"`
		Limit    int    `json:"limit"`
	}
	_ = json.Unmarshal(args, &in)
	res, err := s.searchPublishedKBMerged(in.Category, in.Query, in.Limit)
	if err != nil {
		return "检索知识库失败", true
	}
	// 计量：外部 Agent 命中知识点即记（best-effort）。taskID 由调用方上下文带；此处
	// 无法直接拿到会话任务，记 0 表示非任务归属，仍计入总数与排序。
	if ids := kbNodeIDs(res.Nodes); len(ids) > 0 {
		_ = s.m.pg.InsertKBNodeUsages(ids, 0, "agent-mcp", "mcp_kb_search")
	}
	return jsonText(res), false
}

// kbNodeIDs 提取合流结果里的节点 id，用于调用计量。
func kbNodeIDs(nodes []db.SharedKBNode) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n.ID != "" {
			out = append(out, n.ID)
		}
	}
	return out
}

func (s *Server) agentKBNeighbors(args json.RawMessage) (string, bool) {
	var in struct {
		NodeID string `json:"node_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.NodeID) == "" {
		return "node_id 必填", true
	}
	res, err := s.m.pg.PublishedKBNeighbors(in.NodeID)
	if err != nil {
		return "查询知识库邻接失败", true
	}
	if res == nil {
		return jsonText(map[string]any{"found": false}), false
	}
	return jsonText(res), false
}
