package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
)

// kbStopTokens 是过于宽泛的泛词：若查询中还包含具体技术词，这些泛词不参与单独命中打分，
// 避免「web 渗透」把整库 1000+ 条节点全捞出来再按字母序吐出标点开头的杂项噪声。
var kbStopTokens = map[string]bool{
	"web": true, "ctf": true, "flag": true, "http": true, "https": true,
	"misc": true, "pwn": true, "rev": true, "crypto": true, "forensics": true,
	"server": true, "admin": true, "api": true, "test": true, "check": true,
	"scan": true, "get": true, "post": true, "file": true, "login": true,
	"linux": true, "docker": true, "target": true, "pentest": true,
}

// inferKBCategory 根据显式 category、scenario 或查询词中的强特征推断目标分类，
// 用于在检索 kb_nodes 时做场景强过滤（挡住 IDA/SHA-1/.pyc 等跨类噪声）。
func inferKBCategory(explicitCat, scenario, q string) string {
	cat := strings.ToLower(strings.TrimSpace(explicitCat))
	if cat != "" {
		return cat
	}
	switch strings.ToLower(strings.TrimSpace(scenario)) {
	case "ops_panel", "corp_intranet", "web_business":
		return "web"
	case "binary_pwn":
		return "pwn"
	case "crypto_rev":
		return "rev"
	}
	low := strings.ToLower(q)
	webHints := []string{
		"1panel", "nginx", "apache", "tomcat", "spring", "struts", "shiro", "fastjson",
		"sqli", "sql注入", "lfi", "rfi", "ssrf", "ssti", "xss", "csrf", "xxe", "jwt",
		"oauth", "webshell", "php", "jsp", "aspx", "oa", "portal", "intranet", "内网",
		"横向", "upload", "上传", "deser", "反序列化", "ognl", "spel", "jndi", "velocity", "jinja",
		"hugegraph", "mysql", "redis", "smb", "panel", "面板",
	}
	for _, h := range webHints {
		if strings.Contains(low, h) {
			return "web"
		}
	}
	pwnHints := []string{"rop", "heap", "glibc", "pwntools", "gdb", "asan", "overflow", "栈溢出", "堆利用", "format string"}
	for _, h := range pwnHints {
		if strings.Contains(low, h) {
			return "pwn"
		}
	}
	cryptoHints := []string{"rsa", "aes", "lcg", "ecdsa", "chacha20", "lattice", "lll", "coppersmith", "cbc"}
	for _, h := range cryptoHints {
		if strings.Contains(low, h) {
			return "crypto"
		}
	}
	revHints := []string{"ida", "ghidra", "upx", "pyc", "decompyle", "逆向", "反编译"}
	for _, h := range revHints {
		if strings.Contains(low, h) {
			return "rev"
		}
	}
	return ""
}

// kbAllowedCategories 返回给定目标分类允许命中的 kb_nodes.category 白名单。
func kbAllowedCategories(effCat string) []string {
	switch effCat {
	case "web":
		return []string{"web", "pentest", "network", "cve", "infra", ""}
	case "pwn", "rev", "crypto", "forensics", "misc":
		return []string{effCat}
	default:
		return nil
	}
}

// kbSpecificPatterns 从查询词提取高信噪比词元 LIKE 模式（剔除泛词；若全为泛词则保底保留整串）。
func kbSpecificPatterns(q string) []string {
	q = strings.TrimSpace(q)
	fields := strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ',' || r == ';' || r == '/' || r == '|' || r == '，' || r == '、'
	})
	var out []string
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if len([]rune(f)) < 2 {
			continue
		}
		key := strings.ToLower(f)
		if kbStopTokens[key] || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, "%"+f+"%")
		if len(out) >= 6 {
			break
		}
	}
	if len(out) == 0 && q != "" {
		out = append(out, "%"+q+"%")
	}
	return out
}

