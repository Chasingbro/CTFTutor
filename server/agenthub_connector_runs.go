package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub/cli"
	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// Windows 本机运行生命周期与设备端运行接口（计划 2026-11-20 U5 / KTD5 / KTD6）。
//
// 与平台本地 CLI 运行的分工：
//   - 派题只登记会话 + 一次性启动授权（execution_owner=connector:<id>），由连接器 claim；
//   - 输出由连接器以 seq 事件回传，平台侧解析/脱敏/终态守卫与本地运行一致；
//   - 终态（done/canceled/timeout）一律先下发 cancel_run 停止命令，设备 ack 之后落库；
//     ack 之前对用户显示「停止待确认」，未见 ack 的租约由平台过期清扫兜底。
//
// 设备端路由在 registerAgentConnectorRunRoutes 注册；requireAuth 的精确路径豁免表
// 由 server.go 主控接线（ConnectorRunDevicePaths 提供清单）。

const (
	connectorRunLeaseMinMS = 5000
	connectorRunLeaseMaxMS = 300000
	connectorRunBodyLimit  = 8 << 20
)

// ---------- 运行状态（不进 Server 结构） ----------

// connectorRunStream 保存一次运行的增量解析状态与最后接受的 seq。
// 按 session:epoch 懒建，ack/终态时释放；重复 seq 直接丢弃，旧 epoch 由归属校验拦住。
type connectorRunStream struct {
	mu         sync.Mutex
	lastSeq    int64
	lastNative string
	claude     *cli.TurnAccumulator
	pi         *cli.PiCollector
}

var connectorRunStreams sync.Map // "session:epoch" -> *connectorRunStream

func connectorRunStreamFor(sessionID, epoch int64) *connectorRunStream {
	key := fmt.Sprintf("%d:%d", sessionID, epoch)
	if v, ok := connectorRunStreams.Load(key); ok {
		return v.(*connectorRunStream)
	}
	st := &connectorRunStream{claude: &cli.TurnAccumulator{}, pi: &cli.PiCollector{}}
	actual, _ := connectorRunStreams.LoadOrStore(key, st)
	return actual.(*connectorRunStream)
}

func releaseConnectorRunStream(sessionID, epoch int64) {
	connectorRunStreams.Delete(fmt.Sprintf("%d:%d", sessionID, epoch))
}

// ---------- 判定与配置 ----------

func isConnectorRunSession(sess db.AgentSession) bool {
	_, ok := db.ParseConnectorExecutionOwner(sess.ExecutionOwner)
	return ok
}

// windowsConnectorConn 判定连接是否由本机连接器执行；不借 is_local_endpoint 猜测。
func windowsConnectorConn(conn db.AgentConnection) bool {
	return conn.ExecutionLocation == "windows_connector" && conn.ConnectorID != nil
}

func (s *Server) connectorDeviceOnline(c *db.AgentConnector) bool {
	return c != nil && c.Status == "active" && c.LastSeenAt != nil && time.Since(*c.LastSeenAt) < connectorOnlineFor
}

// connectorRunBypass 决定 Windows 运行能否带「跳过权限确认」：连接默认 false，
// 只有连接本身显式开启、且部署级 agent_platforms.connector_allow_bypass=1
// （运维显式确认）时才为 true。两处确认缺一不可，避免静默落到全权限执行。
func (s *Server) connectorRunBypass(conn db.AgentConnection) bool {
	if !conn.BypassPerms {
		return false
	}
	v, ok, err := s.m.pg.GetSetting("agent_platforms.connector_allow_bypass")
	if err != nil || !ok {
		return false
	}
	return strings.TrimSpace(v) == "1"
}

func connectorRunTimeout(conn db.AgentConnection) time.Duration {
	if conn.TimeoutMs > 0 {
		return time.Duration(conn.TimeoutMs) * time.Millisecond
	}
	return 30 * time.Minute
}

// ---------- 派题（连接器执行） ----------

