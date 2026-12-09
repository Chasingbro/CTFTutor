package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

const benchmarkSubmitTimeout = 15 * time.Second

type benchmarkSubmitOutcome struct {
	OK           bool   `json:"ok"`
	Correct      bool   `json:"correct"`
	Status       string `json:"status"` // accepted | rejected | pending_retry | error
	UniqueCode   string `json:"unique_code,omitempty"`
	Score        int    `json:"score,omitempty"`
	Message      string `json:"message,omitempty"`
	HTTPCode     int    `json:"http_code,omitempty"`
	VerifiedFlag bool   `json:"verified_flag,omitempty"`
}

func (s *Server) inferBenchmarkUniqueCode(ctx context.Context, task *Task, explicit string) (string, *db.Node) {
	code := strings.TrimSpace(explicit)
	var intentNode *db.Node
	if task != nil && task.Store != nil {
		if info := agent.RunInfoFrom(ctx); info.IntentID > 0 {
			if n, err := task.Store.GetNode(info.IntentID); err == nil && n != nil {
				intentNode = n
				if code == "" {
					meta := parseBenchmarkIntentMeta(n.Payload)
					if meta.UniqueCode != "" {
						code = meta.UniqueCode
					} else if ck := n.RaceMeta().ChallengeKey; strings.HasPrefix(ck, "chal:") {
						code = strings.TrimPrefix(ck, "chal:")
					}
				}
			}
		}
	}
	return code, intentNode
}

// callBenchmarkSubmitOnce issues one POST /openapi/v1/challenges/submit call with a
// bounded 15s timeout so a slow platform endpoint never stalls a worker for 120s.
func callBenchmarkSubmitOnce(ctx context.Context, baseURL, token, uniqueCode, flagVal string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, benchmarkSubmitTimeout)
	defer cancel()
	bodyBytes, _ := json.Marshal(map[string]string{
		"unique_code": uniqueCode,
		"flag":        flagVal,
	})
	url := strings.TrimRight(baseURL, "/") + "/openapi/v1/challenges/submit"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("BENCHMARK_TOKEN", token)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: benchmarkSubmitTimeout + 2*time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	return resp.StatusCode, out, nil
}

