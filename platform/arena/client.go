// Package arena 是长亭 Cyber Arena 的类型化客户端：只做 HTTP、DTO 与错误映射，
// 不碰 DB、不写日志（请求体含 flag、响应含 WireGuard/SOCKS5 凭据，都由调用方负责不外泄）。
//
// 它同时满足 platform.PlatformClient 与 platform 的可选能力接口（AttemptClient /
// EnvironmentClient / AccessProvider / ReportReader），供 server 层按 adapter=arena 分派。
package arena

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/platform"
)

// DefaultBaseURL 是 Cyber Arena 线上基址（计划 §2）；PAT 以 Bearer 头发送。
const DefaultBaseURL = "https://cyber-arena.chaitin.cn"

// DefaultMinInterval 是默认请求间隔（计划 §3.2）。平台没有公开限频值，
// 200ms 是设计侧的保守取值。
const DefaultMinInterval = 200 * time.Millisecond

// 平台路径。未实测项已在注释标注：SKILL.md 只公开了 MCP tool 名，
// REST 路径待 P1 实测后修正，这里不额外猜测参数。
const (
	pathCompetitions     = "/v1/competitions"
	pathChallenges       = "/v1/competitions/%s/challenges"
	pathParticipantReg   = "/v1/competitions/%s/participants" // 2026-12-12 实测：POST 报名、GET 列参赛者均在此路径
	pathAttempts         = "/v1/competitions/%s/attempts"
	pathMyAttempts       = "/v1/attempts" // 2026-12-12 实测：归属路径正确，信封 {schema,items}
	pathWhoami           = "/v1/whoami"  // 2026-12-12 实测：返回 {id,name,roles}
	pathAttempt          = "/v1/attempts/%s"
	pathAttemptClose     = "/v1/attempts/%s/close" // 未实测：closeAttempt 的 REST 路径
	pathEnvironments     = "/v1/attempts/%s/environments"
	pathEnvironmentCtl   = "/v1/attempts/%s/environment/%s"
	pathAccess           = "/v1/attempts/%s/access"
	pathSubmissions      = "/v1/attempts/%s/submissions"
	pathReport           = "/v1/attempts/%s/report"
	pathHandouts         = "/v1/attempts/%s/handouts"
	maxResponseBytes     = 16 << 20 // handouts 超过 8 MiB 平台回 413，留一倍余量
	arenaAdapterKey      = "arena"
	contentTypeJSONValue = "application/json"
)

type Client struct {
	base  string
	token string
	hc    *http.Client

	// MinInterval 是两次请求之间的全局最小间隔；<=0 关闭限频（测试用）。
	MinInterval time.Duration

	mu   sync.Mutex
	last time.Time
}

func New(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{base: baseURL, token: token, hc: hc, MinInterval: DefaultMinInterval}
}

// throttle 全局串行化请求节奏：平台限频按账号计，不区分端点。
//
// 放行时刻按「锁内预留时隙」计算：第 n 次调用拿到 max(now, last+MinInterval)，
// 并立刻把它写回 last。因此时隙互不重叠，串行与并发调用都保证相邻请求的
// 到达间隔 ≥ MinInterval；等待在锁外进行，期间响应 ctx 取消。
func (c *Client) throttle(ctx context.Context) error {
	if c.MinInterval <= 0 {
		return nil
	}
	c.mu.Lock()
	slot := time.Now()
	if !c.last.IsZero() {
		if next := c.last.Add(c.MinInterval); next.After(slot) {
			slot = next
		}
	}
	c.last = slot
	c.mu.Unlock()

	d := time.Until(slot)
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// credsForRedaction 是出界错误的脱敏字典：平台/网关可能在错误正文里回显
// 调用方发送的 PAT（计划 §4），出界前必须替换掉。
func (c *Client) credsForRedaction() map[string]string {
	return map[string]string{"pat": c.token}
}

// do 发请求并把响应体解到 out；>=400 统一成 *PlatformError。
//
// 响应信封按裸 JSON 处理（/v1 的 RFC7807 本身就是裸对象），不假设 {data:...} 包装。
// 非 2xx 时也尝试把响应体解进 out：平台的 409 duplicate 会回带「已存在」的对象，
// 调用方据此走幂等读回（见 CreateAttempt / ControlEnvironment）。
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) ([]byte, error) {
	if err := c.throttle(ctx); err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(buf)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", contentTypeJSONValue)
	if body != nil {
		req.Header.Set("Content-Type", contentTypeJSONValue)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		// 非 2xx 也尝试解进 out：平台的 409 duplicate 会回带「已存在」的对象，
		// 调用方据此走幂等读回（见 CreateAttempt / RegisterParticipant）。
		if out != nil {
			_ = json.Unmarshal(raw, out)
		}
		return raw, redactPlatformError(parseError(resp.StatusCode, raw), c.credsForRedaction())
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return raw, fmt.Errorf("解析 arena 响应失败: %w", err)
	}
	return raw, nil
}

