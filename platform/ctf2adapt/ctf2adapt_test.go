package ctf2adapt

import (
	"encoding/json"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

func TestToChallengeMapsFlexStringAndRawDescription(t *testing.T) {
	// FlexString 的归一发生在 UnmarshalJSON（见 ctf2/types.go:13），所以这里必须走
	// 真实反序列化路径，而不是直接构造 FlexString 字面量。
	var src ctf2.Challenge
	payload := `{"id":"42","name":"babyweb","description":"请访问 {{url}}",
		"category":{"zh":"Web","en":"web"},"difficulty":"medium",
		"sub_flags":[{"id":"f1","index":1,"points":100}],
		"points":200,"max_attempts":20,"flag_completion_mode":"all",
		"requires_running_target_for_submit":true,
		"files":[{"id":"9","name":"a.zip","mime_type":"application/zip","size":12}]}`
	if err := json.Unmarshal([]byte(payload), &src); err != nil {
		t.Fatal(err)
	}
	got := ToChallenge(src, "ground-7")

	if got.Category != "Web" && got.Category != "web" {
		t.Fatalf("FlexString 未归一: %q", got.Category)
	}
	if got.Description != "请访问 {{url}}" {
		t.Fatalf("description 未去引号: %q", got.Description)
	}
	if got.CollectionID != "ground-7" || got.RequiresTarget != true || got.MaxAttempts != 20 {
		t.Fatalf("字段丢失: %+v", got)
	}
	if len(got.SubFlags) != 1 || got.SubFlags[0].ID != "f1" {
		t.Fatalf("sub_flags 未映射: %+v", got.SubFlags)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "a.zip" || got.Attachments[0].Size != 12 {
		t.Fatalf("files → attachments 未映射: %+v", got.Attachments)
	}
}

func TestToChallengeToleratesMalformedFiles(t *testing.T) {
	got := ToChallenge(ctf2.Challenge{ID: "1", Files: json.RawMessage(`not json`)}, "")
	if len(got.Attachments) != 0 {
		t.Fatalf("非法 files 必须忽略而不是报错: %+v", got.Attachments)
	}
}

func TestToQueryCarriesFilters(t *testing.T) {
	q := ToQuery(platform.ChallengeQuery{Page: 2, Limit: 50, UnsolvedOnly: true, Category: "web", Difficulty: "easy"})
	if q.Page != 2 || q.Limit != 50 || !q.UnsolvedOnly || q.Category != "web" || q.Difficulty != "easy" {
		t.Fatalf("query 未透传: %+v", q)
	}
}

func TestCapabilitiesAndUnsupported(t *testing.T) {
	c := New(ctf2.New(ctf2.DefaultBaseURL, "ctf2_test", nil))
	if c.AdapterKey() != "ctf2" {
		t.Fatalf("AdapterKey = %q", c.AdapterKey())
	}
	want := []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}
	got := c.Capabilities()
	if len(got) != len(want) {
		t.Fatalf("capabilities = %v", got)
	}
	if c.platform == nil {
		t.Fatal("包装器必须持有原客户端")
	}
}
