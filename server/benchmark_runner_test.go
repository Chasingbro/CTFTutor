package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

func TestBenchmarkRunner_PreflightAndPromptInjection(t *testing.T) {
	s, doOwner := newCTFTestServer(t)

	// 1. 本地 mock TSecBench 预检服务（先返回 ok，后切 down 测试阻断）。
	var healthy atomic.Bool
	healthy.Store(true)
	preflightSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if healthy.Load() {
			_, _ = w.Write([]byte(`{"client_ip":"10.0.0.1","status":"ok","time":"2026-12-08 14:00:00"}`))
		} else {
			_, _ = w.Write([]byte(`{"status":"down"}`))
		}
	}))
	defer preflightSrv.Close()

	// 2. 预置测试主密钥，创建 prompt 模式的 TSecBench 适配器与加密平台账号。
	seedPlatformKey(t, s)
	adKey := fmt.Sprintf("tsecbench-test-%d", time.Now().UnixNano()%1_000_000)
	adapterSpec := fmt.Sprintf(`{
		"spec_version": 1,
		"key": %q,
		"label": "TSecBench 本地实测",
		"provenance": "custom",
		"integration_mode": "prompt",
		"auth": {
			"mode": "custom-header",
			"header": "BENCHMARK_TOKEN",
			"credential_fields": [
				{"name": "BENCHMARK_TOKEN", "label": "Benchmark Token", "secret": true},
				{"name": "BENCHMARK_BASE_URL", "label": "Base URL", "secret": false}
			]
		},
		"prompt": {
			"system_template": "你正在执行 TSecBench 评测，请调用 GET /openapi/v1/challenges 获取题目并提交 flag。",
			"workflow_steps": ["校验 VPN 预检", "拉取题目列表并启动容器", "提交 flag 并关闭容器"],
			"env_vars": [
				{"name": "BENCHMARK_TOKEN", "label": "Benchmark Token", "secret": true},
				{"name": "BENCHMARK_BASE_URL", "label": "Base URL", "secret": false}
			],
			"submit_instruction": "获取 flag 后立即调用 /openapi/v1/challenges/submit"
		},
		"capabilities": {},
		"unsupported": [],
		"limits": {"min_interval_ms": 500, "max_page_size": 100}
	}`, adKey)
	adID, err := s.m.pg.CreatePlatformAdapter(adKey, "TSecBench 本地实测", "custom", "custom", []byte(adapterSpec), 1)
	if err != nil {
		t.Fatalf("create adapter: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, adID) })
	const secretToken = "tsec-secret-token-xyz-999"
	box, err := s.platformBox()
	if err != nil {
		t.Fatalf("platformBox: %v", err)
	}
	credsJSON, _ := json.Marshal(map[string]string{"BENCHMARK_TOKEN": secretToken})
	enc, err := box.Encrypt(string(credsJSON))
	if err != nil {
		t.Fatalf("encrypt creds: %v", err)
	}
	acctID, err := s.m.pg.CreatePlatformAccount("TSecBench 测试账号", "pat", enc, "", "http://127.0.0.1:18080", adID, 1)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	// 3. 通过任务卡片写入 Benchmark 配置。
	taskIDStr := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{
			Category: "web",
			Benchmark: &db.BenchmarkEvalConfig{
				Enabled:             true,
				AdapterID:           adID,
				AccountID:           acctID,
				PreflightURL:        preflightSrv.URL,
				TimeLimitMinutes:    90,
				MaxActiveChallenges: 3,
				AutoSubmit:          true,
			},
		},
	})
	taskID := mustParseInt64(taskIDStr)
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatalf("TaskChallengeMeta: %v", err)
	}

	// 4. 预检通过：应返回完整提示词块，且绝不包含明文 secretToken。
	promptBlock, err := s.PrepareBenchmarkContext(context.Background(), taskID, card)
	if err != nil {
		t.Fatalf("PrepareBenchmarkContext healthy failed: %v", err)
	}
	if !strings.Contains(promptBlock, "GET /openapi/v1/challenges") || !strings.Contains(promptBlock, "90 分钟") {
		t.Fatalf("promptBlock missing expected content:\n%s", promptBlock)
	}
	if strings.Contains(promptBlock, secretToken) {
		t.Fatalf("SECURITY VIOLATION: secret token leaked into promptBlock!")
	}

	// 5. Bash 环境变量注入：应包含解密后的 BENCHMARK_TOKEN 与 BENCHMARK_BASE_URL。
	envs := s.benchmarkTaskEnv(taskID)
	joinedEnv := strings.Join(envs, "\n")
	if !strings.Contains(joinedEnv, "BENCHMARK_TOKEN="+secretToken) {
		t.Fatalf("BENCHMARK_TOKEN missing from worker env: %v", envs)
	}
	if !strings.Contains(joinedEnv, "BENCHMARK_BASE_URL=http://127.0.0.1:18080") {
		t.Fatalf("BENCHMARK_BASE_URL missing from worker env: %v", envs)
	}

	// 6. 预检不通过：应直接阻断启动。
	healthy.Store(false)
	if _, err := s.PrepareBenchmarkContext(context.Background(), taskID, card); err == nil {
		t.Fatalf("expected preflight failure when status=down")
	}

	// 7. 无人评测模式禁止在赛马接口里传外接 CLI（connection_ids）。
	healthy.Store(true)
	code, out := doOwner("POST", "/api/tasks/"+taskIDStr+"/engine/race", map[string]any{
		"connection_ids": []int64{1},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting external CLI in benchmark mode, got %d %v", code, out)
	}
}
