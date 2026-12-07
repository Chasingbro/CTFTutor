package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub"
	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/gateway"
)

// ---------- 会话 API（P1） ----------

// ahSessionLimit 会话数限额：settings agent_platforms.max_sessions_per_connection，
// 默认 5；0 表示不限制。设计稿 §12 的初始值收紧为 5，避免大量开放会话。
func (s *Server) ahSessionLimit() int {
	v, ok, err := s.m.pg.GetSetting("agent_platforms.max_sessions_per_connection")
	if err != nil || !ok {
		return 5
	}
	n := atoiDefault(v, 5)
	if n < 0 {
		return 0
	}
	return n
}

func (s *Server) ahListSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "连接 id 无效")
		return
	}
	list, err := s.m.pg.ListAgentSessionsByConnection(id)
	if err != nil {
		writeErr(w, 500, "读取会话失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": list})
}

func (s *Server) ahCreateSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		ConnectionID int64  `json:"connection_id"`
		Title        string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.ConnectionID <= 0 {
		writeErr(w, 400, "connection_id 必填")
		return
	}
	conn, err := s.m.pg.AgentConnectionByID(req.ConnectionID)
	if err != nil {
		writeErr(w, 404, "连接不存在")
		return
	}
	if conn.Status == "disabled" {
		writeErr(w, 400, "连接已禁用")
		return
	}
	if limit := s.ahSessionLimit(); limit > 0 {
		n, err := s.m.pg.CountActiveAgentSessionsPerConnection(conn.ID)
		if err != nil {
			writeErr(w, 500, "读取会话数失败: "+err.Error())
			return
		}
		if n >= limit {
			writeErr(w, 409, fmt.Sprintf("该连接的活跃会话已达上限 %d，请先结束或取消既有会话", limit))
			return
		}
	}
	v, _ := viewerFrom(r)
	id, err := s.m.pg.CreateAgentSession(conn.ID, 0, "chat", strings.TrimSpace(req.Title), "", v.ID)
	if err != nil {
		writeErr(w, 400, "创建会话失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (s *Server) ahListTurns(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	sess, ok := s.ahSessionForRequest(w, r)
	if !ok {
		return
	}
	since := atoiDefault(r.URL.Query().Get("since"), 0)
	before := atoiDefault(r.URL.Query().Get("before"), 0)
	limit := atoiDefault(r.URL.Query().Get("limit"), 200)
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	latest := r.URL.Query().Get("latest") == "1"
	var (
		turns   []db.AgentTurn
		hasMore bool
		err     error
	)
	switch {
	case before > 0, latest:
		turns, hasMore, err = s.m.pg.ListAgentTurnsBefore(sess.ID, int64(before), limit)
	default:
		turns, err = s.m.pg.ListAgentTurns(sess.ID, int64(since), limit)
	}
	if err != nil {
		writeErr(w, 500, "读取回合失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": turns, "has_more": hasMore, "session": map[string]any{
		"id": sess.ID, "kind": sess.Kind, "status": sess.Status, "title": sess.Title,
		"runtime_kind": sess.RuntimeKind, "terminal_reason": sess.TerminalReason,
	}})
}

// ahSessionForRequest 校验路径会话存在（owner-only 由调用方先行保证）。
func (s *Server) ahSessionForRequest(w http.ResponseWriter, r *http.Request) (db.AgentSession, bool) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "会话 id 无效")
		return db.AgentSession{}, false
	}
	sess, err := s.m.pg.AgentSessionByID(id)
	if err != nil {
		writeErr(w, 404, "会话不存在")
		return db.AgentSession{}, false
	}
	return sess, true
}

