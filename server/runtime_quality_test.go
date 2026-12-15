package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestRuntimeQualityOwnerAndProjection(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	user := func() db.User {
		u, err := pg.CreateUser(db.User{Username: "runtime-quality-" + serverUniqueSuffix(), DisplayName: "fixture", PassHash: "x", Role: db.RoleTrainee})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec("DELETE FROM users WHERE id=$1", u.ID) })
		return *u
	}
	a, b := user(), user()
	s := newRetroServer(pg)
	task, exp := newRetroTestTask(t, pg, &a.ID, "paused", true)
	seedRetroAuditEntry(t, pg, task)
	if _, err := pg.Exec(`INSERT INTO activity(exploration_id,worker,kind,summary,detail,created_at) VALUES
 ($1,'planner','round','omit-marker',NULL,now()-interval '5 minutes'),
 ($1,'planner','thinking','omit-marker','长度',now()-interval '2 minutes'),
 ($1,'planner','result','omit-marker','omit-marker',now()-interval '1 minute'),
 ($1,'planner','result','omit-marker','omit-marker',now()+interval '1 hour'),
 ($1,'other','result','omit-marker','omit-marker',now()-interval '1 minute')`, exp); err != nil {
		t.Fatal(err)
	}
	rec := retroRequest(s, a.ID, a.Role, http.MethodPost, "/api/runtime-retros", nil, fmt.Sprintf(`{"task_ids":["%d"]}`, task))
	var created struct {
		Results []struct {
			ID string `json:"report_id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || len(created.Results) != 1 || created.Results[0].ID == "" {
		t.Fatal("missing synthetic report")
	}
	id := created.Results[0].ID
	read := func(u db.User, want int) db.RuntimeQualityWindow {
		t.Helper()
		r := retroRequest(s, u.ID, u.Role, http.MethodGet, "/api/runtime-retros/"+id+"/quality", map[string]string{"id": id}, "")
		if r.Code != want || strings.Contains(r.Body.String(), "omit-marker") || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("status/privacy mismatch %d", r.Code)
		}
		var result db.RuntimeQualityWindow
		if want == 200 {
			if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	w := read(a, 200)
	if len(w.Events) != 3 || w.Events[0].Kind != "round" || w.Events[1].Chars == nil || *w.Events[1].Chars != 2 || w.Truncated || !w.Paused {
		t.Fatal("incorrect coverage, order or character count")
	}
	read(b, 404)
	if _, err := pg.Exec("UPDATE tasks SET owner_id=$2 WHERE id=$1", task, b.ID); err != nil {
		t.Fatal(err)
	}
	read(a, 404)
	read(b, 404)
}
