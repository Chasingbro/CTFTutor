package server

import (
	"os"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/engine"
)

func TestFlagPool_GlobalFileMultiFlagAndSingleFlagRefresh(t *testing.T) {
	dir := t.TempDir()
	s := &Server{m: &Manager{dir: dir}}
	const taskID int64 = 9001

	// 1. 多 Flag 模式（指定目标数量 2）
	pol := engine.FlagPolicy{Mode: engine.FlagModeMulti, ExpectedCount: 2, PostCandidateWindowSec: 60}
	st := s.updateFlagPoolPolicy(taskID, pol)
	if st.FlagMode != engine.FlagModeMulti || st.ExpectedFlagCount != 2 {
		t.Fatalf("unexpected policy: %+v", st)
	}

	added, st := s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
		Candidate: "flag{part_one}",
		BranchID:  "b1",
		SolverID:  "builtin-web",
		Status:    "pending",
	})
	if !added || len(st.Candidates) != 1 {
		t.Fatalf("expected candidate added, got added=%v len=%d", added, len(st.Candidates))
	}

	// 全局 Agent 可读文件存在且包含候选内容
	raw, err := os.ReadFile(s.flagPoolPath(taskID))
	if err != nil {
		t.Fatalf("flag_candidates.json not readable: %v", err)
	}
	if !strings.Contains(string(raw), "flag{part_one}") {
		t.Fatalf("flag_candidates.json missing candidate: %s", string(raw))
	}

	// 验证第 1 枚通过并刷新窗口（未达 2/2，应继续）
	gov := engine.NewBudgetGovernor(engine.DefaultBudgetPolicy(), nil, nil)
	gov.RecordToolCall()
	gov.RecordToolCall()
	race := &activeEngineRace{
		runID:         "race-test",
		taskID:        taskID,
		running:       true,
		flagPolicy:    pol,
		flagPoolPath:  st.PoolPath,
		branches:      map[string]*engineBranchView{"b1": {BranchID: "b1", SolverID: "builtin-web", Status: "running"}},
		branchGovs:    map[string]*engine.BudgetGovernor{"b1": gov},
		branchSteers:  map[string]func(string){},
		candidateIdx:  map[string]*engineFlagCandidate{},
		rejectedFlags: map[string]bool{},
	}
	race.addFlagCandidate("b1", "builtin-web", "flag{part_one}", "found 1")
	race.addFlagCandidate("b1", "builtin-web", "flag{part_two}", "found 2")

	_, _, _, reached1, steer1, ok := race.decideFlag("flag{part_one}", "accept_continue", "")
	if !ok || reached1 {
		t.Fatalf("1/2 multi-flag should not stop yet: ok=%v reached=%v", ok, reached1)
	}
	if !strings.Contains(steer1, "1/2") {
		t.Fatalf("expected steer message with progress 1/2, got %q", steer1)
	}
	if gov.Snapshot().ToolCalls != 0 || gov.Snapshot().WindowRefreshCount != 1 {
		t.Fatalf("expected budget window refreshed, got %+v", gov.Snapshot())
	}

	// 验证第 2 枚通过：达到 2/2，应自动收敛停止
	_, _, _, reached2, _, ok := race.decideFlag("flag{part_two}", "accept_continue", "")
	if !ok || !reached2 {
		t.Fatalf("2/2 multi-flag should reach target: ok=%v reached=%v", ok, reached2)
	}

	// 2. 单 Flag 模式：模拟缓冲窗超时 awaitingVerification=true，人工打回后刷新窗口并触发续跑
	singleRace := &activeEngineRace{
		runID:                "race-single",
		taskID:               taskID,
		running:              false,
		awaitingVerification: true,
		flagPolicy:           engine.DefaultFlagPolicy(),
		branches:             map[string]*engineBranchView{},
		branchGovs:           map[string]*engine.BudgetGovernor{},
		branchSteers:         map[string]func(string){},
		candidateIdx:         map[string]*engineFlagCandidate{},
		rejectedFlags:        map[string]bool{},
	}
	singleRace.addFlagCandidate("b1", "builtin-web", "flag{false_positive}", "guess")
	entry, _, shouldRelaunch, reached, steerRej, ok := singleRace.decideFlag("flag{false_positive}", "reject_continue", "平台提示格式错误")
	if !ok || reached || !shouldRelaunch {
		t.Fatalf("single-flag reject after timeout should trigger relaunch: ok=%v reached=%v relaunch=%v", ok, reached, shouldRelaunch)
	}
	if entry.Status != "rejected" || entry.Feedback != "平台提示格式错误" || !strings.Contains(steerRej, "平台提示格式错误") {
		t.Fatalf("unexpected reject result: entry=%+v steer=%q", entry, steerRej)
	}
	if !singleRace.isRejected("flag{false_positive}") {
		t.Fatal("expected rejected flag to be excluded from future duplicates")
	}
}
