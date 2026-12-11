package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 崩溃窗口对账：apply 先写盘、再改 DB 状态。若进程在改状态前崩溃，磁盘已追加补丁
// 但提案仍是 proposed/applied 旧值。启动时 reconcile 应能根据「基线已落库但状态
// 未前进」识别出这种半应用，并把磁盘还原到 pre_apply_body。

// setupCrashFixture 造一个 ctf-web 技能文件与一条提案，返回路径与 id。
func setupCrashFixture(t *testing.T) (*Server, int64, string, string) {
	t.Helper()
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	webDir := filepath.Join(s.skillDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# Web\n\n## 概览\n原始正文。\n"
	skillPath := filepath.Join(webDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	owner, _ := spOwner(t, s, "crash-owner")
	batch := spBatch(t, s, owner.ID)
	finding, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "JWT", "skill": "ctf-web"}})
	pid, err := s.m.pg.CreateSkillProposal(owner.ID, batch, finding, "ctf-web", "- 崩溃窗口补丁")
	if err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, pid) })
	return s, pid, skillPath, orig
}

// 半应用：磁盘已追加、基线已落库，但 DB 状态仍是 proposed（模拟改状态前崩溃）。
func TestReconcileSkillApply_RestoresHalfApplied(t *testing.T) {
	s, pid, skillPath, orig := setupCrashFixture(t)

	p, err := s.m.pg.SkillProposalByID(pid)
	if err != nil || p == nil {
		t.Fatalf("load: %v", err)
	}
	// 走正常落盘（等价于崩溃前那一刻：文件已改、基线已写），但**不**改状态。
	if err := s.applySkillProposalToDisk(p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	afterApply, _ := os.ReadFile(skillPath)
	if string(afterApply) == orig {
		t.Fatal("precondition: file should be modified after apply")
	}
	if st := mustStatus(t, s, pid); st != "proposed" {
		t.Fatalf("precondition: status should still be proposed, got %s", st)
	}

	// 启动对账。
	if err := s.reconcileSkillApplyState(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	restored, _ := os.ReadFile(skillPath)
	if string(restored) != orig {
		t.Fatalf("reconcile should restore pre-apply body:\n got=%q\nwant=%q", string(restored), orig)
	}
}

// 正常 applied：基线存在且状态已是 applied → 不应回滚（补丁是有效的）。
func TestReconcileSkillApply_KeepsApplied(t *testing.T) {
	s, pid, skillPath, _ := setupCrashFixture(t)

	p, _ := s.m.pg.SkillProposalByID(pid)
	if err := s.applySkillProposalToDisk(p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// 模拟状态已推进到 applied。
	if ok, err := s.m.pg.SetSkillProposalState(pid, "applied", "", nil); err != nil || !ok {
		t.Fatalf("set applied: ok=%v err=%v", ok, err)
	}
	before, _ := os.ReadFile(skillPath)

	if err := s.reconcileSkillApplyState(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	after, _ := os.ReadFile(skillPath)
	if string(after) != string(before) {
		t.Fatalf("reconcile must not touch a properly applied proposal:\n before=%q\n after=%q", string(before), string(after))
	}
	if !strings.Contains(string(after), "崩溃窗口补丁") {
		t.Fatal("applied patch should remain in file")
	}
}

func mustStatus(t *testing.T, s *Server, id int64) string {
	t.Helper()
	p, err := s.m.pg.SkillProposalByID(id)
	if err != nil || p == nil {
		t.Fatalf("status load: %v", err)
	}
	return p.Status
}

var _ = db.SkillProposalProposed
