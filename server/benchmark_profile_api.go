package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/spec"
	"github.com/Chasingbro/ctftutor/platform/vpn"
)

// ---------- 无人评测一体化平台配置与独立发起（Phase 1） ----------
//
// 收敛原先割裂的「适配器 + 平台账号 + OpenVPN 通道 + 单题建题向导」：
//  - GET  /api/ctf/benchmark/profiles            一次性列出合并后的平台配置与可用适配器
//  - POST /api/ctf/benchmark/profiles            一步创建/更新 账号+加密凭据+OpenVPN 通道
//  - POST /api/ctf/benchmark/profiles/{id}/check 用真实 Docker 工具容器做端到端体检
//  - POST /api/ctf/benchmark/launch              脱离单题建题向导，直接发起整场无人评测

func (s *Server) registerBenchmarkProfileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ctf/benchmark/profiles", s.listBenchmarkProfiles)
	mux.HandleFunc("POST /api/ctf/benchmark/profiles", s.upsertBenchmarkProfile)
	mux.HandleFunc("POST /api/ctf/benchmark/profiles/{id}/check", s.checkBenchmarkProfile)
	mux.HandleFunc("POST /api/ctf/benchmark/launch", s.launchBenchmarkEval)
}

type benchmarkProfileView struct {
	AccountID       int64    `json:"account_id"`
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	BaseURL         string   `json:"base_url"`
	AdapterID       int64    `json:"adapter_id"`
	AdapterKey      string   `json:"adapter_key,omitempty"`
	AdapterLabel    string   `json:"adapter_label,omitempty"`
	HasCredentials  bool     `json:"has_credentials"`
	VPNConnectionID int64    `json:"vpn_connection_id,omitempty"`
	VPNKind         string   `json:"vpn_kind,omitempty"`
	VPNLabel        string   `json:"vpn_label,omitempty"`
	VPNStatus       string   `json:"vpn_status,omitempty"`
	VPNAllowedCIDRs []string `json:"vpn_allowed_cidrs,omitempty"`
	Ready           bool     `json:"ready"`
}

type benchmarkAdapterOption struct {
	ID              int64  `json:"id"`
	Key             string `json:"key"`
	Label           string `json:"label"`
	BaseURL         string `json:"base_url,omitempty"`
	IntegrationMode string `json:"integration_mode,omitempty"`
}

func (s *Server) listBenchmarkProfiles(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	accounts, err := s.m.pg.ListPlatformAccounts()
	if err != nil {
		writeErr(w, 500, "读取平台账号失败: "+err.Error())
		return
	}
	adapters, err := s.m.pg.ListPlatformAdapters()
	if err != nil {
		writeErr(w, 500, "读取平台适配器失败: "+err.Error())
		return
	}
	vpns, err := s.m.pg.ListVPNConnections()
	if err != nil {
		writeErr(w, 500, "读取 VPN 连接失败: "+err.Error())
		return
	}

	adByID := map[int64]db.PlatformAdapter{}
	adOpts := make([]benchmarkAdapterOption, 0, len(adapters))
	for _, ad := range adapters {
		adByID[ad.ID] = ad
		opt := benchmarkAdapterOption{ID: ad.ID, Key: ad.Key, Label: ad.Label}
		if sp, perr := spec.Parse(ad.Spec); perr == nil {
			opt.BaseURL = strings.TrimSpace(sp.BaseURL)
			opt.IntegrationMode = strings.TrimSpace(sp.IntegrationMode)
		}
		adOpts = append(adOpts, opt)
	}
	vpnByAcct := map[int64]db.VPNConnection{}
	for _, vc := range vpns {
		if _, exists := vpnByAcct[vc.AccountID]; !exists {
			vpnByAcct[vc.AccountID] = vc
		}
	}

	profiles := make([]benchmarkProfileView, 0, len(accounts))
	for _, row := range accounts {
		p := benchmarkProfileView{
			AccountID:      row.ID,
			Label:          row.Label,
			Status:         row.Status,
			BaseURL:        strings.TrimSpace(row.BaseURL),
			AdapterID:      row.AdapterID,
			HasCredentials: row.Configured,
		}
		if ad, ok := adByID[row.AdapterID]; ok {
			p.AdapterKey = ad.Key
			p.AdapterLabel = ad.Label
			if p.BaseURL == "" {
				p.BaseURL = specBaseURLFor(ad)
			}
		}
		if vc, ok := vpnByAcct[row.ID]; ok {
			p.VPNConnectionID = vc.ID
			p.VPNKind = vc.Kind
			p.VPNLabel = vc.Label
			p.VPNStatus = vc.Status
			p.VPNAllowedCIDRs = vc.AllowedCIDRs
		}
		p.Ready = row.Status != "disabled" && p.AdapterID > 0 && p.HasCredentials
		profiles = append(profiles, p)
	}
	writeJSON(w, 200, map[string]any{
		"profiles":   profiles,
		"adapters":   adOpts,
		"tool_image": benchmarkToolImage(),
	})
}

