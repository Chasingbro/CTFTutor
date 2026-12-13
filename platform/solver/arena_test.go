package solver

import (
	"context"
	"encoding/base64"
	"time"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newTestArena 起一个 fake solver 面并把客户端指过去（测试零外网）。
func newTestArena(t *testing.T, h http.HandlerFunc) (*Arena, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewArena(srv.URL, "tok-arena", nil), srv
}

func TestArenaChallengeRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotToken, gotAuth string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotToken, gotAuth = r.Header.Get("BENCHMARK_TOKEN"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"unique_code":"c-06","description":"签到题","difficulty":"easy","total_score":100,"flag_count":1,"container_status":"running"}]`)
	})

	ch, err := sc.Challenge(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/openapi/v1/challenges" || gotQuery != "unique_code=c-06" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
	if gotToken != "tok-arena" || gotAuth != "Bearer tok-arena" {
		t.Fatalf("headers = BENCHMARK_TOKEN:%q Authorization:%q", gotToken, gotAuth)
	}
	if ch.UniqueCode != "c-06" || ch.FlagCount != 1 || ch.Description != "签到题" {
		t.Fatalf("challenge = %+v", ch)
	}
}

// 题单信封两种形状都要接受：裸数组与 {items:[...]}；平台不回显 unique_code
// 时单元素回答算本题（P1 容忍分支）。
func TestArenaChallengeEnvelopeTolerance(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"items-wrapper", `{"items":[{"unique_code":"c-1","total_score":50}]}`},
		{"no-unique-code", `[{"description":"only one","total_score":50}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			ch, err := sc.Challenge(context.Background(), "c-1")
			if err != nil {
				t.Fatalf("Challenge: %v", err)
			}
			if ch.TotalScore != 50 {
				t.Fatalf("challenge = %+v", ch)
			}
		})
	}
}

// 线上 sidecar 的题单字段类型不稳定（2026-12-13 连通性实测：difficulty 为 null、
// total_score 与 points 同值、未知字段多），逐字段宽容解析必须全部吞下。
func TestArenaChallengeFieldTypeTolerance(t *testing.T) {
	body := `[{"unique_code":"c-1","description":"probe","difficulty":null,"level":3,
		"testing":true,"points":"100","total_score":"100","flag_count":1,
		"correct_flag_count":0,"is_completed":false,"container_status":"stopped"}]`
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	})
	list, err := sc.ChallengeList(context.Background())
	if err != nil {
		t.Fatalf("ChallengeList: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
	ch := list[0]
	if ch.UniqueCode != "c-1" || ch.Difficulty != "" || ch.TotalScore != 100 ||
		ch.FlagCount != 1 || ch.IsCompleted {
		t.Fatalf("challenge = %+v", ch)
	}
	// P1-1：difficulty 为 JSON 对象（如 CG-50 {"b":0,"a":0,"level":3}）时提取 level。
	scObj, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"unique_code":"cg-1","difficulty":{"b":0,"a":0,"level":3}},{"unique_code":"cg-2","difficulty":{"level":"hard"}}]`)
	})
	objList, err := scObj.ChallengeList(context.Background())
	if err != nil || len(objList) != 2 || objList[0].Difficulty != "3" || objList[1].Difficulty != "hard" {
		t.Fatalf("difficulty object parsing failed: list=%+v err=%v", objList, err)
	}
	// submit 响应的进度字段是字符串数字时也要认出来。
	sc2, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"correct":true,"awarded":100,
			"correct_flag_count":"1","total_flag_count":"2"}`)
	})
	res, err := sc2.Submit(context.Background(), "c-1", "flag{x}")
	if err != nil || !res.Correct {
		t.Fatalf("submit: %+v err=%v", res, err)
	}
	if !res.HasProgress || res.CorrectFlagCount != 1 || res.TotalFlagCount != 2 {
		t.Fatalf("submit progress = %+v", res)
	}
}

