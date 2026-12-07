package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- 智能体连接深度自检 + 受控运行配置 / Skills 绑定 ----------
//
// 安全红线（落实 GPT 评审 P0）：
// 1. 仅限 owner（requireOwner）；
// 2. 绝不接受或回显任意宿主机目录路径：配置种子仅允许从服务端预置槽位（seed_id）选择；
// 3. 探活只对白名单内置可信程序（claude / pi）执行固定 --version（5s 超时、最小环境），
//    绝不执行用户自定义 custom-cli 命令或参数；
// 4. 绑定 Skills 上限 8 项，且仅接受 skills/ 目录中已存在的有效 SKILL.md，无自由 extra_prompt 旁路。

const (
	maxConnBoundSkills = 8
	connCfgKeyPrefix   = "agent_conn_cfg:"
)

type agentConnRuntimeConfig struct {
	SeedID        string   `json:"seed_id,omitempty"` // "" | "env_pi_seed"
	EnabledSkills []string `json:"enabled_skills"`
}

type agentConnCheckItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"` // ok | warn | error
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
}

func (s *Server) listAvailableSkillNames() []string {
	dir := s.skillDir
	if dir == "" {
		dir = "skills"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "SKILL.md")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) loadConnRuntimeConfig(connID int64) agentConnRuntimeConfig {
	cfg := agentConnRuntimeConfig{EnabledSkills: []string{}}
	if s.m == nil || s.m.pg == nil {
		return cfg
	}
	raw, ok, err := s.m.pg.GetSetting(connCfgKeyPrefix + strconv.FormatInt(connID, 10))
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return cfg
	}
	_ = json.Unmarshal([]byte(raw), &cfg)
	if cfg.EnabledSkills == nil {
		cfg.EnabledSkills = []string{}
	}
	return cfg
}

func probeTrustedBinaryVersion(binName string) (found bool, version string, errMsg string) {
	absPath, err := exec.LookPath(binName)
	if err != nil || absPath == "" {
		return false, "", "未在 PATH 中找到可执行文件 " + binName
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, absPath, "--version")
	// 最小环境，不传递任何敏感密钥
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if len(text) > 160 {
		text = text[:160] + "…"
	}
	if ctx.Err() == context.DeadlineExceeded {
		return true, "", "执行 --version 超时（>5s）"
	}
	if err != nil {
		return true, "", "执行 --version 返回非零：" + text
	}
	if line, _, ok := strings.Cut(text, "\n"); ok {
		text = strings.TrimSpace(line)
	}
	return true, text, ""
}

