package db

import "testing"

func TestParseScopeLine(t *testing.T) {
	cases := []struct {
		in      string
		kind    string
		wantErr bool
	}{
		{"example.com", "domain", false},
		{"https://sub.example.com/path", "domain", false},
		{"1.2.3.4", "ip", false},
		{"10.0.0.0/8", "", true},
		{"198.51.100.0/24", "cidr", false},
		{"co.uk", "", true},
		{"not a host", "", true},
		{"1.2.3.1-1.2.3.9", "", true},
	}
	for _, c := range cases {
		r, err := ParseScopeLine(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseScopeLine(%q) want error, got %+v", c.in, r)
			}
			continue
		}
		if err != nil || r.Kind != c.kind {
			t.Errorf("ParseScopeLine(%q) = %+v, %v; want kind %q", c.in, r, err, c.kind)
		}
	}
}

func TestParseAutoScopeLine(t *testing.T) {
	cases := []struct {
		input      string
		kind       string
		normalized string
		wantErr    bool
	}{
		{"example.com", "domain", "example.com", false},
		{"https://sub.example.com/path", "domain", "sub.example.com", false},
		{"https://example.com/path?source=x", "domain", "example.com", false},
		{"http://203.0.113.10/path", "ip", "203.0.113.10/32", false},
		{"203.0.113.10", "ip", "203.0.113.10/32", false},
		{"2001:db8::10", "ip", "2001:db8::10/128", false},
		{"198.51.100.0/24", "cidr", "198.51.100.0/24", false},
		{"京 ICP备 123号", "", "", true},
		{"沪网备案 9988", "", "", true},
		{"备案 www.example.com", "", "", true},
		{"某公司 ICP v1.0", "", "", true},
		{"ACME Security", "", "", true},
		{"", "", "", true},
		{"10.0.0.0/not-a-prefix", "", "", true},
		{"999.0.0.1", "", "", true},
		{"2001:db8::zz", "", "", true},
		{"10.0.0.0/8", "", "", true},
		{"co.uk", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			rule, err := ParseAutoScopeLine(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseAutoScopeLine(%q) = %+v, want error", tc.input, rule)
				}
				return
			}
			if err != nil || rule.Kind != tc.kind {
				t.Fatalf("ParseAutoScopeLine(%q) = %+v, %v", tc.input, rule, err)
			}
			got := rule.Domain
			if rule.Kind == "ip" || rule.Kind == "cidr" {
				got = rule.Net
			}
			if got != tc.normalized {
				t.Fatalf("normalized=%q want %q", got, tc.normalized)
			}
		})
	}
}

func TestParseScopeInputRejectsEnterpriseKinds(t *testing.T) {
	for _, kind := range []string{"company", "icp", "keyword"} {
		if _, err := ParseScopeInput(ScopeInput{Kind: kind, Value: "example.com"}); err == nil {
			t.Errorf("ParseScopeInput accepted retired kind %q", kind)
		}
	}
	if _, err := ParseScopeInput(ScopeInput{Kind: "ip", Value: "example.com"}); err == nil {
		t.Fatal("typed IP accepted a domain")
	}
}
