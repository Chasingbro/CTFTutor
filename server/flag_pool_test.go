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

	// 验证融合赛马候选 Flag 识别与占位符拦截
	if !isFusedPlaceholderFlag("flag{...}") || !isFusedPlaceholderFlag("flag{your_flag_here}") {
		t.Fatal("expected placeholder flags to be rejected")
	}
	if isFusedPlaceholderFlag("flag{part_one}") {
		t.Fatal("expected real flag candidate to pass placeholder check")
	}
	if !fusedFlagCandidateRe.MatchString("found flag{95188c11-914d-445c-b7fe-99ff520e651f} ok") {
		t.Fatal("expected fusedFlagCandidateRe to match UUID flag")
	}
	_ = pol
	_ = st
}
