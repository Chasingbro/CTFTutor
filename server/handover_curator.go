package server

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	handoverDistillThresholdBytes = 4096
	handoverBriefMaxBytes         = 1500
	handoverDistillTimeout        = 15 * time.Second
	benchmarkCloseAttemptTimeout  = 8 * time.Second
)

// closeRetryBaseDelay 用变量暴露给单测以便把退避缩短到毫秒级。
var closeRetryBaseDelay = 300 * time.Millisecond

// HandoverDistillFunc 是事件驱动单次蒸馏的可注入函数缝（无工具纯文本调用）。
type HandoverDistillFunc func(ctx context.Context, prompt string) (string, error)

// DistillHandoverBrief 仅在接力深度 >= 1 且累计前序上下文超过阈值时触发一次蒸馏，
// 输出不超过 1.5KB 的结构化交接简报；任何失败都降级为确定性规则压缩，绝不阻塞接力。
func DistillHandoverBrief(ctx context.Context, depth int, rawHistory string, distill HandoverDistillFunc) (brief string, usedLLM bool) {
	if depth < 1 || len(rawHistory) <= handoverDistillThresholdBytes {
		return "", false
	}
	if distill != nil {
		dctx, cancel := context.WithTimeout(ctx, handoverDistillTimeout)
		defer cancel()
		out, err := distill(dctx, buildHandoverDistillPrompt(rawHistory))
		if err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				return truncateUTF8Bytes(trimmed, handoverBriefMaxBytes), true
			}
		}
	}
	return deterministicHandoverFallback(rawHistory, handoverBriefMaxBytes), false
}

func buildHandoverDistillPrompt(rawHistory string) string {
	return "你是 CTF 接力交接蒸馏器。请把下面的前序执行上下文压缩为不超过 1200 字的中文结构化交接简报。" +
		"只输出纯文本，不要调用任何工具，不要寒暄。固定三段：\n" +
		"1. 已确认立足点/凭据/关键资产\n" +
		"2. 已证伪死路（严禁重试）\n" +
		"3. 下一轮唯一优先切口\n\n" +
		"前序上下文：\n" + rawHistory
}

func deterministicHandoverFallback(rawHistory string, maxBytes int) string {
	keywords := []string{"flag", "cred", "token", "port", "10.", "192.168.", "finding", "死路", "failed"}
	seen := make(map[string]struct{})
	var keyLines []string
	var otherLines []string
	for _, line := range strings.Split(rawHistory, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		lower := strings.ToLower(trimmed)
		matched := false
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				matched = true
				break
			}
		}
		if matched {
			keyLines = append(keyLines, trimmed)
		} else {
			otherLines = append(otherLines, trimmed)
		}
	}
	lines := keyLines
	if len(lines) == 0 {
		lines = otherLines
	}
	var b strings.Builder
	for _, line := range lines {
		candidate := line
		if b.Len() > 0 {
			candidate = "\n" + line
		}
		if b.Len()+len(candidate) > maxBytes {
			break
		}
		b.WriteString(candidate)
	}
	if b.Len() == 0 && len(lines) > 0 {
		return truncateUTF8Bytes(lines[0], maxBytes)
	}
	return b.String()
}

// retryBenchmarkClose 对平台关闭容器做确定性指数退避重试（默认 3 次含首次，退避 300ms/900ms），
// 用于缓解收尾时偶发的 context deadline exceeded 导致的容器泄漏。
func retryBenchmarkClose(ctx context.Context, maxAttempts int, fn func(context.Context) error) error {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr error
	delay := closeRetryBaseDelay
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := fn(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt == maxAttempts-1 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastErr
		case <-timer.C:
		}
		delay *= 3
	}
	return lastErr
}

// DetectBenchmarkIdleStall 判定是否出现「无活跃/无排队意图但仍有未解题且空闲超阈值」的整体空转，
// 供看门狗确定性唤醒 Planner 补位。
func DetectBenchmarkIdleStall(runningIntents, openIntents, unsolvedChallenges int, idleDuration, threshold time.Duration) (stalled bool, reason string) {
	if runningIntents == 0 && openIntents == 0 && unsolvedChallenges > 0 && idleDuration >= threshold {
		return true, fmt.Sprintf("benchmark idle for %s with %d unsolved challenge(s) and no running/open intents", idleDuration, unsolvedChallenges)
	}
	return false, ""
}
