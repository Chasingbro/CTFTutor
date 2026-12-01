package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func sidebarTestUser(t *testing.T, d *DB) int64 {
	t.Helper()
	u, err := d.CreateUser(User{
		Username: "sidebar-" + uniqueSuffix(), DisplayName: "S", Role: RoleTrainee,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	return u.ID
}

func sidebarTestTarget() json.RawMessage {
	return json.RawMessage(`{"pageKey":"ctf","formKey":"challenge_draft","instanceId":"i1","label":"表单","route":"/ctf"}`)
}

func sidebarTestTurnRequest(clientID string) SidebarTurnRequest {
	return SidebarTurnRequest{
		ClientMessageID: clientID,
		Target:          sidebarTestTarget(),
		BaseRevision:    "rev-1",
		Fields:          json.RawMessage(`[]`),
		Context:         json.RawMessage(`{}`),
		Text:            "请帮我填题名",
	}
}

func createSidebarTestTurn(t *testing.T, d *DB, ownerID int64, convID, clientID string) (SidebarMessage, SidebarRun) {
	t.Helper()
	msg, run, created, err := d.CreateSidebarTurn(ownerID, convID, sidebarTestTurnRequest(clientID))
	if err != nil {
		t.Fatalf("CreateSidebarTurn: %v", err)
	}
	if !created {
		t.Fatalf("CreateSidebarTurn created=false for fresh clientMessageId %q", clientID)
	}
	return msg, run
}

func TestSidebarConversationOwnerIsolation(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	ownerA := sidebarTestUser(t, d)
	ownerB := sidebarTestUser(t, d)

	conv, err := d.CreateSidebarConversation(ownerA, "会话")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d.SidebarConversationForOwner(conv.ID, ownerA); err != nil || got.ID != conv.ID {
		t.Fatalf("owner A get = %+v err=%v", got, err)
	}
	if _, err := d.SidebarConversationForOwner(conv.ID, ownerB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owner B get err = %v, want sql.ErrNoRows", err)
	}
	list, err := d.ListSidebarConversations(ownerB, 50)
	if err != nil || len(list) != 0 {
		t.Fatalf("owner B list = %v err=%v", list, err)
	}
	if err := d.DeleteSidebarConversation(conv.ID, ownerB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owner B delete err = %v, want sql.ErrNoRows", err)
	}
	if _, err := d.SidebarConversationForOwner(conv.ID, ownerA); err != nil {
		t.Fatalf("owner A conversation must survive B delete: %v", err)
	}
}

func TestSidebarTurnIdempotencyAndConflict(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	owner := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(owner, "会话")
	if err != nil {
		t.Fatal(err)
	}

	msg1, run1 := createSidebarTestTurn(t, d, owner, conv.ID, "m-1")
	if run1.Status != SidebarRunQueued {
		t.Fatalf("run status = %s", run1.Status)
	}
	msg2, run2, created, err := d.CreateSidebarTurn(owner, conv.ID, sidebarTestTurnRequest("m-1"))
	if err != nil || created {
		t.Fatalf("replay created=%v err=%v", created, err)
	}
	if msg2.ID != msg1.ID || run2.ID != run1.ID {
		t.Fatalf("replay 未返回原消息/run: msg %d→%d run %s→%s", msg1.ID, msg2.ID, run1.ID, run2.ID)
	}

	if _, _, _, err := d.CreateSidebarTurn(owner, conv.ID, sidebarTestTurnRequest("m-2")); !errors.Is(err, ErrSidebarRunConflict) {
		t.Fatalf("并发第二轮 err = %v, want ErrSidebarRunConflict", err)
	}

	claimed, ok, err := d.ClaimSidebarRun(run1.ID)
	if err != nil || !ok || claimed.Status != SidebarRunRunning {
		t.Fatalf("claim = %+v ok=%v err=%v", claimed, ok, err)
	}
	if _, ok, _ := d.ClaimSidebarRun(run1.ID); ok {
		t.Fatal("running run 不应被再次 claim")
	}
	if status, err := d.FinishSidebarRun(run1.ID, SidebarRunCompleted, "", nil); err != nil || status != SidebarRunCompleted {
		t.Fatalf("finish = %s err=%v", status, err)
	}
	if status, err := d.FinishSidebarRun(run1.ID, SidebarRunFailed, "late", nil); err != nil || status != SidebarRunCompleted {
		t.Fatalf("终态被覆盖: status=%s err=%v", status, err)
	}

	// 终态后同会话可以开新 run。
	_, run3 := createSidebarTestTurn(t, d, owner, conv.ID, "m-2")
	if run3.Status != SidebarRunQueued {
		t.Fatalf("new run status = %s", run3.Status)
	}
	cancelled, terminalNow, err := d.RequestSidebarCancel(run3.ID, owner)
	if err != nil || !terminalNow || cancelled.Status != SidebarRunCancelled {
		t.Fatalf("cancel queued = %+v terminalNow=%v err=%v", cancelled, terminalNow, err)
	}
	if _, ok, _ := d.ClaimSidebarRun(run3.ID); ok {
		t.Fatal("已取消的 run 不应被 claim")
	}
	if _, _, err := d.RequestSidebarCancel(run3.ID, owner); !errors.Is(err, ErrSidebarRunTerminal) {
		t.Fatalf("重复取消 err = %v, want ErrSidebarRunTerminal", err)
	}
}

func TestSidebarEventsMonotonicReplay(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	ownerA := sidebarTestUser(t, d)
	ownerB := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(ownerA, "会话")
	if err != nil {
		t.Fatal(err)
	}
	_, run := createSidebarTestTurn(t, d, ownerA, conv.ID, "m-1")

	for i, typ := range []string{"run_started", "text", "run_finished"} {
		ev, err := d.AppendSidebarEvent(run.ID, typ, json.RawMessage(`{"n":1}`))
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
	events, err := d.ListSidebarEvents(run.ID, ownerA, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Seq != 2 || events[1].Seq != 3 {
		t.Fatalf("replay after=1 = %+v", events)
	}
	if _, err := d.ListSidebarEvents(run.ID, ownerB, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owner B events err = %v, want sql.ErrNoRows", err)
	}
}

func TestSidebarProposalsOwnerAndReceipt(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	ownerA := sidebarTestUser(t, d)
	ownerB := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(ownerA, "会话")
	if err != nil {
		t.Fatal(err)
	}
	_, run := createSidebarTestTurn(t, d, ownerA, conv.ID, "m-1")
	if _, ok, err := d.ClaimSidebarRun(run.ID); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}

	fields := json.RawMessage(`[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]`)
	proposal, err := d.CreateSidebarProposal(ownerA, conv.ID, run.ID, sidebarTestTarget(), "rev-1", fields)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Status != "pending" {
		t.Fatalf("proposal status = %s", proposal.Status)
	}
	if _, err := d.CreateSidebarProposal(ownerB, conv.ID, run.ID, sidebarTestTarget(), "rev-1", fields); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("跨 owner 建提案 err = %v, want sql.ErrNoRows", err)
	}
	if _, err := d.SidebarProposalForOwner(proposal.ID, ownerB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("跨 owner 读提案 err = %v", err)
	}
	// applied 只在 run completed 后允许（SFA-P2-03）。
	if _, err := d.UpdateSidebarProposalStatus(proposal.ID, ownerA, "applied"); !errors.Is(err, ErrSidebarProposalRunNotCompleted) {
		t.Fatalf("running run apply err = %v, want ErrSidebarProposalRunNotCompleted", err)
	}
	if status, err := d.FinishSidebarRun(run.ID, SidebarRunCompleted, "", nil); err != nil || status != SidebarRunCompleted {
		t.Fatalf("finish completed = %s err=%v", status, err)
	}

	applied, err := d.UpdateSidebarProposalStatus(proposal.ID, ownerA, "applied")
	if err != nil || applied.Status != "applied" {
		t.Fatalf("apply = %+v err=%v", applied, err)
	}
	if again, err := d.UpdateSidebarProposalStatus(proposal.ID, ownerA, "applied"); err != nil || again.Status != "applied" {
		t.Fatalf("重复 applied 应幂等: %+v err=%v", again, err)
	}
	if _, err := d.UpdateSidebarProposalStatus(proposal.ID, ownerA, "discarded"); !errors.Is(err, ErrSidebarProposalNotPending) {
		t.Fatalf("applied 后 discarded err = %v, want ErrSidebarProposalNotPending", err)
	}
}

// TestSidebarProposalApplyRequiresCompletedRun 覆盖 SFA-P2-03：applied 必须在 SQL 层
// 看到关联 run 已 completed；running/failed/cancelled 一律 ErrSidebarProposalRunNotCompleted。
func TestSidebarProposalApplyRequiresCompletedRun(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	owner := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(owner, "会话")
	if err != nil {
		t.Fatal(err)
	}
	fields := json.RawMessage(`[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]`)
	newPending := func(clientID string) (SidebarRun, SidebarProposal) {
		t.Helper()
		_, run := createSidebarTestTurn(t, d, owner, conv.ID, clientID)
		if _, ok, err := d.ClaimSidebarRun(run.ID); err != nil || !ok {
			t.Fatalf("claim %s ok=%v err=%v", clientID, ok, err)
		}
		p, err := d.CreateSidebarProposal(owner, conv.ID, run.ID, sidebarTestTarget(), "rev-1", fields)
		if err != nil {
			t.Fatalf("create proposal %s: %v", clientID, err)
		}
		return run, p
	}

	// running：拒绝，且提案保持 pending（不是走 stale/已处理分支）。
	run, p := newPending("m-running")
	if _, err := d.UpdateSidebarProposalStatus(p.ID, owner, "applied"); !errors.Is(err, ErrSidebarProposalRunNotCompleted) {
		t.Fatalf("running apply err = %v, want ErrSidebarProposalRunNotCompleted", err)
	}
	if cur, err := d.SidebarProposalForOwner(p.ID, owner); err != nil || cur.Status != "pending" {
		t.Fatalf("running 被拒后 = %+v err=%v, want pending", cur, err)
	}

	// failed：拒绝。
	if _, err := d.FinishSidebarRun(run.ID, SidebarRunFailed, "boom", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpdateSidebarProposalStatus(p.ID, owner, "applied"); !errors.Is(err, ErrSidebarProposalRunNotCompleted) {
		t.Fatalf("failed apply err = %v, want ErrSidebarProposalRunNotCompleted", err)
	}

	// cancelled：拒绝 applied，但 discarded 仍可用（丢弃不受 run 状态限制）。
	run2, p2 := newPending("m-cancelled")
	if _, _, err := d.RequestSidebarCancel(run2.ID, owner); err != nil {
		t.Fatal(err)
	}
	if status, err := d.FinishSidebarRun(run2.ID, SidebarRunCancelled, "", nil); err != nil || status != SidebarRunCancelled {
		t.Fatalf("finish cancelled = %s err=%v", status, err)
	}
	if _, err := d.UpdateSidebarProposalStatus(p2.ID, owner, "applied"); !errors.Is(err, ErrSidebarProposalRunNotCompleted) {
		t.Fatalf("cancelled apply err = %v, want ErrSidebarProposalRunNotCompleted", err)
	}
	if got, err := d.UpdateSidebarProposalStatus(p2.ID, owner, "discarded"); err != nil || got.Status != "discarded" {
		t.Fatalf("cancelled discarded = %+v err=%v", got, err)
	}

	// completed：允许。
	run3, p3 := newPending("m-completed")
	if status, err := d.FinishSidebarRun(run3.ID, SidebarRunCompleted, "", nil); err != nil || status != SidebarRunCompleted {
		t.Fatalf("finish completed = %s err=%v", status, err)
	}
	if got, err := d.UpdateSidebarProposalStatus(p3.ID, owner, "applied"); err != nil || got.Status != "applied" {
		t.Fatalf("completed apply = %+v err=%v", got, err)
	}
}

func TestSidebarImagesOwnerIsolation(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	ownerA := sidebarTestUser(t, d)
	ownerB := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(ownerA, "会话")
	if err != nil {
		t.Fatal(err)
	}
	img := SidebarImage{
		ID: NewSidebarID(), Mime: "image/png", SizeBytes: 128,
		Width: 1, Height: 1, StoredPath: conv.ID + "/x.png",
	}
	if err := d.AddSidebarImage(ownerA, conv.ID, img); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SidebarImageForOwner(conv.ID, img.ID, ownerB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("跨 owner 读图 err = %v", err)
	}
	if _, err := d.ListSidebarImages(conv.ID, ownerB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("跨 owner 列图 err = %v", err)
	}
	if got, err := d.SidebarImageForOwner(conv.ID, img.ID, ownerA); err != nil || got.ID != img.ID {
		t.Fatalf("owner 读图 = %+v err=%v", got, err)
	}
	stored, err := d.DeleteSidebarImage(conv.ID, img.ID, ownerA)
	if err != nil || stored != img.StoredPath {
		t.Fatalf("delete image = %q err=%v", stored, err)
	}
	if _, err := d.SidebarImageForOwner(conv.ID, img.ID, ownerA); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("删除后读图 err = %v", err)
	}
}

func TestSidebarRecoverInterruptedRuns(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	owner := sidebarTestUser(t, d)
	conv, err := d.CreateSidebarConversation(owner, "会话")
	if err != nil {
		t.Fatal(err)
	}
	_, run := createSidebarTestTurn(t, d, owner, conv.ID, "m-1")
	if _, ok, err := d.ClaimSidebarRun(run.ID); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}

	n, err := d.RecoverInterruptedSidebarRuns()
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("recover swept = %d, want >=1", n)
	}
	got, err := d.SidebarRunForOwner(run.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != SidebarRunFailed || got.Error != "interrupted" {
		t.Fatalf("recovered run = %+v", got)
	}
	if _, ok, _ := d.ClaimSidebarRun(run.ID); ok {
		t.Fatal("interrupted run 不应被自动重跑")
	}
}