// files 清单与下载的形状容忍：裸数组 / {items} / 404 / 信封 / 原始正文。
func TestArenaFilesTolerance(t *testing.T) {
	// 裸数组 + 数字 size + kind null 都要吞下。
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi/v1/challenges/files" && r.URL.Query().Get("path") == "" {
			_, _ = io.WriteString(w, `[{"path":"statement.md","kind":"statement","name":"题面","size":"1024"},{"path":"a.tar.gz","kind":null}]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	list, err := sc.FilesList(context.Background(), "c-06")
	if err != nil || len(list) != 2 {
		t.Fatalf("FilesList: %v list=%+v", err, list)
	}
	if list[0].Path != "statement.md" || list[0].Size != 1024 || list[1].Kind != "" {
		t.Fatalf("list = %+v", list)
	}

	// {items} 信封同样接受。
	sc2, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"items":[{"path":"b.png"}]}`)
	})
	list2, err := sc2.FilesList(context.Background(), "c-06")
	if err != nil || len(list2) != 1 || list2[0].Path != "b.png" {
		t.Fatalf("FilesList wrapped: %v %+v", err, list2)
	}

	// 404：该题没有附件，返回空清单不报错。
	sc3, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	if l, err := sc3.FilesList(context.Background(), "c-06"); err != nil || len(l) != 0 {
		t.Fatalf("404: %v %+v", err, l)
	}

	// 下载：base64 信封要解出原始字节；带 encoding 的取 content/data/text 之一。
	sc4, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") == "blob.bin" {
			_, _ = io.WriteString(w, `{"encoding":"base64","content":"`+base64Of("PNGDATA")+`"}`)
			return
		}
		if r.URL.Query().Get("path") == "note.txt" {
			_, _ = io.WriteString(w, `{"encoding":"text","data":"plain text"}`)
			return
		}
		// .json 附件没有 encoding 字段：原样返回，不能被误拆。
		_, _ = io.WriteString(w, `{"answer":42}`)
	})
	for _, tc := range []struct{ path, want string }{{"blob.bin", "PNGDATA"}, {"note.txt", "plain text"}, {"data.json", `{"answer":42}`}} {
		got, err := sc4.FilesGet(context.Background(), "c-06", tc.path)
		if err != nil || string(got) != tc.want {
			t.Fatalf("FilesGet %s: %v %q", tc.path, err, string(got))
		}
	}
}

// matched_flag_index 宽容解析 + SubmitKind 的请求体通道。
func TestArenaSubmitKindAndMatchedIndex(t *testing.T) {
	var gotBody map[string]any
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = io.WriteString(w, `{"correct":true,"awarded":50,"correct_flag_count":2,
			"total_flag_count":3,"matched_flag_index":"1"}`)
	})
	res, err := sc.SubmitKind(context.Background(), "c-06", "flag{x}", "text")
	if err != nil || !res.Correct {
		t.Fatalf("SubmitKind: %v %+v", err, res)
	}
	if gotBody["kind"] != "text" || gotBody["value"] != "flag{x}" || gotBody["flag"] != nil {
		t.Fatalf("kind body = %v", gotBody)
	}
	if !res.HasProgress || res.CorrectFlagCount != 2 || res.TotalFlagCount != 3 {
		t.Fatalf("progress = %+v", res)
	}
	// matched_flag_index 是字符串数字也要认出；缺失时 HasMatchedIndex=false。
	if !res.HasMatchedIndex || res.MatchedFlagIndex != 1 {
		t.Fatalf("matched = %+v", res)
	}

	var gotBody2 map[string]any
	sc2, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody2)
		_, _ = io.WriteString(w, `{"correct":true}`)
	})
	if _, err := sc2.Submit(context.Background(), "c-06", "flag{y}"); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if gotBody2["flag"] != "flag{y}" || gotBody2["kind"] != nil {
		t.Fatalf("flag body = %v", gotBody2)
	}
}