func (s *Server) ahCancelSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	sess, ok := s.ahSessionForRequest(w, r)
	if !ok {
		return
	}
	if sess.Status == "done" {
		writeErr(w, 409, "会话已完成（flag 已验证），不可取消")
		return
	}
	// CLI 会话：先落 canceled 再杀进程树。OnExit 在进程退出后读状态决定是否改
	// failed，顺序反了会把 canceled 覆盖掉；带租约的会话用 owner+epoch 守卫，
	// 迟到的退出回调不会把取消改回 failed。
	if sess.Kind == "cli" && sess.ExecutionOwner != "" {
		// Windows 连接器运行：先下发停止命令，设备 ack 之后才落终态（KTD6）。
		// 在确认前只能回「停止待确认」；租约过期由平台清扫兜底。
		if isExecutorRunSession(sess) {
			_, settled, err := s.requestExecutorRunStop(sess, connector.RunFinalStatusCanceled, "user_canceled")
			if err != nil {
				writeErr(w, 500, "取消失败: "+err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "stop_pending": !settled})
			return
		}
		if isConnectorRunSession(sess) {
			if _, _, err := s.requestConnectorRunStop(sess, connector.RunFinalStatusCanceled, "user_canceled"); err != nil {
				writeErr(w, 500, "取消失败: "+err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{
				"ok": true, "stop_pending": true, "session_status": "stopping",
				"message": "已下发停止命令，等待连接器确认",
			})
			return
		}
		won, err := s.m.pg.CloseAgentRun(sess.ID, sess.ExecutionOwner, sess.LeaseEpoch, "canceled", "user_canceled")
		if err != nil {
			writeErr(w, 500, "取消失败: "+err.Error())
			return
		}
		if !won {
			writeErr(w, 409, "会话已结束，不可取消")
			return
		}
		s.revokeAgentToken(sess.ID)
		s.cliSup().Cancel(sess.ID)
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	won, err := s.m.pg.CancelAgentSessionUnlessDone(sess.ID)
	if err != nil {
		writeErr(w, 500, "取消失败: "+err.Error())
		return
	}
	if !won {
		writeErr(w, 409, "会话已完成，不可取消")
		return
	}
	if sess.Kind == "cli" {
		s.revokeAgentToken(sess.ID)
		s.cliSup().Cancel(sess.ID)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 发一轮消息（chat 与 dispatch 共用核心） ----------

// ahSendMessage 收一条用户消息：重建历史 → adapter.SendTurn（过网关）→
// 落 user/assistant 回合。dispatch 会话额外走 flag 提取与探针裁决。
func (s *Server) ahSendMessage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	sess, ok := s.ahSessionForRequest(w, r)
	if !ok {
		return
	}
	if sess.Kind == "cli" {
		writeErr(w, 409, "CLI 会话不支持追加消息")
		return
	}
	if sess.Status == "canceled" {
		writeErr(w, 409, "会话已取消，不能再发消息")
		return
	}
	// 派题会话是自动解题的外部通路：候选 flag 待人工平台验证期间，登记前就存在的
	// 旧会话也不得续发一轮（否则会真的再调外部模型解题）。纯 chat 会话没有任务，
	// 不受影响。闸门放在任何外部调用与回合落库之前。
	if sess.TaskID != nil && *sess.TaskID > 0 {
		pending, err := s.m.pg.PendingTaskFlagReview(*sess.TaskID)
		if err != nil {
			writeErr(w, 500, "读取候选 flag 验证状态失败: "+err.Error())
			return
		}
		if pending != nil {
			writeErr(w, 409, "本题有候选 flag 待人工平台验证，自动解题已暂停；回填结论后才可继续")
			return
		}
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeErr(w, 400, "text 不能为空")
		return
	}
	out, flagRes, errCode, err := s.ahTurn(r.Context(), sess, text, agenthub.TurnMeta{SessionKey: fmt.Sprintf("sess-%d", sess.ID)})
	if err != nil {
		writeJSON(w, 502, map[string]any{"error_code": errCode, "error": err.Error()})
		return
	}
	resp := map[string]any{
		"reply": out.Reply, "model": out.Model, "usage_in": out.UsageIn, "usage_out": out.UsageOut,
		"session_status": s.ahSessionStatus(sess.ID),
	}
	if flagRes != nil {
		resp["flag"] = flagRes.public()
	}
	writeJSON(w, 200, resp)
}

// ahSessionStatus 重新读一次会话状态（探针裁决可能已把状态推进为 done）。
func (s *Server) ahSessionStatus(id int64) string {
	if sess, err := s.m.pg.AgentSessionByID(id); err == nil {
		return sess.Status
	}
	return ""
}

// ahTurn 执行一轮：插 user 回合 → adapter.SendTurn → 插 assistant 回合。
// dispatch 会话的 flag 提取与探针裁决由 dispatchHook 承担（返回非 nil 时
// 由调用方合并进响应）。
func (s *Server) ahTurn(ctx context.Context, sess db.AgentSession, text string, meta agenthub.TurnMeta) (agenthub.TurnOutput, *dispatchFlagResult, string, error) {
	conn, _, err := s.agentHubConn(sess.ConnectionID)
	if err != nil {
		return agenthub.TurnOutput{}, nil, "connection_error", err
	}
	ad := agenthub.ForKind(conn.AdapterKind)
	if ad == nil {
		return agenthub.TurnOutput{}, nil, "adapter_unimplemented", errors.New("该 adapter 尚未实现")
	}
	// 先读既有历史再落 user 回合：历史只含上一轮及更早的消息，当前文本由
	// 调用方追加一次，避免同一句被计两遍。
	history := []agenthub.TurnInput{}
	turns, herr := s.m.pg.AgentSessionChatHistory(sess.ID)
	if herr != nil {
		return agenthub.TurnOutput{}, nil, "db_error", herr
	}
	for _, t := range turns {
		history = append(history, agenthub.TurnInput{Role: t.Role, Text: t.Content})
	}
	history = append(history, agenthub.TurnInput{Role: "user", Text: text})

	if _, ierr := s.m.pg.InsertAgentTurn(sess.ID, "user", text, nil, 0); ierr != nil {
		return agenthub.TurnOutput{}, nil, "db_error", ierr
	}
	_ = s.m.pg.SetAgentSessionStatus(sess.ID, "awaiting_reply", "")

	started := time.Now()
	var out agenthub.TurnOutput
	gwErr := s.agentHubGateway().Do(ctx, sess.ConnectionID, "send_turn", func() error {
		var e error
		out, e = ad.SendTurn(ctx, conn, history, meta)
		return e
	})
	elapsed := int(time.Since(started) / time.Millisecond)
	if gwErr != nil {
		msg := gwErr.Error()
		if errors.Is(gwErr, gateway.ErrCircuitOpen) {
			msg = "平台熔断中，请稍后重试"
		}
		_, _ = s.m.pg.InsertAgentTurn(sess.ID, "error", msg, nil, elapsed)
		_ = s.m.pg.SetAgentSessionStatus(sess.ID, "open", "")
		return agenthub.TurnOutput{}, nil, agentHubErrCode(gwErr), gwErr
	}
	var toolEvents []byte
	if len(out.ToolEvents) > 0 {
		toolEvents, _ = json.Marshal(redactToolEvents(out.ToolEvents))
	}
	// 外部平台返回的回复里也可能带本机凭据等敏感串，统一过 transcript 脱敏
	// 口径没有 task 上下文；这里只做凭据自隐（连接自己的 credential 永不回显）。
	reply := out.Reply
	if plain := conn.CredentialPlain; plain != "" && strings.Contains(reply, plain) {
		reply = strings.ReplaceAll(reply, plain, "[REDACTED]")
	}
	if _, ierr := s.m.pg.InsertAgentTurn(sess.ID, "assistant", reply, toolEvents, elapsed); ierr != nil {
		return agenthub.TurnOutput{}, nil, "db_error", ierr
	}
	_ = s.m.pg.SetAgentSessionStatus(sess.ID, "open", "")

	var flagRes *dispatchFlagResult
	if sess.Kind == "dispatch" && sess.TaskID != nil {
		flagRes = s.ahDispatchValidate(sess, reply)
	}
	return out, flagRes, "", nil
}
