package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

type submitFake struct {
	mu    sync.Mutex
	calls map[string]int
}

func fakeCTF2Submit(t *testing.T) (*httptest.Server, *submitFake) {
	t.Helper()
	sf := &submitFake{calls: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Flag string `json:"flag"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sf.mu.Lock()
		sf.calls[body.Flag]++
		sf.mu.Unlock()
		switch {
		case strings.Contains(body.Flag, "ok"):
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"accepted": true, "submission_id": "s-1", "attempt": 1, "is_solved": true,
			}})
		case strings.Contains(body.Flag, "no"):
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"accepted": false}})
		case strings.Contains(body.Flag, "cooldown"):
			w.WriteHeader(429)
			json.NewEncoder(w).Encode(map[string]any{"code": "submission_cooldown", "retryable": true, "retry_after_ms": 30000})
		case strings.Contains(body.Flag, "bad"):
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"code": "invalid_request"})
		case strings.Contains(body.Flag, "auth"):
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"code": "unauthorized"})
		case strings.Contains(body.Flag, "up"):
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(map[string]any{"code": "upstream"})
		default:
			w.WriteHeader(500)
		}
	}))
	return srv, sf
}

// seedSubmissionTask 建平台题任务，账号走 API（真加密 token），返回 taskID。
func seedSubmissionTask(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), base string) int64 {
	t.Helper()
	s.platformBase = base
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "review-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create account: %d %v", code, out)
	}
	acctID := int64(out["id"].(float64))
	task, err := s.m.CreateTaskWithOptions("审批测试题", "拿到 flag", db.TaskCreateOptions{Name: "审批测试题"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustParseInt64(task.ID)
	mode := "solve"
	card := db.ChallengeCard{Category: "web", HintBudget: 5, VerifyMode: "manual"}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, nil); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"c5","name":"审批题","category":"Web","difficulty":"easy","has_container":false,"flag_completion_mode":"all","sub_flags":[{"id":"sf1","index":1,"points":10,"is_solved":false,"earned_points":0}]}`)
	if _, err := s.m.pg.Exec(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256,suite_mode,submission_type,alignment_status,local_task_id)
		VALUES ($1,'g5','c5',$2,$3,'sha','all','flag','aligned',$4)`, acctID, "rk-"+serverUniqueSuffix(), raw, taskID); err != nil {
		t.Fatal(err)
	}
	return taskID
}

func proposeForTest(t *testing.T, do func(string, string, any) (int, map[string]any), taskID int64, flag string) int64 {
	t.Helper()
	code, out := do("POST", fmt.Sprintf("/api/tasks/%d/platform/submit-intents", taskID), map[string]any{
		"value": flag, "sub_flag_id": "sf1",
	})
	if code != 200 {
		t.Fatalf("propose %s: %d %v", flag, code, out)
	}
	return int64(out["intent_id"].(float64))
}

func TestApproveMatrix(t *testing.T) {
	cases := []struct {
		name, flag string
		first      string
		again      string
		calls      int
		audit      string
		wantCode   int
	}{
		{"accepted", "flag{ok_1}", "submitted", "", 1, "submission_result", 200},
		{"rejected", "flag{no_1}", "rejected", "", 1, "submission_result", 200},
		{"cooldown", "flag{cooldown_1}", "approved", "unknown", 2, "submission_retry", 200},
		{"bad_request", "flag{bad_1}", "approved", "", 1, "", 400},
		{"unauthorized", "flag{auth_1}", "approved", "", 1, "", 409},
		{"upstream", "flag{up_1}", "approved", "unknown", 2, "submission_retry", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			seedPlatformKey(t, s)
			_ = s.m.pg.SetSetting("platform.enabled", "1")
			_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
			fake, sf := fakeCTF2Submit(t)
			defer fake.Close()
			taskID := seedSubmissionTask(t, s, do, fake.URL)
			intentID := proposeForTest(t, do, taskID, tc.flag)
			code, out := do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
			if code != tc.wantCode {
				t.Fatalf("approve: %d %v, want %d", code, out, tc.wantCode)
			}
			sub, _ := s.m.pg.PlatformSubmissionByID(intentID)
			if sub.State != tc.first {
				t.Fatalf("state after first = %s, want %s", sub.State, tc.first)
			}
			if tc.again != "" {
				code, out = do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
				if code != 200 {
					t.Fatalf("re-approve: %d %v", code, out)
				}
				sub, _ = s.m.pg.PlatformSubmissionByID(intentID)
				if sub.State != tc.again {
					t.Fatalf("state after re-approve = %s, want %s", sub.State, tc.again)
				}
			}
			sf.mu.Lock()
			calls := sf.calls[tc.flag]
			sf.mu.Unlock()
			if calls != tc.calls {
				t.Fatalf("platform calls = %d, want %d (no auto resend)", calls, tc.calls)
			}
			if sub.State == "submitted" || sub.State == "rejected" {
				if sub.FlagEnc != "" {
					t.Fatal("terminal state must clear flag_enc")
				}
			}
			if tc.audit != "" {
				var n int
				_ = s.m.pg.QueryRow(`SELECT count(*) FROM platform_audit WHERE event=$1 AND ref_type='submission' AND ref_id=$2`,
					tc.audit, intentID).Scan(&n)
				if n == 0 {
					t.Fatalf("missing %s audit", tc.audit)
				}
			}
		})
	}
}

func TestApproveSemanticsAndReveal(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	fake, _ := fakeCTF2Submit(t)
	defer fake.Close()
	taskID := seedSubmissionTask(t, s, do, fake.URL)
	intentID := proposeForTest(t, do, taskID, "flag{reveal_secret_1}")

	// reveal：明文返回、no-store、审计且 detail 无明文
	r := httptest.NewRequest("GET", fmt.Sprintf("/api/platform/submissions/%d/reveal", intentID), nil)
	r.Header.Set("Authorization", "Bearer "+ownerJWT(t, s))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "flag{reveal_secret_1}") {
		t.Fatalf("reveal: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("reveal must be no-store")
	}
	var detail string
	if err := s.m.pg.QueryRow(`SELECT detail::text FROM platform_audit WHERE event='flag_revealed' AND ref_id=$1`, intentID).Scan(&detail); err != nil {
		t.Fatalf("flag_revealed audit missing: %v", err)
	}
	if strings.Contains(detail, "reveal_secret") {
		t.Fatalf("audit detail leaked flag: %s", detail)
	}

	// 缺 confirm → 400
	code, _ := do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{})
	if code != 400 {
		t.Fatalf("missing confirm: %d", code)
	}
	// unknown → 409
	_, _ = s.m.pg.Exec(`UPDATE platform_submissions SET state='unknown' WHERE id=$1`, intentID)
	code, _ = do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
	if code != 409 {
		t.Fatalf("approve unknown: %d", code)
	}
	// 终态幂等：submitted 再 approve → 200
	_, _ = s.m.pg.Exec(`UPDATE platform_submissions SET state='submitted', flag_enc='' WHERE id=$1`, intentID)
	code, out := do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
	if code != 200 || out["state"] != "submitted" {
		t.Fatalf("terminal approve idempotent: %d %v", code, out)
	}
	// 终态 reveal → 409
	r = httptest.NewRequest("GET", fmt.Sprintf("/api/platform/submissions/%d/reveal", intentID), nil)
	r.Header.Set("Authorization", "Bearer "+ownerJWT(t, s))
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 409 {
		t.Fatalf("terminal reveal must 409, got %d", rec.Code)
	}
}

func ownerJWT(t *testing.T, s *Server) string {
	t.Helper()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestApproveRequiresRunningEnvironment(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	fake, _ := fakeCTF2Submit(t)
	defer fake.Close()
	taskID := seedSubmissionTask(t, s, do, fake.URL)
	// 标记该题要求靶机运行中才能提交
	raw := []byte(`{"id":"c5","name":"审批题","category":"Web","difficulty":"easy","has_container":true,"requires_running_target_for_submit":true,"flag_completion_mode":"all","sub_flags":[{"id":"sf1","index":1,"points":10,"is_solved":false,"earned_points":0}]}`)
	if _, err := s.m.pg.Exec(`UPDATE platform_challenges SET raw_payload=$1 WHERE local_task_id=$2`, raw, taskID); err != nil {
		t.Fatal(err)
	}
	intentID := proposeForTest(t, do, taskID, "flag{need_env_ok}")
	// 环境未运行 → 409，状态回 approved
	code, _ := do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
	if code != 409 {
		t.Fatalf("no env must 409, got %d", code)
	}
	sub, _ := s.m.pg.PlatformSubmissionByID(intentID)
	if sub.State != db.SubStateApproved {
		t.Fatalf("state=%s want approved", sub.State)
	}
	// 环境 running 且未过期 → 允许提交
	var pcID int64
	_ = s.m.pg.QueryRow(`SELECT id FROM platform_challenges WHERE local_task_id=$1`, taskID).Scan(&pcID)
	expires := "2099-01-01T00:00:00Z"
	_ = s.m.pg.UpdatePlatformEnvironment(pcID, "env-1", "running", []string{"h:1"}, &expires)
	code, out := do("POST", fmt.Sprintf("/api/platform/submissions/%d/approve", intentID), map[string]any{"confirm": true})
	if code != 200 || out["state"] != "submitted" {
		t.Fatalf("running env must submit: %d %v", code, out)
	}
}
