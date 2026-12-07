package server

// 复盘编排与世界组装（benchmark harness P4-4b）：把 P4-1 的证据、P4-2 的独立评审与
// P4-3 的确定性门禁串成一个 HTTP 入口，通过的 finding 落成提案。
//
// 边界：
//   - 世界的事实全部由 buildRetroGateWorld 一次性读出，gateFinding 仍是纯函数。
//   - 任务身份只认 evaluation_items.source_task_id（语料题），attempt.task_id 是每次
//     尝试新建的临时任务，绝不能当语料身份用。
//   - holdout 由调用方（P5-2）按语料传入；只影响 rerun 白名单，不影响证据集。
//   - 落库前对 finding 文本再跑一次 redactToolText：模型输出不可信，门禁的模式
//     匹配会漏，脱敏是最后一道。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/norma/skill"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	// retroHoldoutMaxIDs 与 preflight 的 50 题上限不同量级：holdout 是语料标记，
	// 允许整份语料都带上，但请求体仍要有界。
	retroHoldoutMaxIDs = 200
	retroBodyMaxBytes  = 1 << 20
	// retroRequestIDMaxRunes 只约束审计日志的宽度：request_id 由调用方随意填，
	// 不截断就等于让日志行长度也由它决定。
	retroRequestIDMaxRunes = 128
)

// errRetroSkillCatalogEmpty 是配置故障的稳定码：没有技能库时任何补丁都无处可落。
var errRetroSkillCatalogEmpty = errors.New("skill_catalog_empty")

// retroRejected 是被门禁拒绝的建议：回原因，同时落一条 status=rejected 的行留痕——
// 整批全被拒时重试据此回放结论，不必再付一次模型调用。
type retroRejected struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

// retroRequestBody 是可选请求体。request_id 只进审计日志：幂等按批次判定，
// 不接受调用方用 request_id 制造第二份提案。
type retroRequestBody struct {
	RequestID      string  `json:"request_id"`
	HoldoutTaskIDs []int64 `json:"holdout_task_ids"`
}

// buildRetroGateWorld 组装门禁需要的全部外部事实。
// 失败尝试的证据身份用 attempt id，可重跑任务的身份用题项的 source_task_id。
func buildRetroGateWorld(pg *db.DB, batchID int64, holdout map[int64]bool, skillDir string) (gateWorld, error) {
	if pg == nil {
		return gateWorld{}, errors.New("复盘世界：数据库不可用")
	}
	names, bodies, err := retroSkillCatalog(skillDir)
	if err != nil {
		return gateWorld{}, err
	}
	w := gateWorld{
		SkillNames:              names,
		SkillBodies:             bodies,
		FailedAttemptIDs:        map[int64]bool{},
		FailedNonHoldoutTaskIDs: map[int64]bool{},
	}

	rows, err := pg.Query(`SELECT id FROM evaluation_attempts
		WHERE batch_id=$1 AND status IN ('failed','timeout')`, batchID)
	if err != nil {
		return gateWorld{}, fmt.Errorf("读取批次 %d 失败尝试: %w", batchID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return gateWorld{}, err
		}
		w.FailedAttemptIDs[id] = true
	}
	if err := rows.Err(); err != nil {
		return gateWorld{}, err
	}

	srcRows, err := pg.Query(`SELECT DISTINCT i.source_task_id
		FROM evaluation_attempts a JOIN evaluation_items i ON i.id=a.item_id
		WHERE a.batch_id=$1 AND a.status IN ('failed','timeout') AND i.source_task_id IS NOT NULL`, batchID)
	if err != nil {
		return gateWorld{}, fmt.Errorf("读取批次 %d 失败题项: %w", batchID, err)
	}
	defer srcRows.Close()
	for srcRows.Next() {
		var id int64
		if err := srcRows.Scan(&id); err != nil {
			return gateWorld{}, err
		}
		if holdout[id] {
			continue
		}
		w.FailedNonHoldoutTaskIDs[id] = true
	}
	if err := srcRows.Err(); err != nil {
		return gateWorld{}, err
	}
	return w, nil
}

// retroSkillCatalog 读技能库：名字是目录 basename（落盘脚本按目录找文件），
// 正文是 SKILL.md 原文。正文读失败按空体继续——门禁只拿它做重复检测，
// 缺正文不该让整次复盘失败；但技能一个都没有就是配置故障。
func retroSkillCatalog(skillDir string) (map[string]bool, map[string]string, error) {
	dir := strings.TrimSpace(skillDir)
	if dir == "" {
		return nil, nil, errRetroSkillCatalogEmpty
	}
	reg, err := skill.LoadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 读取技能目录: %v", errRetroSkillCatalogEmpty, err)
	}
	names := map[string]bool{}
	bodies := map[string]string{}
	for _, sk := range reg.List() {
		name := retroSkillName(sk, dir)
		if name == "" {
			continue
		}
		names[name] = true
		if sk.Dir == "" {
			continue
		}
		if raw, rerr := os.ReadFile(filepath.Join(sk.Dir, "SKILL.md")); rerr == nil {
			bodies[name] = string(raw)
		}
	}
	if len(names) == 0 {
		return nil, nil, errRetroSkillCatalogEmpty
	}
	return names, bodies, nil
}