func base64Of(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

// 题单里没有本题时必须报错，不能拿别的题顶替。
func TestArenaChallengeNotFound(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"unique_code":"other","total_score":10},{"unique_code":"c-1","total_score":20}]`)
	})
	if _, err := sc.Challenge(context.Background(), "c-1"); err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	sc2, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"unique_code":"other","total_score":10},{"unique_code":"third","total_score":20}]`)
	})
	if _, err := sc2.Challenge(context.Background(), "c-1"); err == nil {
		t.Fatal("missing unique_code must error")
	}
}

// P1 假设形状：POST /openapi/v1/challenges/submit，body {unique_code,flag}。
func TestArenaSubmitRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotToken string
	var body map[string]string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotToken = r.Header.Get("BENCHMARK_TOKEN")
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"correct":true,"message":"accepted"}`)
	})

	res, err := sc.Submit(context.Background(), "c-06", "flag{abc}")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/submit" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotToken != "tok-arena" {
		t.Fatalf("token header = %q", gotToken)
	}
	if body["unique_code"] != "c-06" || body["flag"] != "flag{abc}" {
		t.Fatalf("body = %v", body)
	}
	if !res.Correct || res.Message != "accepted" || res.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v", res)
	}
}

// 平台判 rejected 是 200 正文，不是错误。
func TestArenaSubmitRejectedIsNotError(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"correct":false,"message":"wrong flag"}`)
	})
	res, err := sc.Submit(context.Background(), "c-06", "flag{bad}")
	if err != nil {
		t.Fatalf("Submit returned error: %v", err)
	}
	if res.Correct {
		t.Fatal("rejected flag must not report correct")
	}
	if res.Message != "wrong flag" {
		t.Fatalf("message = %q", res.Message)
	}
}

// 非 2xx 保留平台原文，并把可能回显的凭据脱敏。
func TestArenaErrorKeepsBodyAndRedactsToken(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"invalid_token","message":"bad token tok-arena"}`)
	})
	_, err := sc.Challenge(context.Background(), "c-06")
	var ae *ArenaError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *ArenaError", err)
	}
	if ae.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", ae.StatusCode)
	}
	if !strings.Contains(ae.Body, "invalid_token") {
		t.Fatalf("body must keep platform text: %q", ae.Body)
	}
	if strings.Contains(ae.Body, "tok-arena") {
		t.Fatalf("body must not echo token: %q", ae.Body)
	}
}

func TestArenaCloseRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `{}`)
	})
	code, err := sc.Close(context.Background(), "d-02")
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/close" || gotQuery != "unique_code=d-02" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
}

// List 语义与 TSecBench 一致：非 200 与解析失败都不返回 error。
func TestArenaList(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Errorf("List must not filter: query = %q", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `[{"unique_code":"c-1","total_score":10}]`)
	})
	res, err := sc.List(context.Background())
	if err != nil || !res.Parsed || len(res.Challenges) != 1 || res.Challenges[0].UniqueCode != "c-1" {
		t.Fatalf("list = %+v err=%v", res, err)
	}

	bad, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"code":"boom","message":"internal"}`)
	})
	res, err = bad.List(context.Background())
	if err != nil {
		t.Fatalf("non-200 List must not error: %v", err)
	}
	if res.StatusCode != http.StatusInternalServerError || res.Parsed {
		t.Fatalf("list = %+v", res)
	}
}

func TestArenaStartRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `{"container_addr":["10.1.0.9:8080"]}`)
	})
	res, err := sc.Start(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/start" || gotQuery != "unique_code=c-06" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
	if len(res.ContainerAddr) != 1 || res.ContainerAddr[0] != "10.1.0.9:8080" {
		t.Fatalf("container addr = %v", res.ContainerAddr)
	}
}

// 平台注入的 ARENA_SOLVER_BASE_URL 不带 /openapi/v1；误带后缀时不能拼出双份路径。
func TestArenaBaseURLPrefixTolerance(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)

	sc := NewArena(srv.URL+"/openapi/v1/", "tok-arena", nil)
	if _, err := sc.ChallengeList(context.Background()); err != nil {
		t.Fatalf("ChallengeList: %v", err)
	}
	if gotPath != "/openapi/v1/challenges" {
		t.Fatalf("path = %q", gotPath)
	}
}

