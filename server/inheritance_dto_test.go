package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

func TestDetachedFindingHasNoTaskAccess(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	s := &Server{}
	if s.canAccessFinding(r, &db.DBFinding{}) {
		t.Fatal("a detached finding has no task authorization")
	}
	if s.canAccessFinding(r, nil) {
		t.Fatal("a missing finding has no task authorization")
	}
}

func TestAttachedFindingAllowsOwner(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxUserID, int64(1))
	ctx = context.WithValue(ctx, ctxRole, db.RoleOwner)
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	taskID := int64(1)
	if !(&Server{}).canAccessFinding(r, &db.DBFinding{TaskID: &taskID}) {
		t.Fatal("the owner should retain access to an attached finding")
	}
}

func TestFindingsListRequiresTask(t *testing.T) {
	for _, query := range []string{"", "?task=", "?task=%20%09"} {
		req := httptest.NewRequest(http.MethodGet, "/api/exploration/findings"+query, nil)
		res := httptest.NewRecorder()
		(&Server{}).findings(res, req)
		if res.Code != http.StatusBadRequest {
			t.Errorf("query %q: got status %d, want %d", query, res.Code, http.StatusBadRequest)
		}
	}
}

func TestInheritedDTOProvenance(t *testing.T) {
	createdAt := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.UTC)
	node := &db.Node{
		ID:           41,
		Kind:         db.KindFinding,
		Payload:      json.RawMessage(`{"vulnclass":"xss","severity":"high","summary":"source finding"}`),
		State:        "confirmed",
		CreatedAt:    createdAt,
		SourceTaskID: 7,
		Inherited:    true,
	}

	nodeDTO := taskNodeDTO(node)
	if !nodeDTO.Inherited || nodeDTO.SourceTaskID != "7" {
		t.Fatalf("node provenance lost: %+v", nodeDTO)
	}
	finding := findingDTOsForOwner("7", "source", []*db.Node{node}, nil, nil)
	if len(finding) != 1 || !finding[0].Inherited || finding[0].SourceTaskID != "7" || finding[0].TaskID != "7" {
		t.Fatalf("finding provenance lost: %+v", finding)
	}

	intentID := int64(44)
	activity := activityDTO(db.Activity{
		ID:           45,
		NodeID:       &intentID,
		CreatedAt:    createdAt,
		SourceTaskID: 7,
		Inherited:    true,
	})
	if !activity.Inherited || activity.SourceTaskID != "7" || activity.IntentID != "44" {
		t.Fatalf("activity provenance lost: %+v", activity)
	}
	assetRef := coverageAssetRefDTO(db.AssetRef{
		ID: 46, Kind: db.KindFact, State: "confirmed", Summary: "source fact", SourceTaskID: 7, Inherited: true,
	})
	if !assetRef.Inherited || assetRef.SourceTaskID != "7" {
		t.Fatalf("asset ref provenance lost: %+v", assetRef)
	}
}

func TestInheritedIntentResultOnlyAllowsHistory(t *testing.T) {
	for _, state := range []string{"done", "blocked", "exhausted", "stopped"} {
		if !inheritedIntentResult(state) {
			t.Errorf("terminal state %q should be inherited history", state)
		}
	}
	for _, state := range []string{"open", "running", ""} {
		if inheritedIntentResult(state) {
			t.Errorf("live state %q must not enter inherited history", state)
		}
	}
}

func TestInheritedGraphSnapshotFiltersLiveIntentsAndEdges(t *testing.T) {
	nodes := []*db.Node{
		{ID: 1, Kind: db.KindFact, State: "confirmed"},
		{ID: 2, Kind: db.KindIntent, State: "running"},
		{ID: 3, Kind: db.KindIntent, State: "done"},
		{ID: 4, Kind: db.KindFinding, State: "confirmed"},
	}
	edges := []db.Edge{
		{From: 1, Rel: db.RelDerivedFrom, To: 2},
		{From: 1, Rel: db.RelDerivedFrom, To: 3},
		{From: 3, Rel: db.RelYields, To: 4},
	}

	gotNodes, gotEdges := inheritedGraphSnapshot(nodes, edges, 77)
	if len(gotNodes) != 3 {
		t.Fatalf("expected fact, terminal intent and finding; got %+v", gotNodes)
	}
	for _, node := range gotNodes {
		if node.ID == 2 {
			t.Fatal("running inherited intent leaked into graph snapshot")
		}
		if !node.Inherited || node.SourceTaskID != 77 {
			t.Fatalf("source provenance missing: %+v", node)
		}
	}
	if len(gotEdges) != 2 {
		t.Fatalf("edge referencing hidden live intent was not removed: %+v", gotEdges)
	}
	for _, edge := range gotEdges {
		if edge.From == 2 || edge.To == 2 {
			t.Fatalf("live intent id leaked through edge: %+v", edge)
		}
	}
}