// retroSkillName 用技能目录名作身份：落盘脚本按目录找 SKILL.md。
// 散装 .md 技能在 registry 里的 Dir 是技能库根目录本身（所有散装技能同值），
// 既不能唯一标识技能、也不是可写补丁的目录，因此返回空串把它挡在白名单外——
// 宁可这类技能不可提案，也不能让模型给根目录这个名字打补丁。
func retroSkillName(sk skill.Skill, catalogRoot string) string {
	if sk.Dir == "" || filepath.Clean(sk.Dir) == filepath.Clean(catalogRoot) {
		return ""
	}
	return filepath.Base(sk.Dir)
}

// decodeRetroRequest 解析可选请求体：空体等价于空对象。holdout 直接决定门禁判定，
// 因此非法 JSON、非正 id、超量都必须 400，不能静默忽略；JSON 之后还有内容的
// 请求同样拒绝，否则「后面那段才是我的意思」这类歧义没法排除。
func decodeRetroRequest(w http.ResponseWriter, r *http.Request) (map[int64]bool, retroRequestBody, bool) {
	var req retroRequestBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, retroBodyMaxBytes))
	switch err := dec.Decode(&req); {
	case errors.Is(err, io.EOF):
		// 无请求体：按全零请求处理。
	case err != nil:
		writeErr(w, 400, "请求体无效")
		return nil, req, false
	default:
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			writeErr(w, 400, "请求体在 JSON 之后还有内容")
			return nil, req, false
		}
	}
	if len(req.HoldoutTaskIDs) > retroHoldoutMaxIDs {
		writeErr(w, 400, fmt.Sprintf("holdout_task_ids 最多 %d 个", retroHoldoutMaxIDs))
		return nil, req, false
	}
	holdout := make(map[int64]bool, len(req.HoldoutTaskIDs))
	for _, id := range req.HoldoutTaskIDs {
		if id <= 0 {
			writeErr(w, 400, "holdout_task_ids 含非法 id")
			return nil, req, false
		}
		holdout[id] = true
	}
	return holdout, req, true
}

// redactRetroFinding 在门禁之前对模型产出的自由文本再脱敏一次。
// 只动会落库或回显的字段；skill 名要参与精确匹配，不改。
func redactRetroFinding(f retroFinding) retroFinding {
	f.Pattern = redactToolText(f.Pattern)
	f.CounterEvidence = redactToolText(f.CounterEvidence)
	f.Edit.Section = redactToolText(f.Edit.Section)
	f.Edit.Patch = redactToolText(f.Edit.Patch)
	return f
}

// retroReviewFailureMessage 把评审失败折成可回显的提示：原始错误（可能含 provider
// 细节）只进日志，对外只给「哪一类失败」。
func retroReviewFailureMessage(err error) string {
	switch {
	case errors.Is(err, errReviewerProfileMissing):
		return "复盘评审未配置 reviewer profile"
	case errors.Is(err, errReviewerProfileUnavailable):
		return "reviewer profile 不可用"
	case errors.Is(err, errReviewerNotIndependent):
		return "reviewer 与解题 profile 不独立"
	}
	return "复盘评审失败"
}