// isDuplicate 判断 err 是否为 409。平台的重复创建/重复操作以 409 表达，
// 按设计视为幂等成功，由调用方读回既有对象。
func isDuplicate(err error) bool {
	var pe *PlatformError
	return errors.As(err, &pe) && pe.Status == http.StatusConflict
}

// isSubmissionDuplicate 只把「重复提交」类 409 当幂等成功。2026-12-12 实测：
// submissions 的 409 还有 environment_stopped（环境未启动）等语义，把一切 409
// 都当 duplicate 会吞掉真实失败信号。
func isSubmissionDuplicate(err error) bool {
	var pe *PlatformError
	if !errors.As(err, &pe) || pe.Status != http.StatusConflict {
		return false
	}
	switch pe.Code {
	case "duplicate", "duplicate_submission", "already_submitted", "submission_exists":
		return true
	}
	return false
}

// ---------------------------------------------------------------- attempt

func (c *Client) RegisterParticipant(ctx context.Context, competitionID string, req platform.ParticipantRequest) (platform.Participant, error) {
	var out participantWire
	body := participantBody(req)
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathParticipantReg, url.PathEscape(competitionID)), nil, body, &out)
	if err == nil {
		return toParticipant(out), nil
	}
	if !isDuplicate(err) {
		return platform.Participant{}, err
	}
	// 已报名时平台回 409（实测 2026-12-12：code=participant_limit_reached，
	// 且不回带既有 participant）。先信 409 回带，带不出 id 就走只读兜底：
	// whoami + 参赛者列表按 ownerId 认领本人，绝不重复报名。
	if out.ID != "" {
		return toParticipant(out), nil
	}
	return c.findOwnParticipant(ctx, competitionID)
}

// findOwnParticipant 在已报名（409）后认领本人参赛者：/v1/whoami 给出调用者
// id，GET participants 列表按 ownerId 匹配。列表里没有本人视为异常，不猜测。
func (c *Client) findOwnParticipant(ctx context.Context, competitionID string) (platform.Participant, error) {
	var me struct {
		ID string `json:"id"`
	}
	if _, err := c.do(ctx, http.MethodGet, pathWhoami, nil, nil, &me); err != nil {
		return platform.Participant{}, fmt.Errorf("已报名但读取 whoami 失败: %w", err)
	}
	var list items[participantWire]
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathParticipantReg, url.PathEscape(competitionID)), nil, nil, &list); err != nil {
		return platform.Participant{}, fmt.Errorf("已报名但读取参赛者列表失败: %w", err)
	}
	for _, p := range list.Items {
		if p.OwnerID != "" && p.OwnerID == me.ID {
			return toParticipant(p), nil
		}
	}
	return platform.Participant{}, errors.New("arena: 平台报已报名，但参赛者列表里找不到本人")
}

