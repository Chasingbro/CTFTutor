package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform/ctf2"
	"github.com/Autumn-27/artex/probe"
)

func fakeCTF2Commit(t *testing.T, withFile bool, fileStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/open/v1/user/practice/g2/challenges/c2/":
			ch := map[string]any{
				"id": "c2", "name": "提交测试题", "category": "Web", "difficulty": "easy",
				"flag_completion_mode": "all", "has_container": false,
				"sub_flags": []map[string]any{{"id": "sf1", "index": 1, "points": 10, "is_solved": false, "earned_points": 0}},
				"files":     []any{},
			}
			if withFile {
				ch["files"] = []map[string]any{{"id": "f1", "name": "../evil a.zip", "size": 4, "mime_type": "application/zip"}}
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": ch})
		case r.URL.Path == "/api/open/v1/user/practice/g2/challenges/c2/files/f1/download/":
			if fileStatus >= 400 {
				w.WriteHeader(fileStatus)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"file_id": "f1", "file_name": "a.zip", "size": 4, "url": "http://" + r.Host + "/blob", "expires_at": "2026-11-14T00:00:00Z",
			}})
		case r.URL.Path == "/blob":
			w.Write([]byte("ZIP!"))
		default:
			w.WriteHeader(404)
		}
	}))
}

func seedAlignedPlatformChallenge(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), base string, ground, cid string) (int64, string) {
	t.Helper()
	s.platformBase = base
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "commit-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create account: %d %v", code, out)
	}
	acctID := int64(out["id"].(float64))
	code, out = do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": acctID, "ground": ground, "challenge_ids": []string{cid},
	})
	if code != 200 {
		t.Fatalf("preview: %d %v", code, out)
	}
	key := fmt.Sprintf("ctf2:%d:practice:%s:%s", acctID, ground, cid)
	code, out = do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": acctID, "ground": ground, "challenge_ids": []string{cid},
		"overrides": map[string]map[string]string{key: {"category": "web"}},
	})
	if code != 200 {
		t.Fatalf("override preview: %d %v", code, out)
	}
	return acctID, key
}

