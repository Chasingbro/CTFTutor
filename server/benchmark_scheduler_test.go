package server

import (
	"testing"
	"time"
)

func TestParseBenchmarkIntentMetaAndBudgets(t *testing.T) {
	cases := []struct {
		payload  string
		wantCode string
		wantDiff string
		wantTurn int
		wantDur  time.Duration
	}{
		{`{"summary":"解决 TSecBench 题目 c-06（easy 100 分）"}`, "c-06", "easy", 20, 5 * time.Minute},
		{`{"summary":"解决 f1-05（hard 500，TCP 行协议）"}`, "f1-05", "hard", 40, 12 * time.Minute},
		{`{"summary":"解决 d-02 AWS Lambda（medium 200 分）"}`, "d-02", "medium", 30, 8 * time.Minute},
		{`{"summary":"常规无题号意图"}`, "", "medium", 30, 8 * time.Minute},
	}
	for _, tc := range cases {
		m := parseBenchmarkIntentMeta([]byte(tc.payload))
		if m.UniqueCode != tc.wantCode || m.Difficulty != tc.wantDiff {
			t.Fatalf("parseBenchmarkIntentMeta(%s) = %+v, want code=%q diff=%q", tc.payload, m, tc.wantCode, tc.wantDiff)
		}
		b := benchmarkBudgetForDifficulty(m.Difficulty)
		if b.MaxTurns != tc.wantTurn || b.MaxDuration != tc.wantDur {
			t.Fatalf("budget(%s) = %+v, want turns=%d dur=%v", m.Difficulty, b, tc.wantTurn, tc.wantDur)
		}
	}
}