// POST /api/ctf/evaluations/{id}/retro — 生成技能补丁提案。
// 幂等按批次判定：一个批次只复盘一次，已有提案时不再调用模型。
func (s *Server) retroEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	v, _ := viewerFrom(r)
	// 复盘按 owner 严格限定：无主批次也不放行，否则任何人都能让它生成提案。
	if batch.OwnerID == nil || *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return
	}
	if !s.m.pg.GetBool(settingAutoSkillApply, false) {
		writeErr(w, 409, "自动技能应用未开启")
		return
	}
	// 幂等只在插入前查一次，两个并发 POST 会各自评审一遍再各插一套提案。
	// 锁覆盖「查既有提案 → 评审 → 落库」整段；评审要调模型（分钟级），
	// 因此不能与 evalSpawnLocks 共用一个键空间，否则取消会被评审拖住。
	// 边界：进程内锁，多实例部署下跨进程仍会双评审。
	unlock := s.retroLocks.lock(batch.ID)
	defer unlock()
	existing, err := s.m.pg.ListSkillProposals(v.ID, &batch.ID)
	if err != nil {
		log.Printf("[retro] list proposals for batch %d failed: %v", batch.ID, err)
		writeErr(w, 500, "读取既有提案失败")
		return
	}
	if len(existing) > 0 {
		proposals, rejected := splitRetroProposals(existing)
		writeJSON(w, 200, map[string]any{"proposals": proposals, "rejected": rejected})
		return
	}

	holdout, req, ok := decodeRetroRequest(w, r)
	if !ok {
		return
	}
	if rid := strings.TrimSpace(req.RequestID); rid != "" {
		log.Printf("[retro] batch %d request_id=%q", batch.ID, truncateRunes(rid, retroRequestIDMaxRunes))
	}

	world, err := buildRetroGateWorld(s.m.pg, batch.ID, holdout, s.skillDir)
	if err != nil {
		if errors.Is(err, errRetroSkillCatalogEmpty) {
			writeErr(w, 500, errRetroSkillCatalogEmpty.Error())
			return
		}
		log.Printf("[retro] assemble world for batch %d failed: %v", batch.ID, err)
		writeErr(w, 500, "复盘证据组装失败")
		return
	}
	in, err := s.buildRetroInput(batch)
	if err != nil {
		log.Printf("[retro] build input for batch %d failed: %v", batch.ID, err)
		writeErr(w, 500, "复盘证据组装失败")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), retroReviewTimeout+30*time.Second)
	defer cancel()
	findings, err := s.reviewRetroInput(ctx, batch.ID, in, retroTaskIDHint(s.m.pg, batch.ID, world.FailedNonHoldoutTaskIDs))
	if err != nil {
		log.Printf("[retro] review batch %d failed: %v", batch.ID, err)
		writeErr(w, 502, retroReviewFailureMessage(err))
		return
	}

	// 被门禁拒绝的建议也落库：只回响应的话，整批全被拒时重试会把同一次评审再买一遍。
	// 拒绝行 status=rejected、reject_reason 存原因；幂等分支据此原样回放 rejected。
	rows := make([]db.SkillProposalReq, 0, len(findings))
	for _, f := range findings {
		f = redactRetroFinding(f)
		item := db.SkillProposalReq{
			Skill: strings.TrimSpace(f.Edit.Skill),
			Patch: f.Edit.Patch,
		}
		reason := ""
		if gerr := gateFinding(f, world); gerr != nil {
			reason = gerr.Error()
		}
		raw, err := json.Marshal(f)
		if err != nil {
			reason = "finding 序列化失败"
			raw = json.RawMessage(`{}`)
		}
		item.Finding = raw
		if reason != "" {
			item.Status = db.SkillProposalRejected
			item.RejectReason = reason
		}
		rows = append(rows, item)
	}
	// 通过与拒绝在同一事务里落库：部分落库会让幂等分支只看到残缺集合，
	// 缺席的 finding 就再也不会被重放。失败即 500，库里仍为零条。
	if _, err := s.m.pg.CreateSkillProposals(v.ID, batch.ID, rows); err != nil {
		log.Printf("[retro] create proposals for batch %d failed: %v", batch.ID, err)
		writeErr(w, 500, "保存技能提案失败")
		return
	}

	// 落库只回自增 id，重读一次拿完整 DTO（含 created_at），避免在这里复刻扫描逻辑。
	stored, err := s.m.pg.ListSkillProposals(v.ID, &batch.ID)
	if err != nil {
		log.Printf("[retro] reload proposals for batch %d failed: %v", batch.ID, err)
		writeErr(w, 500, "读取提案失败")
		return
	}
	proposals, rejected := splitRetroProposals(stored)
	writeJSON(w, 200, map[string]any{"proposals": proposals, "rejected": rejected})
}

// splitRetroProposals 把库里的行拆成两路：status=rejected 的只回 pattern+reason，
// 其余按提案原样返回。幂等分支靠它回放上次的拒绝原因——重试不必再调一次模型。
func splitRetroProposals(stored []db.SkillProposal) ([]db.SkillProposal, []retroRejected) {
	proposals := make([]db.SkillProposal, 0, len(stored))
	rejected := make([]retroRejected, 0)
	for _, p := range stored {
		if p.Status != db.SkillProposalRejected {
			proposals = append(proposals, p)
			continue
		}
		var f retroFinding
		_ = json.Unmarshal(p.Finding, &f)
		rejected = append(rejected, retroRejected{
			Pattern: retroField(f.Pattern, gatePatternMaxRunes),
			Reason:  p.RejectReason,
		})
	}
	return proposals, rejected
}

// retroTaskIDHint 给 reviewer 一份「数字 id = 题名」清单：模型倾向把题名写进
// rerun_task_ids；解析保持严格，靠提示数字 id 消歧。
func retroTaskIDHint(pg *db.DB, batchID int64, ids map[int64]bool) string {
	if len(ids) == 0 {
		return ""
	}
	items, err := pg.ListBatchItems(batchID)
	if err != nil {
		return ""
	}
	lines := make([]string, 0, len(ids))
	for _, it := range items {
		if it.SourceTaskID == nil || !ids[*it.SourceTaskID] {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %d = %s", *it.SourceTaskID, it.Name))
	}
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	return "可重跑题目（rerun_task_ids 必须使用数字 id，不能用题名）：\n" + strings.Join(lines, "\n")
}