func TestCommitBuildsPlatformTask(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.pull_enabled", "1")
	fake := fakeCTF2Commit(t, false, 200)
	defer fake.Close()
	_, key := seedAlignedPlatformChallenge(t, s, do, fake.URL, "g2", "c2")

	var before int64
	_ = s.m.pg.QueryRow(`SELECT COALESCE(max(id),0) FROM tasks`).Scan(&before)
	code, out := do("POST", "/api/platform/pull/commit", map[string]any{"remote_keys": []string{key}, "mode": "solve"})
	if code != 200 {
		t.Fatalf("commit: %d %v", code, out)
	}
	items := out["items"].([]any)
	taskID := int64(items[0].(map[string]any)["task_id"].(float64))
	if taskID <= before {
		t.Fatalf("no task created: %d <= %d", taskID, before)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || mode != "solve" || card.Origin != "ctf2" || card.VerifyMode != "manual" || card.Category != "web" {
		t.Fatalf("card wrong: %+v mode=%s err=%v", card, mode, err)
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil || len(cps) != 1 || cps[0].ID != "platform" {
		t.Fatalf("checkpoint wrong: %+v err=%v", cps, err)
	}
	p, err := probe.Parse(cps[0].Probe)
	if err != nil || p.Type != probe.TypePlatformSubmission {
		t.Fatalf("probe wrong: %+v err=%v", p, err)
	}
	// 幂等：同 key 再 commit 返回既有任务
	code, out = do("POST", "/api/platform/pull/commit", map[string]any{"remote_keys": []string{key}, "mode": "solve"})
	if code != 200 || int64(out["items"].([]any)[0].(map[string]any)["task_id"].(float64)) != taskID {
		t.Fatalf("commit not idempotent: %d %v", code, out)
	}
}

func TestCommitRollbackOnAttachmentFailure(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.pull_enabled", "1")
	fake := fakeCTF2Commit(t, true, 404)
	defer fake.Close()
	_, key := seedAlignedPlatformChallenge(t, s, do, fake.URL, "g2", "c2")

	var before int64
	_ = s.m.pg.QueryRow(`SELECT COALESCE(max(id),0) FROM tasks`).Scan(&before)
	code, _ := do("POST", "/api/platform/pull/commit", map[string]any{"remote_keys": []string{key}, "mode": "solve"})
	if code != 502 {
		t.Fatalf("attachment failure must 502, got %d", code)
	}
	var after int64
	_ = s.m.pg.QueryRow(`SELECT COALESCE(max(id),0) FROM tasks`).Scan(&after)
	if after != before {
		t.Fatalf("rollback left orphan task: %d -> %d", before, after)
	}
}

func TestParseAccessHosts(t *testing.T) {
	main, hosts, err := parseAccessHosts([]ctf2.AccessURL{
		{Type: "http", URL: "http://10.0.0.5:8080"},
		{Type: "nc", URL: "target.example:1337", NCSsl: true},
		{Type: "http", URL: "http://10.0.0.5:9090"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if main != "http://10.0.0.5:8080" {
		t.Fatalf("main=%s", main)
	}
	if len(hosts) != 2 || hosts[0].kind != "ip" || hosts[1].kind != "subdomain" {
		t.Fatalf("hosts=%+v", hosts)
	}
	if _, _, err := parseAccessHosts([]ctf2.AccessURL{{Type: "nc", URL: "10.0.0.0/24"}}); err == nil {
		t.Fatal("CIDR must be rejected")
	}
	if _, _, err := parseAccessHosts([]ctf2.AccessURL{{Type: "http", URL: "http://*.example.com"}}); err == nil {
		t.Fatal("wildcard must be rejected")
	}
}

func TestDispatchPrecheckPlatformContainer(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	// 直接造平台账本 + 本地 coach 任务（不启动引擎）
	task, err := s.m.CreateTaskWithOptions("容器题", "拿到 flag", db.TaskCreateOptions{Name: "容器题"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustParseInt64(task.ID)
	mode := "coach"
	card := db.ChallengeCard{Category: "web", HintBudget: 5, VerifyMode: "manual"}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, &mode, nil); err != nil {
		t.Fatal(err)
	}
	acctID, err := s.m.pg.CreatePlatformAccount("pc-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"c9","name":"容器题","category":"Web","difficulty":"easy","has_container":true,"flag_completion_mode":"all"}`)
	var pcID int64
	if err := s.m.pg.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256,suite_mode,submission_type,alignment_status,local_task_id)
		VALUES ($1,'g9','c9',$2,$3,'sha','all','flag','aligned',$4) RETURNING id`, acctID, "rk-"+serverUniqueSuffix(), raw, taskID).Scan(&pcID); err != nil {
		t.Fatal(err)
	}
	// ConnectionInfo 为空 → start 409
	code, _ := do("POST", fmt.Sprintf("/api/tasks/%d/start", taskID), map[string]any{"start_engine": false})
	if code != 409 {
		t.Fatalf("empty connection_info must 409, got %d", code)
	}
	// 账本地址与卡不一致 → 仍 409
	_ = s.m.pg.UpdatePlatformEnvironment(pcID, "env1", "running", []string{"http://10.0.0.7:8080"}, nil)
	code, _ = do("POST", fmt.Sprintf("/api/tasks/%d/start", taskID), map[string]any{"start_engine": false})
	if code != 409 {
		t.Fatalf("stale connection_info must 409, got %d", code)
	}
	// 卡与账本一致 → 放行（coach 只派发）
	card.ConnectionInfo = "http://10.0.0.7:8080"
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, nil); err != nil {
		t.Fatal(err)
	}
	code, out := do("POST", fmt.Sprintf("/api/tasks/%d/start", taskID), map[string]any{"start_engine": false, "target_authorized": true})
	if code != 200 {
		t.Fatalf("matching env must pass, got %d %v", code, out)
	}
}