// POST /api/agenthub/connections/{id}/self-check
func (s *Server) ahConnectionSelfCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	connID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || connID <= 0 {
		writeErr(w, http.StatusBadRequest, "连接 ID 无效")
		return
	}
	conn, err := s.m.pg.AgentConnectionByID(connID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "连接不存在")
		return
	}
	cfg := s.loadConnRuntimeConfig(connID)
	availSkills := s.listAvailableSkillNames()
	availSet := map[string]bool{}
	for _, n := range availSkills {
		availSet[n] = true
	}

	items := []agentConnCheckItem{}
	isCLI := strings.HasSuffix(conn.AdapterKind, "-cli") || conn.AdapterKind == "custom-cli"

	if isCLI {
		// 1. CLI 程序检查（仅对白名单可信程序执行固定 --version）
		switch conn.AdapterKind {
		case "claude-cli", "pi-cli":
			bin := "claude"
			if conn.AdapterKind == "pi-cli" {
				bin = "pi"
			}
			found, ver, errMsg := probeTrustedBinaryVersion(bin)
			if !found {
				items = append(items, agentConnCheckItem{
					ID: "binary", Name: "CLI 可执行程序", Status: "error",
					Summary: fmt.Sprintf("未找到 %s 程序", bin),
					Detail:  errMsg + "。请确认已安装且加入服务进程 PATH。",
				})
			} else if errMsg != "" {
				items = append(items, agentConnCheckItem{
					ID: "binary", Name: "CLI 可执行程序", Status: "warn",
					Summary: fmt.Sprintf("已定位 %s，但版本探活异常", bin),
					Detail:  errMsg,
				})
			} else {
				items = append(items, agentConnCheckItem{
					ID: "binary", Name: "CLI 可执行程序", Status: "ok",
					Summary: fmt.Sprintf("%s 可执行（%s）", bin, ver),
				})
			}
		default:
			items = append(items, agentConnCheckItem{
				ID: "binary", Name: "CLI 可执行程序", Status: "warn",
				Summary: "custom-cli 未执行自动探活（安全限制）",
				Detail:  "出于安全边界考虑，自检不会自动执行自定义命令；请通过受控运行验证。",
			})
		}

		// 2. 本机必备 CTF 工具链探测
		toolsOK := []string{}
		toolsMissing := []string{}
		for _, tool := range []string{"python", "curl", "git", "node"} {
			candidate := tool
			if tool == "python" {
				if _, e1 := exec.LookPath("python3"); e1 == nil {
					toolsOK = append(toolsOK, "python3")
					continue
				}
			}
			if _, e := exec.LookPath(candidate); e == nil {
				toolsOK = append(toolsOK, candidate)
			} else {
				toolsMissing = append(toolsMissing, candidate)
			}
		}
		tcStatus := "ok"
		if len(toolsMissing) > 0 {
			tcStatus = "warn"
		}
		items = append(items, agentConnCheckItem{
			ID: "toolchain", Name: "宿主机必备工具链", Status: tcStatus,
			Summary: fmt.Sprintf("已就绪 %d/4：%s", len(toolsOK), strings.Join(toolsOK, ", ")),
			Detail:  map[bool]string{true: "缺少工具：" + strings.Join(toolsMissing, ", "), false: "基础脚本与网络调试工具齐全。"}[len(toolsMissing) > 0],
		})

		// 3. 配置种子与认证状态（严格区分「配置可装载」与「认证未验证」，绝不回显路径或密钥）
		if conn.AdapterKind == "pi-cli" {
			seedDir := strings.TrimSpace(os.Getenv("CTF_PI_CONFIG_SEED"))
			if seedDir == "" {
				items = append(items, agentConnCheckItem{
					ID: "seed_config", Name: "隔离运行配置种子（pi）", Status: "error",
					Summary: "未配置服务端环境变量 CTF_PI_CONFIG_SEED",
					Detail:  "pi-cli 每次运行使用全新隔离目录，不自动读取宿主机登录态。请在后端启动环境中设置 CTF_PI_CONFIG_SEED 指向包含 auth.json/settings.json 的只读目录后重启后端。",
				})
			} else {
				hasAuth := fileExistsRegular(filepath.Join(seedDir, "auth.json"))
				hasSettings := fileExistsRegular(filepath.Join(seedDir, "settings.json"))
				if hasAuth || hasSettings {
					items = append(items, agentConnCheckItem{
						ID: "seed_config", Name: "隔离运行配置种子（pi）", Status: "ok",
						Summary: fmt.Sprintf("配置种子可装载（auth:%s · settings:%s）", onOff(hasAuth), onOff(hasSettings)),
						Detail:  "注意：文件存在仅表示配置可装载，上游 API 认证有效性需在首次实际运行时验证。",
					})
				} else {
					items = append(items, agentConnCheckItem{
						ID: "seed_config", Name: "隔离运行配置种子（pi）", Status: "error",
						Summary: "已设置 CTF_PI_CONFIG_SEED，但未找到普通文件 auth.json / settings.json",
						Detail:  "请确认只读种子目录内存在有效配置文件且非符号链接。",
					})
				}
			}
		} else {
			items = append(items, agentConnCheckItem{
				ID: "auth_status", Name: "运行认证状态", Status: "warn",
				Summary: "上游认证未验证（自检不自动发起外部模型请求）",
				Detail:  "请确认该运行身份已在宿主机完成对应 CLI 登录，避免派题后因凭据缺失退出。",
			})
		}

		// 4. 工作目录可写性
		workDir := filepath.Join(s.m.dir, "agent-work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			items = append(items, agentConnCheckItem{
				ID: "workdir", Name: "工作目录与 MCP 配置", Status: "error",
				Summary: "无法创建工作目录", Detail: err.Error(),
			})
		} else {
			items = append(items, agentConnCheckItem{
				ID: "workdir", Name: "工作目录与 MCP 配置", Status: "ok",
				Summary: "工作区与临时 MCP 配置目录可写",
			})
		}
	} else {
		// API 连接自检
		hasCred := strings.TrimSpace(conn.CredentialEnc) != "" || strings.TrimSpace(conn.CredentialRef) != ""
		items = append(items, agentConnCheckItem{
			ID: "credential", Name: "API 凭据配置", Status: map[bool]string{true: "ok", false: "error"}[hasCred],
			Summary: map[bool]string{true: "已配置加密凭据或凭据引用", false: "未配置 API 凭据"}[hasCred],
		})
		hasBase := strings.TrimSpace(conn.BaseURL) != "" && strings.TrimSpace(conn.Model) != ""
		items = append(items, agentConnCheckItem{
			ID: "endpoint", Name: "接口地址与模型", Status: map[bool]string{true: "ok", false: "warn"}[hasBase],
			Summary: fmt.Sprintf("适配器：%s · 模型：%s", conn.AdapterKind, conn.Model),
			Detail:  "注意：API 类连接为对话式接口，不会自动在本地循环执行渗透/解题命令；自动解题请使用内置 LLM 引擎或 CLI 连接。",
		})
	}

	// 5. 已绑定 Skills 检查
	missingSkills := []string{}
	for _, sn := range cfg.EnabledSkills {
		if !availSet[sn] {
			missingSkills = append(missingSkills, sn)
		}
	}
	if len(missingSkills) > 0 {
		items = append(items, agentConnCheckItem{
			ID: "skills", Name: "已绑定技能（Skills）", Status: "warn",
			Summary: fmt.Sprintf("已绑定 %d 项，其中 %d 项在 skills/ 目录中缺失", len(cfg.EnabledSkills), len(missingSkills)),
			Detail:  "缺失技能：" + strings.Join(missingSkills, ", "),
		})
	} else {
		items = append(items, agentConnCheckItem{
			ID: "skills", Name: "已绑定技能（Skills）", Status: "ok",
			Summary: fmt.Sprintf("已绑定 %d 项技能（库内共 %d 项可用）", len(cfg.EnabledSkills), len(availSkills)),
			Detail:  "建议至少绑定 ctf-intel-graph 以启用图谱与知识库操作纪律。",
		})
	}

	overall := "ok"
	for _, it := range items {
		if it.Status == "error" {
			overall = "error"
			break
		}
		if it.Status == "warn" {
			overall = "warn"
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"connection_id": conn.ID,
		"label":         conn.Label,
		"adapter_kind":  conn.AdapterKind,
		"overall":       overall,
		"checked_at":    time.Now().UTC().Format(time.RFC3339),
		"items":         items,
	})
}