// queryPatterns 把查询拆成去重后的 LIKE 模式（整串 + 各长度≥2 的词元），
// 使「Jinja2 SSTI」既能匹配整串，也能分别命中仅含单个术语的节点/历史经验。
// 词元按空白与常见分隔符切分，最多保留 6 个，避免拼出过长的 OR 链。
func queryPatterns(q string) []string {
	q = strings.TrimSpace(q)
	out := []string{"%" + q + "%"}
	seen := map[string]bool{strings.ToLower(q): true}
	fields := strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ',' || r == ';' || r == '/' || r == '|' || r == '，' || r == '、'
	})
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if len([]rune(f)) < 2 {
			continue
		}
		key := strings.ToLower(f)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, "%"+f+"%")
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// buildLiveStrategyContext builds the dynamic prompt context injected into
// Planner & MainAgent: active TaskStrategyConfig + live RaceGroup progress summary.
func (s *Server) buildLiveStrategyContext(taskID int64) string {
	cfg, isBench := s.getTaskStrategyConfig(taskID)
	var sb strings.Builder
	sb.WriteString(buildTaskStrategyPrompt(cfg, isBench))
	if s.m != nil && s.m.pg != nil {
		if groups, err := s.m.pg.ListRaceGroups(taskID); err == nil && len(groups) > 0 {
			sb.WriteString("\n【当前活跃/近期赛马组态势】\n")
			limit := len(groups)
			if limit > 8 {
				limit = 8
			}
			for _, g := range groups[:limit] {
				fmt.Fprintf(&sb, "- %s (%s): status=%s, branches=%d", g.ID, g.Title, g.Status, len(g.BranchSpecs))
				if g.WinnerFlag != "" {
					fmt.Fprintf(&sb, ", winner=%s", preview(g.WinnerFlag, 32))
				}
				sb.WriteByte('\n')
			}
		}
	}
	return sb.String()
}

