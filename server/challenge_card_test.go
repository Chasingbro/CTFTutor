package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

func TestInjectTargetBlock(t *testing.T) {
	got := injectTargetBlock("原题面", "http://10.10.1.7:32768")
	want := "[靶机地址] http://10.10.1.7:32768\n\n原题面"
	if got != want {
		t.Fatalf("target block = %q, want %q", got, want)
	}
	if again := injectTargetBlock(got, "http://10.10.1.7:32768"); again != got {
		t.Fatalf("target block must be idempotent: %q", again)
	}
	if got := injectTargetBlock("原题面", ""); got != "原题面" {
		t.Fatalf("empty connection must not change description: %q", got)
	}
}

func TestFlagSHA256(t *testing.T) {
	if got := flagSHA256("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256(abc) = %s", got)
	}
	if flagSHA256("flag{a}") == flagSHA256("flag{b}") {
		t.Fatal("different flags must not collide")
	}
	if !validFlagHash(flagSHA256("flag{x}")) {
		t.Fatal("generated hash must be valid")
	}
	if validFlagHash(strings.ToUpper(flagSHA256("flag{x}"))) {
		t.Fatal("uppercase hex must be rejected")
	}
}

func TestAutoFlagCheckpoint(t *testing.T) {
	hash := flagSHA256("flag{auto}")
	cps, err := autoFlagCheckpoint(nil, hash)
	if err != nil || len(cps) != 1 {
		t.Fatalf("auto checkpoint: %v %+v", err, cps)
	}
	if cps[0].ID != "flag" || cps[0].Order != 1 {
		t.Fatalf("unexpected auto checkpoint: %+v", cps[0])
	}
	p, err := probeParse(cps[0].Probe)
	if err != nil || p.Type != "flag_match" {
		t.Fatalf("auto checkpoint probe: %v %+v", err, p)
	}
	spec, _ := p.Spec["expected_sha256"].(string)
	if spec != hash {
		t.Fatalf("hash not carried into probe: %q", spec)
	}

	withExisting, err := autoFlagCheckpoint(cps, hash)
	if err != nil || len(withExisting) != 1 {
		t.Fatalf("existing flag_match must be reused: %v %+v", err, withExisting)
	}
	if string(withExisting[0].Probe) != string(cps[0].Probe) {
		t.Fatalf("same hash must keep probe unchanged: %s", withExisting[0].Probe)
	}

	// 重新设置 flag 时，已有 flag_match 的哈希必须同步，否则新 flag 永远判不过。
	newHash := flagSHA256("flag{changed}")
	synced, err := autoFlagCheckpoint(cps, newHash)
	if err != nil || len(synced) != 1 {
		t.Fatalf("sync existing flag_match: %v %+v", err, synced)
	}
	sp, err := probeParse(synced[0].Probe)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := sp.Spec["expected_sha256"].(string); got != newHash {
		t.Fatalf("hash not synced into existing checkpoint: %q", got)
	}
	if string(cps[0].Probe) == string(synced[0].Probe) {
		t.Fatal("autoFlagCheckpoint must not mutate the input slice")
	}

	collision, err := autoFlagCheckpoint([]db.Checkpoint{{ID: "flag", Title: "占位"}}, hash)
	if err != nil || len(collision) != 2 || collision[1].ID != "flag_verify" {
		t.Fatalf("collision fallback: %v %+v", err, collision)
	}
	if _, err := autoFlagCheckpoint([]db.Checkpoint{{ID: "flag"}, {ID: "flag_verify"}}, hash); err == nil {
		t.Fatal("both ids occupied must fail")
	}
}

func TestValidateCheckpoints(t *testing.T) {
	if err := validateCheckpoints([]db.Checkpoint{{ID: "c1"}, {ID: "c1"}}); err == nil {
		t.Fatal("duplicate ids must be rejected")
	}
	if err := validateCheckpoints([]db.Checkpoint{{ID: " "}}); err == nil {
		t.Fatal("blank id must be rejected")
	}
	if err := validateCheckpoints([]db.Checkpoint{{ID: "c1", Probe: json.RawMessage(`{"id":"c1","type":"nope"}`)}}); err == nil {
		t.Fatal("unknown probe type must be rejected")
	}
}