// ChallengeList 拉整个 attempt 的题单：不带 unique_code，非 200 返回 error。
func TestArenaChallengeList(t *testing.T) {
	var gotQuery string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `[{"unique_code":"c-1"},{"unique_code":"c-2","is_completed":true}]`)
	})

	list, err := sc.ChallengeList(context.Background())
	if err != nil {
		t.Fatalf("ChallengeList: %v", err)
	}
	if gotQuery != "" || len(list) != 2 || list[1].UniqueCode != "c-2" || !list[1].IsCompleted {
		t.Fatalf("query = %q list = %+v", gotQuery, list)
	}

	sc401, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"invalid_token","message":"bad"}`)
	})
	if _, err := sc401.ChallengeList(context.Background()); err == nil {
		t.Fatal("401 must return error")
	} else {
		var ae *ArenaError
		if !errors.As(err, &ae) || ae.StatusCode != http.StatusUnauthorized {
			t.Fatalf("err = %v", err)
		}
	}
}

// finish 结束 attempt：POST /openapi/v1/challenges/finish，带 attempt token。
func TestArenaFinishRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotToken string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotToken = r.Method, r.URL.Path, r.Header.Get("BENCHMARK_TOKEN")
		_, _ = io.WriteString(w, `{}`)
	})

	code, err := sc.Finish(context.Background())
	if err != nil || code != http.StatusOK {
		t.Fatalf("Finish = %d, %v", code, err)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/finish" || gotToken != "tok-arena" {
		t.Fatalf("request = %s %s token=%q", gotMethod, gotPath, gotToken)
	}
}

// 提交响应带 flag 槽进度：HasProgress 置位且两个计数原样带出。
func TestArenaSubmitProgress(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"correct":true,"awarded":50,"correct_flag_count":1,"total_flag_count":3}`)
	})

	res, err := sc.Submit(context.Background(), "c-1", "flag{x}")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if !res.Correct || !res.HasProgress || res.CorrectFlagCount != 1 || res.TotalFlagCount != 3 {
		t.Fatalf("res = %+v", res)
	}
}

// D1：判定原文可能出现在 message / reason / submission.* 任一字段，都要回给模型。
func TestArenaSubmitReasonAliases(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"message", `{"correct":false,"message":"submission rejected (vul_exit_code=0, fix_exit_code=0)"}`, "vul_exit_code=0"},
		{"reason", `{"correct":false,"reason":"submission rejected (vul_exit_code=0, fix_exit_code=0)"}`, "vul_exit_code=0"},
		{"submission-message", `{"correct":false,"submission":{"verdict":"rejected","message":"flag did not match"}}`, "flag did not match"},
		{"submission-reason", `{"correct":false,"submission":{"verdict":"rejected","reason":"flag did not match"}}`, "flag did not match"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			res, err := sc.Submit(context.Background(), "c-06", "flag{x}")
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			if res.Correct || !strings.Contains(res.Message, tc.want) {
				t.Fatalf("message = %q, want contains %q", res.Message, tc.want)
			}
		})
	}
}

// B1：Arena 自己的超时缺省取预设（不再引用 tsecbench 的 15s 常量），Start 始终更长。
func TestNewArenaTunedDefaults(t *testing.T) {
	c := NewArenaTuned("http://solver.local", "tok", nil, 0, 0)
	if c.generalTimeout != CyberArenaPreset.RequestTimeout || c.startTimeout != CyberArenaPreset.StartTimeout {
		t.Fatalf("defaults = general %s start %s", c.generalTimeout, c.startTimeout)
	}
	if c.startTimeout <= c.generalTimeout {
		t.Fatalf("Start 必须比通用请求长: general=%s start=%s", c.generalTimeout, c.startTimeout)
	}
	g := NewArenaTuned("http://solver.local", "tok", nil, GenericPreset.RequestTimeout, GenericPreset.StartTimeout)
	if g.generalTimeout != 30*time.Second || g.startTimeout != 90*time.Second {
		t.Fatalf("generic = general %s start %s", g.generalTimeout, g.startTimeout)
	}
}
