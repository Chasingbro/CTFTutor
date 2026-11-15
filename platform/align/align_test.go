package align

import (
	"testing"

	"github.com/Autumn-27/artex/platform/ctf2"
)

func challengeFixture(cat, diff string) ctf2.Challenge {
	return ctf2.Challenge{ID: "c1", Name: "样例题", Category: ctf2.FlexString(cat), Difficulty: ctf2.FlexString(diff)}
}

func TestCategoryAndPending(t *testing.T) {
	cases := map[string]string{"Web": "web", "PWN": "pwn", "Reverse": "rev", "Crypto": "crypto", "Misc": "misc", "Forensics": "forensics"}
	for raw, want := range cases {
		if got, ok := CanonicalCategory(raw); !ok || got != want {
			t.Errorf("%s => %s %v", raw, got, ok)
		}
	}
	if _, ok := CanonicalCategory("Blockchain"); ok {
		t.Error("unknown category must not map")
	}
}

func TestEvaluatePendingAndOverride(t *testing.T) {
	r := Evaluate(challengeFixture("Blockchain", "简单"))
	if r.Status != "pending" || r.Fields["category"].Status != "pending" {
		t.Fatalf("%+v", r)
	}
	r2 := ApplyOverride(r, map[string]string{"category": "web"})
	if r2.Status != "aligned" || r2.Fields["category"].Mapped != "web" {
		t.Fatalf("%+v", r2)
	}
	r3 := ApplyOverride(r, map[string]string{"category": "blockchain"})
	if r3.Status != "pending" {
		t.Fatal("invalid override must stay pending")
	}
}

func TestSuiteModes(t *testing.T) {
	if got := Evaluate(challengeFixture("Web", "easy")).SuiteMode; got != "single" {
		t.Fatal(got)
	}
	anyCh := challengeFixture("Web", "easy")
	anyCh.FlagCompletionMode = "any"
	anyCh.SubFlags = []ctf2.SubFlag{{ID: "a"}, {ID: "b"}}
	if got := Evaluate(anyCh).SuiteMode; got != "any" {
		t.Fatal(got)
	}
	dup := anyCh
	dup.SubFlags = []ctf2.SubFlag{{ID: "a"}, {ID: "a"}}
	if got := Evaluate(dup); got.Status != "pending" {
		t.Fatal("duplicate sub_flag id must pend")
	}
	all := anyCh
	all.FlagCompletionMode = "all"
	if got := Evaluate(all).SuiteMode; got != "all" {
		t.Fatal(got)
	}
}

func TestSubmissionType(t *testing.T) {
	// 缺省按 flag（R4 裁定）
	if got := Evaluate(challengeFixture("Web", "easy")); got.SubmissionType != "flag" {
		t.Fatal(got.SubmissionType)
	}
	choice := challengeFixture("Web", "easy")
	choice.SubmissionType = "choice"
	if got := Evaluate(choice); got.Status != "pending" {
		t.Fatal("choice must pend")
	}
}
