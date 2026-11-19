package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// predicate 探针会在服务器进程权限下执行任意 shell（probe/probe.go 的
// exec.CommandContext），作者权限必须收紧到 owner-only（去上游计划 §8.3 方案 A）。
// 这里覆盖三个非 owner 可达的 checkpoint 写入口：整卡更新、建题、草稿提交。

func predicateCheckpoint(id string) db.Checkpoint {
	return db.Checkpoint{
		ID: id, Title: "predicate", Weight: 1,
		Probe: probeJSON(map[string]any{"id": id, "type": "predicate",
			"spec": map[string]any{"script": "exit 0"}}),
	}
}

func flagCheckpoint(id, hash string) db.Checkpoint {
	return db.Checkpoint{
		ID: id, Title: "flag", Weight: 1,
		Probe: probeJSON(map[string]any{"id": id, "type": "flag_match",
			"spec": map[string]any{"expected_sha256": hash}}),
	}
}

func TestCoachCannotWritePredicateViaCard(t *testing.T) {
	s, doOwner := newCTFTestServer(t)
	hash := flagSHA256("flag{pred_card}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: hash},
	})
	coachTok := newRoleToken(t, s, "pred-card-coach", db.RoleCoach)
	var coachID int64
	if err := s.m.pg.QueryRow(`SELECT id FROM users WHERE username=$1`, "pred-card-coach").Scan(&coachID); err != nil {
		t.Fatal(err)
	}
	// 让 coach 成为该题归属者，从而通过 ensureManager（否则 403 可能只是
	// 不可见，而非 predicate 闸门）。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET owner_id=$2 WHERE id=$1`, mustParseInt64(taskID), coachID); err != nil {
		t.Fatal(err)
	}
	path := "/api/tasks/" + taskID + "/challenge-card"

	code := doAsToken(s, coachTok, "POST", path, map[string]any{
		"checkpoints": []db.Checkpoint{predicateCheckpoint("p1")},
	})
	if code != 403 {
		t.Fatalf("coach 写 predicate 整卡更新: want 403, got %d", code)
	}

	// coach 仍可写非 predicate 探针（正常教学编辑不受影响）。
	code = doAsToken(s, coachTok, "POST", path, map[string]any{
		"checkpoints": []db.Checkpoint{flagCheckpoint("flag", hash)},
	})
	if code != 200 {
		t.Fatalf("coach 写 flag_match 整卡更新: want 200, got %d", code)
	}

	code, out := doOwner("POST", path, map[string]any{
		"checkpoints": []db.Checkpoint{predicateCheckpoint("p1")},
	})
	if code != 200 {
		t.Fatalf("owner 写 predicate 整卡更新: want 200, got %d %v", code, out)
	}
}

func TestCoachCannotCreateChallengeWithPredicate(t *testing.T) {
	s, doOwner := newCTFTestServer(t)
	coachTok := newRoleToken(t, s, "pred-create-coach", db.RoleCoach)
	body := map[string]any{
		"description": "pred create", "goal": "g", "mode": "solve", "defer_start": true,
		"challenge_card": map[string]any{"category": "web"},
		"checkpoints":    []db.Checkpoint{predicateCheckpoint("p1")},
	}
	code := doAsToken(s, coachTok, "POST", "/api/tasks", body)
	if code != 403 {
		t.Fatalf("coach 建 predicate 题: want 403, got %d", code)
	}

	code, out := doOwner("POST", "/api/tasks", body)
	if code != 201 {
		t.Fatalf("owner 建 predicate 题: want 201, got %d %v", code, out)
	}
	id := mustParseInt64(out["id"].(string))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })
}

func TestCoachCannotCommitPredicateDraft(t *testing.T) {
	s, doOwner := newCTFTestServer(t)
	coachTok := newRoleToken(t, s, "pred-draft-coach", db.RoleCoach)
	draftBody := map[string]any{
		"name": "pred draft", "description": "predicate 草稿题面", "goal": "g", "mode": "solve",
		"checkpoints": []db.Checkpoint{predicateCheckpoint("p1")},
	}
	code, out := doAs(t, s, coachTok, "POST", "/api/ctf/drafts", draftBody)
	if code != 201 {
		t.Fatalf("coach 建草稿: want 201, got %d %v", code, out)
	}
	draftID := out["id"].(string)
	rev := int64(out["revision"].(float64))
	code, out = doAs(t, s, coachTok, "POST", "/api/ctf/drafts/"+draftID+"/commit", map[string]any{"revision": rev})
	if code != 403 {
		t.Fatalf("coach 提交 predicate 草稿: want 403, got %d %v", code, out)
	}

	code, out = doOwner("POST", "/api/ctf/drafts", draftBody)
	if code != 201 {
		t.Fatalf("owner 建草稿: want 201, got %d %v", code, out)
	}
	oid := out["id"].(string)
	orev := int64(out["revision"].(float64))
	code, out = doOwner("POST", "/api/ctf/drafts/"+oid+"/commit", map[string]any{"revision": orev})
	if code != 200 {
		t.Fatalf("owner 提交 predicate 草稿: want 200, got %d %v", code, out)
	}
	taskID := int64(out["task_id"].(float64))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(taskID) })
}
