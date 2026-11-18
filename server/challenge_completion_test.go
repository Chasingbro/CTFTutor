package server

import (
	"strconv"
	"testing"
)

// CTF 题不能以正常退出冒充解出：solve 任务在没有已验证 flag、也没有全部通过的
// checkpoint 时，收尾判定必须失败（否则引擎会落 done）。实现改动前该断言为红。
func TestCTFCompletionRequiresEvidence(t *testing.T) {
	s, do := newCTFTestServer(t)
	draftID := createAssistantTestDraft(t, do)
	code, out := commitDraft(do, draftID, 1)
	if code != 200 && code != 201 {
		t.Fatalf("commit = %d %v", code, out)
	}
	raw, ok := out["task_id"].(float64)
	if !ok || raw == 0 {
		t.Fatalf("missing task_id: %v", out)
	}
	tid := int64(raw)
	key := strconv.FormatInt(tid, 10)

	if allowed, why := s.engine.ctfCompletionAllowed(key); allowed {
		t.Fatal("没有验证证据的 solve 任务不得判完成")
	} else if why == "" {
		t.Fatal("阻止完成时应说明原因")
	}

	// checkpoint 有定义但没有任何探针通过 → 仍不得完成
	if _, err := s.m.pg.Exec(`INSERT INTO task_checkpoints(task_id, checkpoint_id, title, weight, probe)
		VALUES($1,'cp-1','回显',1.0,'{}'::jsonb)`, tid); err != nil {
		t.Fatal(err)
	}
	if allowed, why := s.engine.ctfCompletionAllowed(key); allowed || why == "" {
		t.Fatalf("checkpoint 未通过时不得完成: allowed=%v why=%q", allowed, why)
	}

	// 写入已验证 flag 后才允许完成
	card, mode, _, err := s.m.pg.TaskChallengeMeta(tid)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "solve" {
		t.Fatalf("mode = %q, want solve", mode)
	}
	card.VerifiedFlag = "flag{verified}"
	if err := s.m.pg.SetTaskChallengeMeta(tid, &card, nil, nil); err != nil {
		t.Fatal(err)
	}
	if allowed, why := s.engine.ctfCompletionAllowed(key); !allowed {
		t.Fatalf("已有已验证 flag 时应允许完成: why=%q", why)
	}
}