// searchLocalKBTool searches local knowledge base / skills and historical solved
// CTF facts/findings in Postgres (respecting owner isolation), serving as the
// offline substitute when remote_offline network isolation disables web_search.
// 三路来源（全部只读、确定性）：技能 playbook 片段、知识库概念节点、历史已解题经验。
func (s *Server) searchLocalKBTool(task *Task) actool.CoreTool {
	return wrTool(
		"search_local_kb",
		"离线检索本地知识库与历史已解题经验（技能 playbook 片段 + 知识库概念 + 历史 confirmed 线索与突破发现）。在远程托管/离线评测禁网模式下，遇未知组件、漏洞套路、加密/逆向手法时优先调用本工具，不依赖外网搜索。",
		objSchema(map[string]any{
			"query":    strParam("检索关键词，如组件名、CVE、漏洞类型或算法名（如 HugeGraph / Velocity SSTI / LCG / ChaCha20 / UPX）"),
			"category": strParam("可选：限定题型分类以过滤无关噪声（web | pwn | rev | crypto | misc | forensics | pentest）"),
			"scenario": strParam("可选：题目场景（ops_panel | corp_intranet | web_business | binary_pwn | crypto_rev），自动强化场景过滤"),
			"limit":    map[string]any{"type": "integer", "description": "最多返回条数，默认 8，上限 20"},
		}, "query"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Query    string `json:"query"`
				Category string `json:"category"`
				Scenario string `json:"scenario"`
				Limit    int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			q := strings.TrimSpace(a.Query)
			if q == "" {
				return actool.Errorf("query 不能为空"), nil
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 8
			}
			if limit > 20 {
				limit = 20
			}
			effCategory := inferKBCategory(a.Category, a.Scenario, q)
			allowedCats := kbAllowedCategories(effCategory)
			taskID, _ := strconv.ParseInt(task.ID, 10, 64)
			var ownerID int64
			if s.m != nil && s.m.pg != nil && taskID > 0 {
				_ = s.m.pg.QueryRow(`SELECT COALESCE(owner_id, 0) FROM tasks WHERE id=$1`, taskID).Scan(&ownerID)
			}

			type kbHit struct {
				Source  string `json:"source"`
				Task    string `json:"task,omitempty"`
				Kind    string `json:"kind"`
				Summary string `json:"summary"`
				Detail  string `json:"detail,omitempty"`
			}
			hits := make([]kbHit, 0, limit)

			// 1. 本地技能 playbook（skills/*/SKILL.md 片段）。离线时最可靠的知识源，
			//    复用 CRAKEN 的确定性分词检索，不依赖数据库是否被填充。
			for _, h := range engine.SearchSkills(s.skillDir, q, limit) {
				if len(hits) >= limit {
					break
				}
				hits = append(hits, kbHit{
					Source:  "skill",
					Task:    h.SkillName,
					Kind:    "playbook",
					Summary: preview(h.Heading, 180),
					Detail:  h.Snippet,
				})
			}
			// P1-1：search_local_kb 命中 skills/ 片段时同步记入 skill_usage（source='kb_search'），
			// 修复任务命中面板 SkillHits 恒为 0 的记账断链（同一次查询内按 SkillName 去重）。
			if s.m != nil && s.m.pg != nil && taskID > 0 && len(hits) > 0 {
				seenSkill := map[string]bool{}
				for _, h := range hits {
					if h.Source != "skill" || h.Task == "" || seenSkill[h.Task] {
						continue
					}
					seenSkill[h.Task] = true
					_ = s.m.pg.InsertSkillUsage(&db.SkillUsage{
						Skill:    h.Task,
						AgentKey: "worker",
						TaskID:   taskID,
						Found:    true,
						Source:   "kb_search",
					})
				}
			}

			pats := queryPatterns(q)
			specPats := kbSpecificPatterns(q)
			fullPat := "%" + q + "%"
			if s.m != nil && s.m.pg != nil {
				// 2. 知识库概念节点（kb_nodes）：按相关性加权打分 + 最低阈值（>=3）+ 场景/分类强过滤，
				//    按相关性降序而非字母序返回，根治「按字母序吐出标点开头杂项节点」的噪声问题。
				remain := limit - len(hits)
				if remain > 0 {
					catFilterSQL := ""
					qArgs := []any{fullPat, specPats, remain}
					if len(allowedCats) > 0 {
						qArgs = append(qArgs, allowedCats)
						catFilterSQL = fmt.Sprintf(" AND LOWER(COALESCE(category, '')) = ANY($%d::text[])", len(qArgs))
					}
					kbSQL := `
						WITH scored AS (
							SELECT
								id, name, category, array_to_string(aliases, ' ') AS alias_str,
								(CASE WHEN name ILIKE $1 THEN 6 ELSE 0 END)
								+ COALESCE((SELECT COUNT(*)::int * 3 FROM unnest($2::text[]) pat WHERE name ILIKE pat), 0)
								+ COALESCE((SELECT COUNT(*)::int * 2 FROM unnest($2::text[]) pat WHERE EXISTS (SELECT 1 FROM unnest(aliases) al WHERE al ILIKE pat)), 0)
								AS score
							FROM kb_nodes
							WHERE 1=1` + catFilterSQL + `
						)
						SELECT id, name, category, alias_str
						FROM scored
						WHERE score >= 3
						ORDER BY score DESC, char_length(name) ASC, name ASC
						LIMIT $3`
					if rows, err := s.m.pg.QueryContext(ctx, kbSQL, qArgs...); err == nil {
						var hitIDs []string
						for rows.Next() {
							var id, name, cat, aliases string
							if rows.Scan(&id, &name, &cat, &aliases) == nil {
								detail := strings.TrimSpace(cat + " " + aliases)
								hitIDs = append(hitIDs, id)
								hits = append(hits, kbHit{
									Source:  "kb_concept",
									Task:    id,
									Kind:    "concept",
									Summary: preview(name, 180),
									Detail:  preview(detail, 320),
								})
							}
						}
						rows.Close()
						// 任务内知识点命中统计（best-effort，不阻塞检索返回）。
						if len(hitIDs) > 0 {
							_ = s.m.pg.InsertTaskKBNodeHits(taskID, hitIDs)
						}
					}
				}

				// 3. 当前用户可见的历史已解题经验（confirmed 线索与 finding，过滤掉明文 flag）。
				remain = limit - len(hits)
				if remain > 0 {
					conds := make([]string, 0, len(pats))
					args := make([]any, 0, len(pats)+2)
					for _, p := range pats {
						args = append(args, p)
						conds = append(conds, fmt.Sprintf(
							`(n.payload->>'summary' ILIKE $%d OR n.payload->>'detail' ILIKE $%d OR n.payload->>'evidence' ILIKE $%d)`,
							len(args), len(args), len(args)))
					}
					args = append(args, remain)
					limitIdx := len(args)
					args = append(args, ownerID)
					ownerIdx := len(args)
					query := fmt.Sprintf(`
						SELECT COALESCE(t.name, '#' || t.id::text), n.kind,
						       COALESCE(n.payload->>'summary', n.payload->>'text', ''),
						       COALESCE(n.payload->>'detail', n.payload->>'evidence', '')
						FROM exploration_nodes n
						JOIN tasks t ON t.exploration_id = n.exploration_id
						WHERE t.deleted_at IS NULL
						  AND t.mode IN ('solve', 'coach')
						  AND ($%d = 0 OR t.owner_id = $%d)
						  AND n.kind IN ('fact', 'finding')
						  AND n.state = 'confirmed'
						  AND (%s)
						ORDER BY n.created_at DESC
						LIMIT $%d`, ownerIdx, ownerIdx, strings.Join(conds, " OR "), limitIdx)
					rows, err := s.m.pg.QueryContext(ctx, query, args...)
					if err == nil {
						for rows.Next() {
							var tName, kind, sum, det string
							if rows.Scan(&tName, &kind, &sum, &det) == nil {
								// 脱敏历史 flag 明文，只保留解题思路与手法
								sum = fusedFlagCandidateRe.ReplaceAllString(sum, "[REDACTED_FLAG]")
								det = fusedFlagCandidateRe.ReplaceAllString(det, "[REDACTED_FLAG]")
								hits = append(hits, kbHit{
									Source:  "solved_history",
									Task:    tName,
									Kind:    kind,
									Summary: preview(sum, 180),
									Detail:  preview(det, 320),
								})
							}
						}
						rows.Close()
					}
				}
			}

			raw, _ := json.Marshal(map[string]any{
				"query": q,
				"count": len(hits),
				"hits":  hits,
			})
			return actool.Text(string(raw)), nil
		},
	)
}

