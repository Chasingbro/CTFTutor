package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// guest↔executor stdio 帧协议（计划 2026-11-23 U6 / KTD6）。
//
// 隔离容器/VM 内的 guest 没有网络出口，也不持设备 token：它把 MCP 与模型请求写成
// JSONL 帧（stdout），由 executor 转成固定平台端点（/mcp/worker、/worker/model）的
// 调用，再把结果/事件写成帧回到 guest stdin。能力令牌只在 executor 进程内存里，
// guest 帧无法提供 URL、provider key、headers、profile 或端点覆盖。
//
// 两条车道共用同一管道：控制帧（握手、续租、stop）走优先车道，模型流与 MCP 响应
// 走批量车道。5 秒续租排在数 MB 模型帧后面会让 30 秒租约误过期，因此写端永远先排空
// 控制车道。
//
// 限额沿用模型中继常量：单帧 ≤ MaxModelFrameBytes（256 KiB），单次调用响应累计
// ≤ MaxModelCallBytes（8 MiB）；超限先取消上游再回错误帧，不把积压继续转发。请求
// 侧只允许一帧（平台中继自身按同一上限解码请求），因此分片只对超大事件/完整响应
// 生效——它们本就不是合法帧，直接按超限处理。

const (
	// WorkerTransportVersion 是 guest 管道协议的独立版本号，与 RunProtocolVersion、
	// ModelProtocolVersion 无关；握手不一致即不 ready。
	WorkerTransportVersion = 1

	WorkerFrameHello       = "hello"
	WorkerFrameHelloAck    = "hello_ack"
	WorkerFrameMCP         = "mcp"
	WorkerFrameMCPResult   = "mcp_result"
	WorkerFrameModel       = "model"
	WorkerFrameModelCancel = "model_cancel"
	WorkerFrameModelEvent  = "model_event"
	WorkerFrameModelResult = "model_result"
	WorkerFrameRenew       = "renew"
	WorkerFrameRenewResult = "renew_result"
	WorkerFrameStop        = "stop"
	WorkerFrameStopAck     = "stop_ack"
	WorkerFrameError       = "error"

	WorkerLaneControl = "control"
	WorkerLaneBulk    = "bulk"

	// 错误码是固定枚举：guest 据此决定重试/结束，不解析自由文本。
	WorkerErrorProtocol = "protocol_error"
	WorkerErrorRejected = "rejected"
	WorkerErrorLimit    = "limit_exceeded"
	WorkerErrorStopped  = "stopped"
	WorkerErrorUpstream = "upstream_error"

	// workerMaxPipeBytes 是单次会话全管道累计的次级护栏；主护栏是每帧/每调用上限
	// 与平台预算。
	workerMaxPipeBytes = 256 << 20
	workerMaxTools     = 64
	workerMaxSlots     = 8
	workerControlQueue = 16
	workerBulkQueue    = 32
	// workerFrameSlack 留出 JSON 外壳（type/seq/payload 键名）的余量。
	workerFrameSlack = 512
)

var (
	ErrWorkerTransportInvalid = errors.New("worker pipe protocol invalid")
	// ErrWorkerFrameOversize 让调用方把「帧太大」与「管道已坏」分开处理：前者取消
	// 上游调用，后者直接结束会话。
	ErrWorkerFrameOversize = errors.New("worker pipe frame oversize")
	// ErrWorkerRelayRejected 表示平台按策略拒绝（越权/停止/代次失效），不是传输故障。
	ErrWorkerRelayRejected = errors.New("worker relay rejected")
	// errWorkerPipeStopped 是 guest 收到 stop 控制帧后的有序停止。
	errWorkerPipeStopped = errors.New("worker pipe stopped")
)

