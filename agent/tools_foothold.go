package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Chasingbro/ctftutor/db"
)

// effectiveChallengeKey returns a normalized non-empty challenge key for the Foothold Vault,
// normalizing bare codes (e.g. a-13 -> chal:a-13) and falling back to "default" for single-challenge tasks.
func effectiveChallengeKey(ck, fallbackText string) string {
	if norm := db.NormalizeChallengeKey(ck, fallbackText); norm != "" {
		return norm
	}
	ck = strings.TrimSpace(ck)
	if ck == "" {
		return "default"
	}
	return ck
}

// updateFootholdState exposes the `update_foothold_state` Worker tool (S2-2).
// Workers call this immediately after gaining a webshell/SSH/RCE/DB foothold,
// discovering intranet credentials/tunnels/hosts, or writing a foothold.sh script.
// State is persisted per (task_id, challenge_key) in task_challenge_state and
// injected at the top of subsequent/continuation workers' system prompts.
func (t *ToolSet) updateFootholdState() actool.CoreTool {
	return t.writeExpTool(
		"update_foothold_state",
		"将本题目已拿到的立足点(webshell/SSH/RCE/DB)、内网凭据、活跃隧道(SOCKS5/chisel/SSH转发)、发现的内网主机与 foothold.sh 恢复脚本持久化写入题目级「活态战果账本」。首次拿到有效立足点时系统会自动将题目推进至 Phase 2（intranet_lateral），供接力 Worker 直接复用、避免重复扫描外网。",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"challenge_key": map[string]any{
					"type":        "string",
					"description": "题目 key（可选；留空自动使用当前意图所属题目或 default）。",
				},
				"phase": map[string]any{
					"type":        "string",
					"enum":        []string{"recon_entry", "intranet_lateral", "completed"},
					"description": "可选：显式更新推进阶段（拿到首个 foothold 时会自动升级为 intranet_lateral）。",
				},
				"repro_script": map[string]any{
					"type":        "string",
					"description": "可选：一键恢复立足点/隧道的脚本路径，推荐 /work/chal_<key>/foothold.sh。",
				},
				"footholds": map[string]any{
					"type":        "array",
					"description": "新增或更新的立足点列表。",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":           map[string]any{"type": "string"},
							"host":         map[string]any{"type": "string", "description": "宿主机或目标地址"},
							"access_kind":  map[string]any{"type": "string", "description": "webshell | ssh | rce | db | panel | other"},
							"endpoint":     map[string]any{"type": "string", "description": "入口 URL/路径/端口"},
							"note":         map[string]any{"type": "string", "description": "权限、利用方式或关键说明"},
							"repro_script": map[string]any{"type": "string"},
							"active":       map[string]any{"type": "boolean"},
						},
						"required": []string{"host", "access_kind"},
					},
				},
				"creds": map[string]any{
					"type":        "array",
					"description": "新增或更新的内网有效凭据（密码/Token/Cookie/SSH Key）。",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":       map[string]any{"type": "string"},
							"host":     map[string]any{"type": "string"},
							"service":  map[string]any{"type": "string", "description": "ssh | http | mysql | oa | smb | other"},
							"username": map[string]any{"type": "string"},
							"secret":   map[string]any{"type": "string"},
							"kind":     map[string]any{"type": "string", "description": "password | cookie | token | ssh_key"},
							"note":     map[string]any{"type": "string"},
						},
					},
				},
				"tunnels": map[string]any{
					"type":        "array",
					"description": "新增或更新的代理/端口转发隧道。",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":          map[string]any{"type": "string"},
							"kind":        map[string]any{"type": "string", "description": "socks5 | ssh_dynamic | chisel | gost | port_forward"},
							"local_addr":  map[string]any{"type": "string", "description": "本地监听地址，如 127.0.0.1:1080"},
							"target_cidr": map[string]any{"type": "string", "description": "可达内网网段，如 172.20.0.0/24"},
							"note":        map[string]any{"type": "string"},
							"active":      map[string]any{"type": "boolean"},
						},
						"required": []string{"kind", "local_addr"},
					},
				},
				"hosts": map[string]any{
					"type":        "array",
					"description": "新发现的内网主机列表（会自动同步到任务资产台账）。",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"ip":       map[string]any{"type": "string"},
							"hostname": map[string]any{"type": "string"},
							"ports":    map[string]any{"type": "string"},
							"services": map[string]any{"type": "string"},
							"note":     map[string]any{"type": "string"},
						},
						"required": []string{"ip"},
					},
				},
			},
		},
		func(ctx context.Context, raw json.RawMessage) (actool.Result, error) {
			if t.ts == nil || t.ts.DB() == nil || t.taskID <= 0 {
				return actool.Result{}, fmt.Errorf("当前上下文未绑定任务数据库，无法写入战果账本")
			}
			var in struct {
				ChallengeKey string                 `json:"challenge_key"`
				Phase        string                 `json:"phase"`
				ReproScript  string                 `json:"repro_script"`
				Footholds    []db.FootholdEntry     `json:"footholds"`
				Creds        []db.CredEntry         `json:"creds"`
				Tunnels      []db.TunnelEntry       `json:"tunnels"`
				Hosts        []db.IntranetHostEntry `json:"hosts"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return actool.Result{}, fmt.Errorf("参数解析失败: %w", err)
			}
			ck := effectiveChallengeKey(in.ChallengeKey, t.challengeKey)
			if ck == "default" && t.challengeKey != "" {
				ck = effectiveChallengeKey(t.challengeKey, "")
			}
			// Default newly reported footholds/tunnels to active=true unless explicitly false.
			// Because Go bool zero-value is false, parse raw to check whether active was omitted.
			for i := range in.Footholds {
				if !in.Footholds[i].Active && !rawEntryHasFalseActive(raw, "footholds", i) {
					in.Footholds[i].Active = true
				}
			}
			for i := range in.Tunnels {
				if !in.Tunnels[i].Active && !rawEntryHasFalseActive(raw, "tunnels", i) {
					in.Tunnels[i].Active = true
				}
			}
			patch := db.FootholdPatch{
				Phase:       strings.TrimSpace(in.Phase),
				ReproScript: strings.TrimSpace(in.ReproScript),
				Footholds:   in.Footholds,
				Creds:       in.Creds,
				Tunnels:     in.Tunnels,
				Hosts:       in.Hosts,
				AddedBy:     "worker",
			}
			st, gainedFirstFoothold, err := t.ts.DB().MergeChallengeFoothold(t.taskID, ck, patch)
			if err != nil {
				return actool.Result{}, fmt.Errorf("写入战果账本失败: %w", err)
			}
			// S2-3: 同步发现的内网主机到任务 assets 台账。
			syncedHosts := 0
			if t.as != nil && len(in.Hosts) > 0 {
				for _, h := range in.Hosts {
					ip := strings.TrimSpace(h.IP)
					if ip == "" {
						continue
					}
					var bound []string
					if hn := strings.TrimSpace(h.Hostname); hn != "" {
						bound = []string{hn}
					}
					if assetID, uerr := t.as.UpsertIP(db.UpsertIPReq{
						IP:           ip,
						BoundDomains: bound,
						TaskID:       t.taskID,
					}); uerr == nil && assetID > 0 {
						t.anchorOwner(assetID)
						syncedHosts++
					}
				}
			}
			t.writes.Facts++
			t.writes.Assets += syncedHosts
			if gainedFirstFoothold && t.notify != nil {
				t.notify()
			}
			return jsonResult(map[string]any{
				"ok":                    true,
				"challenge_key":         st.ChallengeKey,
				"phase":                 st.Phase,
				"gained_first_foothold": gainedFirstFoothold,
				"footholds_count":       len(st.Footholds),
				"creds_count":           len(st.Creds),
				"tunnels_count":         len(st.Tunnels),
				"hosts_count":           len(st.Hosts),
				"synced_assets":         syncedHosts,
				"repro_script":          st.ReproScript,
			})
		},
	)
}

func rawEntryHasFalseActive(raw json.RawMessage, field string, idx int) bool {
	var top map[string][]map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return false
	}
	arr, ok := top[field]
	if !ok || idx < 0 || idx >= len(arr) {
		return false
	}
	v, exists := arr[idx]["active"]
	if !exists {
		return false
	}
	b, isBool := v.(bool)
	return isBool && !b
}

// renderFootholdVaultBlock 为 Worker 拼装置顶的「题目级活态战果账本」块（S2-2），
// 确保接力 Worker 一开局即可复用已有立足点/凭据/隧道/foothold.sh，严禁重复扫描已突破的外网阶段。
func renderFootholdVaultBlock(ts *db.ExplorationStore, taskID int64, intent *db.Node) string {
	if ts == nil || ts.DB() == nil || taskID <= 0 || intent == nil {
		return ""
	}
	var meta struct {
		Summary string `json:"summary"`
	}
	_ = json.Unmarshal(intent.Payload, &meta)
	ck := effectiveChallengeKey(intent.RaceMeta().ChallengeKey, meta.Summary)
	st, err := ts.DB().GetTaskChallengeState(taskID, ck)
	if err != nil || st == nil {
		// Provide a lightweight convention hint even before first foothold so workers
		// know where to persist footholds & foothold.sh on multi-stage targets.
		return fmt.Sprintf(
			"\n\n【活态战果账本约定（题目 %s）】一旦拿到首个立足点（Webshell/SSH/RCE/DB）、内网凭据、隧道或新主机，请立刻调用 `update_foothold_state` 持久化，并将一键恢复脚本写入 `/work/chal_%s/foothold.sh`，以便热容器或接力 Worker 秒级续跑。",
			ck, ck,
		)
	}
	hasContent := len(st.Footholds) > 0 || len(st.Creds) > 0 || len(st.Tunnels) > 0 || len(st.Hosts) > 0 || st.ReproScript != "" || st.FlagsSolved > 0
	if !hasContent && st.Phase == db.ChallengePhaseReconEntry {
		return fmt.Sprintf(
			"\n\n【活态战果账本约定（题目 %s | 阶段=%s | Flag=%d/%d）】一旦拿到首个立足点、凭据、隧道或内网主机，请立刻调用 `update_foothold_state` 持久化，并将恢复脚本写入 `/work/chal_%s/foothold.sh`。",
			ck, st.Phase, st.FlagsSolved, st.FlagsTotal, ck,
		)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n\n【活态战果账本（题目 %s | 阶段=%s | Flag=%d/%d | 热容器=%v）】\n",
		st.ChallengeKey, st.Phase, st.FlagsSolved, st.FlagsTotal, st.HotContainer)
	if st.Phase == db.ChallengePhaseIntranetLateral {
		b.WriteString("【严禁重复外网扫描】本题已进入 Phase 2（内网横向/多 Flag 收割），必须直接基于下方已有立足点、隧道与凭据向内网推进，禁止从头重跑 Stage 1 外网侦察！\n")
	}
	if st.ReproScript != "" {
		fmt.Fprintf(&b, "- 恢复脚本：%s（若容器重启或会话断开，先执行该脚本秒级恢复入口/隧道）\n", st.ReproScript)
	}
	activeFootholds := 0
	for _, f := range st.Footholds {
		if !f.Active {
			continue
		}
		activeFootholds++
		fmt.Fprintf(&b, "- [立足点 #%s] %s (%s)", f.ID, f.Host, f.AccessKind)
		if f.Endpoint != "" {
			fmt.Fprintf(&b, " 入口=%s", f.Endpoint)
		}
		if f.Note != "" {
			fmt.Fprintf(&b, " | %s", f.Note)
		}
		b.WriteByte('\n')
	}
	if activeFootholds == 0 && len(st.Footholds) > 0 {
		b.WriteString("- 立足点：已有记录均被标记为失效（active=false），请先通过恢复脚本或新漏洞重建入口并调用 `update_foothold_state`。\n")
	}
	for _, tn := range st.Tunnels {
		if !tn.Active {
			continue
		}
		fmt.Fprintf(&b, "- [活跃隧道 #%s] %s @ %s", tn.ID, tn.Kind, tn.LocalAddr)
		if tn.TargetCIDR != "" {
			fmt.Fprintf(&b, " -> %s", tn.TargetCIDR)
		}
		if tn.Note != "" {
			fmt.Fprintf(&b, " | %s", tn.Note)
		}
		b.WriteByte('\n')
	}
	for _, c := range st.Creds {
		fmt.Fprintf(&b, "- [凭据 #%s] %s/%s user=%s secret=%s", c.ID, c.Host, c.Service, c.Username, c.Secret)
		if c.Note != "" {
			fmt.Fprintf(&b, " | %s", c.Note)
		}
		b.WriteByte('\n')
	}
	for _, h := range st.Hosts {
		fmt.Fprintf(&b, "- [内网主机] %s", h.IP)
		if h.Hostname != "" {
			fmt.Fprintf(&b, " (%s)", h.Hostname)
		}
		if h.Ports != "" {
			fmt.Fprintf(&b, " ports=%s", h.Ports)
		}
		if h.Services != "" {
			fmt.Fprintf(&b, " svc=%s", h.Services)
		}
		if h.Note != "" {
			fmt.Fprintf(&b, " | %s", h.Note)
		}
		b.WriteByte('\n')
	}
	b.WriteString("新发现的立足点、凭据、隧道或内网主机请随时调用 `update_foothold_state` 追加同步。\n")
	return b.String()
}