// ahDispatchConnectorRun 只登记会话与一次性启动授权：进程由连接器 claim 后在本机创建。
func (s *Server) ahDispatchConnectorRun(w http.ResponseWriter, r *http.Request, conn db.AgentConnection, taskID int64, dbTask *db.Task, requestID string) {
	dev, err := s.m.pg.AgentConnectorByID(*conn.ConnectorID)
	if err != nil || dev == nil || dev.Status != "active" {
		writeErr(w, 400, "连接器已撤销或不存在，请重新配对")
		return
	}
	title := dbTask.Name
	if title == "" {
		title = "task-" + strconv.FormatInt(taskID, 10)
	}
	v, _ := viewerFrom(r)
	owner := db.ConnectorExecutionOwner(dev.ID)
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID:      conn.ID,
		TaskID:      taskID,
		Kind:        "cli",
		RuntimeKind: cli.RuntimeKindFor(conn.AdapterKind),
		Title:       title,
		CreatedBy:   v.ID,
		Owner:       owner,
		RequestID:   strings.TrimSpace(requestID),
	})
	if err != nil {
		if errors.Is(err, db.ErrTaskBusy) {
			writeErr(w, http.StatusConflict, "任务已有进行中的执行，请等待结束或取消后再派发")
			return
		}
		writeErr(w, 500, "创建会话失败: "+err.Error())
		return
	}
	if _, err := s.m.pg.CreateAgentConnectorStart(db.AgentConnectorStartReq{
		ConnectorID: dev.ID, ConnectionID: conn.ID, SessionID: sessID, TaskID: taskID, Epoch: 1,
	}); err != nil {
		_, _ = s.m.pg.CloseAgentRun(sessID, owner, 1, "failed", "start_record_failed")
		writeErr(w, 500, "登记启动授权失败: "+err.Error())
		return
	}
	run := cliRun{
		SessionID: sessID, Owner: owner, Epoch: 1, Remote: true,
		Deadline: time.Now().Add(connectorRunTimeout(conn)),
	}
	go s.watchAgentLease(run)
	go s.watchConnectorRunDeadline(run)
	detail, _ := json.Marshal(map[string]any{
		"task_id": taskID, "connection_id": conn.ID, "connector_id": dev.ID,
		"kind": "cli", "execution_location": conn.ExecutionLocation,
	})
	_ = s.m.pg.InsertPlatformAudit("agenthub_dispatch_created", v.ID, "agent_session", sessID, string(detail))
	writeJSON(w, 200, map[string]any{
		"session_id": sessID, "session_status": "running",
		"execution_location": conn.ExecutionLocation,
		"connector_id":       dev.ID,
		"connector_online":   s.connectorDeviceOnline(dev),
	})
}

// watchConnectorRunDeadline 到墙钟截止就下发停止命令；真正杀树由连接器执行。
func (s *Server) watchConnectorRunDeadline(run cliRun) {
	if run.Deadline.IsZero() {
		return
	}
	timer := time.NewTimer(time.Until(run.Deadline))
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return
	case <-timer.C:
	}
	sess, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil || !isConnectorRunSession(sess) {
		return
	}
	if sess.Status != "open" && sess.Status != "awaiting_reply" {
		return
	}
	if _, _, err := s.requestConnectorRunStop(sess, connector.RunFinalStatusFailed, "timeout"); err != nil {
		log.Printf("[agenthub] 会话 %d 超时停止命令下发失败: %v", run.SessionID, err)
	}
}

// requestConnectorRunStop 下发停止命令并回收本会话令牌。返回的 bool 表示是否新入队；
// 已有一条未 ack 的命令时复用——平台侧「停止待确认」只对应一条命令。
func (s *Server) requestConnectorRunStop(sess db.AgentSession, finalStatus, reason string) (db.ConnectorRunStop, bool, error) {
	connectorID, ok := db.ParseConnectorExecutionOwner(sess.ExecutionOwner)
	if !ok {
		return db.ConnectorRunStop{}, false, errors.New("会话不属于连接器运行")
	}
	dev, err := s.m.pg.AgentConnectorByID(connectorID)
	if err != nil {
		return db.ConnectorRunStop{}, false, err
	}
	if dev == nil {
		return db.ConnectorRunStop{}, false, db.ErrConnectorNotFound
	}
	stop, created, err := s.m.pg.RequestConnectorRunStop(connectorID, dev.OwnerID, sess.ID, sess.LeaseEpoch, finalStatus, reason)
	if err != nil {
		return stop, false, err
	}
	s.revokeAgentToken(sess.ID)
	return stop, created, nil
}

