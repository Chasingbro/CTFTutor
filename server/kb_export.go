package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Chasingbro/ctftutor/db"
)

// 导出目录优先级：环境变量 > settings.knowledge_export_dir > 项目下 obsidian-note。
// 导出物含解题剧透，目录必须在仓库里 gitignore，不随二进制分发。
const (
	settingKBExportDir = "knowledge_export_dir"
	kbExportEnv        = "CTF_KB_EXPORT_DIR"
	kbExportDefaultDir = "obsidian-note"
)

var errKBNoPublishedPack = errors.New("还没有已发布的知识包")

// POST /api/kb/export {"pack_id": 12} — 省略 pack_id 导出全部已发布包。
func (s *Server) exportKBPacks(w http.ResponseWriter, r *http.Request) {
	if !s.requireKBExporter(w, r) {
		return
	}
	var req struct {
		PackID int64 `json:"pack_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	files, packIDs, err := s.kbExportBundle(req.PackID)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errKBNoPublishedPack) {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	dir, err := kbExportBaseDir(s.m.pg)
	if err != nil {
		writeErr(w, 500, "读取导出目录失败: "+err.Error())
		return
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		writeErr(w, 500, "解析导出目录失败: "+err.Error())
		return
	}
	written := make([]string, 0, len(files))
	for _, rel := range sortedKBBundleKeys(files) {
		full := filepath.Join(base, filepath.FromSlash(rel))
		if !kbPathWithin(base, full) {
			writeErr(w, 500, "导出路径越界: "+rel)
			return
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			writeErr(w, 500, "创建导出目录失败: "+err.Error())
			return
		}
		if err := os.WriteFile(full, files[rel], 0o644); err != nil {
			writeErr(w, 500, "写入导出文件失败: "+err.Error())
			return
		}
		written = append(written, rel)
	}
	abs := base
	writeJSON(w, 200, map[string]any{
		"ok":       true,
		"dir":      abs,
		"files":    written,
		"pack_ids": packIDs,
	})
}

// GET /api/kb/export/zip?pack_id= — 同一个包的内存快照，直接下载，不落盘。
func (s *Server) downloadKBExportZip(w http.ResponseWriter, r *http.Request) {
	if !s.requireKBExporter(w, r) {
		return
	}
	packID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("pack_id")), 10, 64)
	files, _, err := s.kbExportBundle(packID)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errKBNoPublishedPack) {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	name := "ctftutor-kb-" + time.Now().Format("20060102-1504") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	zw := zip.NewWriter(w)
	for _, rel := range sortedKBBundleKeys(files) {
		f, err := zw.Create(rel)
		if err != nil {
			return
		}
		if _, err := f.Write(files[rel]); err != nil {
			return
		}
	}
	_ = zw.Close()
}

func (s *Server) requireKBExporter(w http.ResponseWriter, r *http.Request) bool {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return false
	}
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可导出知识库")
		return false
	}
	return true
}

func kbExportBaseDir(pg *db.DB) (string, error) {
	if dir := strings.TrimSpace(os.Getenv(kbExportEnv)); dir != "" {
		return dir, nil
	}
	if v, ok, err := pg.GetSetting(settingKBExportDir); err != nil {
		return "", err
	} else if ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v), nil
	}
	return kbExportDefaultDir, nil
}

func sortedKBBundleKeys(files map[string][]byte) []string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// kbPathWithin 判断 full 是否落在 base 内（base 必须是绝对路径）。
func kbPathWithin(base, full string) bool {
	rel, err := filepath.Rel(base, full)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// kbExportBundle 在内存里渲染完整导出物（Markdown + 单文件 HTML 图），
// 落盘与 zip 下载共用，保证两条路径内容一致。
func (s *Server) kbExportBundle(onlyPackID int64) (map[string][]byte, []int64, error) {
	allPacks, err := s.m.pg.ListPublishedPacks()
	if err != nil {
		return nil, nil, fmt.Errorf("读取已发布知识包失败: %w", err)
	}
	packs := make([]db.KBPack, 0, len(allPacks))
	for _, p := range allPacks {
		if onlyPackID > 0 && p.ID != onlyPackID {
			continue
		}
		packs = append(packs, p)
	}
	if len(packs) == 0 {
		return nil, nil, errKBNoPublishedPack
	}

	nodes, err := s.m.pg.ListPublishedKBNodes("")
	if err != nil {
		return nil, nil, fmt.Errorf("读取已发布节点失败: %w", err)
	}
	nodeByID := make(map[string]db.KBNode, len(nodes))
	nodeIDs := make([]string, 0, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
		nodeIDs = append(nodeIDs, n.ID)
	}
	edges, err := s.m.pg.ListKBEdgesForNodes(nodeIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("读取知识关系失败: %w", err)
	}
	publishedEdges := make([]db.KBEdge, 0, len(edges))
	edgesByNode := make(map[string][]db.KBEdge)
	for _, e := range edges {
		if e.Status != db.KBStatusPublished {
			continue
		}
		if _, ok := nodeByID[e.SrcID]; !ok {
			continue
		}
		if _, ok := nodeByID[e.DstID]; !ok {
			continue
		}
		publishedEdges = append(publishedEdges, e)
		edgesByNode[e.SrcID] = append(edgesByNode[e.SrcID], e)
		if e.DstID != e.SrcID {
			edgesByNode[e.DstID] = append(edgesByNode[e.DstID], e)
		}
	}
	sort.Slice(publishedEdges, func(i, j int) bool {
		if publishedEdges[i].SrcID != publishedEdges[j].SrcID {
			return publishedEdges[i].SrcID < publishedEdges[j].SrcID
		}
		return publishedEdges[i].DstID < publishedEdges[j].DstID
	})

	files := make(map[string][]byte, len(packs)*2+len(nodes)+2)
	packLinks := make(map[int64]string, len(packs))
	taskTitles := make(map[int64]string, len(packs))
	taskBufs := make(map[int64]*bytes.Buffer)
	taskSlugs := make(map[int64]string)
	used := make([]int64, 0, len(packs))

	for _, p := range packs {
		detail, err := s.m.pg.GetKBPackDetail(p.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("读取知识包 #%d 失败: %w", p.ID, err)
		}
		task, err := s.m.pg.GetTask(p.TaskID)
		if err != nil || task == nil {
			return nil, nil, fmt.Errorf("读取任务 #%d 失败", p.TaskID)
		}
		taskName := strings.TrimSpace(task.Name)
		if taskName == "" {
			taskName = strings.TrimSpace(task.Description)
		}
		if taskName == "" {
			taskName = fmt.Sprintf("任务 #%d", task.ID)
		}
		taskTitles[p.TaskID] = taskName
		slug := taskSlugs[p.TaskID]
		if slug == "" {
			slug = kbExportSlug(fmt.Sprintf("%s-%d", kbExportSlug(taskName, "task"), p.TaskID), "task")
			taskSlugs[p.TaskID] = slug
		}
		packSlug := kbExportSlug(p.Title, fmt.Sprintf("pack-%d", p.ID))
		rel := fmt.Sprintf("tasks/%s/%s-v%d", slug, packSlug, p.Version)

		card, _, _, _ := s.m.pg.TaskChallengeMeta(p.TaskID)
		red := newKBRedactor(card)
		md, err := kbRenderPackMarkdown(red, taskName, p, detail, nodeByID)
		if err != nil {
			return nil, nil, fmt.Errorf("渲染知识包 #%d 失败: %w", p.ID, err)
		}
		files[rel+".md"] = []byte(md)
		packLinks[p.ID] = rel
		used = append(used, p.ID)

		buf := taskBufs[p.TaskID]
		if buf == nil {
			buf = &bytes.Buffer{}
			fmt.Fprintf(buf, "---\ntitle: %s\ntask_id: %d\ntags:\n  - ctf\n  - knowledge-pack\n---\n\n# %s\n\n", yamlQuote(taskName), task.ID, taskName)
			fmt.Fprintf(buf, "- 任务：#%d\n", task.ID)
			if c := strings.TrimSpace(card.Category); c != "" {
				fmt.Fprintf(buf, "- 赛道：%s\n", c)
			}
			buf.WriteString("\n## 知识包\n\n")
			taskBufs[p.TaskID] = buf
		}
		summary := strings.TrimSpace(red.Redact(p.Summary))
		fmt.Fprintf(buf, "- [[%s|%s]]（v%d）— %s\n", rel, p.Title, p.Version, summary)
	}
	for taskID, buf := range taskBufs {
		rel := fmt.Sprintf("tasks/%s/index.md", taskSlugs[taskID])
		files[rel] = buf.Bytes()
	}

	genericRed := newKBRedactor(db.ChallengeCard{})
	for _, n := range nodes {
		examples, err := s.m.pg.ListKBNodeExamples(n.ID, 20)
		if err != nil {
			return nil, nil, fmt.Errorf("读取节点 %s 例子失败: %w", n.ID, err)
		}
		md, err := kbRenderNodeMarkdown(genericRed, n, examples, edgesByNode[n.ID], nodeByID, packLinks, taskTitles)
		if err != nil {
			return nil, nil, fmt.Errorf("渲染节点 %s 失败: %w", n.ID, err)
		}
		files["nodes/"+kbExportFileName(n.ID)+".md"] = []byte(md)
	}

	files["graph.html"] = kbRenderGraphHTML(nodes, publishedEdges)
	files["README.md"] = []byte(kbRenderExportIndex(packs, nodes, taskTitles, packLinks))
	return files, used, nil
}

func yamlQuote(s string) string {
	return strconv.Quote(strings.TrimSpace(s))
}

// kbExportSlug 保留中文与字母数字，其余折叠为单横线；文件名过长会截断。
func kbExportSlug(s, fallback string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 60 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	return out
}

func kbExportFileName(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "node"
	}
	return out
}

var kbKindLabels = map[string]string{
	db.KBKindConcept:   "概念",
	db.KBKindTechnique: "技法",
	db.KBKindTool:      "工具",
	db.KBKindHeuristic: "经验",
}

var kbEdgeLabels = map[string]string{
	"prereq":      "前置",
	"part_of":     "属于",
	"alternative": "替代",
	"uses":        "使用",
}

func kbNodeRef(nodeID string, nodeByID map[string]db.KBNode) string {
	name := nodeID
	if n, ok := nodeByID[nodeID]; ok && strings.TrimSpace(n.Name) != "" {
		name = n.Name
	}
	return fmt.Sprintf("[[nodes/%s|%s]]", kbExportFileName(nodeID), name)
}

func kbNodeBullet(n db.KBNode) string {
	label := kbKindLabels[n.Kind]
	if label == "" {
		label = n.Kind
	}
	def := strings.TrimSpace(db.ParseKBTeaching(n.Teaching).Definition)
	if def == "" {
		return fmt.Sprintf("- %s（%s）", kbNodeRef(n.ID, nil), label)
	}
	return fmt.Sprintf("- %s（%s）— %s", kbNodeRef(n.ID, nil), label, def)
}

// kbScanRendered 逐行扫描渲染结果。整篇扫描会把换行两侧拼成一个词，
// 上一行以 token= 结尾、下一行以内容开头时会误判为凭据赋值。
// 字段在写入前已各自脱敏，按行扫描不会放过残留。
func kbScanRendered(red *kbRedactor, out string) []string {
	seen := map[string]bool{}
	var hits []string
	for _, line := range strings.Split(out, "\n") {
		for _, h := range red.Scan(line) {
			if !seen[h] {
				seen[h] = true
				hits = append(hits, h)
			}
		}
	}
	return hits
}

// kbRenderPackMarkdown 渲染单个知识包的 Obsidian 笔记。所有自然语言字段先脱敏，
// 渲染后再扫一次；任何残留都视为导出失败，避免秘密落盘。
func kbRenderPackMarkdown(red *kbRedactor, taskName string, p db.KBPack, d *db.KBPackDetail, nodeByID map[string]db.KBNode) (string, error) {
	report := db.ParseKBPackReport(p.Report)
	if strings.TrimSpace(report.Goal) != "" || len(report.Plan) > 0 {
		return kbRenderPackMarkdownV2(red, taskName, p, d, nodeByID, report)
	}

	var b strings.Builder
	title := strings.TrimSpace(red.Redact(p.Title))
	if title == "" {
		title = fmt.Sprintf("知识包 #%d", p.ID)
	}
	fmt.Fprintf(&b, "---\ntitle: %s\naliases:\n  - %s\ntags:\n  - ctf\n  - knowledge-pack\n  - %s\npack_id: %d\ntask_id: %d\nversion: %d\nmodel: %s\ngenerated: %s\n---\n\n",
		yamlQuote(title), yamlQuote(title), yamlQuote(kbExportSlug(p.Model, "model")), p.ID, p.TaskID, p.Version, yamlQuote(red.Redact(p.Model)), time.Now().Format("2006-01-02"))

	fmt.Fprintf(&b, "# %s\n\n", title)
	if s := strings.TrimSpace(red.Redact(p.Summary)); s != "" {
		fmt.Fprintf(&b, "> %s\n\n", s)
	}
	fmt.Fprintf(&b, "- 题目：%s（任务 #%d）\n- 知识包：v%d · pack #%d\n- 提示词版本：%s\n\n",
		taskName, p.TaskID, p.Version, p.ID, p.PromptVersion)

	// 节点按角色分组，introduced 在前。
	var intro, used []db.KBNode
	seen := map[string]bool{}
	for _, pn := range d.PackNodes {
		n, ok := nodeByID[pn.NodeID]
		if !ok || seen[pn.NodeID] {
			continue
		}
		seen[pn.NodeID] = true
		if pn.Role == "introduced" {
			intro = append(intro, n)
		} else {
			used = append(used, n)
		}
	}
	b.WriteString("## 概念与工具\n\n")
	if len(intro) > 0 {
		b.WriteString("### 本题引入\n\n")
		for _, n := range intro {
			b.WriteString(kbNodeBullet(n) + "\n")
		}
		b.WriteString("\n")
	}
	if len(used) > 0 {
		b.WriteString("### 复用已有节点\n\n")
		for _, n := range used {
			b.WriteString(kbNodeBullet(n) + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("## 解题步骤\n\n")
	for _, s := range d.Steps {
		marker := ""
		if s.IsKeyStep {
			marker = " ⭐ 关键"
		}
		fmt.Fprintf(&b, "### %d. %s%s\n\n", s.StepNo, strings.TrimSpace(red.Redact(s.Title)), marker)
		writeKBField(&b, "观察", red, s.Observation)
		writeKBField(&b, "假设", red, s.Hypothesis)
		writeKBField(&b, "操作", red, s.Action)
		writeKBField(&b, "结果", red, s.Result)
		if s.PredictionPrompt != "" || s.PredictionAnswer != "" {
			writeKBField(&b, "预测题", red, s.PredictionPrompt)
			writeKBField(&b, "参考答案", red, s.PredictionAnswer)
		}
		if s.ToolNodeID != "" {
			fmt.Fprintf(&b, "- **工具**：%s\n", kbNodeRef(s.ToolNodeID, nodeByID))
		}
		if len(s.ConceptIDs) > 0 {
			refs := make([]string, 0, len(s.ConceptIDs))
			for _, id := range s.ConceptIDs {
				refs = append(refs, kbNodeRef(id, nodeByID))
			}
			fmt.Fprintf(&b, "- **概念**：%s\n", strings.Join(refs, "、"))
		}
		if len(s.ActivityIDs) > 0 {
			ids := make([]string, 0, len(s.ActivityIDs))
			for _, a := range s.ActivityIDs {
				ids = append(ids, fmt.Sprintf("#%d", a))
			}
			fmt.Fprintf(&b, "- **轨迹**：%s\n", strings.Join(ids, " "))
		}
		b.WriteString("\n")
	}

	if len(d.Edges) > 0 {
		b.WriteString("## 本题关系\n\n")
		for _, e := range d.Edges {
			if e.Status != db.KBStatusPublished {
				continue
			}
			label := kbEdgeLabels[e.Kind]
			if label == "" {
				label = e.Kind
			}
			fmt.Fprintf(&b, "- %s -[%s]-> %s\n", kbNodeRef(e.SrcID, nodeByID), label, kbNodeRef(e.DstID, nodeByID))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "---\n\n节点总览：%s\n", "[[graph.html]]")
	out := b.String()
	if hits := kbScanRendered(red, out); len(hits) > 0 {
		return "", fmt.Errorf("导出内容仍含敏感信息（%s）", strings.Join(hits, "、"))
	}
	return out, nil
}

// kbMarkdownFence 返回能安全包裹 content 的围栏：长度总比内容里最长的反引号串多 1，
// 保证日志/命令里的 ``` 不会提前闭合代码块。
func kbMarkdownFence(content string) string {
	max, cur := 0, 0
	for _, r := range content {
		if r == '`' {
			cur++
			if cur > max {
				max = cur
			}
		} else {
			cur = 0
		}
	}
	n := max + 1
	if n < 3 {
		n = 3
	}
	return strings.Repeat("`", n)
}

// writeKBSubList 渲染 ### 级子列表，用于报告的「环境/前置/复用」分栏。
func writeKBSubList(b *strings.Builder, label string, red *kbRedactor, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "### %s\n\n", label)
	for _, s := range items {
		s = strings.TrimSpace(red.Redact(s))
		if s == "" {
			continue
		}
		fmt.Fprintf(b, "- %s\n", s)
	}
	b.WriteString("\n")
}

// kbEnsureBlankLine 保证块级元素（代码块、details、引用）前有空行；
// 紧跟列表项时会被 Markdown 当成列表续行吞进去。
func kbEnsureBlankLine(b *strings.Builder) {
	s := b.String()
	if len(s) == 0 || strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		b.WriteString("\n")
		return
	}
	b.WriteString("\n\n")
}