type upsertBenchmarkProfileReq struct {
	AccountID       int64    `json:"account_id,omitempty"`
	Label           string   `json:"label"`
	AdapterID       int64    `json:"adapter_id"`
	BaseURL         string   `json:"base_url"`
	Token           string   `json:"token,omitempty"`
	VPNKind         string   `json:"vpn_kind,omitempty"`
	VPNLabel        string   `json:"vpn_label,omitempty"`
	VPNConfig       string   `json:"vpn_config,omitempty"`
	VPNAllowedCIDRs []string `json:"vpn_allowed_cidrs,omitempty"`
}

func (s *Server) upsertBenchmarkProfile(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	var req upsertBenchmarkProfileReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	req.Label = strings.TrimSpace(req.Label)
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	req.Token = strings.TrimSpace(req.Token)
	req.VPNConfig = strings.TrimSpace(req.VPNConfig)
	if req.Label == "" {
		writeErr(w, 400, "配置名称不能为空")
		return
	}
	if req.AdapterID <= 0 {
		writeErr(w, 400, "必须选择一个平台适配器")
		return
	}
	ad, err := s.m.pg.PlatformAdapterByID(req.AdapterID)
	if err != nil {
		writeErr(w, 404, "所选平台适配器不存在")
		return
	}
	adSpec, err := spec.Parse(ad.Spec)
	if err != nil {
		writeErr(w, 400, "解析适配器失败: "+err.Error())
		return
	}
	if req.BaseURL == "" {
		req.BaseURL = strings.TrimSpace(adSpec.BaseURL)
	}
	if req.BaseURL != "" {
		if err := validateAccountBaseURL(req.BaseURL, true); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}

	// 按适配器声明的凭据字段构造加密凭据 map（同时保留 BENCHMARK_TOKEN 兜底）。
	var encCreds string
	if req.Token != "" {
		creds := map[string]string{
			"BENCHMARK_TOKEN": req.Token,
			"benchmark_token": req.Token,
		}
		for _, f := range adSpec.Auth.CredentialFields {
			if f.Secret && strings.TrimSpace(f.Name) != "" {
				creds[f.Name] = req.Token
			}
		}
		if adSpec.Prompt != nil {
			for _, ev := range adSpec.Prompt.EnvVars {
				if ev.Secret && strings.TrimSpace(ev.Name) != "" {
					creds[ev.Name] = req.Token
				}
			}
		}
		rawCreds, _ := json.Marshal(creds)
		box, berr := s.platformBox()
		if berr != nil {
			writeErr(w, 500, "初始化凭据加密盒失败: "+berr.Error())
			return
		}
		enc, eerr := box.Encrypt(string(rawCreds))
		if eerr != nil {
			writeErr(w, 500, "加密凭据失败: "+eerr.Error())
			return
		}
		encCreds = enc
	}

	v, _ := viewerFrom(r)
	accountID := req.AccountID
	if accountID > 0 {
		existing, gerr := s.m.pg.PlatformAccountByID(accountID)
		if gerr != nil {
			writeErr(w, 404, "目标平台账号不存在")
			return
		}
		if encCreds == "" {
			encCreds = existing.CredentialEnc
		}
		if err := s.m.pg.UpdatePlatformAccount(accountID, req.Label, existing.IdentityKind, req.BaseURL, encCreds, existing.CredentialRef, "active", ""); err != nil {
			writeErr(w, 500, "更新平台账号失败: "+err.Error())
			return
		}
	} else {
		if encCreds == "" {
			writeErr(w, 400, "新建平台配置必须提供平台 Token")
			return
		}
		newID, cerr := s.m.pg.CreatePlatformAccount(req.Label, "pat", encCreds, "", req.BaseURL, req.AdapterID, v.ID)
		if cerr != nil {
			writeErr(w, 500, "创建平台账号失败: "+cerr.Error())
			return
		}
		accountID = newID
	}

	// 若提交了 VPN 配置文件，自动创建或替换该账号绑定的 OpenVPN/WireGuard 连接。
	var vpnID int64
	if req.VPNConfig != "" {
		kind := strings.ToLower(strings.TrimSpace(req.VPNKind))
		if kind == "" {
			low := strings.ToLower(req.VPNConfig)
			if strings.Contains(low, "remote ") || strings.Contains(low, "<ca>") {
				kind = "openvpn"
			} else {
				kind = "wireguard"
			}
		}
		if kind != "openvpn" && kind != "wireguard" {
			writeErr(w, 400, "仅支持 openvpn 或 wireguard 配置文件")
			return
		}
		if !vpnConfigLooksValid(kind, req.VPNConfig) {
			writeErr(w, 400, "VPN 配置文件格式无效（OpenVPN 需含 remote 行，WireGuard 需含 [Interface]）")
			return
		}
		cidrs := req.VPNAllowedCIDRs
		if len(cidrs) == 0 {
			cidrs = []string{"10.0.0.0/8"}
		}
		if err := vpn.ValidCIDRs(cidrs); err != nil {
			writeErr(w, 400, "VPN 允许网段无效: "+err.Error())
			return
		}
		vpnLabel := strings.TrimSpace(req.VPNLabel)
		if vpnLabel == "" {
			vpnLabel = req.Label + "-" + kind
		}
		filename := vpnConfigFilenameFor(kind)
		sup := s.vpnSup()

		// 替换旧连接前先停掉旧 sidecar，避免 409 网段冲突。
		if old, oerr := s.m.pg.VPNConnectionByAccount(accountID); oerr == nil && old.ID > 0 {
			_ = sup.Stop(r.Context(), old)
			if err := sup.writeVPNConfig(old.ID, filename, req.VPNConfig); err != nil {
				writeErr(w, 500, "写入 VPN 配置失败: "+err.Error())
				return
			}
			if err := s.m.pg.UpdateVPNConnection(old.ID, kind, vpnLabel, filename, cidrs); err != nil {
				writeErr(w, 500, "更新 VPN 连接失败: "+err.Error())
				return
			}
			vpnID = old.ID
		} else {
			newVPNID, verr := s.m.pg.CreateVPNConnection(accountID, kind, vpnLabel, filename, cidrs, v.ID)
			if verr != nil {
				writeErr(w, 500, "创建 VPN 连接失败: "+verr.Error())
				return
			}
			if err := sup.writeVPNConfig(newVPNID, filename, req.VPNConfig); err != nil {
				_ = s.m.pg.DeleteVPNConnection(newVPNID)
				writeErr(w, 500, "写入 VPN 配置失败: "+err.Error())
				return
			}
			vpnID = newVPNID
		}
	} else if existingVPN, verr := s.m.pg.VPNConnectionByAccount(accountID); verr == nil && existingVPN.ID > 0 {
		vpnID = existingVPN.ID
	}

	writeJSON(w, 200, map[string]any{
		"account_id":        accountID,
		"vpn_connection_id": vpnID,
		"status":            "saved",
	})
}

