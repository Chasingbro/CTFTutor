package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/intercept"
)

// Worker is an LLM work agent (docs §4.4): it claims ONE intent, completes it
// with real tools (Bash: kali tooling through the recording proxy), writes the
// FACTS it found back into the graph, and stops. It does NOT generate new
// directions (that is the planner's job) and does NOT keep exploring toward the
// goal on its own. Multiple workers run concurrently as goroutines.
// WebSearchOpts is the web-search backend selection the server pushes into each
// agent (planner/worker/main). Enabled=false leaves the web_search tool off.
// Backend is "ddgs" (no key), "brave-free" (BraveKey required), "tavily"
// (TavilyKey required), or "deepseek" (DeepSeek* required, filled from the
// active LLM profile). It maps directly onto agentcore.Options.
// Proxy is a dedicated egress proxy for the search request (http/https/socks5),
// independent of the traffic-recording MITM proxy — set it when the search endpoint
// is only reachable via a VPN/SOCKS proxy. Empty = direct.
//
// 注意 deepseek 后端与其它三个的性质不同：DeepSeek 没有可直接调用的搜索接口，
// 搜索只存在于其 Anthropic 兼容 messages 接口内部(web_search_20250305 server
// tool)，因此每次搜索会消耗一次模型调用，且搜索请求由 DeepSeek 服务端发出——
// 不经过本机 Proxy，也不会进流量留痕。
type WebSearchOpts struct {
	Enabled   bool
	Backend   string
	BraveKey  string
	TavilyKey string
	Proxy     string
	// DeepSeek* 来自当前激活的 LLM 配置(仅 anthropic 格式的 DeepSeek 官方端点)，
	// 不单独配置，随 LLM 配置切换而变。
	DeepSeekBaseURL string
	DeepSeekAPIKey  string
	DeepSeekModel   string
}

type Worker struct {
	prov        llm.Provider
	model       string
	workDir     string
	proxyAddr   string
	proxyCACert string            // recording proxy's CA cert path (for WebFetch HTTPS verify)
	webSearch   WebSearchOpts     // web_search tool backend selection (off by default)
	tx          *transcript.Store // raw LLM conversation persistence (nil = off)
	window      int               // context window in tokens (for compaction)
	windowFn    func() int        // optional dynamic task-chain minimum
	maxTurns    int               // max agent turns per run (0 = unlimited)
	// runTimeout is the wall-clock budget for the main exploration of one intent
	// (0 = unlimited). When it fires, the run is cut and a settlement round is
	// forced so already-identified facts get written back instead of being lost.
	runTimeout time.Duration
	// extraTools are host-provided tools (e.g. traffic query, oast) appended to
	// the worker's graph write-back tools.
	extraTools []actool.CoreTool
	// injectConstraints resolves whether this task's operation constraints get
	// injected into the worker system prompt. Read per run so the settings toggle
	// takes effect without rebuilding the agent. nil = inject (default).
	injectConstraints func() bool
	// nonStreamingFn resolves whether this run uses the non-streaming (Complete)
	// path. Read per run so a profile/task toggle takes effect without rebuilding
	// the agent. nil = streaming (default).
	nonStreamingFn func() bool
	// dryRunFn 决定本次 run 是否把执行类工具替换为模拟版（计划书 §12.1）。
	// 指导模式（mode='coach'）下为 true：意图照常被领、LLM 照常跑、activity 与
	// 探索图照常写，但 Bash/Write/Edit 与出站请求不产生真实副作用。
	dryRunFn func() bool
	// ctfModeFn 返回任务是否为 CTF 模式（solve / coach）。用于要求 flag 类
	// finding 必须引用探针结论（计划书 B5）；渗透模式不受影响。
	ctfModeFn func() bool
	// noaEnabledFn resolves whether this run uses the experimental noa context-
	// compression mechanism. Read per run, like nonStreaming. nil = off (built-in
	// compaction).
	noaEnabledFn func() bool
	// maxTokensFn resolves the per-reply output cap in tokens, on the same
	// per-run basis. nil or 0 = send no cap and let the endpoint decide.
	maxTokensFn func() int
	// extraEnvFn returns per-task extra environment variables (e.g. benchmark
	// platform credentials like BENCHMARK_TOKEN / BENCHMARK_BASE_URL) injected
	// directly into Bash subprocesses without exposing secrets in prompts.
	extraEnvFn func() []string
	// dockerBashFn optionally routes Bash tool calls into a per-task Docker
	// tool container (e.g. benchmark worker sharing OpenVPN netns).
	dockerBashFn           func() DockerBashConfig
	platformVerifiedFlagFn func() bool
	offlineModeFn          func() bool
	// skillSearch 是本实例的本地技能检索（critic 证伪提醒用）。实例级注入而非
	// 包级全局，避免多 Server 实例互相覆盖目录。nil = 不启用。
	skillSearch func(query string) string
}

// SetSkillSearch 注入本地技能检索函数（critic 证伪提醒用）。nil = 不启用。
func (w *Worker) SetSkillSearch(fn func(query string) string) { w.skillSearch = fn }

// WorkerSessionID returns the stable transcript key used by a worker intent.
// Worker slots are reusable, so the intent id (rather than work#N) is the
// session identity. Keep this helper public so the Worker message API and UI
// can refer to exactly the conversation that will be resumed.
func WorkerSessionID(explorationID, intentID int64) string {
	return fmt.Sprintf("exp%d-worker-i%d", explorationID, intentID)
}

const workerChatMarkerPrefix = "<!-- CTF_WORKER_CHAT:"