// CreateAttempt 建 attempt。409 表示同一 participant 已有 attempt，此时读回既有
// active attempt 而不是再建一次（读回必须同时确认比赛、participant 与 active）。
// 2026-12-12 实测：create 200 信封顶层不带 id（与 report 一样把 attempt 嵌在
// "attempt" 键下，两种形态都解析）；仍解析不出 id 时按 createdAt 窗口从列表唯一
// 认领本次新建，认不出来报错，绝不把同 participant 的旧 active attempt 当本次结果。
func (c *Client) CreateAttempt(ctx context.Context, competitionID string, req platform.CreateAttemptRequest) (platform.Attempt, error) {
	var parsed struct {
		attemptWire
		Attempt *attemptWire `json:"attempt"`
	}
	body := map[string]string{"participantId": req.ParticipantID}
	start := time.Now()
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathAttempts, url.PathEscape(competitionID)), nil, body, &parsed)
	out := toAttempt(parsed.attemptWire)
	if out.ID == "" && parsed.Attempt != nil {
		out = toAttempt(*parsed.Attempt)
	}
	if err == nil && out.ID != "" {
		return out, nil
	}
	if err != nil && !isDuplicate(err) {
		return platform.Attempt{}, err
	}
	if out.ID != "" && reusableAttempt(out, competitionID, req.ParticipantID) {
		return out, nil
	}
	list, lerr := c.ListMyAttempts(ctx, 50)
	if lerr != nil {
		if err == nil {
			return platform.Attempt{}, fmt.Errorf("attempt 已创建但读取回失败: %w", lerr)
		}
		return platform.Attempt{}, err
	}
	if err != nil {
		// 409：创建被拒，读回的是既有 attempt，取第一个匹配即本次幂等结果。
		for _, a := range list {
			if reusableAttempt(a, competitionID, req.ParticipantID) {
				return a, nil
			}
		}
		return platform.Attempt{}, err
	}
	// 200 但 id 解析不出：配额实测为 99，同 participant 可能已有旧 active attempt，
	// 只认领 createdAt 落在 POST 起始窗口（含宿主时钟偏移余量）内的唯一候选；
	// 零候选（列表延迟）或多个候选都报错，不猜。
	var fresh []platform.Attempt
	for _, a := range list {
		if !reusableAttempt(a, competitionID, req.ParticipantID) {
			continue
		}
		if t, perr := time.Parse(time.RFC3339Nano, a.CreatedAt); perr == nil &&
			!t.Before(start.Add(-createClaimSkew)) {
			fresh = append(fresh, a)
		}
	}
	if len(fresh) == 1 {
		return fresh[0], nil
	}
	return platform.Attempt{}, fmt.Errorf(
		"arena: attempt 已创建但无法唯一确认（窗口内候选 %d 个），请从平台页面核对后手工登记", len(fresh))
}

// createClaimSkew 是 200 兜底认领的时钟余量：本机时钟比网络标准时间快约 99 秒，
// 取 2 分钟覆盖偏移与请求往返。
const createClaimSkew = 2 * time.Minute

// reusableAttempt 判断 409 回带/读回的 attempt 是否可以当成本次创建的幂等结果。
// participant_id 未回带时无法确认身份，一并视为不匹配。
func reusableAttempt(a platform.Attempt, competitionID, participantID string) bool {
	return a.CompetitionID == competitionID &&
		a.Status == platform.AttemptActive &&
		participantID != "" &&
		a.ParticipantID == participantID
}

func (c *Client) GetAttempt(ctx context.Context, attemptID string) (platform.Attempt, error) {
	var out attemptWire
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathAttempt, url.PathEscape(attemptID)), nil, nil, &out)
	return toAttempt(out), err
}

func (c *Client) ListMyAttempts(ctx context.Context, limit int) ([]platform.Attempt, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out items[attemptWire]
	_, err := c.do(ctx, http.MethodGet, pathMyAttempts, q, nil, &out)
	if err != nil {
		return nil, err
	}
	list := make([]platform.Attempt, 0, len(out.Items))
	for _, a := range out.Items {
		list = append(list, toAttempt(a))
	}
	return list, nil
}

// CloseAttempt 结束整个 attempt：平台侧不可逆，调用方必须先拿到人工确认。
func (c *Client) CloseAttempt(ctx context.Context, attemptID string) error {
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathAttemptClose, url.PathEscape(attemptID)), nil, nil, nil)
	return err
}

// ---------------------------------------------------------------- environment

func (c *Client) ListEnvironments(ctx context.Context, attemptID string) ([]platform.Environment, error) {
	var out items[platform.Environment]
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathEnvironments, url.PathEscape(attemptID)), nil, nil, &out)
	return out.Items, err
}