// WorkerFrame 是 guest 管道上唯一的一行一帧线格式。
//
// Seq 由写端按发送顺序分配（调用方设置值会被覆盖），读端要求严格单调递增。载荷按
// type 严格解码（拒绝未知字段），因此不同帧类型不可能夹带授权参数。
type WorkerFrame struct {
	Type    string          `json:"type"`
	Seq     int64           `json:"seq"`
	ID      int64           `json:"id,omitempty"`
	CallID  string          `json:"call_id,omitempty"`
	Slot    int             `json:"slot,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Lane 报告帧所在车道：控制帧优先发送，不会被模型流背压饿死。
func (f WorkerFrame) Lane() string {
	switch f.Type {
	case WorkerFrameHello, WorkerFrameHelloAck, WorkerFrameRenew, WorkerFrameRenewResult,
		WorkerFrameStop, WorkerFrameStopAck, WorkerFrameError:
		return WorkerLaneControl
	default:
		return WorkerLaneBulk
	}
}

// Validate 只校验信封与字段组合；类型化载荷由使用方严格解码。
func (f WorkerFrame) Validate() error {
	if f.Seq <= 0 {
		return fmt.Errorf("%w: seq 必须为正", ErrWorkerTransportInvalid)
	}
	if f.Slot < 0 || f.Slot > workerMaxSlots {
		return fmt.Errorf("%w: slot %d", ErrWorkerTransportInvalid, f.Slot)
	}
	switch f.Type {
	case WorkerFrameHello, WorkerFrameStop, WorkerFrameStopAck:
		if f.CallID != "" {
			return fmt.Errorf("%w: %s 帧不能携带 call_id", ErrWorkerTransportInvalid, f.Type)
		}
	case WorkerFrameMCP, WorkerFrameRenew:
		if f.ID <= 0 || f.CallID != "" {
			return fmt.Errorf("%w: %s 帧需要请求 id", ErrWorkerTransportInvalid, f.Type)
		}
	case WorkerFrameMCPResult, WorkerFrameRenewResult, WorkerFrameHelloAck:
		if f.ID <= 0 || f.CallID != "" {
			return fmt.Errorf("%w: %s 帧需要请求 id", ErrWorkerTransportInvalid, f.Type)
		}
	case WorkerFrameModel, WorkerFrameModelCancel:
		if f.ID != 0 || !modelRefPattern.MatchString(f.CallID) {
			return fmt.Errorf("%w: %s 帧需要合法 call_id", ErrWorkerTransportInvalid, f.Type)
		}
	case WorkerFrameModelEvent, WorkerFrameModelResult:
		if f.ID != 0 || !modelRefPattern.MatchString(f.CallID) {
			return fmt.Errorf("%w: %s 帧需要合法 call_id", ErrWorkerTransportInvalid, f.Type)
		}
	case WorkerFrameError:
		// 会话级错误可携带 id/call_id 定位，二者都可空。
		if f.CallID != "" && !modelRefPattern.MatchString(f.CallID) {
			return fmt.Errorf("%w: call_id %q", ErrWorkerTransportInvalid, f.CallID)
		}
	default:
		return fmt.Errorf("%w: 未知帧类型 %q", ErrWorkerTransportInvalid, f.Type)
	}
	return nil
}

// ---------- 类型化载荷 ----------

// WorkerHello 是 guest supervisor 的握手声明：固定二进制、协议版本、运行身份、
// 工具清单与 slots。session/epoch 是回显 executor 注入的身份，只用于一致性校验，
// 不构成授权来源。
type WorkerHello struct {
	ProtocolVersion int      `json:"protocol_version"`
	Binary          string   `json:"binary"`
	WorkerVersion   string   `json:"worker_version"`
	RuntimeKind     string   `json:"runtime_kind"`
	Tools           []string `json:"tools"`
	Slots           int      `json:"slots"`
	SessionID       int64    `json:"session_id"`
	Epoch           int64    `json:"epoch"`
}

func (h WorkerHello) Validate() error {
	if h.ProtocolVersion != WorkerTransportVersion {
		return fmt.Errorf("%w: 管道协议版本 %d", ErrWorkerTransportInvalid, h.ProtocolVersion)
	}
	if !strings.HasPrefix(h.Binary, "/") || strings.Contains(h.Binary, "..") || strings.ContainsAny(h.Binary, " \t\r\n\x00") {
		return fmt.Errorf("%w: 二进制路径 %q", ErrWorkerTransportInvalid, h.Binary)
	}
	if !modelToolNamePattern.MatchString(h.WorkerVersion) {
		return fmt.Errorf("%w: worker 版本 %q", ErrWorkerTransportInvalid, h.WorkerVersion)
	}
	if h.RuntimeKind != KindBuiltinWorker {
		return fmt.Errorf("%w: 运行身份 %q", ErrWorkerTransportInvalid, h.RuntimeKind)
	}
	if h.Slots < 1 || h.Slots > workerMaxSlots {
		return fmt.Errorf("%w: slots %d", ErrWorkerTransportInvalid, h.Slots)
	}
	if len(h.Tools) > workerMaxTools {
		return fmt.Errorf("%w: 工具清单过长", ErrWorkerTransportInvalid)
	}
	for _, name := range h.Tools {
		if !modelToolNamePattern.MatchString(name) {
			return fmt.Errorf("%w: 工具名 %q", ErrWorkerTransportInvalid, name)
		}
	}
	if h.SessionID <= 0 || h.Epoch <= 0 {
		return fmt.Errorf("%w: 缺少 session/epoch 回显", ErrWorkerTransportInvalid)
	}
	return nil
}

// WorkerHelloAck 是 executor 对握手的一次性应答；deadline 让 guest 知道本次运行硬截止。
type WorkerHelloAck struct {
	ProtocolVersion int       `json:"protocol_version"`
	SessionID       int64     `json:"session_id"`
	Epoch           int64     `json:"epoch"`
	Slots           int       `json:"slots"`
	Deadline        time.Time `json:"deadline"`
}

// WorkerMCPCall 是一帧协作 MCP 请求（只允许 tools/call）。
type WorkerMCPCall struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// WorkerMCPResult 是 MCP/续租请求的结果；Error 非空即失败。
type WorkerMCPResult struct {
	Result json.RawMessage   `json:"result,omitempty"`
	Error  *WorkerError `json:"error,omitempty"`
}

// WorkerError 是固定错误码加脱敏短文本，不回 SQL/路径/令牌。
type WorkerError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

func (e WorkerError) Validate() error {
	switch e.Code {
	case WorkerErrorProtocol, WorkerErrorRejected, WorkerErrorLimit, WorkerErrorStopped, WorkerErrorUpstream:
	default:
		return fmt.Errorf("%w: 错误码 %q", ErrWorkerTransportInvalid, e.Code)
	}
	if len(e.Message) > MaxModelErrorTextBytes {
		return fmt.Errorf("%w: 错误文本超限", ErrWorkerTransportInvalid)
	}
	return nil
}

// WorkerModelCall 是一次模型中继请求：intent/generation 供平台按能力校验领取，
// 不作为 executor 的授权依据。
type WorkerModelCall struct {
	IntentID   int64                `json:"intent_id"`
	Generation int64                `json:"generation"`
	Stream     bool                 `json:"stream"`
	Request    CompletionRequestDTO `json:"request"`
}

func (c WorkerModelCall) Validate() error {
	if c.IntentID <= 0 || c.Generation <= 0 {
		return fmt.Errorf("%w: 模型调用缺少意图/代次", ErrWorkerTransportInvalid)
	}
	return c.Request.Validate()
}

// WorkerRenew 是 supervisor 固定轮询的续租控制帧（转发为 renew_work 工具调用）。
type WorkerRenew struct {
	IntentID   int64 `json:"intent_id"`
	Generation int64 `json:"generation"`
	ControlSeq int64 `json:"control_seq"`
}

func (r WorkerRenew) Validate() error {
	if r.IntentID <= 0 || r.Generation <= 0 || r.ControlSeq < 0 {
		return fmt.Errorf("%w: 续租载荷非法", ErrWorkerTransportInvalid)
	}
	return nil
}

// WorkerStop 是 executor 下发的停止指令；reason 只写终态原因，不含题面内容。
type WorkerStop struct {
	Reason string `json:"reason,omitempty"`
}

func (s WorkerStop) Validate() error {
	if len(s.Reason) > MaxRunReasonBytes {
		return fmt.Errorf("%w: 停止原因超限", ErrWorkerTransportInvalid)
	}
	return nil
}

// WorkerModelCancel 是 guest 提前放弃一次调用：executor 取消上游，不再转发事件。
type WorkerModelCancel struct {
	Reason string `json:"reason,omitempty"`
}

func (c WorkerModelCancel) Validate() error {
	if len(c.Reason) > MaxRunReasonBytes {
		return fmt.Errorf("%w: 取消原因超限", ErrWorkerTransportInvalid)
	}
	return nil
}

// ---------- 编解码 ----------

// EncodeWorkerFrame 编码一帧 JSONL；超过单帧上限返回 ErrWorkerFrameOversize。
func EncodeWorkerFrame(f WorkerFrame) ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWorkerTransportInvalid, err)
	}
	if len(b)+1 > MaxModelFrameBytes {
		return nil, fmt.Errorf("%w: 帧 %d 字节超过 %d", ErrWorkerFrameOversize, len(b)+1, MaxModelFrameBytes)
	}
	return append(b, '\n'), nil
}

func encodeWorkerPayload(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWorkerTransportInvalid, err)
	}
	if len(b)+workerFrameSlack > MaxModelFrameBytes {
		return nil, fmt.Errorf("%w: 载荷 %d 字节超过 %d", ErrWorkerFrameOversize, len(b), MaxModelFrameBytes-workerFrameSlack)
	}
	return b, nil
}

// decodeWorkerPayload 严格解码类型化载荷：未知字段、多余 JSON 值一律拒绝。
func decodeWorkerPayload(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("%w: 缺少载荷", ErrWorkerTransportInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrWorkerTransportInvalid, err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: 载荷必须只含一个 JSON 值", ErrWorkerTransportInvalid)
	}
	return nil
}

// workerFrameReader 逐行读帧：单帧受 256 KiB 约束，seq 必须严格单调递增。
type workerFrameReader struct {
	sc      *bufio.Scanner
	lastSeq int64
	total   int
}

func newWorkerFrameReader(r io.Reader) *workerFrameReader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 8<<10), MaxModelFrameBytes)
	return &workerFrameReader{sc: sc}
}

// Next 返回下一帧；流结束返回 io.EOF，协议/限额错误返回带 ErrWorkerTransportInvalid 的错误。
func (r *workerFrameReader) Next() (WorkerFrame, error) {
	for r.sc.Scan() {
		line := bytes.TrimSpace(r.sc.Bytes())
		if len(line) == 0 {
			continue
		}
		r.total += len(line)
		if r.total > workerMaxPipeBytes {
			return WorkerFrame{}, fmt.Errorf("%w: 会话累计帧字节超限", ErrWorkerTransportInvalid)
		}
		var f WorkerFrame
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return WorkerFrame{}, fmt.Errorf("%w: %v", ErrWorkerTransportInvalid, err)
		}
		if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
			return WorkerFrame{}, fmt.Errorf("%w: 帧必须只含一个 JSON 值", ErrWorkerTransportInvalid)
		}
		if err := f.Validate(); err != nil {
			return WorkerFrame{}, err
		}
		if f.Seq <= r.lastSeq {
			return WorkerFrame{}, fmt.Errorf("%w: seq 必须单调递增（上次 %d，收到 %d）", ErrWorkerTransportInvalid, r.lastSeq, f.Seq)
		}
		r.lastSeq = f.Seq
		return f, nil
	}
	if err := r.sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return WorkerFrame{}, fmt.Errorf("%w: 单帧超过 %d 字节", ErrWorkerFrameOversize, MaxModelFrameBytes)
		}
		return WorkerFrame{}, err
	}
	return WorkerFrame{}, io.EOF
}

// workerFrameWriter 把帧写到单一流上并保证控制车道优先：泵每次先取控制道，只有
// 控制道为空时才取批量道。Seq 在入队前按发送顺序分配。
type workerFrameWriter struct {
	dst      io.Writer
	ctrl     chan []byte
	bulk     chan []byte
	flushed  chan struct{}
	finished chan struct{}
	closeOne sync.Once
	seq      atomic.Int64
	mu       sync.Mutex
	err      error
}

func newWorkerFrameWriter(dst io.Writer) *workerFrameWriter {
	w := &workerFrameWriter{
		dst:      dst,
		ctrl:     make(chan []byte, workerControlQueue),
		bulk:     make(chan []byte, workerBulkQueue),
		flushed:  make(chan struct{}),
		finished: make(chan struct{}),
	}
	go w.run()
	return w
}

// Send 编码并排队一帧；调用方给的 Seq 会被覆盖。
func (w *workerFrameWriter) Send(f WorkerFrame) error {
	if err := w.failure(); err != nil {
		return err
	}
	f.Seq = w.seq.Add(1)
	data, err := EncodeWorkerFrame(f)
	if err != nil {
		return err
	}
	lane := w.bulk
	if f.Lane() == WorkerLaneControl {
		lane = w.ctrl
	}
	select {
	case lane <- data:
		return nil
	case <-w.finished:
		if err := w.failure(); err != nil {
			return err
		}
		return errors.New("worker pipe closed")
	}
}

// Close 先排空已入队的帧，再停泵；不会丢弃已经 Send 成功的数据。
func (w *workerFrameWriter) Close() error {
	w.closeOne.Do(func() { close(w.flushed) })
	<-w.finished
	return w.failure()
}

func (w *workerFrameWriter) run() {
	defer close(w.finished)
	for {
		select {
		case data := <-w.ctrl:
			if !w.write(data) {
				return
			}
			continue
		default:
		}
		select {
		case data := <-w.ctrl:
			if !w.write(data) {
				return
			}
		case data := <-w.bulk:
			if !w.write(data) {
				return
			}
		case <-w.flushed:
			w.drain()
			return
		}
	}
}

func (w *workerFrameWriter) drain() {
	for {
		select {
		case data := <-w.ctrl:
			if !w.write(data) {
				return
			}
		case data := <-w.bulk:
			if !w.write(data) {
				return
			}
		default:
			return
		}
	}
}

func (w *workerFrameWriter) write(data []byte) bool {
	if _, err := w.dst.Write(data); err != nil {
		w.mu.Lock()
		if w.err == nil {
			w.err = err
		}
		w.mu.Unlock()
		return false
	}
	return true
}

func (w *workerFrameWriter) failure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// ---------- 调用登记与限额 ----------

// workerCallRegistry 按 call_id 绑定 slot、取消函数与响应累计字节。同一 call_id
// 只能属于一个 slot：跨 slot 复用即拒绝，避免两个 worker 的流混到一起。
type workerCallRegistry struct {
	mu    sync.Mutex
	calls map[string]*workerCallEntry
}

type workerCallEntry struct {
	slot   int
	cancel context.CancelFunc
	bytes  int
}

func newWorkerCallRegistry() *workerCallRegistry {
	return &workerCallRegistry{calls: map[string]*workerCallEntry{}}
}

func (r *workerCallRegistry) open(callID string, slot int, cancel context.CancelFunc) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.calls[callID]; ok {
		if entry.slot != slot {
			return fmt.Errorf("%w: call_id %q 已属于 slot %d", ErrWorkerTransportInvalid, callID, entry.slot)
		}
		return fmt.Errorf("%w: call_id %q 重复", ErrWorkerTransportInvalid, callID)
	}
	r.calls[callID] = &workerCallEntry{slot: slot, cancel: cancel}
	return nil
}

// add 累加某次调用的响应字节；超过单次调用上限返回 ErrWorkerFrameOversize。
func (r *workerCallRegistry) add(callID string, n int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.calls[callID]
	if !ok {
		return fmt.Errorf("%w: 未登记的调用 %q", ErrWorkerTransportInvalid, callID)
	}
	entry.bytes += n
	if entry.bytes > MaxModelCallBytes {
		return fmt.Errorf("%w: 调用 %q 响应 %d 字节超过 %d", ErrWorkerFrameOversize, callID, entry.bytes, MaxModelCallBytes)
	}
	return nil
}

func (r *workerCallRegistry) close(callID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.calls, callID)
}

// cancel 取消一次在途调用的上游请求；调用登记保留到转发 goroutine 收尾。
func (r *workerCallRegistry) cancel(callID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.calls[callID]
	if !ok {
		return false
	}
	entry.cancel()
	return true
}

// cancelAll 在会话结束时取消所有在途上游调用。
func (r *workerCallRegistry) cancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.calls {
		entry.cancel()
	}
}

// ---------- 平台出站中继 ----------

// WorkerModelTarget 定位一次模型中继调用；平台按能力校验 intent/generation 的领取。
type WorkerModelTarget struct {
	IntentID   int64
	Generation int64
}

// WorkerStreamCall 是一次流式中继调用；Close 取消上游。
type WorkerStreamCall interface {
	Next() (StreamEventDTO, error)
	Close() error
}

// WorkerRelay 是 executor 侧唯一允许的出站能力：固定 MCP 端点与固定模型中继。
type WorkerRelay interface {
	MCP(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
	ModelStream(ctx context.Context, target WorkerModelTarget, req CompletionRequestDTO) (WorkerStreamCall, error)
	ModelComplete(ctx context.Context, target WorkerModelTarget, req CompletionRequestDTO) (CompleteResponseDTO, error)
}

// PlatformRelayConfig 全部来自 executor 受信配置与本次运行授权，guest 无法改写。
type PlatformRelayConfig struct {
	BaseURL    string
	MCPToken   string
	ModelToken string
	Epoch      int64
	// HTTP 允许注入测试用 client（例如伪造平台的 httptest server）；空则用禁用代理
	// 且不跟随跳转的默认 client。
	HTTP *http.Client
}

// PlatformRelay 把 guest 帧转成固定平台端点调用。它以 executor 身份附加能力令牌，
// guest 全程看不到令牌，也没有可提供的 URL/headers。
type PlatformRelay struct {
	base       string
	mcpToken   string
	modelToken string
	epoch      int64
	http       *http.Client
}

func NewPlatformRelay(cfg PlatformRelayConfig) (*PlatformRelay, error) {
	if _, err := NewClient(cfg.BaseURL, "origin-validation-only"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.MCPToken) == "" || strings.TrimSpace(cfg.ModelToken) == "" {
		return nil, errors.New("worker relay requires MCP and model capabilities")
	}
	if cfg.Epoch <= 0 {
		return nil, errors.New("worker relay requires a run epoch")
	}
	client := cfg.HTTP
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	return &PlatformRelay{
		base:       strings.TrimRight(cfg.BaseURL, "/"),
		mcpToken:   cfg.MCPToken,
		modelToken: cfg.ModelToken,
		epoch:      cfg.Epoch,
		http:       client,
	}, nil
}

func (r *PlatformRelay) MCP(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != "tools/call" {
		return nil, errors.New("MCP method rejected")
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": json.RawMessage(params)})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.base+"/mcp/worker", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.mcpToken)
	req.Header.Set("X-CTF-Run-Epoch", fmt.Sprintf("%d", r.epoch))
	if slot := WorkerSlotFromContext(ctx); slot >= 0 {
		req.Header.Set("X-CTF-Worker-Slot", fmt.Sprintf("%d", slot))
	}
	res, err := r.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: MCP transport failed", ErrWorkerRelayRejected)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, MaxClientResponseBytes+1))
	if err != nil || len(raw) > MaxClientResponseBytes {
		return nil, fmt.Errorf("%w: MCP response unreadable", ErrWorkerRelayRejected)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: MCP status %d", ErrWorkerRelayRejected, res.StatusCode)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) != nil || len(envelope.Result) == 0 || len(envelope.Error) > 0 {
		return nil, fmt.Errorf("%w: MCP response invalid", ErrWorkerRelayRejected)
	}
	return envelope.Result, nil
}

func (r *PlatformRelay) postModel(ctx context.Context, target WorkerModelTarget, req CompletionRequestDTO, stream bool) (*http.Response, error) {
	body, err := EncodeModelFrame(req)
	if err != nil {
		return nil, err
	}
	endpoint := r.base + "/worker/model?intent_id=" + fmt.Sprintf("%d", target.IntentID) + "&generation=" + fmt.Sprintf("%d", target.Generation)
	if stream {
		endpoint += "&stream=1"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+r.modelToken)
	if slot := WorkerSlotFromContext(ctx); slot >= 0 {
		httpReq.Header.Set("X-CTF-Worker-Slot", fmt.Sprintf("%d", slot))
	}
	res, err := r.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: model transport failed", ErrWorkerRelayRejected)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%w: model status %d", ErrWorkerRelayRejected, res.StatusCode)
	}
	return res, nil
}

func (r *PlatformRelay) ModelStream(ctx context.Context, target WorkerModelTarget, req CompletionRequestDTO) (WorkerStreamCall, error) {
	res, err := r.postModel(ctx, target, req, true)
	if err != nil {
		return nil, err
	}
	return &httpStreamCall{body: res.Body, sse: newWorkerSSEReader(io.LimitReader(res.Body, MaxModelCallBytes+1))}, nil
}

func (r *PlatformRelay) ModelComplete(ctx context.Context, target WorkerModelTarget, req CompletionRequestDTO) (CompleteResponseDTO, error) {
	res, err := r.postModel(ctx, target, req, false)
	if err != nil {
		return CompleteResponseDTO{}, err
	}
	defer res.Body.Close()
	return DecodeModelCompleteResponse(io.LimitReader(res.Body, MaxModelCallBytes+1))
}

type httpStreamCall struct {
	body io.ReadCloser
	sse  *workerSSEReader
}

func (s *httpStreamCall) Next() (StreamEventDTO, error) {
	frame, err := s.sse.next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return StreamEventDTO{}, io.EOF
		}
		return StreamEventDTO{}, fmt.Errorf("%w: stream unreadable", ErrWorkerRelayRejected)
	}
	return DecodeModelStreamEvent(bytes.NewReader(frame))
}

func (s *httpStreamCall) Close() error { return s.body.Close() }

// workerSSEReader 解析中继的 text/event-stream 帧（每帧 "data: <json>\n\n"）。
// 与 worker/sse.go 同形：executor 不能导入 worker 包（会成环）。
type workerSSEReader struct {
	br *bufio.Reader
}

func newWorkerSSEReader(r io.Reader) *workerSSEReader {
	return &workerSSEReader{br: bufio.NewReader(r)}
}

func (s *workerSSEReader) next() ([]byte, error) {
	var data []byte
	for {
		line, err := s.br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && len(data) > 0 {
				return data, nil
			}
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if len(data) > 0 {
				return data, nil
			}
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "data: "); ok {
			data = append(data, after...)
		} else if after, ok := strings.CutPrefix(trimmed, "data:"); ok {
			data = append(data, after...)
		}
	}
}

// ---------- executor 侧转发器 ----------

// WorkerIdentity 是 executor 启动 guest 时注入的受信身份；hello 必须逐项回显。
type WorkerIdentity struct {
	SessionID   int64
	Epoch       int64
	Slots       int
	RuntimeKind string
}

// WorkerForwarder 驱动一次 guest 会话：读帧、校验握手、把 MCP/模型请求转给平台、
// 写回结果，并在取消/停止时先排控制帧。只有握手通过才调用 OnReady。
type WorkerForwarder struct {
	Relay    WorkerRelay
	Identity WorkerIdentity
	// Tools 是允许的协作工具清单；空则用 CollabToolNames（单一 registry）。
	Tools    []string
	Deadline time.Time
	// Emit 接收 guest stderr 诊断文本，不进入帧。
	Emit func(stream, text string) error
	// OnReady 在握手校验通过后调用一次（内置运行据此上报平台 ready）。
	OnReady func(WorkerHello) error
}

// Serve 阻塞直到 guest 关闭管道、发出 stop_ack 或 ctx 取消。
func (f *WorkerForwarder) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if f.Relay == nil || f.Identity.SessionID <= 0 || f.Identity.Epoch <= 0 || f.Identity.Slots < 1 || f.Identity.RuntimeKind != KindBuiltinWorker {
		return errors.New("incomplete worker forwarder configuration")
	}
	reader := newWorkerFrameReader(in)
	writer := newWorkerFrameWriter(out)
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
		})
	}
	registry := newWorkerCallRegistry()
	defer func() {
		stop()
		registry.cancelAll()
		wg.Wait()
		_ = writer.Close()
	}()
	// 取消/停止路径先下发控制帧，再交给调用方关闭 guest 管道；读循环本身仍阻塞在
	// guest stdout 上，由运行时关闭进程解除。
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-runCtx.Done():
			_ = writer.Send(WorkerFrame{Type: WorkerFrameStop, Payload: mustWorkerPayload(WorkerStop{Reason: "run_canceled"})})
		case <-watchDone:
		}
	}()

	tools := f.Tools
	if len(tools) == 0 {
		tools = CollabToolNames()
	}
	handshaken := false
	for {
		frame, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if runCtx.Err() != nil {
					return runCtx.Err()
				}
				return io.EOF
			}
			f.writeError(writer, frame, 0, WorkerErrorProtocol, "frame rejected")
			return err
		}
		if runCtx.Err() != nil {
			return runCtx.Err()
		}
		switch frame.Type {
		case WorkerFrameHello:
			if handshaken {
				f.writeError(writer, frame, 0, WorkerErrorProtocol, "duplicate hello")
				return fmt.Errorf("%w: 重复握手", ErrWorkerTransportInvalid)
			}
			var hello WorkerHello
			if err := decodeWorkerPayload(frame.Payload, &hello); err != nil {
				f.writeError(writer, frame, 0, WorkerErrorProtocol, "invalid hello")
				return err
			}
			if err := f.verifyHello(hello, tools); err != nil {
				f.writeError(writer, frame, 0, WorkerErrorRejected, "hello rejected")
				return err
			}
			ack, err := encodeWorkerPayload(WorkerHelloAck{
				ProtocolVersion: WorkerTransportVersion,
				SessionID:       f.Identity.SessionID,
				Epoch:           f.Identity.Epoch,
				Slots:           f.Identity.Slots,
				Deadline:        f.Deadline,
			})
			if err != nil {
				return err
			}
			if err := writer.Send(WorkerFrame{Type: WorkerFrameHelloAck, ID: frame.ID, Payload: ack}); err != nil {
				return err
			}
			handshaken = true
			if f.OnReady != nil {
				if err := f.OnReady(hello); err != nil {
					return err
				}
			}
		case WorkerFrameMCP:
			if !handshaken {
				f.writeError(writer, frame, frame.ID, WorkerErrorProtocol, "handshake required")
				return fmt.Errorf("%w: 握手前收到 MCP 帧", ErrWorkerTransportInvalid)
			}
			var call WorkerMCPCall
			if err := decodeWorkerPayload(frame.Payload, &call); err != nil {
				f.writeError(writer, frame, frame.ID, WorkerErrorProtocol, "invalid mcp frame")
				continue
			}
			wg.Add(1)
			go func(id int64, slot int, call WorkerMCPCall) {
				defer wg.Done()
				f.forwardMCP(runCtx, writer, id, slot, call)
			}(frame.ID, frame.Slot, call)
		case WorkerFrameModel:
			if !handshaken {
				f.writeError(writer, frame, 0, WorkerErrorProtocol, "handshake required")
				return fmt.Errorf("%w: 握手前收到模型帧", ErrWorkerTransportInvalid)
			}
			var call WorkerModelCall
			if err := decodeWorkerPayload(frame.Payload, &call); err != nil {
				f.writeModelError(writer, frame.CallID, ModelErrorProtocol, "invalid model frame")
				continue
			}
			wg.Add(1)
			go func(callID string, slot int, call WorkerModelCall) {
				defer wg.Done()
				f.forwardModel(runCtx, writer, registry, slot, callID, call)
			}(frame.CallID, frame.Slot, call)
		case WorkerFrameModelCancel:
			var cancel WorkerModelCancel
			if err := decodeWorkerPayload(frame.Payload, &cancel); err != nil {
				f.writeError(writer, frame, 0, WorkerErrorProtocol, "invalid cancel frame")
				continue
			}
			registry.cancel(frame.CallID)
		case WorkerFrameRenew:
			if !handshaken {
				f.writeError(writer, frame, frame.ID, WorkerErrorProtocol, "handshake required")
				return fmt.Errorf("%w: 握手前收到续租帧", ErrWorkerTransportInvalid)
			}
			var renew WorkerRenew
			if err := decodeWorkerPayload(frame.Payload, &renew); err != nil {
				f.writeError(writer, frame, frame.ID, WorkerErrorProtocol, "invalid renew frame")
				continue
			}
			f.forwardRenew(runCtx, writer, frame.ID, renew)
		case WorkerFrameStopAck:
			stop()
			return nil
		default:
			f.writeError(writer, frame, frame.ID, WorkerErrorProtocol, "unsupported frame")
			return fmt.Errorf("%w: guest 发出的帧类型 %q 只允许由 executor 下发", ErrWorkerTransportInvalid, frame.Type)
		}
	}
}

func (f *WorkerForwarder) verifyHello(hello WorkerHello, tools []string) error {
	if err := hello.Validate(); err != nil {
		return err
	}
	if hello.SessionID != f.Identity.SessionID || hello.Epoch != f.Identity.Epoch ||
		hello.Slots != f.Identity.Slots || hello.RuntimeKind != f.Identity.RuntimeKind {
		return fmt.Errorf("%w: 握手身份与本次运行不一致", ErrWorkerTransportInvalid)
	}
	if len(hello.Tools) != len(tools) {
		return fmt.Errorf("%w: 工具清单与登记不一致", ErrWorkerTransportInvalid)
	}
	declared := make(map[string]struct{}, len(hello.Tools))
	for _, name := range hello.Tools {
		declared[name] = struct{}{}
	}
	for _, name := range tools {
		if _, ok := declared[name]; !ok {
			return fmt.Errorf("%w: 工具清单缺 %q", ErrWorkerTransportInvalid, name)
		}
	}
	return nil
}

// workerSlotKey 是 forwarder 向中继传递 guest 帧 slot 的 ctx 键（多 slot 运行：
// 能力令牌绑定运行，slot 由帧推导，平台据此区分 worker）。
type workerSlotKeyType struct{}

var workerSlotKey = workerSlotKeyType{}

// WorkerSlotFromContext 取 forwarder 注入的 guest slot（无则 -1）。
func WorkerSlotFromContext(ctx context.Context) int {
	if v, ok := ctx.Value(workerSlotKey).(int); ok {
		return v
	}
	return -1
}

func (f *WorkerForwarder) forwardMCP(ctx context.Context, writer *workerFrameWriter, id int64, slot int, call WorkerMCPCall) {
	ctx = context.WithValue(ctx, workerSlotKey, slot)
	if call.Method != "tools/call" {
		f.writeError(writer, WorkerFrame{Type: WorkerFrameMCP, CallID: "", Slot: slot}, id, WorkerErrorRejected, "MCP method rejected")
		return
	}
	var inner struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decodeWorkerPayload(call.Params, &inner); err != nil || !IsCollabTool(inner.Name) {
		f.writeError(writer, WorkerFrame{Type: WorkerFrameMCP, Slot: slot}, id, WorkerErrorRejected, "MCP tool rejected")
		return
	}
	result, err := f.Relay.MCP(ctx, call.Method, call.Params)
	payload := WorkerMCPResult{Result: result}
	if err != nil {
		payload = WorkerMCPResult{Error: &WorkerError{Code: relayErrorCode(err), Message: "relay failed"}}
	}
	f.writeMCPResult(writer, WorkerFrameMCPResult, id, payload)
}

func (f *WorkerForwarder) forwardRenew(ctx context.Context, writer *workerFrameWriter, id int64, renew WorkerRenew) {
	params, err := json.Marshal(map[string]any{
		"name": "renew_work",
		"arguments": map[string]any{
			"intent_id":   renew.IntentID,
			"generation":  renew.Generation,
			"control_seq": renew.ControlSeq,
		},
	})
	if err != nil {
		f.writeMCPResult(writer, WorkerFrameRenewResult, id, WorkerMCPResult{Error: &WorkerError{Code: WorkerErrorProtocol}})
		return
	}
	result, err := f.Relay.MCP(ctx, "tools/call", params)
	payload := WorkerMCPResult{Result: result}
	if err != nil {
		payload = WorkerMCPResult{Error: &WorkerError{Code: relayErrorCode(err), Message: "renew failed"}}
	}
	f.writeMCPResult(writer, WorkerFrameRenewResult, id, payload)
}

func (f *WorkerForwarder) forwardModel(ctx context.Context, writer *workerFrameWriter, registry *workerCallRegistry, slot int, callID string, call WorkerModelCall) {
	callCtx, cancel := context.WithCancel(context.WithValue(ctx, workerSlotKey, slot))
	defer cancel()
	if err := registry.open(callID, slot, cancel); err != nil {
		f.writeModelError(writer, callID, ModelErrorProtocol, "call rejected")
		return
	}
	defer registry.close(callID)
	target := WorkerModelTarget{IntentID: call.IntentID, Generation: call.Generation}
	if call.Stream {
		stream, err := f.Relay.ModelStream(callCtx, target, call.Request)
		if err != nil {
			f.writeModelError(writer, callID, relayErrorCode(err), "relay rejected")
			return
		}
		defer stream.Close()
		for {
			ev, err := stream.Next()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				f.writeModelError(writer, callID, ModelErrorUpstream, "stream failed")
				return
			}
			payload, err := encodeWorkerPayload(ev)
			if err != nil {
				// 单帧超限：先取消上游，再回错误帧，不继续排队。
				_ = stream.Close()
				f.writeModelError(writer, callID, ModelErrorProtocol, "event oversize")
				return
			}
			if err := registry.add(callID, len(payload)); err != nil {
				_ = stream.Close()
				f.writeModelError(writer, callID, ModelErrorProtocol, "call byte limit exceeded")
				return
			}
			if err := writer.Send(WorkerFrame{Type: WorkerFrameModelEvent, CallID: callID, Payload: payload}); err != nil {
				if errors.Is(err, ErrWorkerFrameOversize) {
					_ = stream.Close()
					f.writeModelError(writer, callID, ModelErrorProtocol, "event oversize")
				}
				return
			}
		}
	}
	resp, err := f.Relay.ModelComplete(callCtx, target, call.Request)
	if err != nil {
		f.writeModelError(writer, callID, relayErrorCode(err), "relay rejected")
		return
	}
	payload, err := encodeWorkerPayload(resp)
	if err != nil {
		f.writeModelError(writer, callID, ModelErrorProtocol, "response oversize")
		return
	}
	_ = writer.Send(WorkerFrame{Type: WorkerFrameModelResult, CallID: callID, Payload: payload})
}

func (f *WorkerForwarder) writeMCPResult(writer *workerFrameWriter, frameType string, id int64, payload WorkerMCPResult) {
	raw, err := encodeWorkerPayload(payload)
	if err != nil {
		raw = mustWorkerPayload(WorkerMCPResult{Error: &WorkerError{Code: WorkerErrorProtocol, Message: "result oversize"}})
	}
	_ = writer.Send(WorkerFrame{Type: frameType, ID: id, Payload: raw})
}

func (f *WorkerForwarder) writeModelError(writer *workerFrameWriter, callID string, code, message string) {
	ev := StreamEventDTO{
		ProtocolVersion: ModelProtocolVersion,
		CallID:          callID,
		Seq:             1,
		Type:            ModelEventError,
		Error:           &ModelErrorDTO{Code: code, Message: message},
	}
	raw, err := encodeWorkerPayload(ev)
	if err != nil {
		return
	}
	_ = writer.Send(WorkerFrame{Type: WorkerFrameModelEvent, CallID: callID, Payload: raw})
}

func (f *WorkerForwarder) writeError(writer *workerFrameWriter, frame WorkerFrame, id int64, code, message string) {
	raw, err := encodeWorkerPayload(WorkerError{Code: code, Message: message})
	if err != nil {
		return
	}
	out := WorkerFrame{Type: WorkerFrameError, ID: id, Payload: raw}
	if frame.CallID != "" {
		out.CallID = frame.CallID
	}
	_ = writer.Send(out)
}

// relayErrorCode 把平台拒绝与传输故障分成两个固定错误码。
func relayErrorCode(err error) string {
	if errors.Is(err, ErrWorkerRelayRejected) {
		return WorkerErrorRejected
	}
	return WorkerErrorUpstream
}

// mustWorkerPayload 只用于受信固定内容（失败即程序错误，不来自 guest）。
func mustWorkerPayload(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic("executor: fixed worker payload is not encodable")
	}
	return raw
}

// ---------- guest 侧管道 ----------

// StdioWorker 是 guest 侧的管道端点：握手、MCP 调用、模型事件与续租控制帧都由 call_id
// /请求 id 分发，模型事件缓存在内存队列里，因此读泵不会被慢消费者卡住、控制帧
// 也不会被模型流饿死。
type StdioWorker struct {
	writer *workerFrameWriter
	reader *workerFrameReader
	ids    atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan WorkerFrame
	calls   map[string]*stdioCall
	stop    chan struct{}
	stopOne sync.Once
	err     error
}

// NewStdioWorker 绑定 guest 的 stdin/stdout；调用方负责跑 Pump。
func NewStdioWorker(r io.Reader, w io.Writer) *StdioWorker {
	return &StdioWorker{
		writer:  newWorkerFrameWriter(w),
		reader:  newWorkerFrameReader(r),
		pending: map[int64]chan WorkerFrame{},
		calls:   map[string]*stdioCall{},
		stop:    make(chan struct{}),
	}
}

// Pump 读泵：分发响应/事件，直到管道结束或被停止。与调用方并发运行。
func (s *StdioWorker) Pump() error {
	for {
		frame, err := s.reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.fail(io.EOF)
				return io.EOF
			}
			s.fail(err)
			return err
		}
		if err := s.dispatch(frame); err != nil {
			s.fail(err)
			return err
		}
	}
}

func (s *StdioWorker) dispatch(frame WorkerFrame) error {
	switch frame.Type {
	case WorkerFrameStop:
		// 先回控制帧确认，再让读泵停下：supervisor 看到 Stopped 后收尾退出。
		_ = s.writer.Send(WorkerFrame{Type: WorkerFrameStopAck})
		s.fail(errWorkerPipeStopped)
		return nil
	case WorkerFrameError:
		var payload WorkerError
		if err := decodeWorkerPayload(frame.Payload, &payload); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", ErrWorkerTransportInvalid, payload.Code)
	case WorkerFrameHelloAck, WorkerFrameMCPResult, WorkerFrameRenewResult:
		s.mu.Lock()
		ch := s.pending[frame.ID]
		s.mu.Unlock()
		if ch == nil {
			return fmt.Errorf("%w: 未知响应 id %d", ErrWorkerTransportInvalid, frame.ID)
		}
		select {
		case ch <- frame:
		default:
		}
		return nil
	case WorkerFrameModelEvent:
		var ev StreamEventDTO
		if err := decodeWorkerPayload(frame.Payload, &ev); err != nil {
			return err
		}
		// guest 提前放弃的调用仍在途：丢弃残余帧，不让整条管道失败。
		if call := s.call(frame.CallID); call != nil {
			call.push(ev)
		}
		return nil
	case WorkerFrameModelResult:
		var resp CompleteResponseDTO
		if err := decodeWorkerPayload(frame.Payload, &resp); err != nil {
			return err
		}
		if call := s.call(frame.CallID); call != nil {
			call.finish(&resp)
		}
		return nil
	default:
		return fmt.Errorf("%w: guest 不接受的帧类型 %q", ErrWorkerTransportInvalid, frame.Type)
	}
}

func (s *StdioWorker) call(callID string) *stdioCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[callID]
}

func (s *StdioWorker) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	calls := make([]*stdioCall, 0, len(s.calls))
	for _, call := range s.calls {
		calls = append(calls, call)
	}
	channels := make([]chan WorkerFrame, 0, len(s.pending))
	for _, ch := range s.pending {
		channels = append(channels, ch)
	}
	s.mu.Unlock()
	for _, call := range calls {
		call.abort(err)
	}
	for _, ch := range channels {
		select {
		case ch <- WorkerFrame{Type: WorkerFrameError, Payload: mustWorkerPayload(WorkerError{Code: WorkerErrorStopped})}:
		default:
		}
	}
	s.stopOne.Do(func() { close(s.stop) })
}

// Stopped 在收到 stop 帧或管道失败后关闭，供 supervisor 停止 slot。
func (s *StdioWorker) Stopped() <-chan struct{} { return s.stop }

// Close 排空写端并结束读泵调用方。
func (s *StdioWorker) Close() error { return s.writer.Close() }

func (s *StdioWorker) send(frame WorkerFrame) error {
	return s.writer.Send(frame)
}

func (s *StdioWorker) request(ctx context.Context, frame WorkerFrame) (WorkerFrame, error) {
	id := s.ids.Add(1)
	frame.ID = id
	ch := make(chan WorkerFrame, 1)
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	if err := s.send(frame); err != nil {
		return WorkerFrame{}, err
	}
	select {
	case got := <-ch:
		return got, nil
	case <-ctx.Done():
		return WorkerFrame{}, ctx.Err()
	case <-s.stop:
		return WorkerFrame{}, fmt.Errorf("%w: 会话已停止", ErrWorkerTransportInvalid)
	}
}

// Handshake 发送 hello 并等待 hello_ack；身份不一致即失败（不 ready）。
func (s *StdioWorker) Handshake(ctx context.Context, hello WorkerHello) (WorkerHelloAck, error) {
	if err := hello.Validate(); err != nil {
		return WorkerHelloAck{}, err
	}
	payload, err := encodeWorkerPayload(hello)
	if err != nil {
		return WorkerHelloAck{}, err
	}
	frame, err := s.request(ctx, WorkerFrame{Type: WorkerFrameHello, Payload: payload})
	if err != nil {
		return WorkerHelloAck{}, err
	}
	if frame.Type != WorkerFrameHelloAck {
		return WorkerHelloAck{}, fmt.Errorf("%w: 握手应答类型 %q", ErrWorkerTransportInvalid, frame.Type)
	}
	var ack WorkerHelloAck
	if err := decodeWorkerPayload(frame.Payload, &ack); err != nil {
		return WorkerHelloAck{}, err
	}
	if ack.ProtocolVersion != WorkerTransportVersion || ack.SessionID != hello.SessionID || ack.Epoch != hello.Epoch || ack.Slots != hello.Slots {
		return WorkerHelloAck{}, fmt.Errorf("%w: 握手应答与请求不一致", ErrWorkerTransportInvalid)
	}
	return ack, nil
}

// Call 调一个协作 MCP 工具。
func (s *StdioWorker) Call(ctx context.Context, slot int, method string, params json.RawMessage) (json.RawMessage, error) {
	payload, err := encodeWorkerPayload(WorkerMCPCall{Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	frame, err := s.request(ctx, WorkerFrame{Type: WorkerFrameMCP, Slot: slot, Payload: payload})
	if err != nil {
		return nil, err
	}
	return workerResult(frame)
}

// Renew 走控制车道续租，返回平台控制指令投影。
func (s *StdioWorker) Renew(ctx context.Context, slot int, renew WorkerRenew) (json.RawMessage, error) {
	payload, err := encodeWorkerPayload(renew)
	if err != nil {
		return nil, err
	}
	frame, err := s.request(ctx, WorkerFrame{Type: WorkerFrameRenew, Slot: slot, Payload: payload})
	if err != nil {
		return nil, err
	}
	return workerResult(frame)
}

func workerResult(frame WorkerFrame) (json.RawMessage, error) {
	var payload WorkerMCPResult
	if err := decodeWorkerPayload(frame.Payload, &payload); err != nil {
		return nil, err
	}
	if payload.Error != nil {
		return nil, fmt.Errorf("%w: %s", ErrWorkerRelayRejected, payload.Error.Code)
	}
	return payload.Result, nil
}

// Model 发起一次模型中继调用；返回的流按 call_id 收事件或完整响应。
func (s *StdioWorker) Model(ctx context.Context, slot int, intentID, generation int64, stream bool, req CompletionRequestDTO) (*StdioModelStream, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	call := newStdioCall()
	s.mu.Lock()
	if _, ok := s.calls[req.CallID]; ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: call_id %q 重复", ErrWorkerTransportInvalid, req.CallID)
	}
	s.calls[req.CallID] = call
	s.mu.Unlock()
	payload, err := encodeWorkerPayload(WorkerModelCall{IntentID: intentID, Generation: generation, Stream: stream, Request: req})
	if err != nil {
		s.release(req.CallID)
		return nil, err
	}
	if err := s.send(WorkerFrame{Type: WorkerFrameModel, CallID: req.CallID, Slot: slot, Payload: payload}); err != nil {
		s.release(req.CallID)
		return nil, err
	}
	return &StdioModelStream{worker: s, callID: req.CallID, call: call}, nil
}

func (s *StdioWorker) release(callID string) {
	s.mu.Lock()
	delete(s.calls, callID)
	s.mu.Unlock()
}

// StdioModelStream 是一次模型调用的 guest 侧接收端。
type StdioModelStream struct {
	worker *StdioWorker
	callID string
	call   *stdioCall
	once   sync.Once
}

// NextEvent 返回下一个流事件；流正常结束返回 io.EOF。
func (s *StdioModelStream) NextEvent() (StreamEventDTO, error) { return s.call.next() }

// Complete 等待非流式完整响应。
func (s *StdioModelStream) Complete() (CompleteResponseDTO, error) {
	for {
		if ev, err := s.call.next(); err != nil {
			if errors.Is(err, io.EOF) {
				if resp := s.call.response(); resp != nil {
					return *resp, nil
				}
			}
			return CompleteResponseDTO{}, err
		} else if ev.Type == ModelEventError {
			return CompleteResponseDTO{}, fmt.Errorf("%w: %s", ErrWorkerRelayRejected, ev.Error.Code)
		}
	}
}

// Close 释放本次调用状态：先摘除登记（残余帧被丢弃），再请求 executor 取消上游。
func (s *StdioModelStream) Close() error {
	s.once.Do(func() {
		s.worker.release(s.callID)
		s.call.abort(io.EOF)
		if payload, err := encodeWorkerPayload(WorkerModelCancel{Reason: "guest_closed"}); err == nil {
			_ = s.worker.send(WorkerFrame{Type: WorkerFrameModelCancel, CallID: s.callID, Payload: payload})
		}
	})
	return nil
}

// stdioCall 是非阻塞事件队列：executor 写入速度不受 guest 消费速度影响。
type stdioCall struct {
	mu     sync.Mutex
	cond   *sync.Cond
	events []StreamEventDTO
	result *CompleteResponseDTO
	end    error
}

func newStdioCall() *stdioCall {
	c := &stdioCall{}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *stdioCall) push(ev StreamEventDTO) {
	c.mu.Lock()
	if c.end == nil {
		c.events = append(c.events, ev)
		if ev.Type == ModelEventError || ev.Type == ModelEventMessageStop {
			// 平台流以 message_stop 或 error 收尾，与 SSE 语义一致。
			c.end = io.EOF
		}
	}
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *stdioCall) finish(resp *CompleteResponseDTO) {
	c.mu.Lock()
	c.result = resp
	c.end = io.EOF
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *stdioCall) abort(err error) {
	c.mu.Lock()
	if c.end == nil {
		c.end = err
	}
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *stdioCall) response() *CompleteResponseDTO {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result
}

func (c *stdioCall) next() (StreamEventDTO, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.events) == 0 && c.end == nil {
		c.cond.Wait()
	}
	if len(c.events) > 0 {
		ev := c.events[0]
		c.events = c.events[1:]
		return ev, nil
	}
	return StreamEventDTO{}, c.end
}