func TestConnectionTarget(t *testing.T) {
	host, loopback, err := connectionTarget("http://127.0.0.1:8080")
	if err != nil || host != "127.0.0.1" || !loopback {
		t.Fatalf("loopback parse: %q %v %v", host, loopback, err)
	}
	host, loopback, err = connectionTarget("10.1.2.3:31337")
	if err != nil || host != "10.1.2.3" || loopback {
		t.Fatalf("remote ip parse: %q %v %v", host, loopback, err)
	}
	host, loopback, err = connectionTarget("nc 10.1.2.3 31337")
	if err != nil || host != "10.1.2.3" || loopback {
		t.Fatalf("nc remote parse: %q %v %v", host, loopback, err)
	}
	host, loopback, err = connectionTarget("nc ::1 31337")
	if err != nil || host != "::1" || !loopback {
		t.Fatalf("nc ipv6 loopback parse: %q %v %v", host, loopback, err)
	}
	if _, _, err := connectionTarget("这不是一个地址"); err == nil {
		t.Fatal("unparseable connection must fail")
	}
}

func TestParseTargetForms(t *testing.T) {
	cases := []struct {
		in     string
		scheme string
		host   string
		port   int
		ok     bool
	}{
		{"nc 1.2.3.4 31337", "http", "1.2.3.4", 31337, true},
		{"NC EXAMPLE.COM 8443", "https", "example.com", 8443, true},
		{"1.2.3.4:31337", "http", "1.2.3.4", 31337, true},
		{"https://example.com/x", "https", "example.com", 443, true},
		{"http://1.2.3.4:31337/path", "http", "1.2.3.4", 31337, true},
		{"[::1]:8080", "http", "::1", 8080, true},
		{"http://[::1]:8080", "http", "::1", 8080, true},
		{"nc ::1 31337", "http", "::1", 31337, true},
		{"nc 1.2.3.4", "", "", 0, false},
		{"这不是一个地址", "", "", 0, false},
	}
	for _, c := range cases {
		scheme, host, port, ok := parseTarget(c.in)
		if ok != c.ok {
			t.Fatalf("parseTarget(%q) ok = %v, want %v", c.in, ok, c.ok)
		}
		if !c.ok {
			continue
		}
		if scheme != c.scheme || host != c.host || port != c.port {
			t.Fatalf("parseTarget(%q) = (%q, %q, %d), want (%q, %q, %d)",
				c.in, scheme, host, port, c.scheme, c.host, c.port)
		}
	}
}

func TestNormalizeConnectionInfo(t *testing.T) {
	cases := []struct{ in, want string }{
		{"nc 1.2.3.4 31337", "1.2.3.4:31337"},
		{"nc ::1 31337", "[::1]:31337"},
		{"nc [::1] 31337", "[::1]:31337"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"  10.1.2.3:31337  ", "10.1.2.3:31337"},
		{"nc 1.2.3.4", "nc 1.2.3.4"},
		{"", ""},
	}
	for _, c := range cases {
		if got := normalizeConnectionInfo(c.in); got != c.want {
			t.Fatalf("normalizeConnectionInfo(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestScopeForHost(t *testing.T) {
	if kind, _ := scopeForHost("10.1.2.3"); kind != "ip" {
		t.Fatalf("ip kind = %q", kind)
	}
	if kind, value := scopeForHost("ctf.example.com"); kind != "subdomain" || value != "ctf.example.com" {
		t.Fatalf("domain scope = %q %q", kind, value)
	}
}

func TestChallengeCardFlagHashJSON(t *testing.T) {
	b, _ := json.Marshal(db.ChallengeCard{})
	if strings.Contains(string(b), "flag_hash") {
		t.Fatalf("empty card must omit flag_hash: %s", b)
	}
}

func probeParse(raw json.RawMessage) (probe.Probe, error) { return probe.Parse(raw) }

// TestHintHistoryUnlocksNotNull 覆盖历史提示节点缺 unlocks 字段的情况：
// 接口必须输出 []，否则前端 h.unlocks.join(...) 会因 null 崩溃。
func TestHintHistoryUnlocksNotNull(t *testing.T) {
	s, _ := newCTFTestServer(t)
	task, err := s.m.CreateTask("hint history", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		t.Fatal("exploration store unavailable")
	}
	if _, err := exp.AddNode(db.KindHint, map[string]any{"text": "旧提示", "level": 1}, 0, "consumed", "coach_agent", nil); err != nil {
		t.Fatal(err)
	}
	items := s.hintHistory(task)
	if len(items) != 1 {
		t.Fatalf("hint history len = %d, want 1", len(items))
	}
	if items[0].Unlocks == nil {
		t.Fatalf("unlocks must not be nil: %+v", items[0])
	}
	b, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"unlocks":null`) {
		t.Fatalf("api output must not contain null unlocks: %s", b)
	}
}