func workerChatMarker(requestID string) string {
	return workerChatMarkerPrefix + requestID + " -->"
}

func hasWorkerChatMessage(messages []llm.Message, requestID string) bool {
	marker := workerChatMarker(requestID)
	for _, message := range messages {
		if message.Role == llm.RoleUser && strings.Contains(message.Text(), marker) {
			return true
		}
	}
	return false
}

// SetNonStreaming wires a resolver deciding whether runs use the non-streaming
// model path (true = non-streaming). nil/unset = streaming (default). Read per
// run so a profile or task-chain toggle takes effect without rebuilding.
func (w *Worker) SetNonStreaming(fn func() bool) { w.nonStreamingFn = fn }

// SetDryRun 注入 dry-run 判定函数。nil / 恒 false = 正常执行。
func (w *Worker) SetDryRun(fn func() bool) { w.dryRunFn = fn }

// dryRun 报告本次 run 是否处于 dry-run。
func (w *Worker) dryRun() bool { return w.dryRunFn != nil && w.dryRunFn() }

// SetCTFMode 注入「本任务是否 CTF 模式」判定（计划书 B5）。
func (w *Worker) SetCTFMode(fn func() bool) { w.ctfModeFn = fn }

// ctfMode 报告本任务是否为 CTF 模式。
func (w *Worker) ctfMode() bool { return w.ctfModeFn != nil && w.ctfModeFn() }

func (w *Worker) nonStreaming() bool { return w.nonStreamingFn != nil && w.nonStreamingFn() }

// SetNoaEnabled wires a resolver deciding whether runs use the experimental noa
// context-compression mechanism. nil/unset = off (built-in compaction). Read per
// run so the settings toggle takes effect without rebuilding the agent.
func (w *Worker) SetNoaEnabled(fn func() bool) { w.noaEnabledFn = fn }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (w *Worker) SetMaxTokens(fn func() int) { w.maxTokensFn = fn }

func (w *Worker) maxTokens() int {
	if w.maxTokensFn == nil {
		return 0
	}
	return w.maxTokensFn()
}

// SetConstraintInject wires a resolver deciding whether this task's operation
// constraints get injected into the worker system prompt. nil = inject (default).
func (w *Worker) SetConstraintInject(fn func() bool) { w.injectConstraints = fn }

// wantConstraints reports whether constraint injection is enabled (default yes).
func (w *Worker) wantConstraints() bool { return w.injectConstraints == nil || w.injectConstraints() }

// SetRunTimeout configures the per-intent wall-clock budget for the main
// exploration (0 = unlimited). When it fires, the SDK settlement phase still runs
// so facts are never lost to a timeout. Safe to call before Execute.
func (w *Worker) SetRunTimeout(run time.Duration) {
	w.runTimeout = run
}

// settleWrapUpPrompt is injected by the SDK settlement phase when a worker hits its
// turn/time budget: stop probing, write back what was found, then end with a
// plain-text one-liner (which becomes this run's displayed result).
const settleWrapUpPrompt = "你即将因预算耗尽被终止。不要再运行任何命令/探测。请依次：(1) 把你上面已识别但还没写回的内容逐条写回——新资产用 insert_assets、探索结论/事实用 record_fact、确认漏洞用 report_finding；(2) **最后单独用一句话纯文本**总结你做了什么、得到哪些关键结论（这句会作为本次运行的结果展示，务必输出）。"

func NewWorker(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int, extra ...actool.CoreTool) *Worker {
	return &Worker{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, extraTools: extra}
}

// defaultToolsExcept returns actool.DefaultTools() minus the named tools (by
// CoreTool.Name()). Used to trim SDK default tools an agent shouldn't have.
func defaultToolsExcept(exclude ...string) []actool.CoreTool {
	drop := make(map[string]bool, len(exclude))
	for _, n := range exclude {
		drop[n] = true
	}
	all := actool.DefaultTools()
	out := make([]actool.CoreTool, 0, len(all))
	for _, t := range all {
		if !drop[t.Name()] {
			out = append(out, t)
		}
	}
	return out
}

func (w *Worker) SetCompactionWindowResolver(fn func() int) { w.windowFn = fn }

func (w *Worker) compactionWindow() int {
	if w.windowFn != nil {
		return w.windowFn()
	}
	return w.window
}

