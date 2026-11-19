package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/platform"
)

func TestFilterSuggestCandidates(t *testing.T) {
	real := map[string]bool{"ctfd:acct1:c:101": true, "ctfd:acct1:c:102": true}
	got := FilterSuggestCandidates([]SuggestPick{
		{RemoteKey: "ctfd:acct1:c:101", Reason: "匹配 web 简单题"},
		{RemoteKey: "幻觉键:999"},
		{RemoteKey: "ctfd:acct1:c:101", Reason: "重复"},
	}, real)
	if len(got) != 1 || got[0].RemoteKey != "ctfd:acct1:c:101" {
		t.Fatalf("白名单过滤不符: %+v", got)
	}
	if FilterSuggestCandidates(nil, real) != nil {
		t.Fatal("空结果必须原样合法返回")
	}
}

type fakeSuggestClient struct {
	items []platform.Challenge
}

func (f *fakeSuggestClient) AdapterKey() string     { return "ctfd" }
func (f *fakeSuggestClient) Capabilities() []string { return []string{"list_challenges"} }
func (f *fakeSuggestClient) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	return nil, nil
}
func (f *fakeSuggestClient) ListChallenges(ctx context.Context, collectionID string, q platform.ChallengeQuery) (platform.ChallengePage, error) {
	return platform.ChallengePage{Items: f.items, Page: 1, PageSize: 100, Total: len(f.items), TotalPage: 1}, nil
}
func (f *fakeSuggestClient) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	return platform.Challenge{}, nil
}
func (f *fakeSuggestClient) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	return nil, platform.AttachmentMeta{}, nil
}
func (f *fakeSuggestClient) SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	return platform.SubmitResult{}, nil
}
func (f *fakeSuggestClient) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	return platform.ProbeReport{}, nil
}

func newSuggestFakeLLM(t *testing.T, reply string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` +
			mustJSONString(reply) + `}}],"model":"m","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	suggestFakeURL = srv.URL // 由调用方 applyLLM 注入
}

var suggestFakeURL string

func TestSuggestChallengesCore(t *testing.T) {
	newSuggestFakeLLM(t, `[{"remote_key":"ctfd:7:collection:g1:101","reason":"web 简单"},{"remote_key":"fake:999","reason":"幻觉"}]`)
	s, _ := newCTFTestServer(t)
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: suggestFakeURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	cli := &fakeSuggestClient{items: []platform.Challenge{
		{ID: "101", Name: "Easy Web", Category: "web", Difficulty: "easy", Points: 100},
		{ID: "102", Name: "Hard Pwn", Category: "pwn", Difficulty: "hard", Points: 500},
	}}
	items, truncated, err := s.suggestChallenges(context.Background(), cli, 7, "g1", "collection", "来一道 web 题")
	if err != nil {
		t.Fatalf("suggest: %v", err)
	}
	if truncated {
		t.Fatal("少量结果不应 truncated")
	}
	if len(items) != 1 {
		t.Fatalf("幻觉键必须被滤掉: %+v", items)
	}
	// remote_key 由 adapter/account/source/ground/id 生成，核心只保证白名单与标题补齐。
	if items[0]["title"] != "Easy Web" || items[0]["reason"] != "web 简单" {
		t.Fatalf("结果不符: %+v", items[0])
	}
	// 空结果合法
	newSuggestFakeLLM(t, `[]`)
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: suggestFakeURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	items, _, err = s.suggestChallenges(context.Background(), cli, 7, "g1", "collection", "没有匹配")
	if err != nil || len(items) != 0 {
		t.Fatalf("空结果应合法: items=%v err=%v", items, err)
	}
}

func TestSuggestRouteRegistered(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.pull_enabled", "1")
	code, out := do("POST", "/api/platform/challenges/suggest", map[string]any{"account_id": 0})
	if code != 400 {
		t.Fatalf("缺参数应 400: %d %v", code, out)
	}
	if !strings.Contains(string(mustJSON(out)), "account_id") {
		t.Fatalf("错误文案不符: %v", out)
	}
}