func TestFindingProvenanceInTask(t *testing.T) {
	task := &Task{ID: "10", SourceTaskIDs: []int64{7, 8}}

	local := int64(10)
	if source, inherited, allowed := findingProvenanceInTask(task, &local); !allowed || inherited || source != "" {
		t.Fatalf("local finding: source=%q inherited=%v allowed=%v", source, inherited, allowed)
	}
	sourceID := int64(7)
	if source, inherited, allowed := findingProvenanceInTask(task, &sourceID); !allowed || !inherited || source != "7" {
		t.Fatalf("direct source finding: source=%q inherited=%v allowed=%v", source, inherited, allowed)
	}
	unrelated := int64(6)
	if _, _, allowed := findingProvenanceInTask(task, &unrelated); allowed {
		t.Fatal("unrelated finding must not be readable through task context")
	}
	if _, _, allowed := findingProvenanceInTask(task, nil); allowed {
		t.Fatal("detached finding must not be readable through task context")
	}
}

func TestFindingRoutesEnforceTaskOwnership(t *testing.T) {
	s, _ := newCTFTestServer(t)
	newUser := func(label string) (*db.User, string) {
		t.Helper()
		u, err := s.m.pg.CreateUser(db.User{
			Username: label + "-" + serverUniqueSuffix(), DisplayName: label, Role: db.RoleTrainee,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
		token, err := signJWTFor(s.jwtKey, u)
		if err != nil {
			t.Fatal(err)
		}
		return u, token
	}
	ownerUser, owner := newUser("finding-owner")
	otherUser, other := newUser("finding-other")
	ownerTask, err := s.m.CreateTaskWithOptions("finding owner task", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	otherTask, err := s.m.CreateTaskWithOptions("finding other task", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.DeleteTask(ownerTask.ID, DeleteTaskOptions{})
		_, _ = s.m.DeleteTask(otherTask.ID, DeleteTaskOptions{})
	})
	ownerTaskID := mustTaskID(t, ownerTask.ID)
	otherTaskID := mustTaskID(t, otherTask.ID)
	if err := s.m.pg.SetTaskOwner(ownerTaskID, ownerUser.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetTaskOwner(otherTaskID, otherUser.ID); err != nil {
		t.Fatal(err)
	}
	findingID, err := s.m.pg.AddFinding(ownerTaskID, 0, "observation", "synthetic", db.SeverityLow, "owner-only", "", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM findings WHERE id=$1`, findingID) })
	base := fmt.Sprintf("/api/exploration/findings/%d", findingID)
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, base, nil},
		{http.MethodGet, base + "/lineage", nil},
		{http.MethodPatch, base, map[string]any{"status": "confirmed"}},
		{http.MethodDelete, base, nil},
	} {
		if code := doAsToken(s, other, tc.method, tc.path, tc.body); code != http.StatusNotFound {
			t.Errorf("other user %s %s = %d, want 404", tc.method, tc.path, code)
		}
	}
	if code := doAsToken(s, owner, http.MethodGet, base, nil); code != http.StatusOK {
		t.Fatalf("owner GET finding = %d, want 200", code)
	}
	if code := doAsToken(s, owner, http.MethodPatch, base, map[string]any{"status": "confirmed"}); code != http.StatusOK {
		t.Fatalf("owner PATCH finding = %d, want 200", code)
	}
	if code := doAsToken(s, owner, http.MethodGet, "/api/exploration/findings?task="+ownerTask.ID, nil); code != http.StatusOK {
		t.Fatalf("owner list findings = %d, want 200", code)
	}
	if code := doAsToken(s, other, http.MethodGet, "/api/exploration/findings?task="+ownerTask.ID, nil); code != http.StatusNotFound {
		t.Fatalf("other user list owner findings = %d, want 404", code)
	}
}
