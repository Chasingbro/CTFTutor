package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// M1 验收 1：脱敏清洗剥离 flag 字面量、私网 IP:port、URL 凭据与显式秘钥，同时保留通用技术词。
func TestSanitizeKBTextRedactsSecretsPreservesTechTerms(t *testing.T) {
	in := "Use token and password auth against http://admin:pass123@10.0.0.5:8080/api " +
		"with 192.168.1.9:9000 BENCHMARK_TOKEN=abc123456789 sk-abcdefghijklmnop1234 " +
		"recovered flag{real_secret_flag} and CVE-2023-1234."
	got := SanitizeKBText(in)
	for _, forbidden := range []string{"flag{real_secret_flag}", "admin:pass123@", "10.0.0.5:8080", "192.168.1.9:9000", "abc123456789", "sk-abcdefghijklmnop1234"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("sanitizer leaked %q in %q", forbidden, got)
		}
	}
	for _, keep := range []string{"token", "password", "CVE-2023-1234", "[REDACTED_FLAG]", "[REDACTED_ADDR]", "[REDACTED_CRED]", "[REDACTED_SECRET]"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("sanitizer lost %q in %q", keep, got)
		}
	}
}

// M1 验收 2：双源检索（playbook + 内存倒排 JSONL 语料）同时命中并标注来源，并发安全。
func TestSearchLocalKBMultiToolDualSourceAndRace(t *testing.T) {
	skillsDir := t.TempDir()
	pwnDir := filepath.Join(skillsDir, "pwn-heap")
	if err := os.MkdirAll(pwnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pwnDir, "SKILL.md"), []byte("# Heap Tcache\nUse tcache poisoning to overwrite free_hook.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	corpusPath := filepath.Join(t.TempDir(), "corpus.jsonl")
	entries := []KBCorpusEntry{
		{ID: "k1", Kind: "technique", Category: "pwn", Name: "tcache poisoning（tcache 投毒）", Content: "glibc 2.27+ tcache poisoning 与堆题原语识别"},
		{ID: "k2", Kind: "heuristic", Category: "rev", Name: "CVE-2023-4863 WebP 堆溢出", Content: "WebP Huffman 表构建时触发 heap buffer overflow"},
	}
	var raw bytes.Buffer
	for _, e := range entries {
		b, _ := json.Marshal(e)
		raw.Write(b)
		raw.WriteByte('\n')
	}
	if err := os.WriteFile(corpusPath, raw.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	tl, cnt := kbToolForSources(skillsDir, corpusPath)
	if tl == nil || cnt != 2 {
		t.Fatalf("expected multi-source kb tool with 2 corpus entries, got tl=%v cnt=%d", tl, cnt)
	}

	// 并发检索测试（-race 覆盖）+ 验证双源标注。
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := tl.Call(context.Background(), json.RawMessage(`{"query":"tcache poisoning","limit":6}`), nil)
			if err != nil {
				t.Errorf("Call: %v", err)
				return
			}
			out := flatten(t, res)
			if !strings.Contains(out, "[playbook |") || !strings.Contains(out, "[kb | pwn/technique |") {
				t.Errorf("expected both playbook and kb sources, got: %s", out)
			}
		}()
	}
	wg.Wait()

	// 验证 CVE 编号精确高权召回。
	resCVE, err := tl.Call(context.Background(), json.RawMessage(`{"query":"CVE-2023-4863","limit":4}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(flatten(t, resCVE), "CVE-2023-4863") {
		t.Fatalf("expected CVE hit, got: %s", flatten(t, resCVE))
	}
}

// M2 验收 1：4 种首轮排序策略按预期生效，CG-50 同难度时保持原序。
func TestSolverSupervisorStrategyOrdering(t *testing.T) {
	ch := newParallelFakeChannel(nil)
	mixed := []solver.ChallengeStatus{
		{UniqueCode: "c-hard", Difficulty: "3", TotalScore: 300},
		{UniqueCode: "c-easy", Difficulty: "1", TotalScore: 200},
		{UniqueCode: "c-med", Difficulty: "2", TotalScore: 100},
	}

	check := func(order string, input []solver.ChallengeStatus, want []string) {
		t.Helper()
		sup, err := NewSolverSupervisor(SolverSupervisorConfig{
			Channel:       ch,
			Provider:      textProvider{text: "ok"},
			StrategyOrder: order,
		})
		if err != nil {
			t.Fatal(err)
		}
		got := sup.sortForFirstRound(input)
		for i, w := range want {
			if got[i].UniqueCode != w {
				t.Fatalf("order=%s pos=%d got=%s want=%s (all=%v)", order, i, got[i].UniqueCode, w, got)
			}
		}
	}

	check(StrategyOrderDefault, mixed, []string{"c-hard", "c-easy", "c-med"})
	check(StrategyOrderEasyFirst, mixed, []string{"c-easy", "c-med", "c-hard"})
	check(StrategyOrderHardFirst, mixed, []string{"c-hard", "c-med", "c-easy"})
	// score_ratio: easy=200/1=200, hard=300/3=100, med=100/2=50
	check(StrategyOrderScoreRatio, mixed, []string{"c-easy", "c-hard", "c-med"})

	// CG-50 全员 level=3 同分值 → 保持原序。
	uniform := []solver.ChallengeStatus{
		{UniqueCode: "cg-1", Difficulty: "3", TotalScore: 1000},
		{UniqueCode: "cg-2", Difficulty: "3", TotalScore: 1000},
		{UniqueCode: "cg-3", Difficulty: "3", TotalScore: 1000},
	}
	check(StrategyOrderEasyFirst, uniform, []string{"cg-1", "cg-2", "cg-3"})
}

// M2 验收 2：解题姿态提示词（scout_first / poc_first）正确注入系统提示词。
func TestSolverSupervisorStrategyPosturePrompt(t *testing.T) {
	for _, tc := range []struct {
		posture string
		want    string
	}{
		{StrategyPostureScoutFirst, "Solving posture (scout_first)"},
		{StrategyPosturePoCFirst, "Solving posture (poc_first)"},
	} {
		t.Run(tc.posture, func(t *testing.T) {
			ch := newParallelFakeChannel([]solver.ChallengeStatus{{UniqueCode: "c-1"}})
			var gotSys string
			prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
				gotSys = strings.Join(req.System, "\n")
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("flag{ok}")}}, llm.Usage{}, nil
			}}
			sup, err := NewSolverSupervisor(SolverSupervisorConfig{
				Channel:         ch,
				Provider:        prov,
				WorkDir:         t.TempDir(),
				PollInterval:    time.Millisecond,
				SubmitInterval:  time.Millisecond,
				StrategyPosture: tc.posture,
				Concurrency:     1,
				Budget:          time.Hour,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sup.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !strings.Contains(gotSys, tc.want) {
				t.Fatalf("system prompt missing %q:\n%s", tc.want, gotSys)
			}
		})
	}
}

// M3 档 2 验收：二轮高价值题（Tier 3）触发 2 路异构赛马：
// ① 只 Start/Close 1 次（共享题目环境）；
// ② 两路分叉各自独立 WorkingDir 互不覆盖且结束后清理；
// ③ Fork 1 解出后立即 cancel Fork 2（First-Win）；
// ④ 共用同一 SubmissionBudget。
func TestSolverSupervisorSecondRoundRaceForksFirstWin(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{{UniqueCode: "c-race"}})
	ch.submitHook = func(code, flag string) (solver.ArenaSubmitResult, error) {
		if flag == "poc-win-fork1" {
			return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
		}
		return solver.ArenaSubmitResult{StatusCode: 200, Correct: false, Message: "vul_exit_code=0"}, nil
	}

	workRoot := t.TempDir()
	var fork2Canceled atomic.Bool
	var round2ForksSeen atomic.Int32
	var mu sync.Mutex
	var round int

	prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		sys := strings.Join(req.System, "\n")
		// 首轮：提交一个被拒的 PoC（触发 Tier 3），不解出。
		if !strings.Contains(sys, "Race fork") {
			mu.Lock()
			round++
			r := round
			mu.Unlock()
			if r == 1 {
				args, _ := json.Marshal(map[string]any{"flag": "poc-r1-miss"})
				return llm.Message{
					Role:    llm.RoleAssistant,
					Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "r1", Name: "submit_flag", Input: args}},
				}, llm.Usage{InputTokens: 10}, nil
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("r1 summary")}}, llm.Usage{InputTokens: 10}, nil
		}

		// 二轮赛马分叉：
		round2ForksSeen.Add(1)
		if strings.Contains(sys, "Race fork 1") {
			// Fork 1 先写同名文件验证隔离，随后提交正确 PoC 获胜。
			if len(req.Messages) <= 2 {
				args, _ := json.Marshal(map[string]any{"file_path": "poc.bin", "content": "fork1"})
				return llm.Message{
					Role:    llm.RoleAssistant,
					Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "f1w", Name: "Write", Input: args}},
				}, llm.Usage{InputTokens: 10}, nil
			}
			args, _ := json.Marshal(map[string]any{"flag": "poc-win-fork1"})
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "f1s", Name: "submit_flag", Input: args}},
			}, llm.Usage{InputTokens: 10}, nil
		}
		// Fork 2 等待被 First-Win 取消。
		select {
		case <-ctx.Done():
			fork2Canceled.Store(true)
			return llm.Message{}, llm.Usage{}, ctx.Err()
		case <-time.After(2 * time.Second):
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("fork2 timeout")}}, llm.Usage{}, nil
		}
	}}

	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              prov,
		Log:                   log.New(&buf, "arena-solver ", 0),
		WorkDir:               workRoot,
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		Concurrency:           1,
		RaceForks:             2,
		ChallengeSoftDeadline: time.Minute,
		SweepSoftDeadline:     2 * time.Minute,
		Budget:                time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 首轮 1 次 + 二轮共享环境 1 次 = 总计 Start 2 次、Close 2 次（不是 3 次）。
	if len(ch.startedOrder) != 2 || len(ch.closed) != 2 {
		t.Fatalf("expected exactly 2 Start/Close (1 per round, shared across forks), started=%v closed=%v", ch.startedOrder, ch.closed)
	}
	if !fork2Canceled.Load() {
		t.Fatalf("expected Fork 2 to be canceled immediately on Fork 1 win; logs=%s", buf.String())
	}
	if !strings.Contains(buf.String(), "event=race.started") || !strings.Contains(buf.String(), "event=race.won") {
		t.Fatalf("expected race.started and race.won logs: %s", buf.String())
	}
	entries, err := os.ReadDir(workRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected all fork workdirs cleaned up, remaining=%v err=%v", entries, err)
	}
}