// stopAgentRunAfterTerminal 在平台已裁决后停止运行：本地 CLI 直接杀进程树，
// Windows 运行改为下发停止命令并等待设备 ack（终态在 ack 后落库）。
func (s *Server) stopAgentRunAfterTerminal(sess db.AgentSession, finalStatus, reason string) {
	if isExecutorRunSession(sess) {
		if _, _, err := s.requestExecutorRunStop(sess, finalStatus, reason); err != nil {
			log.Printf("[agenthub] 会话 %d 登记隔离停止意图失败: %v", sess.ID, err)
		}
		return
	}
	if isConnectorRunSession(sess) {
		if _, _, err := s.requestConnectorRunStop(sess, finalStatus, reason); err != nil {
			log.Printf("[agenthub] 会话 %d 下发停止命令失败: %v", sess.ID, err)
		}
		return
	}
	s.cliSup().Cancel(sess.ID)
}

// ---------- 设备端：领取启动授权 ----------

func (s *Server) ahConnectorRunClaim(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req connector.RunClaimRequest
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
	start, err := s.m.pg.ClaimAgentConnectorStart(dev.ID)
	if err != nil {
		writeErr(w, 500, "领取启动授权失败")
		return
	}
	resp := connector.RunClaimResponse{ProtocolVersion: connector.ProtocolVersion, ServerTime: time.Now().UTC()}
	if start == nil {
		writeJSON(w, 200, resp)
		return
	}
	// 取消可能早于本次领取：已下发停止命令时不再生成启动载荷——没有进程要停，
	// 直接把授权与终态收敛，连接器拿到 run 为空（取消在 claim 后零新进程）。
	pending, perr := s.m.pg.PendingConnectorRunStop(dev.ID, start.SessionID, start.Epoch)
	if perr != nil {
		writeErr(w, 500, "读取停止命令失败")
		return
	}
	if pending != nil {
		s.settleConnectorRunBeforeStart(dev, start, pending)
		writeJSON(w, 200, resp)
		return
	}
	payload, err := s.buildConnectorRunStart(dev, start)
	if err != nil {
		// 授权与当前会话/配置不一致：记录失败并拒绝本次启动，绝不半途执行。
		_, _ = s.m.pg.MarkAgentConnectorStart(start.SessionID, start.Epoch, "failed", "claim_rejected")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "启动授权不可用: " + err.Error(), "code": "run_claim_rejected",
		})
		return
	}
	resp.Run = payload
	writeJSON(w, 200, resp)
}

// settleConnectorRunBeforeStart 收敛「领取前已取消」的授权：确认停止命令、
// 关闭会话与启动记录。此时没有任何进程，所以 ack 语义等价于“确认无运行”。
func (s *Server) settleConnectorRunBeforeStart(dev *db.AgentConnector, start *db.AgentConnectorStart, stop *db.ConnectorRunStop) {
	_, _ = s.m.pg.AckConnectorRunStop(dev.ID, start.SessionID, start.Epoch)
	_, _ = s.m.pg.MarkAgentConnectorStart(start.SessionID, start.Epoch, "stopped", stop.Reason)
	s.revokeAgentToken(start.SessionID)
	releaseConnectorRunStream(start.SessionID, start.Epoch)
	_, _ = s.m.pg.CloseAgentRun(start.SessionID, db.ConnectorExecutionOwner(dev.ID), start.Epoch, stop.FinalStatus, stop.Reason)
}

