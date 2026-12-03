package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
	"github.com/Chasingbro/ctftutor/score"
)

// taskForRequest 取路径里的 task 并做 A6 归属校验；越权与不存在同样 404。
func (s *Server) taskForRequest(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil || !s.canAccessTask(r, id) {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	return task, true
}

// taskFromQuery 解析 ?task= 并做归属校验。参数为空时返回 (nil, true)，
// 保持调用方原有的「无 task 参数 = 全局视角」语义；参数存在但越权时写 404。
func (s *Server) taskFromQuery(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("task"))
	if raw == "" {
		return nil, true
	}
	task := s.m.ResolveTask(raw)
	if task == nil {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil || !s.canAccessTask(r, id) {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	return task, true
}

// canAccessTaskParam 校验任意来源的 task id 字符串（query/body）。解析失败按越权处理。
func (s *Server) canAccessTaskParam(r *http.Request, raw string) bool {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return false
	}
	return s.canAccessTask(r, id)
}

func mustParseInt64(raw string) int64 {
	n, _ := strconv.ParseInt(raw, 10, 64)
	return n
}

// taskWorkDir 返回题目附件的根目录。上传的附件落在 data/files/<task_id>/，
// 下载与删除也只允许在这个目录内活动。
func (s *Server) taskWorkDir(taskID int64) string {
	return filepath.Join(s.m.dir, "files", strconv.FormatInt(taskID, 10))
}

// taskProbeDir 返回 agent 的任务工作目录（其 CWD）。解题产物按 artifactSpec
// 写在这里，因此探针先查此目录，再回落到附件目录。
func (s *Server) taskProbeDir(taskID int64) string {
	return filepath.Join(s.m.dir, "tasks", strconv.FormatInt(taskID, 10))
}

// GET /api/tasks/{id}/checkpoints — checkpoint 定义 + 最近一次探针状态。
func (s *Server) listCheckpoints(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	latest, err := s.m.pg.LatestProbePass(taskID)
	if err != nil {
		writeErr(w, 500, "读取探针状态失败: "+err.Error())
		return
	}
	manager := s.isChallengeManager(r, taskID)
	out := make([]map[string]any, 0, len(cps))
	for _, cp := range cps {
		pass, seen := latest[cp.ID]
		out = append(out, checkpointView(cp, pass, seen, manager))
	}
	writeJSON(w, 200, map[string]any{"checkpoints": out})
}

// POST /api/tasks/{id}/checkpoints — 整体替换 checkpoint 定义（owner/教练）。
func (s *Server) replaceCheckpoints(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	if v, _ := viewerFrom(r); !v.isOwner() {
		writeErr(w, 403, "仅 owner 可修改 checkpoint")
		return
	}
	var req struct {
		Checkpoints []db.Checkpoint `json:"checkpoints"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	for _, cp := range req.Checkpoints {
		if strings.TrimSpace(cp.ID) == "" {
			writeErr(w, 400, "checkpoint 缺少 id")
			return
		}
		if len(cp.Probe) > 0 {
			if _, err := probe.Parse(cp.Probe); err != nil {
				writeErr(w, 400, fmt.Sprintf("checkpoint %s 的探针无效: %v", cp.ID, err))
				return
			}
		}
	}
	taskID := mustParseInt64(task.ID)
	// 与 startTask 共用同一把每任务锁：checkpoint 总数写回也走整卡更新，
	// 不能覆盖并发派发/验证刚写入的字段。
	unlock := s.dispatchLocks.lock(taskID)
	defer unlock()
	if err := s.m.pg.ReplaceCheckpoints(taskID, req.Checkpoints); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	if card, mode, ownerID, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		card.CheckpointTotal = len(req.Checkpoints)
		_ = s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, ownerID)
		_ = mode
	}
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(req.Checkpoints)})
}

// DELETE /api/tasks/{id}/checkpoints/{cp} — 删除单条定义并清理该探针历史。
// 与整体替换不同，这里按 id 精确删除，避免把 GET 视图混入的展示字段回写成定义。
func (s *Server) deleteCheckpoint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.ensureManager(w, r, taskID, "仅 owner / 教练可修改 checkpoint") {
		return
	}
	cpID := strings.TrimSpace(r.PathValue("cp"))
	if cpID == "" {
		writeErr(w, 400, "checkpoint id 不能为空")
		return
	}
	unlock := s.dispatchLocks.lock(taskID)
	defer unlock()
	removed, err := s.m.pg.DeleteCheckpoint(taskID, cpID)
	if err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	if !removed {
		writeErr(w, 404, "checkpoint 不存在")
		return
	}
	// 定义已经删掉，历史清理失败只记日志，不能把成功操作报成 500。
	if err := s.m.pg.DeleteProbeResults(taskID, cpID); err != nil {
		log.Printf("[ctf] 清理 %s 探针历史失败: %v", cpID, err)
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	if card, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		card.CheckpointTotal = len(cps)
		_ = s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, ownerID)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "remaining": len(cps)})
}

// checkpointRunResult 是一次探针执行的可复用结果。Observed/Error 含探针细节，
// 只允许回给管理者；给 worker 的 submit_flag 工具只暴露 Pass。
type checkpointRunResult struct {
	CheckpointID string
	ProbeType    string
	Pass         bool
	Observed     string
	Error        string
	ElapsedMs    int
	ResultID     int64
}

// probeScopeAllow 把 task_scope 行投影为 AllowedTarget 的 allow 列表。
// 复用 taskScopeAllowValues，避免各消费点各读一个字段（ip 行存的是 Net）。
func probeScopeAllow(rows []db.TaskScope) []any {
	vals := taskScopeAllowValues(rows)
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

// setProbeScope 总是覆盖 spec["scope"]：读取失败时写入空列表（只允许回环），
// 防止 checkpoint 定义里自带的 scope 在数据库故障时接管授权判定。
func (s *Server) setProbeScope(spec map[string]any, taskID int64) {
	var rows []db.TaskScope
	var err error
	if as := s.m.Assets(); as != nil {
		rows, err = as.ListTaskScope(taskID)
	} else {
		err = errors.New("asset store 未启用")
	}
	if err != nil {
		log.Printf("[probe] 读取 task_scope 失败，按空白名单收紧: %v", err)
		spec["scope"] = []any{}
		return
	}
	spec["scope"] = probeScopeAllow(rows)
}

// runCheckpoint 执行一条 checkpoint 的探针并落历史 / fact / verified flag。
// candidate 是候选 flag（选手手动提交或 worker 调用 submit_flag 传入）；
// 空串表示沿用探针定义里的 value / path。
type checkpointAttemptOnly struct{}

func (s *Server) runCheckpoint(ctx context.Context, task *Task, cp *db.Checkpoint, candidate string) (checkpointRunResult, error) {
	out := checkpointRunResult{CheckpointID: cp.ID}
	p, err := probe.Parse(cp.Probe)
	if err != nil {
		return out, fmt.Errorf("探针定义无效: %w", err)
	}
	out.ProbeType = p.Type
	if p.Spec == nil {
		p.Spec = map[string]any{}
	}
	taskID := mustParseInt64(task.ID)
	// 平台提交 checkpoint：只查本地 facts，绝不进 probe.Run（不调平台、无文件/网络副作用）。
	if p.Type == probe.TypePlatformSubmission {
		states, mode, ferr := s.m.pg.PlatformSubmissionFacts(taskID, p.Spec)
		if ferr != nil {
			return out, fmt.Errorf("读取平台提交状态失败: %w", ferr)
		}
		pass := probe.EvaluatePlatformSubmission(mode, states)
		res := probe.Result{ProbeID: cp.ID, Type: p.Type, Pass: pass, Observed: "平台提交状态判定"}
		out.Pass, out.Observed = pass, res.Observed
		row, rerr := s.m.pg.RecordProbeResult(db.ProbeResult{
			TaskID: taskID, ProbeID: cp.ID, Pass: pass, Observed: res.Observed,
		})
		if rerr != nil {
			log.Printf("[probe] 写历史失败: %v", rerr)
		}
		if row != nil {
			out.ResultID = row.ID
		}
		if pass {
			s.recordCheckpointFact(task, cp)
			// 不写 VerifiedFlag：flag 明文只属 flag_match 的已验证候选。
		}
		return out, nil
	}
	// 范围白名单注入：port_open 的目标必须命中本任务 task_scope。
	// 无论读取成功与否都必须覆盖 spec["scope"]，否则定义自带的 scope 会绕过授权。
	if p.Type == probe.TypePortOpen {
		s.setProbeScope(p.Spec, taskID)
		// VPN 选路注入（设计 §8 P2-a）：许可判定（setProbeScope/AllowedTarget）已在
		// 上面与 probe 内执行；这里只换拨号路径，命中活跃 VPN 网段才走 SOCKS 出口。
		ctx = probe.WithDialer(ctx, s.probeDialer())
	}
	if p.Type == probe.TypePredicate {
		// 仅当存在活跃 VPN 时注入代理环境；无 VPN 返回 nil，predicate 环境不变。
		ctx = probe.WithProxyEnv(ctx, s.predicateProxyEnv())
	}
	if candidate != "" {
		p.Spec["value"] = candidate
	}

	res, err := probe.Run(ctx, p, s.taskProbeDir(taskID), s.taskWorkDir(taskID))
	if err != nil && res.Error == "" {
		res.Error = err.Error()
	}
	out.Pass, out.Observed, out.Error, out.ElapsedMs = res.Pass, res.Observed, res.Error, res.ElapsedMs
	row, rerr := s.m.pg.RecordProbeResult(db.ProbeResult{
		TaskID: taskID, ProbeID: cp.ID, Pass: res.Pass, Observed: res.Observed,
		ElapsedMs: res.ElapsedMs, Error: res.Error,
	})
	if rerr != nil {
		log.Printf("[probe] 写历史失败: %v", rerr)
	}
	if row != nil {
		out.ResultID = row.ID
	}
	// 探针变绿时把 checkpoint 作为 fact 落进探索图（计划书 §5.3 / B4）。
	if res.Pass && ctx.Value(checkpointAttemptOnly{}) != true {
		s.recordCheckpointFact(task, cp)
		// flag_match 通过后记录已验证 flag，供 writeup 输出（§7.7）。只在此处
		// 写入：未经探针裁决的候选值一律不落库。
		if p.Type == probe.TypeFlagMatch {
			s.recordVerifiedFlag(taskID, candidate, p)
		}
	}
	return out, nil
}

// POST /api/tasks/{id}/probes/{probe}/run — 执行单条探针并落历史。
func (s *Server) runProbe(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	probeID := strings.TrimSpace(r.PathValue("probe"))
	taskID := mustParseInt64(task.ID)
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	var target *db.Checkpoint
	for i := range cps {
		if cps[i].ID == probeID {
			target = &cps[i]
			break
		}
	}
	if target == nil {
		writeErr(w, 404, "checkpoint 不存在")
		return
	}
	// 平台题探针不消费候选值：旧人工提交通道显式拒绝，避免 flag 被静默丢弃。
	if checkpointProbeType(*target) == probe.TypePlatformSubmission {
		writeErr(w, 400, "平台题请走提交候选入口")
		return
	}
	// flag_match 允许用请求体覆盖候选值（选手提交 flag）。
	var override struct {
		Value string `json:"value"`
	}
	_ = json.NewDecoder(r.Body).Decode(&override)

	run, err := s.runCheckpoint(r.Context(), task, target, override.Value)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 人工提交且本地探针通过的候选登记为待平台验证：本地通过不等于平台通过。
	if run.Pass && checkpointProbeType(*target) == probe.TypeFlagMatch {
		if value := strings.TrimSpace(override.Value); value != "" {
			if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, value, nil); regErr != nil &&
				!errors.Is(regErr, db.ErrFlagReviewPending) {
				log.Printf("[flag-review] task %s 登记人工候选失败: %v", task.ID, regErr)
			}
		}
	}
	out := map[string]any{
		"probe_id": probeID, "pass": run.Pass, "observed": run.Observed,
		"elapsed_ms": run.ElapsedMs, "error": run.Error,
	}
	if run.ResultID != 0 {
		out["result_id"] = run.ResultID
	}
	// 探针细节只对 owner / 教练回显：solve 模式学员同样不能看到 observed/error。
	if !s.isChallengeManager(r, taskID) {
		out["observed"] = "（探针细节仅 owner / 教练可见）"
		out["error"] = ""
	} else if _, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID); mode == challengeModeCoach {
		out["observed"] = "（指导模式不回显探针细节）"
	}
	writeJSON(w, 200, out)
}

// recordCheckpointFact 把命中的 checkpoint 写成 fact 节点，payload 带
// checkpoint_id / probe_pass / probe_at / weight / concept（§5.3）。
func (s *Server) recordCheckpointFact(task *Task, cp *db.Checkpoint) {
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return
	}
	// 已有同 checkpoint 的 fact 则不重复写，避免刷屏。
	exists, err := s.hasCheckpointFact(exp, cp.ID)
	if err == nil && exists {
		return
	}
	payload := map[string]any{
		"text":          cp.Title,
		"checkpoint_id": cp.ID,
		"probe_pass":    true,
		"probe_at":      time.Now().UTC().Format(time.RFC3339),
		"weight":        cp.Weight,
	}
	if cp.Concept != "" {
		payload["concept"] = cp.Concept
	}
	if _, err := exp.AddNode(db.KindFact, payload, 0, "confirmed", "probe", nil); err != nil {
		log.Printf("[probe] 写 checkpoint fact 失败: %v", err)
	}
}

func (s *Server) hasCheckpointFact(exp *db.ExplorationStore, checkpointID string) (bool, error) {
	facts, err := exp.ListByKind(db.KindFact, 1000)
	if err != nil {
		return false, err
	}
	for _, f := range facts {
		var payload struct {
			CheckpointID string `json:"checkpoint_id"`
		}
		if json.Unmarshal(f.Payload, &payload) == nil && payload.CheckpointID == checkpointID {
			return true, nil
		}
	}
	return false, nil
}

// recordVerifiedFlag 把已判定通过的 flag 明文记入 challenge_card.VerifiedFlag。
// 仅当探针真的通过时调用，因此不会存下错误猜测。
func (s *Server) recordVerifiedFlag(taskID int64, overrideValue string, p probe.Probe) {
	value := overrideValue
	if value == "" {
		value, _ = p.Spec["value"].(string)
	}
	if value == "" {
		return
	}
	// 与 startTask 共用同一把每任务锁：verified_flag 的整卡写回不能覆盖并发
	// 派发状态，也不能用旧 flag_hash 覆盖并发 reflag。
	unlock := s.dispatchLocks.lock(taskID)
	defer unlock()
	card, mode, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return
	}
	card.VerifiedFlag = value
	_ = s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, ownerID)
}

// GET /api/tasks/{id}/probes — 探针历史。
func (s *Server) listProbeResults(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.m.pg.ListProbeResults(mustParseInt64(task.ID), r.URL.Query().Get("probe"), limit)
	if err != nil {
		writeErr(w, 500, "读取探针历史失败: "+err.Error())
		return
	}
	manager := s.isChallengeManager(r, mustParseInt64(task.ID))
	writeJSON(w, 200, map[string]any{"results": probeResultViews(rows, manager)})
}

// ---------- 附件管理（计划书 §7.2） ----------

// POST /api/tasks/{id}/files — 上传附件。multipart，字段名 file，可选 role。
func (s *Server) uploadChallengeFile(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	if !s.ensureManager(w, r, mustParseInt64(task.ID), "仅 owner / 教练可上传题目附件") {
		return
	}
	taskID := mustParseInt64(task.ID)
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeErr(w, 400, "解析上传失败: "+err.Error())
		return
	}
	role := strings.TrimSpace(r.FormValue("role"))
	if role == "" {
		role = "material"
	}
	if !db.ValidFileRole(role) {
		writeErr(w, 400, "role 只能是 material / answer / solve_script")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少 file 字段")
		return
	}
	defer file.Close()

	// 文件名只保留 basename，防止 ../ 或盘符注入。
	name := filepath.Base(header.Filename)
	if name == "." || name == string(os.PathSeparator) || name == "" {
		writeErr(w, 400, "文件名无效")
		return
	}
	dir := s.taskWorkDir(taskID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		writeErr(w, 500, "创建目录失败: "+err.Error())
		return
	}
	// 先写临时文件并算摘要，再按 (task, sha256) 幂等登记。
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		writeErr(w, 500, "创建临时文件失败: "+err.Error())
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), file)
	if err != nil {
		tmp.Close()
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	if err := tmp.Close(); err != nil {
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	sum := hex.EncodeToString(h.Sum(nil))
	stored := filepath.Join(strconv.FormatInt(taskID, 10), sum[:16]+"-"+name)
	finalPath := filepath.Join(s.m.dir, "files", stored)
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o750); err != nil {
		writeErr(w, 500, "创建目录失败: "+err.Error())
		return
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	rec, err := s.m.pg.AddChallengeFile(db.ChallengeFile{
		TaskID: taskID, Filename: name, SHA256: sum, SizeBytes: size,
		Mime: header.Header.Get("Content-Type"), Role: role, StoredPath: stored,
	})
	if err != nil {
		writeErr(w, 500, "登记失败: "+err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"file": rec})
}

// GET /api/tasks/{id}/files — 列出附件。answer 类只对 owner/coach 可见。
func (s *Server) listChallengeFiles(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	files, err := s.m.pg.ListChallengeFiles(taskID, "")
	if err != nil {
		writeErr(w, 500, "读取附件失败: "+err.Error())
		return
	}
	v, _ := viewerFrom(r)
	isCoachOrOwner := v.isOwner() || v.Role == db.RoleCoach
	out := make([]map[string]any, 0, len(files))
	for _, f := range files {
		// role=answer / solve_script 属于教练侧材料，学员看不到。
		if f.Role != "material" && !isCoachOrOwner {
			continue
		}
		out = append(out, map[string]any{
			"id": f.ID, "filename": f.Filename, "sha256": f.SHA256,
			"size_bytes": f.SizeBytes, "mime": f.Mime, "role": f.Role,
			"created_at": f.CreatedAt,
		})
	}
	writeJSON(w, 200, map[string]any{"files": out})
}

// GET /api/tasks/{id}/files/{fid}/download — 下载 material 附件。
// answer / solve_script 永不通过此接口下发（计划书 §7.2 硬约束）。
func (s *Server) downloadChallengeFile(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	fid, ok := pathInt(r, "fid")
	if !ok {
		writeErr(w, 400, "附件 id 无效")
		return
	}
	rec, err := s.m.pg.GetChallengeFile(fid)
	if err != nil || rec == nil || rec.TaskID != mustParseInt64(task.ID) {
		writeErr(w, 404, "附件不存在")
		return
	}
	v, _ := viewerFrom(r)
	if rec.Role != "material" && !(v.isOwner() || v.Role == db.RoleCoach) {
		writeErr(w, 404, "附件不存在")
		return
	}
	full := filepath.Join(s.m.dir, "files", rec.StoredPath)
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(rec.Filename))
	http.ServeFile(w, r, full)
}

// DELETE /api/tasks/{id}/files/{fid}
func (s *Server) deleteChallengeFile(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	if !s.ensureManager(w, r, mustParseInt64(task.ID), "仅 owner / 教练可删除题目附件") {
		return
	}
	fid, ok := pathInt(r, "fid")
	if !ok {
		writeErr(w, 400, "附件 id 无效")
		return
	}
	rec, err := s.m.pg.GetChallengeFile(fid)
	if err != nil || rec == nil || rec.TaskID != mustParseInt64(task.ID) {
		writeErr(w, 404, "附件不存在")
		return
	}
	if err := s.m.pg.DeleteChallengeFile(fid); err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	_ = os.Remove(filepath.Join(s.m.dir, "files", rec.StoredPath))
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 评分（计划书 §7.4） ----------

// computeScoreInput 从数据库组装 CCI 输入，保证评分不依赖任何外部状态。
func (s *Server) computeScoreInput(task *Task, taskID int64) (scoreInputResult, error) {
	var out scoreInputResult
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return out, err
	}
	out.Card = card
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return out, err
	}
	latest, err := s.m.pg.LatestProbePass(taskID)
	if err != nil {
		return out, err
	}
	for _, cp := range cps {
		out.Checkpoints = append(out.Checkpoints, score.Checkpoint{
			ID: cp.ID, Weight: cp.Weight, Hit: latest[cp.ID],
		})
	}
	steps, err := s.m.pg.CountToolUses(task.ExpID)
	if err != nil {
		return out, err
	}
	out.Steps = steps
	out.Hints, out.SawL4 = s.hintUsage(task)
	return out, nil
}

type scoreInputResult struct {
	Card        db.ChallengeCard
	Checkpoints []score.Checkpoint
	Steps       int
	Hints       int
	SawL4       bool
}

// hintUsage 统计已释放（consumed）的 hint 数量与是否看过 L4。
func (s *Server) hintUsage(task *Task) (int, bool) {
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return 0, false
	}
	hints, err := exp.ListByKind(db.KindHint, 1000)
	if err != nil {
		return 0, false
	}
	used := 0
	sawL4 := false
	for _, h := range hints {
		if h.State != "consumed" {
			continue
		}
		used++
		var payload struct {
			Level int `json:"level"`
		}
		if json.Unmarshal(h.Payload, &payload) == nil && payload.Level == 4 {
			sawL4 = true
		}
	}
	return used, sawL4
}

// GET /api/tasks/{id}/score — 计算并返回 CCI。
func (s *Server) taskScore(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	in, err := s.computeScoreInput(task, taskID)
	if err != nil {
		writeErr(w, 500, "组装评分数据失败: "+err.Error())
		return
	}
	cps := in.Checkpoints
	budget := in.Card.HintBudget
	if budget <= 0 {
		budget = 5
	}
	weights := score.WeightsDefault
	if wRaw, ok, err := s.m.pg.GetSetting("score_weights"); err == nil && ok {
		var parsed score.Weights
		if json.Unmarshal([]byte(wRaw), &parsed) == nil && parsed.C > 0 {
			weights = parsed
		}
	}
	bd, err := score.Compute(score.Input{
		Checkpoints: cps, Steps: in.Steps, ShortestPath: in.Card.ShortestPath,
		HintsUsed: in.Hints, HintBudget: budget, Weights: weights,
		HintCapped: in.SawL4 || in.Hints >= budget,
	})
	if errors.Is(err, score.ErrNoCheckpoints) {
		writeErr(w, 409, "题目未定义 checkpoint，无法评分")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"score": bd, "checkpoints": in.Checkpoints,
		"card": redactChallengeCard(in.Card, s.isChallengeManager(r, taskID)),
	})
}

// ---------- 诊断（计划书 §7.5） ----------

// GET /api/tasks/{id}/diagnosis — 卡点四分类 + 依据行号。
func (s *Server) taskDiagnosis(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, map[string]any{"diagnosis": s.diagnoseTask(task)})
}

// checkpointHitOrder 从 fact 节点还原 checkpoint 命中顺序（按节点 id 升序）。
func (s *Server) checkpointHitOrder(task *Task) []string {
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return nil
	}
	facts, err := exp.ListByKind(db.KindFact, 1000)
	if err != nil {
		return nil
	}
	var out []string
	for _, f := range facts {
		var payload struct {
			CheckpointID string `json:"checkpoint_id"`
			ProbePass    bool   `json:"probe_pass"`
		}
		if json.Unmarshal(f.Payload, &payload) != nil {
			continue
		}
		if payload.CheckpointID != "" && payload.ProbePass {
			out = append(out, payload.CheckpointID)
		}
	}
	return out
}

// taskIsCoachMode 报告任务是否处于指导模式（dry-run 判定用）。读失败按
// 「非指导模式」处理：宁可真实执行也不要在渗透任务上误开模拟。
func (s *Server) taskIsCoachMode(taskID int64) bool {
	if s.m == nil || s.m.pg == nil {
		return false
	}
	_, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return false
	}
	return mode == "coach"
}

// taskIsCTFMode 报告任务是否属于 CTF 模式（solve / coach）。用于 B5 的
// 「flag 类 finding 必须过探针」；渗透模式不受影响。
func (s *Server) taskIsCTFMode(taskID int64) bool {
	if s.m == nil || s.m.pg == nil {
		return false
	}
	_, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return false
	}
	return mode == "solve" || mode == "coach"
}

// installTrafficScopeGuard 把出站白名单接到 traffic 录制代理（计划书 §9.2）。
// 语义与探针层一致：只放行回环 + 任一 CTF 任务 task_scope 里登记的主机/CIDR。
// 渗透模式任务不受影响——它们沿用原有边界（仅本地隔离环境）。
func (s *Server) installTrafficScopeGuard() {
	tr := s.m.Traffic()
	if tr == nil {
		return
	}
	tr.SetScopeGuard(func(host string) bool {
		return s.hostAllowedForCTF(host)
	})
	// VPN 选路（设计 §4.1）：host 命中活跃连接登记网段 → 该连接 SOCKS 出口。
	// 与上面的闸门相互独立——闸门判「能不能打」，选路判「怎么到达」。
	tr.SetVPNRouteResolver(s.vpnRouteForHost)
}

// hostAllowedForCTF 汇总所有 CTF 任务（mode != pentest）的 task_scope，
// 命中任一即放行。没有 CTF 任务时保持原行为（返回 true 由 scopeAddon 的
// nil 判定处理，这里只在有 CTF 任务时才收紧）。
func (s *Server) hostAllowedForCTF(host string) bool {
	if s.m == nil || s.m.pg == nil || s.m.Assets() == nil {
		return true
	}
	tasks, err := s.m.pg.ListTasks()
	if err != nil {
		return true
	}
	allow := []string{}
	hasCTF := false
	for _, task := range tasks {
		_, mode, _, err := s.m.pg.TaskChallengeMeta(task.ID)
		if err != nil || mode == "" || mode == "pentest" {
			continue
		}
		hasCTF = true
		rows, err := s.m.Assets().ListTaskScope(task.ID)
		if err != nil {
			continue
		}
		allow = append(allow, taskScopeAllowValues(rows)...)
	}
	if !hasCTF {
		return true
	}
	return probe.AllowedTarget(host, allow)
}
