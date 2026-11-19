package spec

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/platform/tpl"
)

func TestVarsWhitelistIsClosed(t *testing.T) {
	s, err := Parse([]byte(strings.Replace(strings.TrimSpace(ctfdLikeSpec), "%s", "https://ctf.test", 1)))
	if err != nil {
		t.Fatal(err)
	}
	cli := New(s, map[string]string{"api_token": "T", "key": "K", "secret": "S"}, nil, 1, nil)
	vars := cli.Vars("submit_flag", map[string]string{"challenge_id": "1", "flag": "f"})
	allowed := map[string]bool{
		"base_url": true, "collection_id": true, "challenge_id": true, "challenge_id_json": true,
		"file_id": true, "flag": true, "flag_json": true, "page": true, "limit": true,
		"search": true, "category": true, "difficulty": true, "timestamp": true, "nonce": true,
		"sign": true, "credential:key": true,
	}
	for k := range vars {
		if !allowed[k] {
			t.Fatalf("vars 出现白名单外的键: %s", k)
		}
	}
	if _, leaked := vars["credential:secret"]; leaked {
		t.Fatal("secret 字段不得进入 vars")
	}
	for k, v := range vars {
		if v == "S" && strings.Contains(k, "credential:") {
			t.Fatalf("secret 值泄漏进 vars: %s=%s", k, v)
		}
	}
}

func TestCheckVarsRejectsUnknownVariable(t *testing.T) {
	err := tpl.CheckVars("{{base_url}}/{{evil}}", func(name string) error {
		if !AllowedVars[name] {
			return fmt.Errorf("模板变量不支持: %s", name)
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "evil") {
		t.Fatalf("白名单外的变量必须被拒: %v", err)
	}
}