// dispatchScoutTool allows Planner to explicitly dispatch a lightweight L1 Scout
// worker (strategy=scout_recon, short turn budget) grouped under the Scout role.
func (s *Server) dispatchScoutTool(task *Task) actool.CoreTool {
	return wrTool(
		"dispatch_scout",
		"派发独立 L1 侦察兵（Scout 角色，短预算 8 轮）：专门对指定目标/题目做快速横向摸底（端口/指纹/路由/附件/WAF），将已证实线索写入共享情报图供后续多路解题 Worker 复用。",
		objSchema(map[string]any{
			"challenge_key": strParam("目标/题目唯一标识（如 chal:g-03 或 task:101）"),
			"title":         strParam("侦察目标名称（如 g-03 Chunky 博客）"),
			"direction":     strParam("侦察指引：写明要摸底的接口/附件/端口与平台操作"),
		}, "challenge_key", "title", "direction"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ChallengeKey string `json:"challenge_key"`
				Title        string `json:"title"`
				Direction    string `json:"direction"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Direction) == "" {
				return actool.Errorf("title 和 direction 必填"), nil
			}
			ck := strings.TrimSpace(a.ChallengeKey)
			if ck == "" {
				ck = "task:" + task.ID
			}
			payload := map[string]any{
				"summary":       fmt.Sprintf("[L1侦察] %s", strings.TrimSpace(a.Title)),
				"direction":     strings.TrimSpace(a.Direction),
				"challenge_key": ck,
				"branch_id":     "scout",
				"strategy":      "scout_recon",
				"turn_budget":   8,
				"turn_used":     0,
			}
			iid, err := task.Store.AddIntentWithLineage(payload, 95, nil, nil, "planner")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			raw, _ := json.Marshal(map[string]any{"ok": true, "scout_intent_id": iid, "challenge_key": ck})
			return actool.Text(string(raw)), nil
		},
	)
}

// launchRaceGroupTool lets Planner natively initiate a fused multi-branch RaceGroup
// respecting the task's per-difficulty concurrency caps.
func (s *Server) launchRaceGroupTool(task *Task) actool.CoreTool {
	return wrTool(
		"launch_race_group",
		"由 Planner 主动对指定题目/目标发起融合多路异构赛马组（可选 L1 侦察底座先行，按难度并发配额自动裁剪路数，共享该题容器与局部已证实线索，任一路通过立即早停兄弟分支）。",
		objSchema(map[string]any{
			"challenge_key": strParam("目标/题目唯一标识（如 chal:g-03 或 task:101）"),
			"title":         strParam("目标/题目名称"),
			"difficulty":    strParam("题目难度：easy | medium | hard（决定允许的并发路数上限）"),
			"scout_first":   map[string]any{"type": "boolean", "description": "是否先派 L1 侦察兵再自动分叉（中难题推荐 true）"},
			"strategies":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "各路策略（hypothesis_first | deep_analysis | waf_protocol）"},
			"prompt_hint":   strParam("可选：给各分支的统一上下文指引或已发现突破口"),
		}, "challenge_key", "title"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ChallengeKey string   `json:"challenge_key"`
				Title        string   `json:"title"`
				Difficulty   string   `json:"difficulty"`
				ScoutFirst   *bool    `json:"scout_first"`
				Strategies   []string `json:"strategies"`
				PromptHint   string   `json:"prompt_hint"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			taskID, _ := strconv.ParseInt(task.ID, 10, 64)
			cfg, _ := s.getTaskStrategyConfig(taskID)

			// 按难度硬限流单题内部并发路数
			capN := cfg.MediumConcurrency
			switch strings.ToLower(strings.TrimSpace(a.Difficulty)) {
			case "easy":
				capN = cfg.EasyConcurrency
			case "hard":
				capN = cfg.HardConcurrency
			}
			if capN < 1 {
				capN = 1
			}
			if capN > 3 {
				capN = 3
			}

			strats := a.Strategies
			if len(strats) == 0 {
				presets := []string{"hypothesis_first", "deep_analysis", "waf_protocol"}
				strats = presets[:capN]
			}
			if len(strats) > capN {
				strats = strats[:capN]
			}

			scoutFirst := cfg.ScoutFirst == nil || *cfg.ScoutFirst
			if a.ScoutFirst != nil {
				scoutFirst = *a.ScoutFirst
			}
			if strings.EqualFold(strings.TrimSpace(a.Difficulty), "easy") && a.ScoutFirst == nil {
				scoutFirst = false
			}

			branches := make([]launchRaceBranchInput, 0, len(strats))
			for _, st := range strats {
				branches = append(branches, launchRaceBranchInput{
					Strategy:   agent.NormalizeStrategy(st),
					PromptHint: strings.TrimSpace(a.PromptHint),
				})
			}

			rg, intentIDs, err := s.launchFusedRaceGroup(task, taskID, launchRaceGroupReq{
				Title:        strings.TrimSpace(a.Title),
				ChallengeKey: strings.TrimSpace(a.ChallengeKey),
				ScoutFirst:   scoutFirst,
				Branches:     branches,
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			raw, _ := json.Marshal(map[string]any{
				"ok":              true,
				"race_group_id":   rg.ID,
				"status":          rg.Status,
				"intent_ids":      intentIDs,
				"concurrency_cap": capN,
			})
			return actool.Text(string(raw)), nil
		},
	)
}

// forkRaceBranchTool allows MainAgent to append a human-directed branch to an existing RaceGroup.
func (s *Server) forkRaceBranchTool(task *Task) actool.CoreTool {
	return wrTool(
		"fork_race_branch",
		"代人向已有赛马组追加一条人工指定方向的新分支（共享该目标已证实线索与死路），无需重启其他分支。",
		objSchema(map[string]any{
			"race_group_id": strParam("目标赛马组 ID（如 rg-xxxxxx）"),
			"strategy":      strParam("分支策略：hypothesis_first | deep_analysis | waf_protocol"),
			"prompt_hint":   strParam("人工指定的新思路或攻击面指引"),
		}, "race_group_id", "prompt_hint"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				RaceGroupID string `json:"race_group_id"`
				Strategy    string `json:"strategy"`
				PromptHint  string `json:"prompt_hint"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			taskID, _ := strconv.ParseInt(task.ID, 10, 64)
			raceCoordinatorMu.Lock()
			defer raceCoordinatorMu.Unlock()
			rg, err := s.m.pg.GetRaceGroup(strings.TrimSpace(a.RaceGroupID))
			if err != nil || rg == nil || rg.TaskID != taskID {
				return actool.Errorf(fmt.Sprintf("找不到指定的赛马组 %s", a.RaceGroupID)), nil
			}
			strat := agent.NormalizeStrategy(a.Strategy)
			spec := db.RaceBranchSpec{
				BranchID:   fmt.Sprintf("b%d-%s", len(rg.BranchSpecs)+1, strat),
				Strategy:   strat,
				PromptHint: strings.TrimSpace(a.PromptHint),
				Source:     "human_fork",
			}
			iid, err := s.spawnRaceBranchIntent(task, rg, spec, 24)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			spec.IntentID = iid
			rg.BranchSpecs = append(rg.BranchSpecs, spec)
			if rg.Status == "exhausted" || rg.Status == "cancelled" {
				rg.Status = "running"
			}
			_ = s.m.pg.UpdateRaceGroup(rg)
			_ = s.m.SetTaskStatus(task.ID, "running")
			s.engine.Resume(task)
			s.engine.Run(s.ctx, task)
			task.Notify()
			raw, _ := json.Marshal(map[string]any{"ok": true, "intent_id": iid, "branch": spec})
			return actool.Text(string(raw)), nil
		},
	)
}

// controlTaskTool allows MainAgent to pause or resume the entire task (Level 4 global control).
func (s *Server) controlTaskTool(task *Task) actool.CoreTool {
	return wrTool(
		"control_task",
		"暂停或恢复整场任务的自主运行（Planner + 全部 Workers）。注意分级授权：若用户未明确说「直接停/立即暂停/直接恢复」，请先向用户复述当前活跃分支与影响，获得确认后再调用。",
		objSchema(map[string]any{
			"action": strParam("pause（暂停整场任务）或 resume（恢复运行）"),
		}, "action"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			act := strings.ToLower(strings.TrimSpace(a.Action))
			if act != "pause" && act != "resume" {
				return actool.Errorf("action 必须是 pause 或 resume"), nil
			}
			res, err := s.applyTaskControl(task, act)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			raw, _ := json.Marshal(res)
			return actool.Text(string(raw)), nil
		},
	)
}

// updateStrategyConfigTool lets MainAgent hot-swap attitude, concurrency caps, or network mode mid-run.
func (s *Server) updateStrategyConfigTool(task *Task) actool.CoreTool {
	return wrTool(
		"update_strategy_config",
		"盘中热更新任务调度与网络策略：可切换做题态度倾向（easy_first/hard_first/score_ratio/balanced）、分难度并发路数（easy/medium/hard: 1..3）、Scout 开关或网络隔离模式（auto/local_online/remote_offline），更新后立即唤醒 Planner 生效。",
		objSchema(map[string]any{
			"attitude_strategy":  strParam("可选：easy_first | hard_first | score_ratio | balanced"),
			"scout_first":        map[string]any{"type": "boolean", "description": "可选：中难题是否先派 L1 Scout"},
			"easy_concurrency":   map[string]any{"type": "integer", "description": "可选：Easy 单题并发上限 (1..3)"},
			"medium_concurrency": map[string]any{"type": "integer", "description": "可选：Medium 单题并发上限 (1..3)"},
			"hard_concurrency":   map[string]any{"type": "integer", "description": "可选：Hard 单题并发上限 (1..3)"},
			"scout_slots":        map[string]any{"type": "integer", "description": "可选：独立轻量 Scout 槽位数 (0..2)"},
			"network_mode":       strParam("可选：auto | local_online | remote_offline"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var patch db.TaskStrategyConfig
			if err := json.Unmarshal(in, &patch); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			taskID, _ := strconv.ParseInt(task.ID, 10, 64)
			updated, isBench, err := s.updateTaskStrategyConfig(task, taskID, patch)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			raw, _ := json.Marshal(map[string]any{
				"ok":                true,
				"strategy":          updated,
				"effective_offline": updated.EffectiveOffline(isBench),
			})
			return actool.Text(string(raw)), nil
		},
	)
}