type benchmarkCheckItem struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
	LatencyMs int64  `json:"latency_ms"`
}

func (s *Server) checkBenchmarkProfile(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	accountID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accountID <= 0 {
		writeErr(w, 400, "account_id 无效")
		return
	}
	var req struct {
		PreflightURL string `json:"preflight_url,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	preflightURL := strings.TrimSpace(req.PreflightURL)
	if preflightURL == "" {
		preflightURL = "http://10.0.100.58"
	}

	acct, err := s.m.pg.PlatformAccountByID(accountID)
	if err != nil {
		writeErr(w, 404, "平台账号不存在")
		return
	}
	creds, err := s.credsForAccount(acct)
	if err != nil {
		writeErr(w, 400, "读取账号凭据失败: "+err.Error())
		return
	}
	token := strings.TrimSpace(creds["BENCHMARK_TOKEN"])
	if token == "" {
		for _, v := range creds {
			if strings.TrimSpace(v) != "" {
				token = strings.TrimSpace(v)
				break
			}
		}
	}
	baseURL := strings.TrimSpace(acct.BaseURL)
	if baseURL == "" && acct.AdapterID > 0 {
		if ad, aerr := s.m.pg.PlatformAdapterByID(acct.AdapterID); aerr == nil {
			baseURL = specBaseURLFor(ad)
		}
	}

	checks := make([]benchmarkCheckItem, 0, 4)
	allOK := true
	addCheck := func(item benchmarkCheckItem) {
		if !item.OK {
			allOK = false
		}
		checks = append(checks, item)
	}

	// 1. 确保 OpenVPN/WireGuard sidecar 已启动且隧道网卡就绪。
	var vpnConn db.VPNConnection
	hasSidecar := false
	t0 := time.Now()
	if vc, verr := s.m.pg.VPNConnectionByAccount(accountID); verr == nil && vc.ID > 0 {
		vpnConn = vc
		if vc.Kind != "host" {
			if vc.Status != db.VPNStateRunning {
				started, serr := s.vpnSup().Start(r.Context(), vc)
				if serr != nil {
					addCheck(benchmarkCheckItem{
						Name: "vpn_sidecar", Label: "OpenVPN / VPN 隧道启动",
						OK: false, Detail: serr.Error(), LatencyMs: time.Since(t0).Milliseconds(),
					})
					writeJSON(w, 200, map[string]any{"ok": false, "checks": checks})
					return
				}
				vpnConn = started
			}
			health := s.vpnSup().healthWithHandshake(r.Context(), vpnConn)
			if health != db.VPNStateRunning {
				addCheck(benchmarkCheckItem{
					Name: "vpn_sidecar", Label: "OpenVPN / VPN 隧道状态",
					OK: false, Detail: "隧道状态异常: " + health, LatencyMs: time.Since(t0).Milliseconds(),
				})
				writeJSON(w, 200, map[string]any{"ok": false, "checks": checks})
				return
			}
			hasSidecar = true
			addCheck(benchmarkCheckItem{
				Name: "vpn_sidecar", Label: "OpenVPN / VPN 隧道就绪",
				OK:        true,
				Detail:    fmt.Sprintf("容器 %s 运行中（CIDR: %s）", vpnConn.ContainerName, strings.Join(vpnConn.AllowedCIDRs, ",")),
				LatencyMs: time.Since(t0).Milliseconds(),
			})
		} else {
			addCheck(benchmarkCheckItem{
				Name: "vpn_sidecar", Label: "VPN 模式",
				OK: true, Detail: "宿主直连 VPN 模式", LatencyMs: time.Since(t0).Milliseconds(),
			})
		}
	} else {
		addCheck(benchmarkCheckItem{
			Name: "vpn_sidecar", Label: "VPN 通道",
			OK: false, Detail: "该账号尚未上传 .ovpn / WireGuard 配置文件", LatencyMs: time.Since(t0).Milliseconds(),
		})
		writeJSON(w, 200, map[string]any{"ok": false, "checks": checks})
		return
	}

	// 辅助函数：在临时 Linux 工具容器（共享 VPN netns、清空代理环境变量）内执行探针命令。
	runInProbeContainer := func(timeout time.Duration, extraEnv []string, script string) (string, error) {
		cctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		args := []string{
			"run", "--rm",
			"-e", "HTTP_PROXY=",
			"-e", "HTTPS_PROXY=",
			"-e", "ALL_PROXY=",
			"-e", "http_proxy=",
			"-e", "https_proxy=",
			"-e", "all_proxy=",
		}
		if hasSidecar {
			vpnName := strings.TrimSpace(vpnConn.ContainerName)
			if vpnName == "" {
				vpnName = vpnContainerName(vpnConn.ID)
			}
			args = append(args, "--network", "container:"+vpnName)
		}
		for _, kv := range extraEnv {
			args = append(args, "-e", kv)
		}
		args = append(args, "--entrypoint", "bash", benchmarkToolImage(), "-lc", script)
		return runDockerCLI(cctx, args...)
	}

	// 2. 容器内实测 preflight_url（验证 L3 tun0 透明路由，不靠 ALL_PROXY）。
	t1 := time.Now()
	pfOut, pfErr := runInProbeContainer(15*time.Second, []string{"PREFLIGHT_URL=" + preflightURL},
		`curl -sS --max-time 8 -w "\nHTTP_CODE:%{http_code}" "$PREFLIGHT_URL"`)
	if pfErr != nil {
		addCheck(benchmarkCheckItem{
			Name: "container_preflight", Label: "容器内靶场内网预检（tun0）",
			OK: false, Detail: fmt.Sprintf("请求 %s 失败: %s", preflightURL, trimCheckOutput(pfOut)), LatencyMs: time.Since(t1).Milliseconds(),
		})
	} else if !strings.Contains(pfOut, "HTTP_CODE:200") || !strings.Contains(strings.ToLower(pfOut), `"ok"`) {
		addCheck(benchmarkCheckItem{
			Name: "container_preflight", Label: "容器内靶场内网预检（tun0）",
			OK: false, Detail: fmt.Sprintf("响应异常: %s", trimCheckOutput(pfOut)), LatencyMs: time.Since(t1).Milliseconds(),
		})
	} else {
		addCheck(benchmarkCheckItem{
			Name: "container_preflight", Label: "容器内靶场内网预检（tun0）",
			OK: true, Detail: fmt.Sprintf("%s 返回 200 ok（原生 tun0 路由，无 Clash 干扰）", preflightURL), LatencyMs: time.Since(t1).Milliseconds(),
		})
	}

	// 3. 容器内实测公网评测平台 API 鉴权（验证 eth0 公网出口 + Token 有效性）。
	t2 := time.Now()
	if baseURL == "" || token == "" {
		addCheck(benchmarkCheckItem{
			Name: "container_api_auth", Label: "容器内平台 API 鉴权（eth0）",
			OK: false, Detail: "缺少 Base URL 或平台 Token", LatencyMs: time.Since(t2).Milliseconds(),
		})
	} else {
		apiURL := strings.TrimRight(baseURL, "/") + "/openapi/v1/challenges"
		apiOut, apiErr := runInProbeContainer(15*time.Second, []string{
			"BENCHMARK_TOKEN=" + token,
			"CHECK_API_URL=" + apiURL,
		}, `code=$(curl -sS -o /tmp/api_resp.txt -w "%{http_code}" --max-time 10 -H "Authorization: Bearer $BENCHMARK_TOKEN" -H "BENCHMARK_TOKEN: $BENCHMARK_TOKEN" "$CHECK_API_URL"); echo "HTTP_CODE:$code"; head -c 200 /tmp/api_resp.txt`)
		if apiErr != nil {
			addCheck(benchmarkCheckItem{
				Name: "container_api_auth", Label: "容器内平台 API 鉴权（eth0）",
				OK: false, Detail: fmt.Sprintf("访问 %s 失败: %s", apiURL, trimCheckOutput(apiOut)), LatencyMs: time.Since(t2).Milliseconds(),
			})
		} else if strings.Contains(apiOut, "HTTP_CODE:200") {
			addCheck(benchmarkCheckItem{
				Name: "container_api_auth", Label: "容器内平台 API 鉴权（eth0）",
				OK: true, Detail: fmt.Sprintf("%s 返回 200（公网直连与凭据有效）", apiURL), LatencyMs: time.Since(t2).Milliseconds(),
			})
		} else {
			addCheck(benchmarkCheckItem{
				Name: "container_api_auth", Label: "容器内平台 API 鉴权（eth0）",
				OK: false, Detail: fmt.Sprintf("%s 返回非 200: %s", apiURL, trimCheckOutput(apiOut)), LatencyMs: time.Since(t2).Milliseconds(),
			})
		}
	}

	writeJSON(w, 200, map[string]any{
		"ok":     allOK,
		"checks": checks,
	})
}

func trimCheckOutput(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 240 {
		return s[:240] + "…"
	}
	return s
}

type launchBenchmarkEvalReq struct {
	Board               string                 `json:"board"`
	AccountID           int64                  `json:"account_id"`
	Name                string                 `json:"name,omitempty"`
	CategoryID          *int64                 `json:"category_id,omitempty"`
	PreflightURL        string                 `json:"preflight_url,omitempty"`
	TimeLimitMinutes    int                    `json:"time_limit_minutes,omitempty"`
	MaxActiveChallenges int                    `json:"max_active_challenges,omitempty"`
	AutoSubmit          bool                   `json:"auto_submit"`
	TargetAuthorized    bool                   `json:"target_authorized"`
	Strategy            *db.TaskStrategyConfig `json:"strategy,omitempty"`
	// 任务级一次性临时接入（ephemeral=true）：直接选平台接口模板 + 临时 Token + 临时 .ovpn，
	// 跟随任务生命周期自动停毁，不落入全局可复用平台账号/VPN 列表。
	Ephemeral       bool     `json:"ephemeral,omitempty"`
	AdapterID       int64    `json:"adapter_id,omitempty"`
	BaseURL         string   `json:"base_url,omitempty"`
	Token           string   `json:"token,omitempty"`
	VPNKind         string   `json:"vpn_kind,omitempty"`
	VPNConfig       string   `json:"vpn_config,omitempty"`
	VPNAllowedCIDRs []string `json:"vpn_allowed_cidrs,omitempty"`
}

// stopTaskEphemeralVPNs 停止并销毁绑定到指定任务的一次性临时 VPN 容器，释放 10.0.0.0/8 网段。
func (s *Server) stopTaskEphemeralVPNs(taskID int64) {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return
	}
	conns, err := s.m.pg.ListVPNConnectionsByTask(taskID)
	if err != nil || len(conns) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sup := s.vpnSup()
	for _, c := range conns {
		if c.Status != db.VPNStateStopped {
			_ = sup.Stop(ctx, c)
			log.Printf("[vpn] task=%d 已自动回收一次性临时 VPN #%d", taskID, c.ID)
		}
	}
}

// stopIdleEphemeralVPNs 在启动新的临时 VPN 前，回收所有「绑定任务已非 running」的活跃临时 VPN，
// 彻底避免旧评测残留 10.0.0.0/8 导致网段重叠拒绝启动。
func (s *Server) stopIdleEphemeralVPNs() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	active, err := s.m.pg.ListActiveVPNConnections()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sup := s.vpnSup()
	for _, c := range active {
		if !c.Ephemeral {
			continue
		}
		if c.ArenaAttemptID > 0 {
			// Arena attempt 通道（Task 8）由 attempt close 收口，不随其它任务的
			// 生命周期被顺手回收：它不是任务级一次性 VPN，bound_task_id 恒为空。
			continue
		}
		if c.BoundTaskID > 0 {
			st := s.m.TaskStatus(strconv.FormatInt(c.BoundTaskID, 10))
			if st == "running" {
				continue
			}
		}
		_ = sup.Stop(ctx, c)
		log.Printf("[vpn] 已回收空闲一次性临时 VPN #%d (task=%d)", c.ID, c.BoundTaskID)
	}
}

// POST /api/ctf/benchmark/launch — 独立发起整场无人评测（脱离单题建题向导）：
// 支持两种接入方式：
// 1. 一次性临时接入（ephemeral=true）：选平台模板 + 临时 Token + 临时 .ovpn，随任务创建与回收，不污染全局可复用层；
// 2. 复用已有长期账号（account_id>0）。
func (s *Server) launchBenchmarkEval(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	var req launchBenchmarkEvalReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !req.TargetAuthorized {
		writeErr(w, 409, "请先勾选确认：已获目标靶场与 VPN 网段评测授权（target_authorized=true）")
		return
	}
	req.Board = strings.Join(strings.Fields(req.Board), " ")
	if req.Board == "" || !safeStudyText(req.Board, 80) {
		writeErr(w, 400, "请指定评测题单，名称限 80 字且不能含敏感信息")
		return
	}
	v, _ := viewerFrom(r)
	isEphemeral := req.Ephemeral || (req.AccountID <= 0 && req.AdapterID > 0)

	var acct db.PlatformAccount
	var ad db.PlatformAdapter
	var vpnConnID int64
	var vpnCIDRs []string

	if isEphemeral {
		if req.AdapterID <= 0 {
			writeErr(w, 400, "一次性临时接入必须选择一个平台接口模板")
			return
		}
		if strings.TrimSpace(req.Token) == "" {
			writeErr(w, 400, "一次性临时接入必须提供本次评测 Token")
			return
		}
		var err error
		ad, err = s.m.pg.PlatformAdapterByID(req.AdapterID)
		if err != nil {
			writeErr(w, 404, "平台接口模板不存在")
			return
		}
		adSpec, _ := spec.Parse(ad.Spec)
		baseURL := strings.TrimSpace(req.BaseURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(adSpec.BaseURL)
		}
		if baseURL != "" {
			if err := validateAccountBaseURL(baseURL, true); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		}
		creds := map[string]string{
			"BENCHMARK_TOKEN": strings.TrimSpace(req.Token),
			"benchmark_token": strings.TrimSpace(req.Token),
		}
		for _, f := range adSpec.Auth.CredentialFields {
			if f.Secret && strings.TrimSpace(f.Name) != "" {
				creds[f.Name] = strings.TrimSpace(req.Token)
			}
		}
		rawCreds, _ := json.Marshal(creds)
		box, berr := s.platformBox()
		if berr != nil {
			writeErr(w, 500, "初始化凭据加密盒失败: "+berr.Error())
			return
		}
		encCreds, eerr := box.Encrypt(string(rawCreds))
		if eerr != nil {
			writeErr(w, 500, "加密临时凭据失败: "+eerr.Error())
			return
		}
		ephemLabel := fmt.Sprintf("task-tmp-%s-%s", ad.Key, time.Now().Format("0102-150405"))
		newAcctID, cerr := s.m.pg.CreatePlatformAccount(ephemLabel, "pat", encCreds, "", baseURL, ad.ID, v.ID)
		if cerr != nil {
			writeErr(w, 500, "创建临时任务凭据失败: "+cerr.Error())
			return
		}
		_ = s.m.pg.MarkPlatformAccountEphemeral(newAcctID, 0)
		acct, _ = s.m.pg.PlatformAccountByID(newAcctID)

		if strings.TrimSpace(req.VPNConfig) != "" {
			kind := strings.ToLower(strings.TrimSpace(req.VPNKind))
			if kind == "" {
				low := strings.ToLower(req.VPNConfig)
				if strings.Contains(low, "remote ") || strings.Contains(low, "<ca>") {
					kind = "openvpn"
				} else {
					kind = "wireguard"
				}
			}
			if !vpnConfigLooksValid(kind, req.VPNConfig) {
				_ = s.m.pg.DeletePlatformAccount(newAcctID)
				writeErr(w, 400, "临时 VPN 配置文件格式无效（OpenVPN 需含 remote 行，WireGuard 需含 [Interface]）")
				return
			}
			cidrs := req.VPNAllowedCIDRs
			if len(cidrs) == 0 {
				cidrs = []string{"10.0.0.0/8"}
			}
			if err := vpn.ValidCIDRs(cidrs); err != nil {
				_ = s.m.pg.DeletePlatformAccount(newAcctID)
				writeErr(w, 400, "VPN 允许网段无效: "+err.Error())
				return
			}
			filename := vpnConfigFilenameFor(kind)
			newVPNID, verr := s.m.pg.CreateVPNConnection(newAcctID, kind, ephemLabel+"-"+kind, filename, cidrs, v.ID)
			if verr != nil {
				_ = s.m.pg.DeletePlatformAccount(newAcctID)
				writeErr(w, 500, "创建临时 VPN 连接失败: "+verr.Error())
				return
			}
			if err := s.vpnSup().writeVPNConfig(newVPNID, filename, req.VPNConfig); err != nil {
				_ = s.m.pg.DeleteVPNConnection(newVPNID)
				_ = s.m.pg.DeletePlatformAccount(newAcctID)
				writeErr(w, 500, "写入临时 VPN 配置失败: "+err.Error())
				return
			}
			_ = s.m.pg.MarkVPNConnectionEphemeral(newVPNID, 0)
			vpnConnID = newVPNID
			vpnCIDRs = cidrs
		}
	} else {
		if req.AccountID <= 0 {
			writeErr(w, 400, "请先选择一个平台账号，或切换为「一次性临时接入」")
			return
		}
		var err error
		acct, err = s.m.pg.PlatformAccountByID(req.AccountID)
		if err != nil {
			writeErr(w, 404, "平台账号不存在")
			return
		}
		if acct.Status == "disabled" {
			writeErr(w, 400, "该平台账号已禁用")
			return
		}
		if acct.AdapterID <= 0 {
			writeErr(w, 400, "该平台账号未绑定适配器")
			return
		}
		ad, err = s.m.pg.PlatformAdapterByID(acct.AdapterID)
		if err != nil {
			writeErr(w, 404, "账号绑定的平台适配器不存在")
			return
		}
		if vc, verr := s.m.pg.VPNConnectionByAccount(acct.ID); verr == nil && vc.ID > 0 {
			vpnConnID = vc.ID
			vpnCIDRs = vc.AllowedCIDRs
		}
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("%s 无人评测 %s", acct.Label, time.Now().Format("01-02 15:04"))
	}
	preflightURL := strings.TrimSpace(req.PreflightURL)
	if preflightURL == "" {
		preflightURL = "http://10.0.100.58"
	}
	timeLimit := req.TimeLimitMinutes
	if timeLimit <= 0 {
		timeLimit = 120
	}
	maxActive := req.MaxActiveChallenges
	if maxActive <= 0 {
		maxActive = 3
	}

	verifyMode := verifyModeManual
	if req.AutoSubmit {
		verifyMode = verifyModeAuto
	}
	normStrategy := db.NormalizeStrategyConfig(req.Strategy, true)
	card := db.ChallengeCard{
		Origin:     "benchmark",
		HintBudget: 5,
		VerifyMode: verifyMode,
		Benchmark: &db.BenchmarkEvalConfig{
			Enabled:             true,
			AdapterID:           ad.ID,
			AccountID:           acct.ID,
			VPNConnectionID:     vpnConnID,
			PreflightURL:        preflightURL,
			TimeLimitMinutes:    timeLimit,
			MaxActiveChallenges: maxActive,
			AutoSubmit:          req.AutoSubmit,
		},
		Strategy: &normStrategy,
	}

	desc := fmt.Sprintf("整场线上无人评测任务（平台账号：%s / 适配器：%s）。题目列表、动态靶机与容器均在运行期通过平台 API 动态获取，无需预先指定靶机地址。", acct.Label, ad.Label)
	goal := "完成本场在线无人评测，按当前做题策略获取尽可能多的有效 Flag 并通过平台接口提交成功，全程保留可追溯运行记录。"

	tx, err := s.m.pg.Begin()
	if err != nil {
		writeErr(w, 500, "开启事务失败: "+err.Error())
		return
	}
	defer tx.Rollback()

	pt, err := s.m.pg.CreateTaskTx(tx, desc, goal, db.TaskCreateOptions{Name: name, CategoryID: req.CategoryID})
	if err != nil {
		writeErr(w, 500, "创建评测任务失败: "+err.Error())
		return
	}
	taskID := pt.ID
	if isEphemeral {
		_ = s.m.pg.MarkPlatformAccountEphemeral(acct.ID, taskID)
		if vpnConnID > 0 {
			_ = s.m.pg.MarkVPNConnectionEphemeral(vpnConnID, taskID)
		}
	}
	card.DispatchedAt = time.Now().UTC().Format(time.RFC3339)
	card.DispatchedBy = v.ID

	cardJSON, err := json.Marshal(card)
	if err != nil {
		writeErr(w, 500, "序列化评测配置失败: "+err.Error())
		return
	}
	if _, err := tx.Exec(`UPDATE tasks SET challenge_card=$2, mode=$3, owner_id=$4 WHERE id=$1`,
		taskID, cardJSON, challengeModeSolve, v.ID); err != nil {
		writeErr(w, 500, "写入评测元数据失败: "+err.Error())
		return
	}
	if err := db.BindStudyBoardTx(tx, v.ID, taskID, req.Board); err != nil {
		writeErr(w, 500, "保存评测题单失败")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, "提交评测任务失败: "+err.Error())
		return
	}

	task := s.m.RegisterCreatedTask(pt)
	if task == nil {
		writeErr(w, 500, "注册评测任务到运行时失败")
		return
	}

	// 检查内置 LLM 就绪态，避免创建后静默卡在 engine idle。
	if ready, reason := s.taskLLMReady(taskID); !ready {
		writeErr(w, 400, reason)
		return
	}

	// 自动登记本场无人评测的 ScopeGuard 授权范围：VPN 允许网段 + preflight 主机 + 平台 API 主机。
	if as := s.m.Assets(); as != nil {
		for _, cidr := range vpnCIDRs {
			cidr = strings.TrimSpace(cidr)
			if cidr != "" {
				_, _ = as.AddAgentScope(taskID, "cidr", cidr, "benchmark profile vpn cidr", "manual")
			}
		}
		if u, uerr := url.Parse(preflightURL); uerr == nil && strings.TrimSpace(u.Hostname()) != "" {
			kind, val := scopeForHost(u.Hostname())
			_, _ = as.AddAgentScope(taskID, kind, val, "benchmark preflight", "manual")
		}
		baseURL := strings.TrimSpace(acct.BaseURL)
		if baseURL == "" {
			baseURL = specBaseURLFor(ad)
		}
		if u, uerr := url.Parse(baseURL); uerr == nil && strings.TrimSpace(u.Hostname()) != "" {
			kind, val := scopeForHost(u.Hostname())
			_, _ = as.AddAgentScope(taskID, kind, val, "benchmark platform api", "manual")
		}
	}

	// 回收旧任务残留的空闲一次性 VPN，防止 10.0.0.0/8 网段重叠拒绝启动。
	s.stopIdleEphemeralVPNs()

	// 自动启动 OpenVPN sidecar → 预检 → 拉起共享 netns 的 Docker 工具容器 → 生成协议指令。
	bmPrompt, berr := s.PrepareBenchmarkContext(r.Context(), taskID, card)
	if berr != nil {
		writeErr(w, http.StatusPreconditionFailed, berr.Error())
		return
	}
	seedText := taskSeedText(task, card)
	if bmPrompt != "" {
		seedText = bmPrompt + "\n\n" + seedText
		newDesc := bmPrompt + "\n\n" + strings.TrimSpace(task.Description)
		task.Description = newDesc
		_, _ = s.m.pg.Exec(`UPDATE tasks SET description=$2 WHERE id=$1`, taskID, newDesc)
		if task.Store != nil {
			originSummary := "任务起点：" + newDesc + "；目标：" + task.Goal
			_, _ = s.m.pg.Exec(
				`UPDATE exploration_nodes
				 SET payload = jsonb_set(COALESCE(payload, '{}'::jsonb), '{summary}', to_jsonb($2::text), true)
				 WHERE exploration_id=$1 AND kind='fact' AND state='origin'`,
				task.Store.ID(), originSummary,
			)
		}
	}

	// seedFirstIntent=false：不发包揽全局的单条种子意图，直接唤醒 Planner 第 1 轮，
	// 由 Planner 拉取题目清单后按 max_active_challenges 并发下发多条独立单题意图给多个 Worker。
	if err := s.launchTask(task, seedText, false); err != nil {
		writeErr(w, 500, "启动评测引擎失败: "+err.Error())
		return
	}
	log.Printf("[benchmark-launch] task=%d account=%d vpn=%d container=%s", taskID, acct.ID, vpnConnID, benchmarkWorkerContainerName(taskID))
	resp := map[string]any{
		"task_id":   taskID,
		"status":    "running",
		"container": benchmarkWorkerContainerName(taskID),
		"vpn_id":    vpnConnID,
	}
	if s.m != nil {
		workers := s.m.Workers()
		maxActive := req.MaxActiveChallenges
		if maxActive <= 0 {
			maxActive = 3
		}
		recommended := maxActive + 2
		resp["workers"] = workers
		resp["recommended_workers"] = recommended
		if workers > 0 && workers < recommended {
			warn := fmt.Sprintf("当前全局并发 Worker 数仅 %d，而同时活跃题数上限为 %d（含多路赛马时建议调至 %d 以上），否则队列中的 Easy 题可能因物理槽位满载而等待", workers, maxActive, recommended)
			log.Printf("[benchmark-launch] task=%d warning: %s", taskID, warn)
			resp["worker_slot_warning"] = warn
		}
	}
	writeJSON(w, 200, resp)
}
