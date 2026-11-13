package db

import (
	"strings"
	"testing"
)

func TestValidateKBPackReport(t *testing.T) {
	errs := ValidateKBPackReport(KBPackReport{Plan: []string{"only plan"}}, 3)
	joined := strings.Join(errs, " ")
	if !strings.Contains(joined, "goal") || !strings.Contains(joined, "conclusion") {
		t.Fatalf("missing required report errors: %v", errs)
	}

	ok := NormalizeKBPackReport(KBPackReport{
		Goal:       " 拿到 flag ",
		Plan:       []string{" 侦察 ", ""},
		Conclusion: " 完成 ",
		Decisions: []KBPackDecision{
			{StepNo: 1, Signal: " 回显 ", Judgement: " 注入 ", Choice: " UNION "},
		},
	})
	if ok.Goal != "拿到 flag" || len(ok.Plan) != 1 || ok.Decisions[0].Choice != "UNION" {
		t.Fatalf("normalize failed: %+v", ok)
	}
	if errs := ValidateKBPackReport(ok, 1); len(errs) != 0 {
		t.Fatalf("valid report rejected: %v", errs)
	}
	if warns := KBPackReportWarnings(ok, 1); len(warns) == 0 {
		t.Fatal("expected plan length warning")
	}
}

func TestNormalizeKBLogFindings(t *testing.T) {
	got := NormalizeKBLogFindings([]KBLogFinding{
		{Line: "  ", Meaning: "  "},
		{Line: "SQL error", Meaning: " 注入点 "},
	})
	if len(got) != 1 || got[0].Line != "SQL error" || got[0].Meaning != "注入点" {
		t.Fatalf("unexpected findings: %+v", got)
	}

	overall := NormalizeKBLogFindings([]KBLogFinding{{Line: "  ", Meaning: " 整体无报错 "}})
	if len(overall) != 1 || overall[0].Line != "" || overall[0].Meaning != "整体无报错" {
		t.Fatalf("empty line overall finding must be kept: %+v", overall)
	}

	extra := make([]KBLogFinding, 0, KBLogFindingMax+2)
	for i := 0; i < KBLogFindingMax+2; i++ {
		extra = append(extra, KBLogFinding{Line: "line", Meaning: "m"})
	}
	if len(NormalizeKBLogFindings(extra)) != KBLogFindingMax {
		t.Fatalf("findings not capped")
	}
}