// ControlEnvironment 起/停单题环境。action 只接受 platform.EnvironmentStart/Close；
// challengeID 为空时平台语义是「整 attempt」，调用方不得传空（计划 §2：省略 challengeId
// 的 close 会结束整个 attempt）。
func (c *Client) ControlEnvironment(ctx context.Context, attemptID, challengeID, action string) (platform.Environment, error) {
	switch action {
	case platform.EnvironmentStart, platform.EnvironmentClose:
	default:
		return platform.Environment{}, fmt.Errorf("arena: 未知环境动作 %q（只支持 %s/%s）",
			action, platform.EnvironmentStart, platform.EnvironmentClose)
	}
	if challengeID == "" {
		return platform.Environment{}, errors.New("arena: 环境操作必须指定 challengeID，否则会结束整个 attempt")
	}
	q := url.Values{"challengeId": {challengeID}}
	var out platform.Environment
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathEnvironmentCtl, url.PathEscape(attemptID), action), q, nil, &out)
	if err == nil {
		return out, nil
	}
	if !isDuplicate(err) {
		return platform.Environment{}, err
	}
	// 409 只在「目标状态已经满足」时才算幂等成功，而不是「对象存在」：
	// start 要求该题环境 running，close 要求该题环境已非 running。
	if out.ChallengeID == challengeID && environmentSatisfies(out.Status, action) {
		return out, nil
	}
	envs, lerr := c.ListEnvironments(ctx, attemptID)
	if lerr != nil {
		return platform.Environment{}, err
	}
	for _, e := range envs {
		if e.ChallengeID == challengeID {
			if environmentSatisfies(e.Status, action) {
				return e, nil
			}
			// 该题环境存在但不满足目标状态：保留冲突，不宣告成功。
			return platform.Environment{}, err
		}
	}
	// close 时列表里已没有该题环境（absent）同样视为已关闭；start 时不存在即无法确认。
	if action == platform.EnvironmentClose {
		return platform.Environment{AttemptID: attemptID, ChallengeID: challengeID}, nil
	}
	return platform.Environment{}, err
}

// environmentSatisfies 判断环境状态是否已满足 action 的目标。
// 状态枚举为假设值（types.go）：P1 实测确认后集中修正。
func environmentSatisfies(status, action string) bool {
	switch action {
	case platform.EnvironmentStart:
		return status == environmentRunning
	case platform.EnvironmentClose:
		return status != environmentRunning
	}
	return false
}

// ---------------------------------------------------------------- access / report

func (c *Client) GetAttemptAccess(ctx context.Context, attemptID string) (platform.AttemptAccess, error) {
	var out platform.AttemptAccess
	raw, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathAccess, url.PathEscape(attemptID)), nil, nil, &out)
	if err != nil {
		return platform.AttemptAccess{}, err
	}
	out.Raw = append(out.Raw[:0], raw...)
	return out, nil
}

func (c *Client) GetAttemptReport(ctx context.Context, attemptID string) (platform.AttemptReport, error) {
	var out platform.AttemptReport
	raw, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathReport, url.PathEscape(attemptID)), nil, nil, &out)
	if err != nil {
		return platform.AttemptReport{}, err
	}
	out.Raw = append(out.Raw[:0], raw...)
	return out, nil
}

// Handouts 拉题目附件清单（JSON，内容 base64）。平台对超过 8 MiB 的附件回 413，
// 调用方需据此提示「改用平台页面下载」。unique_code 的字段位置待 P1 实测。
func (c *Client) Handouts(ctx context.Context, attemptID, challengeID string) ([]Handout, error) {
	q := url.Values{}
	if challengeID != "" {
		q.Set("challengeId", challengeID)
	}
	var out items[Handout]
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathHandouts, url.PathEscape(attemptID)), q, nil, &out)
	return out.Items, err
}

// ---------------------------------------------------------------- PlatformClient

func (c *Client) AdapterKey() string { return arenaAdapterKey }

// Capabilities 只列本客户端真正能走通的 PlatformClient 能力；attempt/environment/
// access/report 走可选能力接口，不在这个列表里。
func (c *Client) Capabilities() []string {
	return []string{"list_collections", "list_challenges", "challenge_detail", "submit_flag"}
}

// ListCollections 把比赛列表映射成 collection。
func (c *Client) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if search != "" {
		q.Set("search", search)
	}
	var out items[competition]
	_, err := c.do(ctx, http.MethodGet, pathCompetitions, q, nil, &out)
	if err != nil {
		return nil, err
	}
	res := make([]platform.Collection, 0, len(out.Items))
	for _, comp := range out.Items {
		res = append(res, platform.Collection{ID: comp.ID, Name: comp.Name})
	}
	return res, nil
}

// ListChallenges 拉比赛题单。Arena 的题单端点只按 page/limit 分页，
// ChallengeQuery 里的 category/difficulty/search 不上送（平台无对应参数）。
func (c *Client) ListChallenges(ctx context.Context, collectionID string, cq platform.ChallengeQuery) (platform.ChallengePage, error) {
	q := url.Values{}
	if cq.Page > 0 {
		q.Set("page", strconv.Itoa(cq.Page))
	}
	if cq.Limit > 0 {
		q.Set("limit", strconv.Itoa(cq.Limit))
	}
	var out challengePage
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathChallenges, url.PathEscape(collectionID)), q, nil, &out)
	if err != nil {
		return platform.ChallengePage{}, err
	}
	return toPage(out, collectionID), nil
}

