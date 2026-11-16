package tpl

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRenderLeavesUnknownVarIntact(t *testing.T) {
	got := Render("{{base_url}}/x/{{nope}}", map[string]string{"base_url": "https://a.test"})
	if got != "https://a.test/x/{{nope}}" {
		t.Fatalf("got %q", got)
	}
}

func TestCheckVarsRejectsUnknown(t *testing.T) {
	allow := map[string]bool{"base_url": true}
	err := CheckVars("{{base_url}}{{secret}}", func(name string) error {
		if !allow[name] {
			return errors.New("模板变量不支持: " + name)
		}
		return nil
	})
	if err == nil || err.Error() != "模板变量不支持: secret" {
		t.Fatalf("got %v", err)
	}
}

func TestJSONPathGetNestedAndIndex(t *testing.T) {
	var obj any
	if err := json.Unmarshal([]byte(`{"data":{"items":[{"id":"7"}]}}`), &obj); err != nil {
		t.Fatal(err)
	}
	v, ok := JSONPathGet(obj, "$.data.items[0].id")
	if !ok || v != "7" {
		t.Fatalf("got %v %v", v, ok)
	}
	if _, ok := JSONPathGet(obj, "$.data.missing"); ok {
		t.Fatal("expected miss")
	}
}

func TestExtractPredicateAndPlainPath(t *testing.T) {
	var obj any
	_ = json.Unmarshal([]byte(`{"success":true,"data":{"status":"correct","message":"ok"}}`), &obj)

	v, err := Extract(obj, "$.data.status == 'correct'")
	if err != nil || v != true {
		t.Fatalf("predicate: %v %v", v, err)
	}
	v, err = Extract(obj, "$.success")
	if err != nil || v != true {
		t.Fatalf("bool path: %v %v", v, err)
	}
	v, err = Extract(obj, "$.data.message")
	if err != nil || v != "ok" {
		t.Fatalf("string path: %v %v", v, err)
	}
	if _, err := Extract(obj, "$.nope.missing"); err == nil {
		t.Fatal("expected error for missing path")
	}
}
