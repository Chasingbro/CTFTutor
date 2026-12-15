package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Chasingbro/ctftutor/db"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStudyStatsAndReview(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	user := func() db.User {
		u, err := pg.CreateUser(db.User{Username: "study-" + serverUniqueSuffix(), DisplayName: "fixture", PassHash: "x", Role: db.RoleTrainee})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pg.Exec("DELETE FROM users WHERE id=$1", u.ID) })
		return *u
	}
	a, b := user(), user()
	task, exp := newRetroTestTask(t, pg, &a.ID, "paused", true)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pg.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE tasks SET first_run_at=now()-interval '1 day',benchmark_snapshot_at=now(),benchmark_snapshot='[{"unique_code":"z-1","category":"math","is_completed":true},{"unique_code":"z-2","category":"math","is_completed":false}]' WHERE id=$1`, task)
	for i, days := range []int{4, 10, 95, 6} {
		owner := a.ID
		if i == 3 {
			owner = b.ID
		}
		old, _ := newRetroTestTask(t, pg, &owner, "done", false)
		code := "z-3"
		if i > 1 {
			code = "z-4"
		}
		exec(`UPDATE tasks SET completed_at=now()-$2::integer*interval '1 day',benchmark_snapshot_at=now()-$2::integer*interval '1 day',benchmark_snapshot=$3::jsonb WHERE id=$1`, old, days, fmt.Sprintf(`[{"unique_code":"z-1","category":"math","is_completed":true},{"unique_code":"%s","category":"math","is_completed":true}]`, code))
	}
	exec(`INSERT INTO exploration_nodes(exploration_id,kind,payload,state) VALUES($1,'intent','{"challenge_key":"chal:z-1"}','running'),($1,'intent','{"challenge_key":"z-1"}','running')`, exp)
	exec(`UPDATE exploration_nodes SET study_run_since=clock_timestamp()-interval '1 minute' WHERE exploration_id=$1`, exp)
	exec(`UPDATE exploration_nodes SET state='paused' WHERE exploration_id=$1`, exp)
	exec(`UPDATE exploration_nodes SET state='running' WHERE exploration_id=$1`, exp)
	exec(`UPDATE exploration_nodes SET state='done' WHERE exploration_id=$1`, exp)
	s := newRetroServer(pg)
	mux := http.NewServeMux()
	s.registerTaskRuntimeRetroRoutes(mux)
	call := func(u db.User, url, body string, want int) []byte {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		ctx := context.WithValue(r.Context(), ctxUserID, u.ID)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxRole, u.Role)))
		if w.Code != want || strings.Contains(w.Body.String(), "DO-NOT-COPY") {
			t.Fatalf("route %s got %d want %d", url, w.Code, want)
		}
		return w.Body.Bytes()
	}
	url := fmt.Sprintf("/api/tasks/%d/study-stats", task)
	call(b, url, "", 404)
	var stats db.StudyStats
	if err := json.Unmarshal(call(a, url, "", 200), &stats); err != nil {
		t.Fatal(err)
	}
	c := stats.Current
	if c.Final != 1 || c.Total != 2 || c.Solved != 1 || c.Timed != 1 || *c.Average < 120000 || *c.Average > 125000 || len(stats.Categories) != 1 || stats.Categories[0].History.Final != 1 {
		t.Fatalf("stats %+v", stats)
	}
	seedRetroAuditEntry(t, pg, task)
	r := retroRequest(s, a.ID, a.Role, http.MethodPost, "/api/runtime-retros", nil, fmt.Sprintf(`{"task_ids":["%d"]}`, task))
	var id int64
	if err := pg.QueryRow("SELECT id FROM task_runtime_retro_reports WHERE task_id=$1", task).Scan(&id); err != nil {
		t.Fatalf("fixture %d %v", r.Code, err)
	}
	payload := json.RawMessage(`{"kb_proposals":[{"id":"kb-1","kind":"concept","name":"Mean","content":"definition"},{"id":"kb-2","kind":"concept","name":"mean","content":"other"}],"skill_proposals":[{"id":"skill-1","skill_name":"lesson","section":"part","patch_summary":"outline","patch":"DO-NOT-COPY"}]}`)
	if err := pg.FinishRuntimeRetroJudge(t.Context(), id, payload); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/runtime-retros/%d", id)
	path := func(pid string) string { return base + "/proposals/" + pid + "/study" }
	call(b, path("kb-1"), "{}", 404)
	call(a, path("kb-1"), `{"confirm":true}`, 409)
	call(a, path("kb-1"), `{"title":"flag{synthetic_hidden_marker}"}`, 422)
	call(a, path("kb-1"), `{"extra":true}`, 400)
	for _, pid := range []string{"kb-1", "kb-2", "skill-1"} {
		var m studyMaterial
		if err := json.Unmarshal(call(a, path(pid), "{}", 200), &m); err != nil {
			t.Fatal(err)
		}
		if pid == "kb-2" {
			if m.Existing == nil || *m.Existing != "definition" {
				t.Fatal("conflict not detected")
			}
			call(a, path(pid), fmt.Sprintf(`{"confirm":true,"revision":"%s"}`, m.Revision), 409)
			if err := json.Unmarshal(call(a, path(pid), `{"title":"new"}`, 200), &m); err != nil {
				t.Fatal(err)
			}
		}
		req := fmt.Sprintf(`{"confirm":true,"revision":"%s","title":"%s"}`, m.Revision, m.Title)
		call(a, path(pid), req, 201)
		call(a, path(pid), req, 409)
	}
	var list []studyMaterial
	if err := json.Unmarshal(call(a, base+"/study-materials", "", 200), &list); err != nil || len(list) != 3 {
		t.Fatal("missing audit list")
	}
	call(b, base+"/study-materials", "", 404)
	exec("UPDATE tasks SET owner_id=$2 WHERE id=$1", task, b.ID)
	call(a, base+"/study-materials", "", 404)
	call(b, base+"/study-materials", "", 404)
}