func fileExistsRegular(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular()
}

// GET /api/agenthub/connections/{id}/runtime-config
func (s *Server) ahGetConnectionRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	connID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || connID <= 0 {
		writeErr(w, http.StatusBadRequest, "连接 ID 无效")
		return
	}
	if _, err := s.m.pg.AgentConnectionByID(connID); err != nil {
		writeErr(w, http.StatusNotFound, "连接不存在")
		return
	}
	cfg := s.loadConnRuntimeConfig(connID)
	envPiConfigured := strings.TrimSpace(os.Getenv("CTF_PI_CONFIG_SEED")) != ""
	writeJSON(w, http.StatusOK, map[string]any{
		"connection_id":    connID,
		"seed_id":          cfg.SeedID,
		"enabled_skills":   cfg.EnabledSkills,
		"available_skills": s.listAvailableSkillNames(),
		"max_skills":       maxConnBoundSkills,
		"available_seeds": []map[string]any{
			{"id": "", "label": "不使用配置种子（默认）", "ready": true},
			{"id": "env_pi_seed", "label": "服务端环境变量 CTF_PI_CONFIG_SEED（只读种子）", "ready": envPiConfigured},
		},
	})
}

// PUT /api/agenthub/connections/{id}/runtime-config
func (s *Server) ahPutConnectionRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	if !s.requireOwner(w, r) {
		return
	}
	connID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || connID <= 0 {
		writeErr(w, http.StatusBadRequest, "连接 ID 无效")
		return
	}
	if _, err := s.m.pg.AgentConnectionByID(connID); err != nil {
		writeErr(w, http.StatusNotFound, "连接不存在")
		return
	}
	var in agentConnRuntimeConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效")
		return
	}
	if in.SeedID != "" && in.SeedID != "env_pi_seed" {
		writeErr(w, http.StatusBadRequest, "不支持的 seed_id，仅允许选择服务端预置种子槽位")
		return
	}
	availSet := map[string]bool{}
	for _, n := range s.listAvailableSkillNames() {
		availSet[n] = true
	}
	seen := map[string]bool{}
	cleanSkills := make([]string, 0, len(in.EnabledSkills))
	for _, rawName := range in.EnabledSkills {
		name := strings.TrimSpace(rawName)
		if name == "" || seen[name] {
			continue
		}
		if !availSet[name] {
			writeErr(w, http.StatusBadRequest, "未知技能："+name)
			return
		}
		seen[name] = true
		cleanSkills = append(cleanSkills, name)
	}
	if len(cleanSkills) > maxConnBoundSkills {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("单个连接最多绑定 %d 项技能", maxConnBoundSkills))
		return
	}
	in.EnabledSkills = cleanSkills
	b, _ := json.Marshal(in)
	if err := s.m.pg.SetSetting(connCfgKeyPrefix+strconv.FormatInt(connID, 10), string(b)); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存运行配置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"seed_id":        in.SeedID,
		"enabled_skills": in.EnabledSkills,
	})
}

func onOff(v bool) string {
	if v {
		return "开"
	}
	return "关"
}
