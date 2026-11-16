package platform

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRawToStringUnquotesJSONString(t *testing.T) {
	cases := map[string]string{
		`"hello"`:         "hello",
		`"line\nbreak"`:   "line\nbreak",
		`{"a":1}`:         `{"a":1}`,
		``:                "",
		`not json at all`: "not json at all",
	}
	for in, want := range cases {
		if got := RawToString(json.RawMessage(in)); got != want {
			t.Errorf("RawToString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestErrCapabilityUnsupportedIsSentinel(t *testing.T) {
	err := errors.Join(ErrCapabilityUnsupported, errors.New("list_collections"))
	if !errors.Is(err, ErrCapabilityUnsupported) {
		t.Fatal("errors.Is 必须能识别包装后的哨兵错误")
	}
}