// buildConnectorRunStart 组装一次性启动载荷：argv 取本机发现项，prompt 取题面，
// profile 来源附本次运行的配置快照（含密钥，只在本通道出现一次）。
func (s *Server) buildConnectorRunStart(dev *db.AgentConnector, start *db.AgentConnectorStart) (*connector.RunStartPayload, error) {
	conn, err := s.m.pg.AgentConnectionByID(start.ConnectionID)
	if err != nil {
		return nil, err
	}
	if !windowsConnectorConn(conn) || *conn.ConnectorID != dev.ID {
		return nil, errors.New("连接未绑定该连接器")
	}
	sess, err := s.m.pg.AgentSessionByID(start.SessionID)
	if err != nil {
		return nil, err
	}
	if sess.Status != "open" && sess.Status != "awaiting_reply" {
		return nil, errors.New("会话已结束")
	}
	if sess.LeaseEpoch != start.Epoch || sess.ExecutionOwner != db.ConnectorExecutionOwner(dev.ID) {
		return nil, errors.New("会话租约与启动授权不一致")
	}
	runtimeKind := cli.RuntimeKindFor(conn.AdapterKind)
	if runtimeKind != connector.RuntimeClaude && runtimeKind != connector.RuntimePi {
		return nil, errors.New("Windows 连接只支持 claude/pi 运行协议")
	}
	if sess.TaskID == nil || *sess.TaskID <= 0 {
		return nil, errors.New("会话未绑定题目")
	}
	task, err := s.m.pg.GetTask(*sess.TaskID)
	if err != nil || task == nil {
		return nil, errors.New("任务不存在")
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(*sess.TaskID)
	if err != nil {
		return nil, err
	}
	cps, err := s.m.pg.ListCheckpoints(*sess.TaskID)
	if err != nil {
		return nil, err
	}
	argv, err := s.connectorRunArgv(conn, runtimeKind)
	if err != nil {
		return nil, err
	}
	runCfg, fingerprint, err := s.connectorRunConfig(conn, runtimeKind)
	if err != nil {
		return nil, err
	}
	timeout := connectorRunTimeout(conn)
	return &connector.RunStartPayload{
		ProtocolVersion:   connector.ProtocolVersion,
		SessionID:         start.SessionID,
		Epoch:             start.Epoch,
		ConnectionID:      conn.ID,
		TaskID:            *sess.TaskID,
		ConnectorID:       dev.ID,
		RuntimeKind:       runtimeKind,
		Argv:              argv,
		Prompt:            buildCLIDispatchPrompt(task, card, cps),
		TimeoutMS:         int(timeout / time.Millisecond),
		Deadline:          time.Now().Add(timeout).UTC(),
		ConfigSource:      normalizeConnConfigSource(conn.ConfigSource),
		ConfigFingerprint: fingerprint,
		RunConfig:         runCfg,
		MCP: &connector.RunMCPPayload{
			URL:   s.mcpBaseURL() + "/mcp",
			Token: s.issueAgentToken(start.SessionID),
		},
		BypassPerms: s.connectorRunBypass(conn),
	}, nil
}

// connectorRunArgv 只接受本机登记的结构化 argv：网页下发的自由 command 不能用于
// Windows 执行（R4），所以缺发现项时直接拒绝而不是退回 command 字段。
func (s *Server) connectorRunArgv(conn db.AgentConnection, runtimeKind string) ([]string, error) {
	if conn.DiscoveredClientID == nil {
		return nil, errors.New("连接未绑定本机发现项")
	}
	client, err := s.m.pg.AgentDiscoveredClientByID(*conn.DiscoveredClientID)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("发现项不存在")
	}
	if conn.ConnectorID == nil || client.ConnectorID != *conn.ConnectorID {
		return nil, errors.New("发现项不属于该连接器")
	}
	if client.Status == "removed" {
		return nil, errors.New("发现项已移除")
	}
	if client.RuntimeKind != "" && client.RuntimeKind != runtimeKind {
		return nil, errors.New("发现项运行时与连接不一致")
	}
	var argv []string
	if err := json.Unmarshal(client.Argv, &argv); err != nil || len(argv) == 0 {
		return nil, errors.New("发现项缺少可执行 argv")
	}
	return argv, nil
}