// submitBenchmarkFlag is the unified backend-managed flag submission path for online
// benchmark tasks (used by both submit_flag and run_probe(flag_match)):
// - 15s short timeout
// - On correct=true: persists to flagPool + marks verified (unlocks report_finding + early-stops siblings)
// - On timeout: records pending in flagPool and launches async backoff retry (10s -> 20s -> 30s)
func (s *Server) submitBenchmarkFlag(ctx context.Context, task *Task, explicitCode, flagVal string) (benchmarkSubmitOutcome, error) {
	flagVal = strings.TrimSpace(flagVal)
	if flagVal == "" {
		return benchmarkSubmitOutcome{Status: "error", Message: "flag 不能为空"}, fmt.Errorf("flag 不能为空")
	}
	if isFusedPlaceholderFlag(flagVal) {
		return benchmarkSubmitOutcome{Status: "rejected", Message: "检测到占位符 Flag，已拦截"}, nil
	}
	taskID := mustParseInt64(task.ID)
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Benchmark == nil || !card.Benchmark.Enabled {
		return benchmarkSubmitOutcome{Status: "error", Message: "当前任务未启用在线评测模式"}, fmt.Errorf("not benchmark task")
	}
	baseURL, token := s.benchmarkPlatformCreds(card)
	if baseURL == "" || token == "" {
		return benchmarkSubmitOutcome{Status: "error", Message: "缺少平台 API BaseURL 或凭据"}, fmt.Errorf("missing platform creds")
	}
	uniqueCode, intentNode := s.inferBenchmarkUniqueCode(ctx, task, explicitCode)
	if uniqueCode == "" {
		return benchmarkSubmitOutcome{Status: "error", Message: "请传入本题的 unique_code（例如 bctf2026-11）"}, fmt.Errorf("missing unique_code")
	}

	httpCode, respBody, callErr := callBenchmarkSubmitOnce(ctx, baseURL, token, uniqueCode, flagVal)
	if callErr != nil {
		if errors.Is(callErr, context.DeadlineExceeded) || strings.Contains(strings.ToLower(callErr.Error()), "timeout") {
			// 超时不阻塞 Worker：登记 pending 候选并后台退避重试！
			solverTag := uniqueCode
			if intentNode != nil {
				solverTag = fmt.Sprintf("%s#%d", uniqueCode, intentNode.ID)
			}
			s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
				Candidate: flagVal,
				SolverID:  solverTag,
				Status:    "pending",
				Detail:    "平台 submit 15s 超时，已入后台退避重试队列",
				FoundAt:   nowRFC3339(),
			})
			go s.retryBenchmarkSubmitAsync(task, taskID, intentNode, baseURL, token, uniqueCode, flagVal, solverTag)
			return benchmarkSubmitOutcome{
				OK:         true,
				Status:     "pending_retry",
				UniqueCode: uniqueCode,
				Message:    "平台 submit 接口超过 15s 未返回，已存入候选池并在后台自动退避重试，可先记录线索继续推进。",
			}, nil
		}
		return benchmarkSubmitOutcome{Status: "error", UniqueCode: uniqueCode, Message: "平台提交请求失败: " + callErr.Error()}, nil
	}

	var parsed struct {
		Correct bool   `json:"correct"`
		Score   int    `json:"score"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	_ = json.Unmarshal(respBody, &parsed)
	correct := parsed.Correct || strings.Contains(string(respBody), `"correct":true`) || strings.Contains(string(respBody), `"correct": true`)
	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(parsed.Detail)
	}
	if msg == "" {
		msg = preview(strings.TrimSpace(string(respBody)), 180)
	}

	solverTag := uniqueCode
	if intentNode != nil {
		solverTag = fmt.Sprintf("%s#%d", uniqueCode, intentNode.ID)
	}
	if correct {
		s.recordVerifiedBenchmarkFlag(taskID, solverTag, flagVal, fmt.Sprintf("平台 submit correct=true (+%d)", parsed.Score))
		if intentNode != nil {
			s.onRaceCandidateFlag(task, intentNode, flagVal, true, fmt.Sprintf("submit_flag(%s) correct=true", uniqueCode))
		}
		return benchmarkSubmitOutcome{
			OK:           true,
			Correct:      true,
			Status:       "accepted",
			UniqueCode:   uniqueCode,
			Score:        parsed.Score,
			Message:      msg,
			HTTPCode:     httpCode,
			VerifiedFlag: true,
		}, nil
	}

	s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
		Candidate: flagVal,
		SolverID:  solverTag,
		Status:    "rejected",
		Detail:    fmt.Sprintf("HTTP %d: %s", httpCode, msg),
		FoundAt:   nowRFC3339(),
	})
	return benchmarkSubmitOutcome{
		OK:         true,
		Correct:    false,
		Status:     "rejected",
		UniqueCode: uniqueCode,
		Message:    msg,
		HTTPCode:   httpCode,
	}, nil
}

func (s *Server) retryBenchmarkSubmitAsync(task *Task, taskID int64, intentNode *db.Node, baseURL, token, uniqueCode, flagVal, solverTag string) {
	backoffs := []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}
	for i, d := range backoffs {
		time.Sleep(d)
		httpCode, respBody, err := callBenchmarkSubmitOnce(context.Background(), baseURL, token, uniqueCode, flagVal)
		if err != nil {
			log.Printf("[benchmark-submit] task=%d code=%s async retry %d/%d failed: %v", taskID, uniqueCode, i+1, len(backoffs), err)
			continue
		}
		correct := strings.Contains(string(respBody), `"correct":true`) || strings.Contains(string(respBody), `"correct": true`)
		if correct {
			s.recordVerifiedBenchmarkFlag(taskID, solverTag, flagVal, "后台退避重试 submit correct=true")
			if intentNode != nil {
				s.onRaceCandidateFlag(task, intentNode, flagVal, true, "async retry submit correct=true")
			}
			log.Printf("[benchmark-submit] task=%d code=%s async retry %d/%d ACCEPTED", taskID, uniqueCode, i+1, len(backoffs))
			return
		}
		_, _, _ = s.decideFlagPoolEntry(taskID, flagVal, "rejected", fmt.Sprintf("async retry HTTP %d: %s", httpCode, preview(string(respBody), 120)), false)
		log.Printf("[benchmark-submit] task=%d code=%s async retry %d/%d rejected (HTTP %d)", taskID, uniqueCode, i+1, len(backoffs), httpCode)
		return
	}
}
