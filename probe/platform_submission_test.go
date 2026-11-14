package probe

import "testing"

func TestValidateAcceptsPlatformSubmission(t *testing.T) {
	p := Probe{ID: "platform", Type: TypePlatformSubmission, Spec: map[string]any{"mode": "single"}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEvaluatePlatformSubmission(t *testing.T) {
	cases := []struct {
		mode   string
		states map[string]string
		want   bool
	}{
		{"single", map[string]string{"": "submitted"}, true},
		{"single", map[string]string{"": "rejected"}, false},
		{"any", map[string]string{"a": "rejected", "b": "submitted"}, true},
		{"any", map[string]string{"a": "rejected", "b": "unknown"}, false},
		{"all", map[string]string{"a": "submitted", "b": "submitted"}, true},
		{"all", map[string]string{"a": "submitted", "b": "unknown"}, false},
		{"all", map[string]string{}, false},
		{"unknown", map[string]string{"": "submitted"}, false},
	}
	for _, c := range cases {
		if got := EvaluatePlatformSubmission(c.mode, c.states); got != c.want {
			t.Errorf("%s %v => %v want %v", c.mode, c.states, got, c.want)
		}
	}
}