// normalizeConnConfigSource 收敛配置来源两种拼写：schema 落库值是 llm_profile，
// connector 包的常量是 profile；两者必须映射到同一分支，否则 Windows 运行会误判
// 「沿用客户端配置」而静默使用本地凭据。
func normalizeConnConfigSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "llm_profile", connector.ConfigSourceProfile:
		return connector.ConfigSourceProfile
	case "client", "":
		return connector.ConfigSourceClient
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// connectorRunConfig 返回 profile 来源的一次性配置快照与指纹；沿用客户端配置时
// 只返回空载荷（连接器本机按白名单只读导入，密钥不上传也不下载）。
func (s *Server) connectorRunConfig(conn db.AgentConnection, runtimeKind string) (*connector.RunConfigPayload, string, error) {
	switch normalizeConnConfigSource(conn.ConfigSource) {
	case "", connector.ConfigSourceClient:
		return nil, "", nil
	case connector.ConfigSourceProfile:
		if conn.LLMProfileID == nil {
			return nil, "", errors.New("连接未绑定 LLM profile")
		}
		profile, err := s.m.pg.ProfileByID(*conn.LLMProfileID)
		if err != nil {
			return nil, "", err
		}
		if profile == nil {
			return nil, "", errors.New("LLM profile 不存在")
		}
		plan, err := connector.BuildProfileConfig(runtimeKind, profileInputFromDB(*profile))
		if err != nil {
			return nil, "", err
		}
		files := make([]connector.RunConfigFile, 0, len(plan.Files))
		for _, f := range plan.Files {
			files = append(files, connector.RunConfigFile{Path: f.Path, Content: f.Content, Mode: uint32(f.Mode)})
		}
		warnings := append([]string(nil), plan.Warnings...)
		for _, iss := range plan.Unsupported {
			warnings = append(warnings, "字段 "+iss.Field+" 未迁移："+iss.Reason)
		}
		return &connector.RunConfigPayload{
			RuntimeKind:  plan.RuntimeKind,
			ConfigSource: plan.ConfigSource,
			ConfigDirVar: plan.ConfigDirVar,
			APIKind:      plan.APIKind,
			ProviderID:   plan.ProviderID,
			Files:        files,
			Fingerprint:  plan.Fingerprint,
			SecretHint:   profile.APIKeyHint,
			Warnings:     warnings,
		}, plan.Fingerprint, nil
	default:
		return nil, "", fmt.Errorf("未知配置来源: %s", conn.ConfigSource)
	}
}

// ---------- 设备端：运行归属校验 ----------

// connectorRunForDevice 校验设备归属与 epoch；返回 nil 表示已写出错误响应。
func (s *Server) connectorRunForDevice(w http.ResponseWriter, dev *db.AgentConnector, sessionID, epoch int64) *db.ConnectorRunSession {
	run, err := s.m.pg.ConnectorRunSession(dev.ID, sessionID)
	if err != nil {
		writeErr(w, 500, "读取运行失败")
		return nil
	}
	if run == nil {
		writeErr(w, 404, "运行不存在")
		return nil
	}
	if run.Epoch != epoch {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "运行 epoch 已过期", "code": "epoch_mismatch"})
		return nil
	}
	return run
}

func connectorRunActive(run *db.ConnectorRunSession) bool {
	return run != nil && (run.Status == "open" || run.Status == "awaiting_reply")
}

// ---------- 设备端：输出事件 ----------

func (s *Server) ahConnectorRunEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, connectorRunBodyLimit)
	var req connector.RunEventsRequest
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
	run := s.connectorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	if !connectorRunActive(run) {
		// 终态之后到达的输出一律拒绝：迟到事件不能改写终态（R15）。
		writeJSON(w, http.StatusConflict, map[string]any{"error": "运行已结束，拒绝写入输出", "code": "run_closed"})
		return
	}
	accepted, last := s.acceptConnectorRunEvents(run, req.Events)
	if accepted > 0 {
		_, _ = s.m.pg.MarkAgentConnectorStart(run.SessionID, run.Epoch, "started", "")
		_ = s.m.pg.TouchAgentOutput(run.SessionID, run.ExecutionOwner, run.Epoch)
	}
	writeJSON(w, 200, connector.RunEventsResponse{
		ProtocolVersion: connector.ProtocolVersion,
		Accepted:        accepted,
		LastSeq:         last,
		ServerTime:      time.Now().UTC(),
	})
}