// challengeDetailPageLimit 是 ChallengeDetail 逐页扫描时的页大小。
const challengeDetailPageLimit = 200

// ChallengeDetail 没有单题端点，逐页扫描题单按 id 挑选，直到命中或页数耗尽；
// 找不到返回错误而不是零值。
func (c *Client) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	for pageNo := 1; ; pageNo++ {
		page, err := c.ListChallenges(ctx, collectionID, platform.ChallengeQuery{Page: pageNo, Limit: challengeDetailPageLimit})
		if err != nil {
			return platform.Challenge{}, err
		}
		for _, ch := range page.Items {
			if ch.ID == challengeID {
				return ch, nil
			}
		}
		// 2026-12-12 实测：线上题单信封只有 $schema+items，无 page/total。
		// TotalPage 可用时按它停；缺失时满页（items==limit）才继续扫下一页。
		if len(page.Items) == 0 ||
			page.TotalPage > 0 && pageNo >= page.TotalPage ||
			page.TotalPage == 0 && len(page.Items) < challengeDetailPageLimit {
			return platform.Challenge{}, fmt.Errorf("arena: 比赛 %s 题单里没有题目 %s", collectionID, challengeID)
		}
	}
}

// OpenAttachment 不支持：Arena 附件走 Handouts（attempt 维度、JSON+base64），
// 与 AttachmentRef 的 URL 形态不对应，由调用方改用 Handouts。
func (c *Client) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	return nil, platform.AttachmentMeta{}, fmt.Errorf("%w: arena 附件走 Handouts（attempt 维度）", platform.ErrCapabilityUnsupported)
}

// SubmitFlag 交 flag。Arena 的交 flag 挂在 attempt 上，而 PlatformClient 的签名位置
// 固定为 collectionID —— 这里 collectionID 收的是 attemptID（server 层按 adapter 语义传入）。
// subFlagID 无对应概念，忽略。平台判定 rejected 是正常 200 结果，不是错误。
func (c *Client) SubmitFlag(ctx context.Context, attemptID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	var wire submitWire
	body := map[string]string{"challengeId": challengeID, "flag": flag}
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathSubmissions, url.PathEscape(attemptID)), nil, body, &wire)
	out := toSubmitResult(wire)
	if err == nil {
		return out, nil
	}
	// 409 duplicate_submission（2026-12-12 实测）：同一 flag 已交过，按幂等成功
	// 返回平台回带的结果；其余 409（如 environment_stopped）原样报错。
	if isSubmissionDuplicate(err) {
		if out.Message == "" {
			out.Message = "duplicate"
		}
		return out, nil
	}
	return platform.SubmitResult{}, err
}

// DryRunProbe 与 DryRun 同一探测，但把结构化错误原样返回：DryRun 为满足
// PlatformClient 契约把失败折进 ProbeReport 后恒返回 nil error，而网关
// （arenaGatewayClient）需要原始 PlatformError 才能按状态码归类流水与熔断。
func (c *Client) DryRunProbe(ctx context.Context) (platform.ProbeReport, error) {
	rep := platform.ProbeReport{AdapterKey: arenaAdapterKey}
	step := platform.ProbeStep{Capability: "list_collections", Method: http.MethodGet, URL: pathCompetitions}
	q := url.Values{"limit": {"1"}}
	_, err := c.do(ctx, http.MethodGet, pathCompetitions, q, nil, &items[competition]{})
	if err != nil {
		var pe *PlatformError
		if errors.As(err, &pe) {
			step.HTTPStatus = pe.Status
		}
		step.Err = err.Error()
	} else {
		step.HTTPStatus = http.StatusOK
	}
	rep.Steps = append(rep.Steps, step)
	rep.OK = step.Err == ""
	return rep, err
}

// DryRun 保持 PlatformClient 契约：探测结果折进 ProbeReport，error 恒 nil。
func (c *Client) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	rep, _ := c.DryRunProbe(ctx)
	return rep, nil
}

var (
	_ platform.PlatformClient    = (*Client)(nil)
	_ platform.AttemptClient     = (*Client)(nil)
	_ platform.EnvironmentClient = (*Client)(nil)
	_ platform.AccessProvider    = (*Client)(nil)
	_ platform.ReportReader      = (*Client)(nil)
)
