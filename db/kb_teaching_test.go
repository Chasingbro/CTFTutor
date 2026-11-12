package db

import (
	"testing"
)

func TestValidateKBTeachingMinimum(t *testing.T) {
	valid := KBTeaching{
		Definition:  "通过 UNION SELECT 把查询结果拼接到回显位。",
		Recognition: []string{"页面有回显位"},
		Procedure:   []string{"探列数", "确认回显位", "读数据"},
		Pitfalls:    []string{"列数不匹配会报错"},
		Tools:       []string{"curl"},
	}
	if errs := ValidateKBTeaching(KBKindTechnique, valid); len(errs) != 0 {
		t.Fatalf("expected valid teaching, got %v", errs)
	}
	empty := KBTeaching{}
	errs := ValidateKBTeaching(KBKindConcept, empty)
	if len(errs) < 4 {
		t.Fatalf("expected at least 4 errors for empty teaching, got %v", errs)
	}
}

func TestValidateKBTeachingTechniqueNeedsTool(t *testing.T) {
	tch := KBTeaching{
		Definition:  "一种手法",
		Recognition: []string{"信号"},
		Procedure:   []string{"a", "b", "c"},
		Pitfalls:    []string{"坑"},
	}
	errs := ValidateKBTeaching(KBKindTechnique, tch)
	found := false
	for _, e := range errs {
		if e == "technique 至少绑定 1 个工具" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected technique tool error, got %v", errs)
	}
	tch.Tools = []string{"curl"}
	if errs := ValidateKBTeaching(KBKindTechnique, tch); len(errs) != 0 {
		t.Fatalf("expected valid after adding tool, got %v", errs)
	}
}

func TestValidateKBTeachingDefinitionLength(t *testing.T) {
	long := make([]rune, 121)
	for i := range long {
		long[i] = '字'
	}
	tch := KBTeaching{
		Definition:  string(long),
		Recognition: []string{"信号"},
		Procedure:   []string{"a", "b", "c"},
		Pitfalls:    []string{"坑"},
	}
	errs := ValidateKBTeaching(KBKindConcept, tch)
	if len(errs) == 0 || errs[0] != "definition 超过 120 字" {
		t.Fatalf("expected definition length error, got %v", errs)
	}
}

func TestKBTeachingWarnings(t *testing.T) {
	tch := KBTeaching{
		Definition:  "定义",
		Recognition: []string{"a", "b", "c"},
		Procedure:   []string{"1", "2", "3", "4", "5", "6", "7"},
		Pitfalls:    []string{"a", "b", "c"},
	}
	warns := KBTeachingWarnings(KBKindConcept, tch)
	if len(warns) != 3 {
		t.Fatalf("expected 3 warnings, got %v", warns)
	}
}

func TestValidKBEdgeKind(t *testing.T) {
	for _, k := range []string{"prereq", "part_of", "alternative", "uses"} {
		if !ValidKBEdgeKind(k) {
			t.Fatalf("%s should be valid", k)
		}
	}
	if ValidKBEdgeKind("nope") {
		t.Fatal("nope should be invalid")
	}
}