// acceptConnectorRunEvents 按 seq 单调去重并落 assistant 回合；stderr 只计数不落库
// （客户端诊断可能含凭据，写进回合等于把秘密留在业务库）。
func (s *Server) acceptConnectorRunEvents(run *db.ConnectorRunSession, events []connector.RunEvent) (int, int64) {
	st := connectorRunStreamFor(run.SessionID, run.Epoch)
	st.mu.Lock()
	defer st.mu.Unlock()
	accepted := 0
	for _, ev := range events {
		if ev.Seq <= st.lastSeq {
			continue
		}
		st.lastSeq = ev.Seq
		accepted++
		if ev.Stream != connector.StreamStdout {
			continue
		}
		for _, rec := range st.feed(run.RuntimeKind, ev.Text) {
			var tools []byte
			if len(rec.ToolEvents) > 0 {
				tools, _ = json.Marshal(redactToolEvents(rec.ToolEvents))
			}
			_, _ = s.m.pg.InsertAgentTurn(run.SessionID, rec.Role, rec.Content, tools, 0)
		}
	}
	if run.RuntimeKind == "pi" && st.pi.SessionID != "" && st.pi.SessionID != st.lastNative {
		st.lastNative = st.pi.SessionID
		_ = s.m.pg.SetAgentNativeSessionID(run.SessionID, run.ExecutionOwner, run.Epoch, st.pi.SessionID)
	}
	return accepted, st.lastSeq
}

func (st *connectorRunStream) feed(runtimeKind, line string) []cli.TurnRecord {
	if runtimeKind == "pi" {
		ev, ok := cli.ParsePiLine([]byte(line))
		if !ok {
			return nil
		}
		return st.pi.Feed(ev)
	}
	ev, ok, err := cli.ParseClaudeLine([]byte(line))
	if err != nil || !ok {
		return nil
	}
	st.claude.Feed(ev)
	switch ev.Type {
	case "result", "message", "text", "tool":
		return st.claude.Flush()
	}
	return nil
}

// ---------- 设备端：租约校验 ----------

func (s *Server) ahConnectorRunLease(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req connector.RunLeaseRequest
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
	run := s.connectorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	if !connectorRunActive(run) {
		writeJSON(w, 200, connector.RunLeaseResponse{
			ProtocolVersion: connector.ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: connectorRunFinalStatus(run.Status), Reason: "run_closed",
			ServerTime: time.Now().UTC(),
		})
		return
	}
	pending, err := s.m.pg.PendingConnectorRunStop(dev.ID, run.SessionID, run.Epoch)
	if err != nil {
		writeErr(w, 500, "读取停止命令失败")
		return
	}
	if pending != nil {
		writeJSON(w, 200, connector.RunLeaseResponse{
			ProtocolVersion: connector.ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: pending.FinalStatus, Reason: pending.Reason,
			ServerTime: time.Now().UTC(),
		})
		return
	}
	leaseMS := req.LeaseMS
	if leaseMS == 0 {
		leaseMS = connectorRunLeaseMinMS
	}
	if leaseMS < connectorRunLeaseMinMS {
		leaseMS = connectorRunLeaseMinMS
	}
	if leaseMS > connectorRunLeaseMaxMS {
		leaseMS = connectorRunLeaseMaxMS
	}
	ttl := time.Duration(leaseMS) * time.Millisecond
	ok, err := s.m.pg.RenewAgentLease(run.SessionID, db.ConnectorExecutionOwner(dev.ID), run.Epoch, ttl)
	if err != nil {
		writeErr(w, 500, "续租失败")
		return
	}
	if !ok {
		writeJSON(w, 200, connector.RunLeaseResponse{
			ProtocolVersion: connector.ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: connector.RunFinalStatusCanceled, Reason: "lease_lost",
			ServerTime: time.Now().UTC(),
		})
		return
	}
	// 设备心跳续租：一次租约请求把该设备名下所有在跑的 Windows 运行租约推后，
	// 长于单次 TTL 的运行不会因为「平台没有本地进程」被判失效。
	_, _ = s.m.pg.RenewConnectorAgentLeases(dev.ID, db.DefaultAgentLeaseTTL)
	expires := time.Now().Add(db.DefaultAgentLeaseTTL).UTC()
	writeJSON(w, 200, connector.RunLeaseResponse{
		ProtocolVersion: connector.ProtocolVersion, Valid: true,
		LeaseExpiresAt: &expires, ServerTime: time.Now().UTC(),
	})
}

