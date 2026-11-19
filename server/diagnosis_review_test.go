package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/coach"
	"github.com/Chasingbro/ctftutor/db"
)

func TestDiagnosisReviewRejectsClassified(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	code, out := do("POST", "/api/tasks/"+taskID+"/diagnosis/review", map[string]any{})
	if code != 409 || out["error"] == nil {
		t.Fatalf("classified diagnosis must not call LLM: code=%d out=%v", code, out)
	}
}

func TestParseDiagnosisReview(t *testing.T) {
	trace := []coach.Activity{
		{Seq: 11, Tool: "bash"},
		{Seq: 12, Tool: "curl", IsError: true},
	}
	cases := []struct {
		name     string
		raw      string
		wantErr  bool
		wantType coach.BottleneckType
		wantSeq  int64
	}{
		{name: "valid T", raw: `{"type":"T","advice":"先确认题型是否判断错","citation_seq":11}`, wantType: coach.TypeT, wantSeq: 11},
		{name: "valid K lower trim", raw: `{"type":" k ","advice":"补知识节点材料","citation_seq":12}`, wantType: coach.TypeK, wantSeq: 12},
		{name: "unknown type letter", raw: `{"type":"Z","advice":"x","citation_seq":11}`, wantErr: true},
		{name: "unknown sentinel", raw: `{"type":"unknown","advice":"x","citation_seq":11}`, wantErr: true},
		{name: "citation not in trace", raw: `{"type":"R","advice":"画链路图","citation_seq":99}`, wantErr: true},
		{name: "empty advice", raw: `{"type":"R","advice":"  ","citation_seq":11}`, wantErr: true},
		{name: "advice too long", raw: fmt.Sprintf(`{"type":"R","advice":%q,"citation_seq":11}`, strings.Repeat("字", 201)), wantErr: true},
		{name: "flag leak", raw: `{"type":"R","advice":"直接提交 flag{abc}","citation_seq":11}`, wantErr: true},
		{name: "markdown fence", raw: "```json\n{\"type\":\"R\",\"advice\":\"画链路\",\"citation_seq\":11}\n```", wantErr: true},
		{name: "prose", raw: "我觉得是推理断裂", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDiagnosisReview(tc.raw, trace)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Type != tc.wantType || len(got.Evidence) != 1 || got.Evidence[0].Seq != tc.wantSeq {
				t.Fatalf("unexpected diagnosis: %+v", got)
			}
			if got.Label != tc.wantType.Label() {
				t.Fatalf("label = %q, want %q", got.Label, tc.wantType.Label())
			}
		})
	}
}
