package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/db"
)

var (
	binaryAttachmentExts = []string{".elf", ".bin", ".so", ".o", ".c", ".cpp", ".h", ".out", ".exe"}

	binarySignalRe = regexp.MustCompile(`(?i)\b(?:pwn\w*|ret2libc|rop\w*|heap|uaf|tcache|overflow\w*|sigsegv|afl\w*|fuzz\w*|gdb|checksec|reverse\w*)\b`)
	webSignalRe    = regexp.MustCompile(`(?i)\b(?:web|http|https|sqli|sql|xss|csrf|ssrf|ssti|lfi|rfi|xxe|php|jsp|aspx|shiro|fastjson|spring|struts|webshell|upload|nginx|apache|tomcat|portal)\b|内网|渗透|上传|注入|反序列化|面板|逻辑漏洞|横向`)
	cloudSignalRe  = regexp.MustCompile(`(?i)\b(?:k8s|kubernetes|serviceaccount|kubelet|etcd|imds|iam|s3|oss|harbor|helm|kubectl|crictl)\b|docker\.sock|container escape|容器逃逸|169\.254\.169\.254|privileged pod|特权容器`)

	binarySignalZH = []string{"二进制", "栈溢出", "堆利用"}
)

// InferChallengeProfile 零延迟确定性初判题目所属能力域 Profile。
func InferChallengeProfile(title, desc string, attachments []string) string {
	for _, a := range attachments {
		low := strings.ToLower(strings.TrimSpace(a))
		for _, ext := range binaryAttachmentExts {
			if strings.HasSuffix(low, ext) {
				return ProfileBinary
			}
		}
	}
	text := strings.ToLower(strings.TrimSpace(title + "\n" + desc))
	if text == "" {
		return ProfilePentest
	}
	if cloudSignalRe.MatchString(text) {
		return ProfileCloud
	}
	hit := binarySignalRe.MatchString(text)
	if !hit {
		for _, kw := range binarySignalZH {
			if strings.Contains(text, kw) {
				hit = true
				break
			}
		}
	}
	if hit && !webSignalRe.MatchString(text) {
		return ProfileBinary
	}
	return ProfilePentest
}

// NormalizeDomainProfile 仅允许 pentest / binary / cloud，无效输入回退 pentest。
func NormalizeDomainProfile(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ProfileBinary:
		return ProfileBinary
	case ProfileCloud:
		return ProfileCloud
	}
	return ProfilePentest
}

// RecordChallengeProfile 幂等将 profile 并入 task_challenge_state.active_profiles。
func (s *Server) RecordChallengeProfile(taskID int64, challengeKey, profile string) error {
	if s == nil || s.m == nil || s.m.pg == nil {
		return fmt.Errorf("数据库不可用")
	}
	ck := db.NormalizeChallengeKey(challengeKey, "")
	if ck == "" {
		ck = strings.TrimSpace(challengeKey)
	}
	if taskID <= 0 || ck == "" {
		return fmt.Errorf("task_id 与 challenge_key 不能为空")
	}
	p := NormalizeDomainProfile(profile)
	_, err := s.m.pg.Exec(`
INSERT INTO task_challenge_state (task_id, challenge_key, active_profiles, updated_at)
VALUES ($1, $2, ARRAY[$3]::text[], now())
ON CONFLICT (task_id, challenge_key) DO UPDATE SET
    active_profiles = CASE
        WHEN $3 = ANY(task_challenge_state.active_profiles) THEN task_challenge_state.active_profiles
        ELSE array_append(task_challenge_state.active_profiles, $3)
    END,
    updated_at = now()`, taskID, ck, p)
	return err
}

// ResolveProfileModelKey 返回 Profile 对应的 Agent Role key：binary/cloud 优先查专精绑定。
func (s *Server) ResolveProfileModelKey(profile string) string {
	switch NormalizeDomainProfile(profile) {
	case ProfileBinary:
		return "worker-binary"
	case ProfileCloud:
		return "worker-cloud"
	}
	return "worker"
}

func (s *Server) activateProfileTool(taskID int64, challengeKey string, vpnConnID int64) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name:        "activate_profile",
		Description: "显式激活当前题目的能力域 Profile（pentest、binary 或 cloud）。binary/cloud 会懒拉起独立专精工具容器并与主容器共享 /work 卷与同一 VPN 网络命名空间。",
		Prompt:      "当发现当前阶段需要切换能力域（例如渗透题中需要调试本地 ELF、二进制题需要连接内网 Web 面板，或遇到云/K8s/容器逃逸题需要 cloud 工具箱）时调用 activate_profile。profile 只能是 pentest、binary 或 cloud；reason 简述原因。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"profile": map[string]any{
					"type":        "string",
					"enum":        []any{ProfilePentest, ProfileBinary, ProfileCloud},
					"description": "要激活的能力域 Profile：pentest、binary 或 cloud。",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "激活该 Profile 的原因。",
				},
			},
			"required": []any{"profile"},
		},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				Profile string `json:"profile"`
				Reason  string `json:"reason"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: 参数解析失败: %v", err)), nil
			}
			raw := strings.ToLower(strings.TrimSpace(in.Profile))
			if raw != ProfilePentest && raw != ProfileBinary && raw != ProfileCloud {
				return actool.Errorf(fmt.Sprintf("Error: profile 必须是 pentest、binary 或 cloud，收到 %q", in.Profile)), nil
			}
			if taskID <= 0 {
				return actool.Errorf("Error: 未绑定有效 task_id"), nil
			}
			ck := strings.TrimSpace(challengeKey)
			if ck == "" {
				ck = "default"
			}
			if err := s.RecordChallengeProfile(taskID, ck, raw); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: 写入 active_profiles 失败: %v", err)), nil
			}
			reason := strings.TrimSpace(in.Reason)
			suffix := ""
			if reason != "" {
				suffix = "；原因: " + reason
			}
			if raw == ProfilePentest {
				return actool.Text(fmt.Sprintf("已激活 Profile: pentest（挑战 %s）%s；工具容器共享 /work 卷。", ck, suffix)), nil
			}
			name, err := s.EnsureBenchmarkWorkerContainerForProfile(ctx, taskID, vpnConnID, raw)
			if err != nil {
				if raw == ProfileCloud {
					log.Printf("[profile] task=%d 拉起 cloud 工具容器失败，回退主容器: %v", taskID, err)
					return actool.Text(fmt.Sprintf("已激活 Profile: cloud（挑战 %s）%s；cloud 专精容器暂不可用（%v），已回退使用 pentest 主容器，可继续执行并稍后重试。", ck, suffix, err)), nil
				}
				return actool.Errorf(fmt.Sprintf("Error: 启动 binary 工具容器失败: %v", err)), nil
			}
			return actool.Text(fmt.Sprintf("已激活 Profile: %s（挑战 %s）%s；容器 %s 已就绪，与主容器共享 /work 卷与同一 VPN 网络命名空间。", raw, ck, suffix, name)), nil
		},
	})
}