func connectorRunFinalStatus(sessionStatus string) string {
	switch sessionStatus {
	case "done":
		return connector.RunFinalStatusDone
	case "failed":
		return connector.RunFinalStatusFailed
	default:
		return connector.RunFinalStatusCanceled
	}
}

// ---------- 设备端：停止确认 ----------

// ahConnectorRunStop 是停止命令的 ack：平台在此落终态。终态以平台记录的停止命令为准，
// 连接器自报 done 一律拒绝（flag 只能由平台探针裁决）。
func (s *Server) ahConnectorRunStop(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req connector.RunStopRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireConnectorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error(), "code": "final_status_rejected"})
		return
	}
	run := s.connectorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	owner := db.ConnectorExecutionOwner(dev.ID)
	pending, err := s.m.pg.PendingConnectorRunStop(dev.ID, run.SessionID, run.Epoch)
	if err != nil {
		writeErr(w, 500, "读取停止命令失败")
		return
	}
	var finalStatus, reason string
	switch {
	case pending != nil:
		finalStatus, reason = pending.FinalStatus, pending.Reason
	case strings.TrimSpace(req.FinalStatus) == connector.RunFinalStatusDone:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "运行完成必须由平台裁决，连接器不能自报 done", "code": "final_status_rejected",
		})
		return
	case strings.TrimSpace(req.FinalStatus) == connector.RunFinalStatusCanceled:
		finalStatus, reason = connector.RunFinalStatusCanceled, firstNonEmpty(req.Reason, "connector_stopped")
	default:
		finalStatus, reason = connector.RunFinalStatusFailed, firstNonEmpty(req.Reason, "run_exited")
	}
	_, _ = s.m.pg.AckConnectorRunStop(dev.ID, run.SessionID, run.Epoch)
	_, _ = s.m.pg.MarkAgentConnectorStart(run.SessionID, run.Epoch, "stopped", reason)
	s.revokeAgentToken(run.SessionID)
	releaseConnectorRunStream(run.SessionID, run.Epoch)
	status := finalStatus
	won, err := s.m.pg.CloseAgentRun(run.SessionID, owner, run.Epoch, finalStatus, reason)
	if err != nil {
		writeErr(w, 500, "落终态失败")
		return
	}
	if !won {
		// 已有终态（另一条路径先落库）：回真实状态，连接器按它对账。
		if cur, e := s.m.pg.AgentSessionByID(run.SessionID); e == nil {
			status = cur.Status
		}
	} else if finalStatus == connector.RunFinalStatusDone && run.TaskID != nil {
		s.completeTaskIfEvidenceDone(*run.TaskID, run.SessionID)
	}
	writeJSON(w, 200, connector.RunStopResponse{
		ProtocolVersion: connector.ProtocolVersion, OK: true,
		SessionStatus: status, ServerTime: time.Now().UTC(),
	})
}

func firstNonEmpty(v, fallback string) string {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return fallback
}

// ---------- 路由 ----------

// ConnectorRunDevicePaths 是本单元新增的设备端路径清单。requireAuth 的精确豁免表由
// server.go 主控接线：接线时把这里的结果并入 connectorDevicePaths，否则设备请求会
// 被 JWT 中间件拦下。
func ConnectorRunDevicePaths() []string {
	return []string{
		"/api/agenthub/connector/runs/claim",
		"/api/agenthub/connector/runs/events",
		"/api/agenthub/connector/runs/lease",
		"/api/agenthub/connector/runs/stop",
	}
}

// registerAgentConnectorRunRoutes 挂在 /api 鉴权 mux 上（主控在 Handler 里调用）。
func (s *Server) registerAgentConnectorRunRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/agenthub/connector/runs/claim", s.ahConnectorRunClaim)
	mux.HandleFunc("POST /api/agenthub/connector/runs/events", s.ahConnectorRunEvents)
	mux.HandleFunc("POST /api/agenthub/connector/runs/lease", s.ahConnectorRunLease)
	mux.HandleFunc("POST /api/agenthub/connector/runs/stop", s.ahConnectorRunStop)
}