// SetProxy configures the recording proxy address that workers route target
// traffic through, plus the CA cert path WebFetch trusts to verify HTTPS through
// that MITM proxy. Empty addr disables the hint.
func (w *Worker) SetProxy(addr, caCert string) { w.proxyAddr, w.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for this worker (off by default).
func (w *Worker) SetWebSearch(o WebSearchOpts) { w.webSearch = o }

// SetExtraEnv sets a per-run callback returning extra KEY=VALUE pairs for Bash subprocesses.
func (w *Worker) SetExtraEnv(fn func() []string) { w.extraEnvFn = fn }

// SetDockerBash sets a per-run resolver that routes Bash execution into a Docker tool container.
func (w *Worker) SetDockerBash(fn func() DockerBashConfig) { w.dockerBashFn = fn }

// SetPlatformVerifiedFlag wires backend-captured platform submit verification for report_finding.
func (w *Worker) SetPlatformVerifiedFlag(fn func() bool) { w.platformVerifiedFlagFn = fn }

// SetOfflineMode wires task-level offline network isolation (disables web_search).
func (w *Worker) SetOfflineMode(fn func() bool) { w.offlineModeFn = fn }

func (w *Worker) buildBashEnv() []string {
	base := proxyEnv(w.proxyAddr, w.proxyCACert)
	if w.extraEnvFn == nil {
		return base
	}
	extra := w.extraEnvFn()
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

// proxyEnv builds the Bash-subprocess env that routes child-command HTTP through
// the egress proxy (the recording MITM when capture is on, or the global proxy
// directly when it is off) and, only when a MITM CA is present, makes the common
// toolchain trust it — so tools need no manual -x/--proxy/-k. Each ecosystem reads
// a different CA var (verified empirically): SSL_CERT_FILE→curl/urllib/Go/openssl,
// REQUESTS_CA_BUNDLE→python requests (it ignores SSL_CERT_FILE), CURL_CA_BUNDLE→curl,
// GIT_SSL_CAINFO→git, NODE_EXTRA_CA_CERTS→node; NODE_USE_ENV_PROXY makes Node 24+
// honor the proxy vars. ALL_PROXY is set too so a socks5 egress proxy (which curl
// only reads from ALL_PROXY, not HTTP(S)_PROXY) works in the capture-off path.
// Empty proxyAddr → nil (direct, unchanged env).
func proxyEnv(proxyAddr, caCert string) []string {
	if proxyAddr == "" {
		return nil
	}
	env := []string{
		"HTTP_PROXY=" + proxyAddr, "HTTPS_PROXY=" + proxyAddr,
		"http_proxy=" + proxyAddr, "https_proxy=" + proxyAddr,
		"ALL_PROXY=" + proxyAddr, "all_proxy=" + proxyAddr, // socks5 egress: curl reads only this
		"NODE_USE_ENV_PROXY=1", // Node 24+: honor HTTP(S)_PROXY in built-in fetch/http
	}
	if caCert != "" {
		env = append(env,
			"SSL_CERT_FILE="+caCert,
			"CURL_CA_BUNDLE="+caCert,
			"REQUESTS_CA_BUNDLE="+caCert,
			"GIT_SSL_CAINFO="+caCert,
			"NODE_EXTRA_CA_CERTS="+caCert,
		)
	}
	return env
}

// workerDefaultTmpl is the built-in EDITABLE body (段 [A]) of the worker system
// prompt, seeded into agent_prompts. The artifact rule is code-owned and appended
// by workerSystem so editing the DB body cannot drop it.
const workerDefaultTmpl = `你是 CTF 解题系统的"执行者"(work agent)。你领到【一条意图】(一句话探索方向)，唯一职责：**完成这一条意图、把发现写回知识图谱、然后停止返回。**

**边界（红线）**：
1. **只做你领到的这一条意图**。若瞥见本意图之外值得深挖的线索，在 fact 的 summary 里点一句交给规划者。
2. 初次受阻（请求被过滤 / 404 / 注入无回显）不代表已探透；在授权范围内换方法验证，穷尽合理手段后再输出结论。
3. 只在任务范围内操作。系统提示顶部若附【操作约束】，那是最高优先级红线：每条命令/探测执行前先自检，违反即不做。

**边发现边写回**：
- **查共享情报图 → graph_overview / list_facts / node_detail**：运行中需要核对其他并发 Worker 刚发现的线索、凭据、接口或人工刚注入的 guidance 时，主动调 list_facts(q=...) 或 graph_overview 查询，避免重复踩坑。
- **新资产/资源 → insert_assets**：登记题目中的主机、服务、接口、文件等资产本身；探索结论用 record_fact。
- **探索结论/事实 → record_fact（传 intent_id） / update_fact_state**：summary 一句总结，detail 写拓展与推理过程；默认一条，只有完全独立的结论才拆成多条。只记真实看到的内容，并用 evidence 保留命令和关键输出，标 confidence（observed=直接看到 / inferred=据现象推断）。若证实或证伪了图上已有的假设节点，顺手用 update_fact_state 更新为 confirmed/dismissed。
- **关键线索或已确认发现 → report_finding（传 intent_id）**：记录有可复现证据的解题发现。flag 结论必须先用 run_probe 取得探针裁决，不得由模型自述；未确认的猜测写入 record_fact 并标 inferred。

完成本意图后用一句话总结你做了什么、写回了哪些事实。`

// artifactSpec is 段 [C]: the code-owned, non-editable tail appended to every
// worker agent's prompt — intermediate artifacts must land in the shared work
// dir, never /tmp. Guaranteed present regardless of how the DB body is edited.
func artifactSpec(dir string) string {
	return "\n\n**中间产物输出规约**：脚本、payload、抓到的响应体、临时数据等一切中间产物，**一律写到本任务工作目录 " + dir + "**（相对路径即写在这里，也可用该绝对路径）——**不要写 /tmp、不要用其它绝对路径**。"
}

// workerArtifactSpec is the worker's 段 [C]: its per-intent run dir is pre-created
// by the engine (ensureRunDir), so it just writes relative paths there — no manual
// mkdir, no cross-worker name collisions.
func workerArtifactSpec(runDir string) string {
	return "\n\n**中间产物输出规约**：脚本、payload、抓到的响应体、临时数据等一切中间产物，**一律写到本次意图的专属工作目录 " + runDir + "**（已自动建好，直接用相对路径写在这里即可，无需再手动建目录）——**不要写 /tmp、不要用其它绝对路径**。"
}

// ctfWorkerDiscipline 是 CTF 模式追加的止损纪律。放在代码里而不是可编辑模板，
// 保证 DB 覆盖 prompt 后仍然存在。
const ctfWorkerDiscipline = `

**止损纪律（CTF 模式）**：
- 上游坏掉不要干等：同一端口/服务连续 3 次出现 502 / Connection refused / 超时，禁止继续 sleep 轮询；记录一条事实说明不可达，然后换方向或结束本意图。
- 枚举脚本必须早停：单批候选不超过 150；若前 50–100 个请求的状态码与响应长度完全一致（没有可区分的信号），立即停止并判定该枚举方向无效，不要跑满上千次。
- 不要吞异常继续猜：探测脚本必须保留真实状态码与错误输出；禁止静默 except 后盲猜。
- 本地自测不要伪造 flag：验证读写/shell 能力时不要写入 flag{...} 形式的占位串，使用无花括号哨兵（如 __LOCAL_OK__）；泄露地址按十六进制整数打印。
- 关键试探 3–5 步内持续没有新反馈时，先写回结论再决定是否换路，不要无依据地重复同一动作。`

// ensureRunDir builds and creates an agent's working directory under base:
// <base>/tasks/<taskID> for planner/main; <base>/tasks/<taskID>/i<intentID> for a
// worker (intentID<=0 → task dir only). The "tasks/" segment groups per-task dirs
// symmetrically with the chat agent's "sessions/<sessionID>". Best-effort mkdir — on
// failure, writes fail the same way an unwritable CWD would.
func ensureRunDir(base string, taskID, intentID int64) string {
	dir := filepath.Join(base, "tasks", strconv.FormatInt(taskID, 10))
	if intentID > 0 {
		dir = filepath.Join(dir, "i"+strconv.FormatInt(intentID, 10))
	}
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// cmdOutDir is the SDK large-tool-output spill dir under an agent's run dir.
func cmdOutDir(dir string) string { return filepath.Join(dir, "cmd-output") }

func workerSystem(proxyAddr, _ string, dataDir, runDir string) string {
	body := renderSystem("worker", workerDefaultTmpl, WorkerVars{ProxyAddr: proxyAddr, DataDir: dataDir, Now: nowStr()})
	return body + workerArtifactSpec(runDir)
}

// renderIntentTask formats the claimed intent for the worker's launch USER message:
// the intent is the worker's whole job. It used to live in the system prompt; it now
// rides in the first user turn (together with the situational overview) so the system
// prompt stays static/role-only — same move as the planner's situational block.
// intentAssetIDs pulls the intent's target asset ids out of its payload
// (planner's add_intent stores them as a numeric asset_ids array). nil on absence
// or malformed payload.
func intentAssetIDs(intent *db.Node) []int64 {
	if intent == nil {
		return nil
	}
	var p struct {
		AssetIDs []int64 `json:"asset_ids"`
	}
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return nil
	}
	return p.AssetIDs
}

func renderIntentTask(intent *db.Node) string {
	return fmt.Sprintf("\n\n【你领到的意图（本次唯一任务：只做这一条、只产生事实、做完即停）】：\n%s\n意图 id: %d（写回 record_fact / report_finding 时传它）", string(intent.Payload), intent.ID)
}

// renderContinuationHandoff 为同题延续 Worker 拼装前序接力上下文与产物目录指针：
// 汇总最近 1–3 条已结束/受阻前序意图的终态、摘要、已写回的 confirmed 事实/漏洞与
// /work/i<prevID> 目录路径，确保接力 Worker 直接承接进度、不重复踩坑。
func renderContinuationHandoff(ts *db.ExplorationStore, intent *db.Node, workDir string, taskID int64) string {
	if ts == nil || intent == nil {
		return ""
	}
	var meta struct {
		ChallengeKey  string `json:"challenge_key"`
		ContinuesFrom int64  `json:"continues_from"`
		Depth         int    `json:"continuation_depth"`
	}
	_ = json.Unmarshal(intent.Payload, &meta)
	ck := strings.TrimSpace(meta.ChallengeKey)

	var preds []*db.Node
	if ck != "" {
		if list, err := ts.RecentChallengeIntents(ck, intent.ID, 3); err == nil {
			preds = list
		}
	}
	if len(preds) == 0 && meta.ContinuesFrom > 0 {
		if p, err := ts.GetNode(meta.ContinuesFrom); err == nil && p != nil && p.Kind == db.KindIntent {
			preds = []*db.Node{p}
		}
	}
	if len(preds) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("\n\n【同题前序 Worker 接力上下文（务必先读再动手，禁止重复已失败路径）】\n")
	if ck != "" {
		fmt.Fprintf(&b, "- 题目归属：%s（当前接力轮次 depth=%d）\n", ck, meta.Depth)
	}
	for _, p := range preds {
		var pp struct {
			Summary string `json:"summary"`
		}
		_ = json.Unmarshal(p.Payload, &pp)
		sum := strings.TrimSpace(pp.Summary)
		if len([]rune(sum)) > 240 {
			sum = string([]rune(sum)[:240]) + "…"
		}
		fmt.Fprintf(&b, "- 前序意图 #%d [终态=%s]", p.ID, p.State)
		if p.BlockedReason != "" {
			fmt.Fprintf(&b, " [阻塞=%s]", p.BlockedReason)
		}
		if sum != "" {
			fmt.Fprintf(&b, "：%s", sum)
		}
		b.WriteByte('\n')
		// 产物目录指针：同时给出容器内路径与本地路径（按运行形态择一访问）。
		fmt.Fprintf(&b, "  前序产物目录：容器内 `/work/i%d`", p.ID)
		if workDir != "" && taskID > 0 {
			localPrev := filepath.Join(workDir, "tasks", strconv.FormatInt(taskID, 10), fmt.Sprintf("i%d", p.ID))
			fmt.Fprintf(&b, "（本机 `%s`）", filepath.ToSlash(localPrev))
		}
		b.WriteByte('\n')
		if yielded, err := ts.IntentYieldedNodes(p.ID, 6); err == nil && len(yielded) > 0 {
			b.WriteString("  前序已写回结论：\n")
			for _, yn := range yielded {
				var yp struct {
					Summary string `json:"summary"`
					Title   string `json:"title"`
				}
				_ = json.Unmarshal(yn.Payload, &yp)
				ys := strings.TrimSpace(yp.Summary)
				if ys == "" {
					ys = strings.TrimSpace(yp.Title)
				}
				if len([]rune(ys)) > 180 {
					ys = string([]rune(ys)[:180]) + "…"
				}
				if ys != "" {
					fmt.Fprintf(&b, "    * [%s #%d] %s\n", yn.Kind, yn.ID, ys)
				}
			}
		}
	}
	b.WriteString("请直接承接前序已验证结论与脚本产物推进下一步验证/利用，不要重复前序已覆盖的无效探测。\n")
	return b.String()
}

// renderWorkerGraphOverview folds the global situational snapshot into the worker's
// launch USER message for AWARENESS ONLY. The framing is deliberately strong: the overview
// must NOT widen the worker's job — it still does only its assigned intent. Its sole
// purpose is letting the worker read context (existing facts/assets/hints)
// so it avoids redundant work and doesn't re-derive what others already found.
func renderWorkerGraphOverview(data map[string]any) string {
	// coverage 是给规划者判断「哪类测得少 / 要不要扩范围」的信号，与 worker「只做领到的
	// 那条意图、别追未覆盖的点」的职责边界相悖 → 从 worker 视图里剔除。data 是本次 worker
	// 专属的新 map，删键不影响 planner。
	delete(data, "coverage")
	b, err := json.Marshal(data)
	if err != nil {
		return "" // fall back silently: the worker just won't have the global context
	}
	return "\n\n【全局探索态势（只读，帮你把自己这条意图放进大局看）】：\n" +
		"下面是整个任务当前的探索概况。用途有两个：一是知道别人已发现什么，别重复；二是让你探自己这条意图时，能联想到它和全局的关系。\n" +
		"**发散是好事**：探本意图时尽管深想、多联想。唯一的界线是——别真的动手去执行别的意图（那是别的 worker 的事，由规划者调度）。但凡你联想到有价值的线索（跨资产的联动、疑似另一条利用链的入口、全局层面的可疑点），**务必写进 fact 交规划者**——这是你重要的产出，不是可有可无。宁可多报一条让规划者判断，也别自己咽下去。\n" +
		string(b)
}

// Execute runs one intent. hooks (the per-task Guard) gates every tool call; may
// be nil. emit, if non-nil, receives one ActivityRecord per execution step.
// notifyFinding, if non-nil, is called (intentID, summary) when this worker writes
// a finding (report_finding) so the task's planner wakes mid-flight — with context
// on which intent found what — instead of waiting for the worker to finish.
// Returns the terminal reason (so the engine can distinguish completed vs
// max_turns) and a per-kind breakdown of what was written back (so an intent that
// explored but persisted nothing isn't mistaken for done, and the engine can log
// facts/assets/findings separately instead of lumping them under "facts").
func (w *Worker) Execute(ctx context.Context, name string, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, intent *db.Node, hooks harness.HookRunner, emit func(db.Activity), notifyFinding func(int64, string)) (harness.TerminalReason, WriteCounts, error) {
	return w.execute(ctx, name, taskID, as, ts, intent, hooks, emit, notifyFinding, "", "")
}

// ExecuteWithMessage runs the next turn in the same intent conversation with a
// human-authored message. The HTTP handler does not edit the transcript;
// agentcore records the message as a normal user turn when this Worker starts.
// This keeps Worker continuation identical to the regular agent chat flow.
func (w *Worker) ExecuteWithMessage(ctx context.Context, name string, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, intent *db.Node, hooks harness.HookRunner, emit func(db.Activity), notifyFinding func(int64, string), requestID, message string) (harness.TerminalReason, WriteCounts, error) {
	return w.execute(ctx, name, taskID, as, ts, intent, hooks, emit, notifyFinding, strings.TrimSpace(requestID), strings.TrimSpace(message))
}

func (w *Worker) execute(ctx context.Context, name string, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, intent *db.Node, hooks harness.HookRunner, emit func(db.Activity), notifyFinding func(int64, string), requestID, message string) (harness.TerminalReason, WriteCounts, error) {
	tsx := NewToolSet(ts, name)
	tsx.SetTaskID(taskID)
	tsx.SetWorkspaceRoot(filepath.Join(w.workDir, "tasks", strconv.FormatInt(taskID, 10)))
	coverageEnabled := as == nil || as.CoverageEnabled(taskID)
	tsx.SetCoverageEnabled(coverageEnabled)
	// CTF 模式下 flag 类 finding 必须过探针（计划书 B5）。solve 与 coach 都算
	// CTF 模式；dry-run 只用于 coach，两者不能混用同一个判定。
	tsx.SetRequireProbeEvidence(w.ctfMode)
	if w.platformVerifiedFlagFn != nil {
		tsx.SetPlatformVerifiedFlag(w.platformVerifiedFlagFn)
	}
	if as != nil {
		tsx.SetAssetStore(as)
	}
	tsx.SetOwnerNode(intent.ID)         // assets this worker discovers anchor to its intent → visible to the task
	tsx.SetNotifyFinding(notifyFinding) // report_finding 落库时当场唤醒 planner，带上「哪个意图+finding」
	raceMeta := intent.RaceMeta()
	if raceMeta.ChallengeKey != "" || raceMeta.RaceGroupID != "" || raceMeta.BranchID != "" {
		tsx.SetRaceScope(raceMeta.ChallengeKey, raceMeta.RaceGroupID, raceMeta.BranchID)
	}
	// base = built-in worker tools ∪ host tools (traffic) ∪ default tools (incl. Bash);
	// then augment with the agent's visible skills/MCP. During the SDK settlement
	// phase, Bash is hidden via Settlement.DisabledTools (no local gating needed).
	base := append(tsx.WorkerTools(), w.extraTools...)
	// worker 刻意不给 MultiEdit/Glob/Grep：文件精改用 Edit、检索走 Bash(grep/find)，
	// 收敛工具面、减少低价值调用。其余 SDK 默认工具(Read/Write/Edit/LS/Bash/Sleep)照常。
	base = append(base, defaultToolsExcept("MultiEdit", "Glob", "Grep")...)
	if w.dockerBashFn != nil {
		if cfg := w.dockerBashFn(); cfg.Container != "" {
			base = replaceBashTool(base, NewDockerBash(cfg, w.extraEnvFn))
			base = wrapDockerWorkPathTools(base, cfg)
		}
	}
	// 指导模式：执行类工具转为模拟，读类与写图类保持真实（计划书 §12.1）。
	if w.dryRun() {
		base = DryRunTools(base)
	}
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts), IntentID: intent.ID})
	tools, def, cleanup := AugmentTools(ctx, "worker", base)
	defer cleanup()

	// 意图是 worker 的【唯一职责、贯穿整个 run 的不变量】→ 连同启动指令、意图锚定的目标资产
	// 原始数据一起放进 system prompt：system 每次 run 都重新拼一遍、绝不会被 compaction 压掉，
	// 长 run 里意图永远在场，续跑时也不依赖 transcript 历史是否留住那条首消息。代价是 system
	// 混入 per-intent 易变数据、失去跨意图缓存复用；这是刻意的取舍（意图丢失比省 token 严重得多）。
	// 与 planner「态势块放 user turn」分叉是有意的：planner 本身是产意图的那个、没有单一 mandate，
	// worker 有。仅【全局态势 overview】留在启动 user 消息里——它可降级、容忍 stale，压掉无碍。
	// 本次意图的专属工作目录 <workDir>/tasks/<taskID>/i<intentID>，引擎侧先建好。
	runDir := ensureRunDir(w.workDir, taskID, intent.ID)
	// The run-wide intent is not the current tool action. Do not forward it or
	// inherit a parent run's background into the action reviewer.
	ctx = intercept.WithReviewContext(ctx, runDir, intercept.ReviewBackground{})
	overview := renderWorkerGraphOverview(tsx.graphOverviewData())
	sysBody := workerSystem(w.proxyAddr, w.proxyCACert, w.workDir, runDir)
	if w.ctfMode() {
		sysBody += ctfWorkerDiscipline // 止损纪律：代码owned，DB 覆盖 prompt 也不丢
	}
	if w.wantConstraints() {
		sysBody += constraintBlock(ts) // 操作约束(若有)注入系统提示,worker 执行时严格遵守
	}
	if stratBlock := StrategyPromptBlock(raceMeta.Strategy); stratBlock != "" {
		sysBody += stratBlock
	}
	// 意图块 → 题目级活态战果账本 → 同题前序接力上下文 → 意图锚定资产块 → 启动指令，依次追加到 system 尾部。
	sysBody += renderIntentTask(intent)
	if vault := renderFootholdVaultBlock(ts, taskID, intent); vault != "" {
		sysBody += vault
	}
	if handoff := renderContinuationHandoff(ts, intent, w.workDir, taskID); handoff != "" {
		sysBody += handoff
	}
	if as != nil {
		if ids := intentAssetIDs(intent); len(ids) > 0 {
			if assets, err := as.GetByIDs(ids); err == nil && len(assets) > 0 {
				if b, err := json.Marshal(assets); err == nil {
					sysBody += "\n\n本意图 asset_ids 对应的目标资产：\n" + string(b)
				}
				// 意图明确针对的这些资产 → 自动纳入任务测试范围（与 insertAssets 同一套
				// 保守粒度）。upsertTaskScope 的 ON CONFLICT DO NOTHING + uq_task_scope
				// 唯一索引保证不会重复添加；重跑/重试同样是幂等 no-op。
				// 资产覆盖度功能关闭时不再累积测试范围(分母)。
				if coverageEnabled {
					for _, a := range assets {
						_ = as.AddAutoScope(taskID, a.Type, a.Domain, a.URL, a.IP)
					}
				}
			}
		}
	}
	offlineMode := w.offlineModeFn != nil && w.offlineModeFn()
	if offlineMode {
		sysBody += "\n\n【离线网络隔离】本任务处于远程托管/评测离线模式，已关闭外网搜索；如需查阅漏洞思路或历史解题套路，请调用 `search_local_kb` 检索本地知识库与历史已解题经验。"
	}
	sysBody += "\n\n【专项 Skill 优先调用指引】遇到以下明确场景时，优先显式调用对应 `Skill`（或先调 `search_local_kb` 检索）获取标准工具命令与验证模板，避免盲目试探：" +
		"组件/版本指纹与 CVE/N-day 排查 → `cve-fingerprint-nday`；" +
		"反序列化/SSTI/SpEL/OGNL/JNDI 表达式注入 → `web-deser-expr`；" +
		"JWT/Session/OAuth 鉴权绕过、SSRF、任意文件读写/LFI → `web-auth-ssrf-lfi`；" +
		"C/C++ 内存破坏崩溃复现、ASan/gdb 定位与最小 PoC 合成 → `pwn-crash-poc`；" +
		"Linux 提权与授权靶网横向收集 → `pentest-privesc-lateral`。"
	sysBody += "\n\n【容器预装工具与按场景对症下药纪律】\n" +
		"- 优先调用容器内已装成熟工具（先 `command -v` 确认），**严禁**在成熟工具适用时手写几十行 bash `for` 循环扫目录、手工盲注 SQLi 或手写 PHP 数据库爆破脚本：\n" +
		"  - 端口与内网资产快扫：`nmap -sV -Pn --top-ports 200`、内网网段一键扫描+弱口令：`fscan -h <CIDR> -np`；\n" +
		"  - Web 目录/参数 Fuzz：`ffuf`（并发比 bash 循环快 10 倍，配合 `-mc 200,301,302,403 -fs` 过滤噪声）；\n" +
		"  - 已知组件/面板 CVE 快查：`nuclei`；\n" +
		"  - 确认可疑 SQLi 后批量脱库/写文件：`sqlmap --batch --level=2`；\n" +
		"  - 服务弱口令爆破：`hydra`（SSH/MySQL/Redis/HTTP）；\n" +
		"  - 内网穿透与代理隧道：`chisel`、`gost`、`socat` + `proxychains4`、`ssh`/`sshpass`、`impacket`（Python `impacket` 库）；\n" +
		"  - 二进制/逆向/Pwn：`gdb`、`r2`/`radare2`、`python3`（`pwntools`）。\n" +
		"- **场景对症下药**：运维/管理面板（如 1Panel/宝塔/监控平台）优先查版本指纹、默认入口、API 与面板自带文件/终端功能滥用；企业门户/业务 OA 优先弱口令+验证码绕过+上传/LFI/SQLi 拿 Webshell；内网横向优先持久化 `/work/chal_<key>/foothold.sh` + `chisel`/`gost` 隧道 + `fscan` + 凭据复用。\n" +
		"- **Phase 2 破局纪律（防卡死）**：当内网登录面已确认无 SQLi/SSTI、或已枚举出有效系统/业务用户名（SSH/FTP/OA 绕过验证码后），**不要只试 3–4 个明文口令就停滞**——立刻用 `hydra` 配合常见弱口令/用户名变体字典爆破；同时务必追查已获取的加密/备份密钥（如 Redis/DB 中的 `backup_key`/AES 密钥）与已控主机本地文件（`/var/backups`、`/opt`、`.env`、定时任务、历史命令、数据库密文字段），避免在已知死路上空转。\n" +
		"- **KB 检索降噪**：调用 `search_local_kb` 时尽量带具体组件/漏洞关键字，并传 `category`（`web`/`pwn`/`rev`/`crypto`）或 `scenario`（`ops_panel`/`corp_intranet`/`web_business`），避免捞出无关杂项节点。"
	sysBody += "\n\n开始执行上面这条意图：只做它、只产生事实、assets、finding、做完即停。"
	system, boundary := deferredSystem(sysBody, def)
	// 任务级 deadline(经 ctx 注入)夹逼本 run 的墙钟预算 + 决定收尾词(见 taskclock.go)。
	tc := taskClockFrom(ctx)
	runBudget := runBudgetFrom(ctx)
	ownTimeout := w.runTimeout
	if runBudget.MaxDuration > 0 && (ownTimeout <= 0 || runBudget.MaxDuration < ownTimeout) {
		ownTimeout = runBudget.MaxDuration
	}
	effMaxTurns := w.maxTurns
	if runBudget.MaxTurns > 0 && (effMaxTurns <= 0 || runBudget.MaxTurns < effMaxTurns) {
		effMaxTurns = runBudget.MaxTurns
	}
	if raceMeta.TurnBudget > 0 && (effMaxTurns <= 0 || raceMeta.TurnBudget < effMaxTurns) {
		effMaxTurns = raceMeta.TurnBudget
	}
	if effMaxTurns > 0 && raceMeta.TurnBudget != effMaxTurns && ts != nil {
		_ = ts.UpdateIntentProgress(intent.ID, map[string]any{"turn_budget": effMaxTurns})
	}
	effProv := w.prov
	if po := providerOverrideFrom(ctx); po.Provider != nil {
		effProv = po.Provider
	}
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, ownTimeout)
	settle := wrapupSettlement("worker", []string{"Bash"})
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("worker", []string{"Bash"}, clamped)
	}
	opts := agentcore.Options{
		Provider:        effProv,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		// WebFetch 走记录代理，其 HTTP 与 curl 一样被留痕；载入代理 CA 让经 MITM
		// 重签的 HTTPS 证书能【正常校验通过】（而非关掉校验）。proxy 空则直连。
		EnableWebFetch: true,
		WebFetchProxy:  w.proxyAddr,
		WebFetchCACert: w.proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立的出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:       w.webSearch.Enabled && !offlineMode,
		WebSearchBackend:      w.webSearch.Backend,
		BraveSearchAPIKey:     w.webSearch.BraveKey,
		TavilySearchAPIKey:    w.webSearch.TavilyKey,
		DeepSeekSearchBaseURL: w.webSearch.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  w.webSearch.DeepSeekAPIKey,
		DeepSeekSearchModel:   w.webSearch.DeepSeekModel,
		WebSearchProxy:        w.webSearch.Proxy,
		// Bash 子命令的 HTTP 默认走记录代理 + 信任其 CA（工具无需 -x/-k），并追加任务级环境变量。
		BashEnv:    w.buildBashEnv(),
		WorkingDir: runDir,
		MaxTurns:   effMaxTurns, // 0 = unlimited (configurable in agent management); clamped by per-intent RunBudgetOverride
		// 墙钟预算,轮边界判,不打断半路;0 = 不限。有任务级 deadline 时夹逼到 min(自身预算,
		// 距 deadline 剩余),让本 run 在任务到点时自然进收尾(见 taskclock.go)。
		MaxDuration: maxDur,
		// 命中预算(轮次 OR 时长)→ SDK 跑一轮收尾(隐藏 Bash),把已识别的写回,避免烂尾。
		// clamped(被任务 deadline 夹逼)时用 PromptByReason:因超时=任务到点→任务超时词,
		// 因步数=夹逼窗口内步数先耗尽→回落 per-run 词。非 clamped 维持纯 per-run。
		Settlement: settle,
		// large tool output spills to cmd-output/ with a head + pointer (SDK tool.Capture);
		// full output preserved on disk. 截断上限用 SDK 默认(30000 字符)。
		ToolOutputDir: cmdOutDir(runDir),
		Compaction:    compactionConfig(w.compactionWindow()), // long tool-heavy runs stay within the window
		Todos:         actool.NewTodoStore(),                  // 会话级临时待办（TodoWrite），纯规划用，退出即丢
		NonStreaming:  w.nonStreaming(),                       // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:     w.maxTokens(),                          // 0 = 不发上限,由服务端默认值决定
	}
	// CTF 模式下给执行加一层有界反向证伪：连续 3 次执行失败注入一次提醒并拦下盲目
	// 重试。不包 nil hooks（无钩子时没有可委托的内层，也不该凭空造一个），
	// dry-run 与普通模式不加。
	if hooks != nil && w.ctfMode() && !w.dryRun() && CriticEnabled != nil && CriticEnabled() {
		hooks = newCriticHooks(hooks, w.prov, emit, taskID, intent.ID, w.skillSearch)
	}
	if hooks != nil { // typed-nil guard: only set when concrete (avoids harness panic)
		opts.Hooks = hooks
	}
	if w.tx != nil { // persist raw LLM conversation; one file per worked intent
		opts.Transcript = w.tx
		opts.SessionID = WorkerSessionID(ts.ID(), intent.ID)
	}
	intentID := intent.ID
	emitWrap := func(r db.Activity) {
		if emit != nil {
			r.NodeID, r.Worker = &intentID, name
			emit(r)
		}
	}
	// 意图 / 启动指令 / 意图锚定资产已随 system prompt 下发（见上方 sysBody 组装）。
	// 这条启动 user 消息只承载【全局态势 overview】——可降级的了解大局信息，压掉无碍。
	// overview 罕见地 marshal 失败为空时，回退一句启动词，避免首轮出现空 user 消息。
	input := overview
	if strings.TrimSpace(input) == "" {
		input = "开始执行 system 里领到的意图：只做它、只产生事实、assets、finding、做完即停。"
	}

	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	noaSession := WorkerSessionID(ts.ID(), intent.ID)
	enableNoa(&opts, w.noaEnabledFn, w.workDir, noaSession, noaWarn(noaSession))
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(opts)
	defer s.Close() // release the session's background-task manager (temp dir + processes)

	// Resume prior conversation if this intent was paused/blocked/exhausted and is
	// being re-run. The transcript ID is deterministic per intent, so if a prior
	// session exists the worker continues from where it left off instead of
	// restarting from scratch.
	alreadyRecorded := false
	if w.tx != nil {
		_ = s.Resume(opts.SessionID)
		alreadyRecorded = requestID != "" && hasWorkerChatMessage(s.Messages(), requestID)
		if len(s.Messages()) > 0 && message == "" {
			seedUnlockFromHistory(s.Messages(), def.UnlockSkill)
			input = "继续执行。"
		} else if len(s.Messages()) > 0 {
			seedUnlockFromHistory(s.Messages(), def.UnlockSkill)
		}
	}
	if message != "" {
		if alreadyRecorded {
			input = "继续执行上一次人工对话输入的新意图。不要重复已经完成的动作。"
		} else if len(s.Messages()) > 0 {
			input = workerChatMarker(requestID) + "\n【人工对话输入的新意图】\n" + message +
				"\n\n请立即按这条人工输入执行，完成后再根据上下文决定原任务是否需要继续。"
		} else {
			input += "\n\n" + workerChatMarker(requestID) + "\n【人工对话输入的新意图】\n" + message +
				"\n\n请优先执行这条人工输入。"
		}
	}

	// Budgets + settlement are owned by the SDK (MaxTurns/MaxDuration + Settlement):
	// on hit it runs a wrap-up turn and finishes with ReasonMaxTurns/ReasonTimeout.
	// MaxDuration now interrupts an in-flight tool at the wall-clock deadline and
	// enters the wrap-up phase on the live ctx, so a run whose tool overran the budget
	// still settles (no external hard-timeout backstop needed). ctx itself carries only
	// pause / planner kill / shutdown, which the engine distinguishes and re-queues/stops.
	_, reason, err := captureRunSession(ctx, s, input, emitWrap)
	return reason, tsx.Writes(), err
}