// kbRenderPackMarkdownV2 渲染带结构化报告的知识包：先说整题（目标/环境/思路/
// 决策链/坑位），再逐步骤展开命令、关键日志与下一步判断。只有 report.goal 或
// report.plan 有内容时才走这里，保证旧包仍用 v1 模板。
func kbRenderPackMarkdownV2(red *kbRedactor, taskName string, p db.KBPack, d *db.KBPackDetail, nodeByID map[string]db.KBNode, report db.KBPackReport) (string, error) {
	var b strings.Builder
	title := strings.TrimSpace(red.Redact(p.Title))
	if title == "" {
		title = fmt.Sprintf("知识包 #%d", p.ID)
	}
	fmt.Fprintf(&b, "---\ntitle: %s\naliases:\n  - %s\ntags:\n  - ctf\n  - knowledge-pack\n  - writeup\npack_id: %d\ntask_id: %d\nversion: %d\nprompt_version: %s\nmodel: %s\ngenerated: %s\n---\n\n",
		yamlQuote(title), yamlQuote(title), p.ID, p.TaskID, p.Version,
		yamlQuote(p.PromptVersion), yamlQuote(red.Redact(p.Model)), time.Now().Format("2006-01-02"))

	fmt.Fprintf(&b, "# %s\n\n", title)
	if s := strings.TrimSpace(red.Redact(p.Summary)); s != "" {
		fmt.Fprintf(&b, "> %s\n\n", s)
	}
	fmt.Fprintf(&b, "- 题目：%s（任务 #%d）\n- 知识包：v%d · pack #%d\n- 提示词版本：%s\n\n",
		taskName, p.TaskID, p.Version, p.ID, p.PromptVersion)

	if report.Goal != "" {
		fmt.Fprintf(&b, "## 实验目标\n\n%s\n\n", red.Redact(report.Goal))
	}
	if len(report.Environment) > 0 || len(report.Prerequisites) > 0 {
		b.WriteString("## 环境与前置\n\n")
		writeKBSubList(&b, "环境", red, report.Environment)
		writeKBSubList(&b, "前置概念", red, report.Prerequisites)
	}
	writeKBList(&b, "总体思路", red, report.Plan)
	if len(report.Decisions) > 0 {
		b.WriteString("## 关键决策链\n\n| 步骤 | 看到什么 | 怎么判断 | 选择 |\n|---|---|---|---|\n")
		for _, dec := range report.Decisions {
			fmt.Fprintf(&b, "| #%d | %s | %s | %s |\n",
				dec.StepNo, red.Redact(dec.Signal), red.Redact(dec.Judgement), red.Redact(dec.Choice))
		}
		b.WriteString("\n")
	}
	if len(report.Pitfalls) > 0 {
		b.WriteString("## 踩坑与回退\n\n")
		for _, pit := range report.Pitfalls {
			fmt.Fprintf(&b, "- **现象**：%s；**原因**：%s；**处理**：%s\n",
				red.Redact(pit.Symptom), red.Redact(pit.Cause), red.Redact(pit.Fix))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 分步执行\n\n")
	for _, s := range d.Steps {
		marker := ""
		if s.IsKeyStep {
			marker = " ⭐ 关键"
		}
		fmt.Fprintf(&b, "### %d. %s%s\n\n", s.StepNo, strings.TrimSpace(red.Redact(s.Title)), marker)
		writeKBField(&b, "目的", red, s.Goal)
		writeKBField(&b, "观察", red, s.Observation)
		writeKBField(&b, "假设", red, s.Hypothesis)
		writeKBField(&b, "一句话操作", red, s.Action)
		if s.Command != "" {
			kbEnsureBlankLine(&b)
			fence := kbMarkdownFence(s.Command)
			fmt.Fprintf(&b, "**命令**\n\n%s\n%s\n%s\n\n", fence, red.Redact(s.Command), fence)
		}
		for _, f := range s.LogFindings {
			kbEnsureBlankLine(&b)
			if f.Line == "" {
				fmt.Fprintf(&b, "> 解读：%s\n\n", red.Redact(f.Meaning))
				continue
			}
			fence := kbMarkdownFence(f.Line)
			fmt.Fprintf(&b, "**关键日志**\n\n%s\n%s\n%s\n\n> 解读：%s\n\n",
				fence, red.Redact(f.Line), fence, red.Redact(f.Meaning))
		}
		if s.LogFull != "" {
			suffix := ""
			if s.LogTruncated {
				suffix = "（已截断）"
			}
			kbEnsureBlankLine(&b)
			fence := kbMarkdownFence(s.LogFull)
			fmt.Fprintf(&b, "<details><summary>完整日志%s</summary>\n\n%s\n%s\n%s\n\n</details>\n\n",
				suffix, fence, red.Redact(s.LogFull), fence)
		}
		writeKBField(&b, "判断与下一步", red, s.Decision)
		if s.ToolNodeID != "" {
			fmt.Fprintf(&b, "- **工具**：%s\n", kbNodeRef(s.ToolNodeID, nodeByID))
		}
		if len(s.ConceptIDs) > 0 {
			refs := make([]string, 0, len(s.ConceptIDs))
			for _, id := range s.ConceptIDs {
				refs = append(refs, kbNodeRef(id, nodeByID))
			}
			fmt.Fprintf(&b, "- **概念**：%s\n", strings.Join(refs, "、"))
		}
		if len(s.ActivityIDs) > 0 {
			ids := make([]string, 0, len(s.ActivityIDs))
			for _, a := range s.ActivityIDs {
				ids = append(ids, fmt.Sprintf("#%d", a))
			}
			fmt.Fprintf(&b, "- **轨迹**：%s\n", strings.Join(ids, " "))
		}
		if s.PredictionPrompt != "" || s.PredictionAnswer != "" {
			writeKBField(&b, "预测题", red, s.PredictionPrompt)
			writeKBField(&b, "参考答案", red, s.PredictionAnswer)
		}
		b.WriteString("\n")
	}

	if report.Conclusion != "" || len(report.Reuse) > 0 {
		b.WriteString("## 结论与复用\n\n")
		if report.Conclusion != "" {
			fmt.Fprintf(&b, "%s\n\n", red.Redact(report.Conclusion))
		}
		writeKBSubList(&b, "复用清单", red, report.Reuse)
	}
	fmt.Fprintf(&b, "---\n\n节点总览：%s\n", "[[graph.html]]")
	out := b.String()
	if hits := kbScanRendered(red, out); len(hits) > 0 {
		return "", fmt.Errorf("导出内容仍含敏感信息（%s）", strings.Join(hits, "、"))
	}
	return out, nil
}

func writeKBField(b *strings.Builder, label string, red *kbRedactor, v string) {
	v = strings.TrimSpace(red.Redact(v))
	if v == "" {
		return
	}
	fmt.Fprintf(b, "- **%s**：%s\n", label, v)
}

func kbRenderNodeMarkdown(red *kbRedactor, n db.KBNode, examples []db.KBNodeExample, edges []db.KBEdge, nodeByID map[string]db.KBNode, packLinks map[int64]string, taskTitles map[int64]string) (string, error) {
	t := db.NormalizeKBTeaching(db.ParseKBTeaching(n.Teaching))
	var b strings.Builder
	name := strings.TrimSpace(n.Name)
	if name == "" {
		name = n.ID
	}
	fmt.Fprintf(&b, "---\ntitle: %s\naliases:\n  - %s\ntags:\n  - ctf\n  - knowledge\n  - %s\nnode_id: %s\nkind: %s\ncategory: %s\n---\n\n",
		yamlQuote(name), yamlQuote(name), yamlQuote(kbExportSlug(n.Kind, "concept")), yamlQuote(n.ID), yamlQuote(n.Kind), yamlQuote(n.Category))
	fmt.Fprintf(&b, "# %s\n\n", name)
	if len(n.Aliases) > 0 {
		fmt.Fprintf(&b, "别名：%s\n\n", strings.Join(n.Aliases, " / "))
	}
	if t.Definition != "" {
		fmt.Fprintf(&b, "%s\n\n", red.Redact(t.Definition))
	}
	writeKBList(&b, "识别信号", red, t.Recognition)
	writeKBList(&b, "操作步骤", red, t.Procedure)
	writeKBList(&b, "工具", red, t.Tools)
	writeKBList(&b, "坑位", red, t.Pitfalls)

	if len(edges) > 0 {
		b.WriteString("## 关系\n\n")
		for _, e := range edges {
			label := kbEdgeLabels[e.Kind]
			if label == "" {
				label = e.Kind
			}
			if e.SrcID == n.ID {
				fmt.Fprintf(&b, "- %s → %s\n", label, kbNodeRef(e.DstID, nodeByID))
			} else {
				fmt.Fprintf(&b, "- ← %s：%s\n", label, kbNodeRef(e.SrcID, nodeByID))
			}
		}
		b.WriteString("\n")
	}

	if len(examples) > 0 {
		b.WriteString("## 本题例子\n\n")
		for _, ex := range examples {
			title := strings.TrimSpace(ex.TaskName)
			if title == "" {
				title = strings.TrimSpace(ex.PackTitle)
			}
			if title == "" {
				title = fmt.Sprintf("任务 #%d", ex.TaskID)
			}
			prefix := ""
			if link := packLinks[ex.PackID]; link != "" {
				prefix = fmt.Sprintf("[[%s|%s]]", link, title)
			} else {
				prefix = title
			}
			fmt.Fprintf(&b, "- %s · 步骤 #%d · %s", prefix, ex.StepNo, strings.TrimSpace(ex.StepTitle))
			if len(ex.ActivityIDs) > 0 {
				ids := make([]string, 0, len(ex.ActivityIDs))
				for _, a := range ex.ActivityIDs {
					ids = append(ids, fmt.Sprintf("#%d", a))
				}
				fmt.Fprintf(&b, "（轨迹 %s）", strings.Join(ids, " "))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	out := b.String()
	if hits := kbScanRendered(red, out); len(hits) > 0 {
		return "", fmt.Errorf("导出内容仍含敏感信息（%s）", strings.Join(hits, "、"))
	}
	return out, nil
}

func writeKBList(b *strings.Builder, label string, red *kbRedactor, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "## %s\n\n", label)
	for _, s := range items {
		s = strings.TrimSpace(red.Redact(s))
		if s == "" {
			continue
		}
		fmt.Fprintf(b, "- %s\n", s)
	}
	b.WriteString("\n")
}

func kbRenderExportIndex(packs []db.KBPack, nodes []db.KBNode, taskTitles map[int64]string, packLinks map[int64]string) string {
	var b strings.Builder
	b.WriteString("# CTFTutor 知识库导出\n\n")
	fmt.Fprintf(&b, "> 由 CTFTutor 生成 · %s · 只读快照\n>\n> 关系图：[[graph.html]]（浏览器打开）\n\n", time.Now().Format("2006-01-02 15:04"))
	b.WriteString("## 题目与知识包\n\n")
	lastTask := int64(-1)
	for _, p := range packs {
		if p.TaskID != lastTask {
			title := taskTitles[p.TaskID]
			if title == "" {
				title = fmt.Sprintf("任务 #%d", p.TaskID)
			}
			fmt.Fprintf(&b, "- **%s**（#%d）\n", title, p.TaskID)
			lastTask = p.TaskID
		}
		fmt.Fprintf(&b, "  - [[%s|%s]]（v%d）— %s\n", packLinks[p.ID], p.Title, p.Version, strings.TrimSpace(p.Summary))
	}
	b.WriteString("\n## 节点\n\n")
	for _, n := range nodes {
		label := kbKindLabels[n.Kind]
		if label == "" {
			label = n.Kind
		}
		fmt.Fprintf(&b, "- %s（%s · %s）\n", kbNodeRef(n.ID, nil), label, n.Category)
	}
	return b.String()
}

// kbRenderGraphHTML 生成单文件离线图：内联 CSS/SVG，不依赖网络。
func kbRenderGraphHTML(nodes []db.KBNode, edges []db.KBEdge) []byte {
	layers := kbExportLayers(nodes, edges)
	const (
		colW = 260
		rowH = 100
		padX = 40
		padY = 60
		boxW = 200
		boxH = 54
	)
	cols := map[int][]int{}
	maxLayer := 0
	for i := range nodes {
		l := layers[nodes[i].ID]
		cols[l] = append(cols[l], i)
		if l > maxLayer {
			maxLayer = l
		}
	}
	pos := make(map[string][2]int, len(nodes))
	height := 0
	for l := 0; l <= maxLayer; l++ {
		list := cols[l]
		sort.Slice(list, func(i, j int) bool { return nodes[list[i]].Name < nodes[list[j]].Name })
		for row, idx := range list {
			pos[nodes[idx].ID] = [2]int{padX + l*colW, padY + row*rowH}
			if padY+row*rowH+boxH > height {
				height = padY + row*rowH + boxH
			}
		}
	}
	width := padX + maxLayer*colW + boxW + padX
	if height == 0 {
		height = 200
	}
	height += padY

	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=\"zh-CN\">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">\n")
	b.WriteString("<title>CTFTutor 知识图</title>\n<style>\n")
	b.WriteString("body{font:14px/1.6 -apple-system,'Segoe UI',sans-serif;margin:24px;color:#1e293b;background:#f8fafc}\n")
	b.WriteString("h1{font-size:20px;margin:0 0 8px}.meta{color:#64748b;font-size:12px;margin-bottom:16px}\n")
	b.WriteString(".legend{display:flex;gap:14px;flex-wrap:wrap;font-size:12px;margin-bottom:12px}\n")
	b.WriteString(".legend label{cursor:pointer;user-select:none}\n")
	b.WriteString(".dot{display:inline-block;width:10px;height:10px;border-radius:3px;margin-right:5px;vertical-align:-1px}\n")
	b.WriteString(".wrap{overflow:auto;border:1px solid #e2e8f0;border-radius:10px;background:#fff}\n")
	b.WriteString("svg text{font-family:inherit}\n")
	b.WriteString("details{border:1px solid #e2e8f0;border-radius:8px;padding:8px 12px;margin:8px 0;background:#fff}\n")
	b.WriteString("summary{cursor:pointer;font-weight:600}\n")
	b.WriteString(".node-link:hover rect{stroke:#0f172a}\n")
	b.WriteString("</style>\n</head>\n<body>\n")
	b.WriteString("<h1>CTFTutor 知识图</h1>\n")
	fmt.Fprintf(&b, "<p class=\"meta\">%d 个节点 · %d 条关系 · 生成于 %s · 只读快照</p>\n", len(nodes), len(edges), time.Now().Format("2006-01-02 15:04"))
	b.WriteString("<div class=\"legend\">\n")
	for _, kind := range []string{db.KBKindConcept, db.KBKindTechnique, db.KBKindTool, db.KBKindHeuristic} {
		fmt.Fprintf(&b, "<label><input type=\"checkbox\" data-kind-toggle=\"%s\" checked><span class=\"dot\" style=\"background:%s\"></span>%s</label>\n",
			html.EscapeString(kind), kbGraphKindColor(kind), html.EscapeString(kbKindLabels[kind]))
	}
	for _, kind := range []string{"prereq", "part_of", "alternative", "uses"} {
		fmt.Fprintf(&b, "<span style=\"color:%s\">— %s</span>\n", kbGraphEdgeColor(kind), html.EscapeString(kbEdgeLabels[kind]))
	}
	b.WriteString("</div>\n<div class=\"wrap\">\n")
	fmt.Fprintf(&b, "<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"%d\" height=\"%d\" viewBox=\"0 0 %d %d\">\n", width, height, width, height)
	b.WriteString("<defs>\n")
	for _, kind := range []string{"prereq", "part_of", "alternative", "uses"} {
		fmt.Fprintf(&b, "<marker id=\"arrow-%s\" viewBox=\"0 0 10 10\" refX=\"9\" refY=\"5\" markerWidth=\"7\" markerHeight=\"7\" orient=\"auto-start-reverse\"><path d=\"M0,0 L10,5 L0,10 z\" fill=\"%s\"/></marker>\n", kind, kbGraphEdgeColor(kind))
	}
	b.WriteString("</defs>\n")

	for _, e := range edges {
		src, ok1 := pos[e.SrcID]
		dst, ok2 := pos[e.DstID]
		if !ok1 || !ok2 {
			continue
		}
		x1 := src[0] + boxW
		y1 := src[1] + boxH/2
		x2 := dst[0]
		y2 := dst[1] + boxH/2
		dash := ""
		if e.Kind == "alternative" || e.Kind == "uses" {
			dash = " stroke-dasharray=\"6 4\""
		}
		fmt.Fprintf(&b, "<line x1=\"%d\" y1=\"%d\" x2=\"%d\" y2=\"%d\" stroke=\"%s\" stroke-width=\"1.6\" stroke-opacity=\"0.65\"%s marker-end=\"url(#arrow-%s)\"/>\n",
			x1, y1, x2, y2, kbGraphEdgeColor(e.Kind), dash, e.Kind)
		mx := (x1 + x2) / 2
		my := (y1+y2)/2 - 4
		fmt.Fprintf(&b, "<text x=\"%d\" y=\"%d\" font-size=\"10\" fill=\"%s\" text-anchor=\"middle\">%s</text>\n",
			mx, my, kbGraphEdgeColor(e.Kind), html.EscapeString(kbEdgeLabels[e.Kind]))
	}

	for _, n := range nodes {
		p, ok := pos[n.ID]
		if !ok {
			continue
		}
		name := n.Name
		if name == "" {
			name = n.ID
		}
		runes := []rune(name)
		if len(runes) > 14 {
			name = string(runes[:14]) + "…"
		}
		fmt.Fprintf(&b, "<a class=\"node-link\" data-node-kind=\"%s\" href=\"#node-%s\"><g><rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"10\" fill=\"%s\" stroke=\"%s\" stroke-width=\"1.4\"/>\n",
			html.EscapeString(n.Kind), html.EscapeString(n.ID), p[0], p[1], boxW, boxH, kbGraphKindFill(n.Kind), kbGraphKindColor(n.Kind))
		fmt.Fprintf(&b, "<text x=\"%d\" y=\"%d\" font-size=\"13\" font-weight=\"600\" fill=\"#1e293b\">%s</text>\n", p[0]+12, p[1]+23, html.EscapeString(name))
		fmt.Fprintf(&b, "<text x=\"%d\" y=\"%d\" font-size=\"11\" fill=\"#64748b\">%s · %s</text></g></a>\n", p[0]+12, p[1]+42, html.EscapeString(kbKindLabels[n.Kind]), html.EscapeString(n.Category))
	}
	b.WriteString("</svg>\n</div>\n")
	b.WriteString("<h2>节点详情</h2>\n")
	for _, n := range nodes {
		t := db.NormalizeKBTeaching(db.ParseKBTeaching(n.Teaching))
		name := n.Name
		if name == "" {
			name = n.ID
		}
		fmt.Fprintf(&b, "<details id=\"node-%s\" data-node-kind=\"%s\">\n<summary>%s <span style=\"color:#64748b;font-weight:400\">（%s · %s）</span></summary>\n",
			html.EscapeString(n.ID), html.EscapeString(n.Kind), html.EscapeString(name), html.EscapeString(kbKindLabels[n.Kind]), html.EscapeString(n.Category))
		if t.Definition != "" {
			fmt.Fprintf(&b, "<p>%s</p>\n", html.EscapeString(t.Definition))
		}
		writeKBHTMLList(&b, "识别信号", t.Recognition)
		writeKBHTMLList(&b, "操作步骤", t.Procedure)
		writeKBHTMLList(&b, "工具", t.Tools)
		writeKBHTMLList(&b, "坑位", t.Pitfalls)
		fmt.Fprintf(&b, "<p style=\"color:#64748b;font-size:12px\">节点 id：%s</p>\n</details>\n", html.EscapeString(n.ID))
	}
	b.WriteString(`<script>
(function(){
  function openHash(){
    var id = location.hash.slice(1);
    if (id.indexOf('node-') !== 0) return;
    var el = document.getElementById(id);
    if (el && el.tagName === 'DETAILS') el.open = true;
  }
  window.addEventListener('hashchange', openHash);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', openHash);
  else openHash();
  var boxes = document.querySelectorAll('[data-kind-toggle]');
  for (var i = 0; i < boxes.length; i++) {
    boxes[i].addEventListener('change', function(){
      var items = document.querySelectorAll('[data-node-kind="' + this.getAttribute('data-kind-toggle') + '"]');
      for (var j = 0; j < items.length; j++) items[j].style.display = this.checked ? '' : 'none';
    });
  }
})();
</script>
`)
	b.WriteString("</body>\n</html>\n")
	return []byte(b.String())
}

func writeKBHTMLList(b *strings.Builder, label string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "<p><strong>%s</strong></p>\n<ul>\n", label)
	for _, s := range items {
		fmt.Fprintf(b, "<li>%s</li>\n", html.EscapeString(s))
	}
	b.WriteString("</ul>\n")
}

func kbGraphKindColor(kind string) string {
	switch kind {
	case db.KBKindTechnique:
		return "#7c3aed"
	case db.KBKindTool:
		return "#d97706"
	case db.KBKindHeuristic:
		return "#059669"
	default:
		return "#2563eb"
	}
}

func kbGraphKindFill(kind string) string {
	switch kind {
	case db.KBKindTechnique:
		return "#f5f3ff"
	case db.KBKindTool:
		return "#fffbeb"
	case db.KBKindHeuristic:
		return "#ecfdf5"
	default:
		return "#eff6ff"
	}
}

func kbGraphEdgeColor(kind string) string {
	switch kind {
	case "part_of":
		return "#3b82f6"
	case "alternative":
		return "#f59e0b"
	case "uses":
		return "#8b5cf6"
	default:
		return "#64748b"
	}
}

// kbExportLayers 用 Kahn 最长路径分层；环上的节点留在第 0 层。
func kbExportLayers(nodes []db.KBNode, edges []db.KBEdge) map[string]int {
	layer := make(map[string]int, len(nodes))
	indeg := make(map[string]int, len(nodes))
	succ := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		layer[n.ID] = 0
		indeg[n.ID] = 0
	}
	for _, e := range edges {
		if _, ok := indeg[e.SrcID]; !ok {
			continue
		}
		if _, ok := indeg[e.DstID]; !ok {
			continue
		}
		if e.SrcID == e.DstID {
			continue
		}
		succ[e.SrcID] = append(succ[e.SrcID], e.DstID)
		indeg[e.DstID]++
	}
	queue := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if indeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	for i := 0; i < len(queue); i++ {
		u := queue[i]
		for _, v := range succ[u] {
			if layer[v] < layer[u]+1 {
				layer[v] = layer[u] + 1
			}
			indeg[v]--
			if indeg[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	return layer
}
