package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"
)

func req(t *testing.T, raw string) *http.Request {
	t.Helper()
	r, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestApplyAuthBearerAndPrefixAndCustom(t *testing.T) {
	cases := []struct {
		mode, header, prefix, want string
	}{
		{"bearer", "", "", "Authorization=Bearer tok"},
		{"bearer", "X-Auth", "", "X-Auth=Bearer tok"},
		{"token-prefix", "Authorization", "Token", "Authorization=Token tok"},
		{"custom-header", "Authentication", "", "Authentication=tok"},
	}
	for _, c := range cases {
		a := Auth{Mode: c.mode, Header: c.header, Prefix: c.prefix,
			CredentialFields: []CredentialField{{Name: "api_token", Secret: true}}}
		r := req(t, "https://ctf.test/api")
		if err := ApplyAuth(r, a, "/api", map[string]string{"api_token": "tok"}); err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		name, val, _ := strings.Cut(c.want, "=")
		if got := r.Header.Get(name); got != val {
			t.Errorf("%s: header %s = %q, want %q", c.mode, name, got, val)
		}
	}
}

func TestApplyAuthCookieCSRF(t *testing.T) {
	a := Auth{Mode: "cookie-csrf", CredentialFields: []CredentialField{
		{Name: "cookie", Secret: true}, {Name: "csrf_token", Secret: true}}}
	r := req(t, "https://ctf.test/api/game/1")
	err := ApplyAuth(r, a, "/api/game/1", map[string]string{"cookie": "sid=abc", "csrf_token": "zzz"})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Header.Get("Cookie"); got != "sid=abc" {
		t.Errorf("Cookie = %q", got)
	}
	if got := r.Header.Get("CSRF-Token"); got != "zzz" {
		t.Errorf("CSRF-Token = %q", got)
	}
}

func TestApplyAuthMissingCredentialIsError(t *testing.T) {
	a := Auth{Mode: "bearer", CredentialFields: []CredentialField{{Name: "api_token", Secret: true}}}
	err := ApplyAuth(req(t, "https://ctf.test/api"), a, "/api", map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "api_token") {
		t.Fatalf("缺凭据必须点名缺哪个字段，got %v", err)
	}
}

func TestSignParamsKnownAnswer(t *testing.T) {
	a := Auth{
		Mode: "signed-query",
		Sign: &SignSpec{
			Algo:   "sha256",
			Expr:   "/v2/api/{path}#{key}#{timestamp}#{secret}",
			Params: map[string]string{"key": "key", "timestamp": "time", "sign": "sign"},
		},
		CredentialFields: []CredentialField{
			{Name: "key", Secret: false}, {Name: "secret", Secret: true}},
	}
	creds := map[string]string{"key": "K", "secret": "S"}
	now := time.Unix(1700000000, 0)

	params, err := SignParams(a, "/problem/get", creds, now)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("/v2/api//problem/get#K#1700000000#S"))
	if params["sign"] != hex.EncodeToString(want[:]) {
		t.Fatalf("sign = %s", params["sign"])
	}
	if params["key"] != "K" || params["time"] != "1700000000" {
		t.Fatalf("params = %v", params)
	}
	if _, leaked := params["secret"]; leaked {
		t.Fatal("secret 不得作为 query 参数出现")
	}
}

func TestApplyAuthSignedQueryPutsParamsInURLNotHeaders(t *testing.T) {
	a := Auth{
		Mode: "signed-query",
		Sign: &SignSpec{Algo: "sha256", Expr: "{path}#{key}#{timestamp}#{secret}",
			Params: map[string]string{"key": "key", "timestamp": "time", "sign": "sign"}},
		CredentialFields: []CredentialField{{Name: "key"}, {Name: "secret", Secret: true}},
	}
	r := req(t, "https://ctf.test/v2/api/problem/get")
	if err := ApplyAuth(r, a, "/v2/api/problem/get", map[string]string{"key": "K", "secret": "S"}); err != nil {
		t.Fatal(err)
	}
	q := r.URL.Query()
	if q.Get("sign") == "" || q.Get("time") == "" || q.Get("key") != "K" {
		t.Fatalf("query = %v", q)
	}
	if strings.Contains(r.URL.Query().Get("key"), "S") {
		t.Fatal("secret 明文不得进 query")
	}
	if len(r.Header) != 0 {
		t.Fatalf("signed-query 不应加认证头: %v", r.Header)
	}
}

func TestRequiredCredNamesCoversDeclaredFields(t *testing.T) {
	a := Auth{Mode: "cookie-csrf", CredentialFields: []CredentialField{
		{Name: "cookie", Secret: true}, {Name: "csrf_token", Secret: true}}}
	got := RequiredCredNames(a)
	if len(got) != 2 || got[0] != "cookie" || got[1] != "csrf_token" {
		t.Fatalf("got %v", got)
	}
}
