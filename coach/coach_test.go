package coach

import (
	"testing"
	"time"
)

func act(seq int64, tool string, isErr bool, input, detail string) Activity {
	return Activity{Seq: seq, Tool: tool, IsError: isErr, Input: input, Detail: detail}
}

// 压根没看题 → T。
func TestClassifyTypeT(t *testing.T) {
	trace := []Activity{
		act(1, "bash", false, "ls /tmp", ""),
		act(2, "http", false, "GET /", ""),
	}
	d := Classify(trace, Card{Checkpoints: []string{"c1", "c2"}})
	if d.Type != TypeT {
		t.Fatalf("got %v, want T (%+v)", d.Type, d)
	}
	if len(d.Evidence) == 0 || d.Evidence[0].Seq != 1 {
		t.Fatalf("evidence must cite a trace line: %+v", d.Evidence)
	}
}

// 同类命令连续 3 次参数错 → K。
func TestClassifyTypeK(t *testing.T) {
	trace := []Activity{
		act(1, "bash", false, "cat chall.zip", ""),
		act(2, "bash", true, "unzip chall.zip", "syntax error near unexpected token"),
		act(3, "bash", true, "unzip -O chall.zip", "invalid option"),
		act(4, "bash", true, "unzip --x chall.zip", "unknown flag"),
	}
	d := Classify(trace, Card{MaterialTouched: true, Checkpoints: []string{"c1", "c2", "c3"}})
	if d.Type != TypeK {
		t.Fatalf("got %v, want K (%+v)", d.Type, d)
	}
}

// 构造「顺序错乱」轨迹 → R 而非 X（验收项）。
func TestClassifyTypeROutOfOrder(t *testing.T) {
	trace := []Activity{
		act(1, "bash", false, "cat app.zip", ""),
		act(2, "bash", true, "python solve.py", "traceback: path not found"),
		act(3, "bash", false, "curl http://web1/flag", ""),
	}
	d := Classify(trace, Card{
		MaterialTouched: true,
		Checkpoints:     []string{"c1", "c2", "c3"},
		HitOrder:        []string{"c1", "c3", "c2"}, // c3 先于 c2 命中
	})
	if d.Type != TypeR {
		t.Fatalf("got %v, want R (%+v)", d.Type, d)
	}
}

// 只差最后一步 + 语法错 → X。
func TestClassifyTypeX(t *testing.T) {
	trace := []Activity{
		act(1, "bash", false, "cat app.zip", ""),
		act(2, "bash", false, "unzip app.zip", ""),
		act(3, "bash", true, "python3 ./solve.py", "SyntaxError: invalid syntax"),
	}
	d := Classify(trace, Card{
		MaterialTouched: true,
		Checkpoints:     []string{"c1", "c2", "c3"},
		HitOrder:        []string{"c1", "c2"},
	})
	if d.Type != TypeX {
		t.Fatalf("got %v, want X (%+v)", d.Type, d)
	}
}

// 顺序正确、又不是最后一步时不应误判为 R 或 X。
func TestClassifyUnknownFallback(t *testing.T) {
	trace := []Activity{act(1, "bash", false, "cat a.zip", "")}
	d := Classify(trace, Card{
		MaterialTouched: true,
		Checkpoints:     []string{"c1", "c2", "c3"},
		HitOrder:        []string{"c1"},
	})
	if d.Type != TypeUnknown {
		t.Fatalf("got %v, want unknown", d.Type)
	}
	if d.Evidence[0].Seq == 0 {
		t.Fatal("unknown must still cite a trace line")
	}
}

func TestTouchedMaterial(t *testing.T) {
	trace := []Activity{act(1, "bash", false, "cat data/files/3/chall.bin", "")}
	if !TouchedMaterial(trace, []string{"data/files/3/chall.bin"}) {
		t.Fatal("should detect material touch")
	}
	if TouchedMaterial(trace, []string{"data/files/4/other.bin"}) {
		t.Fatal("must not match a different path")
	}
}

// SM-2：答对间隔按 EF 推进、EF 上升；答错间隔归 1、EF 下降。
func TestSM2Progress(t *testing.T) {
	today := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	s := NewReviewState(today)
	s = UpdateReview(s, true, today.AddDate(0, 0, 1))
	// 1 × 2.5 = 2.5，half-up 取整为 3 天。
	if s.IntervalDays != 3 {
		t.Fatalf("interval = %d, want 3", s.IntervalDays)
	}
	if s.EF <= 2.5 {
		t.Fatalf("EF should increase: %v", s.EF)
	}
	s = UpdateReview(s, false, today)
	if s.IntervalDays != 1 || s.EF >= 2.6 {
		t.Fatalf("wrong answer must reset: %+v", s)
	}
	// 间隔上限 60 天。
	long := ReviewState{EF: 3.0, IntervalDays: 60}
	long = UpdateReview(long, true, today)
	if long.IntervalDays != 60 {
		t.Fatalf("interval cap = %d", long.IntervalDays)
	}
}

func TestIsDue(t *testing.T) {
	now := time.Now()
	if !IsDue(ReviewState{DueAt: now.Add(-time.Hour)}, now) {
		t.Fatal("past due should be due")
	}
	if IsDue(ReviewState{DueAt: now.Add(time.Hour)}, now) {
		t.Fatal("future should not be due")
	}
}

// D6：排除刚做过的题，优先同节点不同题目；没得选才退化重做。
func TestRecommendExcludesJustDone(t *testing.T) {
	got, reason, ok := Recommend(RecommendInput{
		NodeID: "ssrf-internal",
		Candidates: []MaterialRef{
			{Kind: "challenge", Ref: "web-ssrf-01"},
			{Kind: "challenge", Ref: "web-ssrf-02"},
		},
		JustDone: []string{"web-ssrf-01"},
	})
	if !ok || got.Ref != "web-ssrf-02" {
		t.Fatalf("should skip just-done challenge: %+v (%s)", got, reason)
	}

	// 参考文档排在 challenge 之后。
	doc, _, ok := Recommend(RecommendInput{
		NodeID:     "x",
		Candidates: []MaterialRef{{Kind: "doc", Ref: "guide.md"}, {Kind: "challenge", Ref: "c2"}},
	})
	if !ok || doc.Kind != "challenge" {
		t.Fatalf("challenge should win over doc: %+v", doc)
	}

	// 没有其它题时退化重做原题并要求零提示。
	again, reason, ok := Recommend(RecommendInput{
		NodeID:     "x",
		Candidates: []MaterialRef{{Kind: "challenge", Ref: "only-one"}},
		JustDone:   []string{"only-one"},
	})
	if !ok || again.Ref != "only-one" || again.Note != "重做原题，要求零提示" {
		t.Fatalf("fallback: %+v (%s)", again, reason)
	}

	// 什么都没有 → 明确失败，不编造。
	if _, _, ok := Recommend(RecommendInput{NodeID: "empty"}); ok {
		t.Fatal("empty node must not produce a pick")
	}
}
