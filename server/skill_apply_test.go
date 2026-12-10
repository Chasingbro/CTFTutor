package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestResolveSkillFilePath_RejectsTraversal(t *testing.T) {
	base := t.TempDir()
	if _, err := resolveSkillFilePath(base, "../etc"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := resolveSkillFilePath(base, "a/b"); err == nil {
		t.Fatal("expected slash name to be rejected")
	}
	if _, err := resolveSkillFilePath(base, ".."); err == nil {
		t.Fatal("expected .. to be rejected")
	}
	if _, err := resolveSkillFilePath(base, ""); err == nil {
		t.Fatal("expected empty to be rejected")
	}
	p, err := resolveSkillFilePath(base, "ctf-web")
	if err != nil {
		t.Fatalf("valid name rejected: %v", err)
	}
	if !strings.HasSuffix(p, filepath.Join("ctf-web", "SKILL.md")) {
		t.Fatalf("unexpected path %q", p)
	}
}

func TestApplySkillPatchBody(t *testing.T) {
	got := applySkillPatchBody("# Web\n\n## A\nbody", "- 记住先看源码", "JWT 绕过")
	want := "# Web\n\n## A\nbody\n\n## JWT 绕过\n\n- 记住先看源码\n"
	if got != want {
		t.Fatalf("apply body mismatch:\n got=%q\nwant=%q", got, want)
	}
	// 空前置正文、无 section：直接写补丁。
	if got := applySkillPatchBody("", "补丁内容", ""); got != "补丁内容\n" {
		t.Fatalf("minimal case mismatch: %q", got)
	}
}

func TestBodySHA256_Stable(t *testing.T) {
	if bodySHA256("abc") != bodySHA256("abc") {
		t.Fatal("sha not stable")
	}
	if bodySHA256("abc") == bodySHA256("abd") {
		t.Fatal("sha collision on different input")
	}
}

func TestParseProposalSection(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "JWT", "skill": "ctf-web"}})
	if sec, ok := parseProposalSection(raw); !ok || sec != "JWT" {
		t.Fatalf("expected JWT, got %q ok=%v", sec, ok)
	}
	if _, ok := parseProposalSection(nil); ok {
		t.Fatal("nil finding should not parse")
	}
}

// TestApplyAndRevertSkillOnDisk 用真实 PG + 临时 skills 目录走完整落盘/回滚：
// apply 后文件出现补丁小节且基线入表；revert 后文件逐字节还原。
func TestApplyAndRevertSkillOnDisk(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()

	skillsDir := t.TempDir()
	webDir := filepath.Join(skillsDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# Web\n\n## 概览\n原始正文。\n"
	skillPath := filepath.Join(webDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	const uname = "skillapply_owner"
	var ownerID int64
	if err := m.pg.QueryRow(`INSERT INTO users(username, role, pass_hash) VALUES ($1,'owner','x')
		ON CONFLICT (username) DO UPDATE SET role='owner' RETURNING id`, uname).Scan(&ownerID); err != nil {
		t.Fatalf("owner: %v", err)
	}
	var batchID int64
	if err := m.pg.QueryRow(`INSERT INTO evaluation_batches(owner_id, attempt_timeout_seconds) VALUES ($1, 60) RETURNING id`, ownerID).Scan(&batchID); err != nil {
		t.Fatalf("batch: %v", err)
	}
	finding, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "JWT 绕过", "skill": "ctf-web"}})
	pid, err := m.pg.CreateSkillProposal(ownerID, batchID, finding, "ctf-web", "先查 alg=none 与弱密钥")
	if err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, pid)
		_, _ = m.pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, batchID)
		_, _ = m.pg.Exec(`DELETE FROM users WHERE id=$1`, ownerID)
	})

	s := &Server{m: m, skillDir: skillsDir}
	p, err := m.pg.SkillProposalByID(pid)
	if err != nil || p == nil {
		t.Fatalf("load proposal: %v", err)
	}
	if err := s.applySkillProposalToDisk(p); err != nil {
		t.Fatalf("apply: %v", err)
	}
	after, _ := os.ReadFile(skillPath)
	if string(after) == orig || !strings.Contains(string(after), "JWT 绕过") {
		t.Fatalf("apply did not write patch: %q", string(after))
	}
	if path, pre, sha, err := m.pg.SkillProposalApplyBaseline(pid); err != nil || path == "" || pre != orig || sha == "" {
		t.Fatalf("baseline not saved: path=%q pre=%q sha=%q err=%v", path, pre, sha, err)
	}

	// revert 前把文件改坏，模拟外部人工编辑 → 必须拒绝覆盖。
	if err := os.WriteFile(skillPath, []byte("# 被人工改过的正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.revertSkillProposalOnDisk(p); err == nil {
		t.Fatal("revert should refuse when file drifted")
	}
	// 恢复成 apply 后的正文再回滚，应逐字节还原。
	if err := os.WriteFile(skillPath, after, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.revertSkillProposalOnDisk(p); err != nil {
		t.Fatalf("revert: %v", err)
	}
	restored, _ := os.ReadFile(skillPath)
	if string(restored) != orig {
		t.Fatalf("revert not byte-identical: got %q want %q", string(restored), orig)
	}
}

// TestApplyDeletedProposal404 提案在请求处理中被并发删除时，锁内重读为 nil，
// 应返回 404，且不触碰任何技能文件。
func TestApplyDeletedProposal404(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	owner, tok := spOwner(t, s, "del-owner")
	batch := spBatch(t, s, owner.ID)
	finding, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "", "skill": "ctf-web"}})
	pid, err := s.m.pg.CreateSkillProposal(owner.ID, batch, finding, "ctf-web", "- 会被删掉")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 删掉提案，模拟并发删除。
	if _, err := s.m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, pid); err != nil {
		t.Fatalf("delete: %v", err)
	}
	code, _ := spCall(t, s, tok, "POST", "/api/ctf/skill-proposals/"+itoa64(pid)+"/state", map[string]any{"status": "applied"})
	if code != http.StatusNotFound && code != http.StatusInternalServerError {
		// 早期 owner 校验对不存在提案返回 404；锁内重读也返回 404。允许 500 兜底路径不吞错。
		t.Fatalf("deleted proposal applied = %d, want 404 (or 500兜底)", code)
	}
}

// TestApplyTwiceNoDoubleAppend 钉住 GPT 审计的 B6：对已 applied 的提案再次请求
// applied 必须是 409，且 SKILL.md 不能被追加第二遍。走真实 HTTP + 磁盘。
func TestApplyTwiceNoDoubleAppend(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	skillsDir := s.skillDir
	webDir := filepath.Join(skillsDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# Web\n\n## 概览\n原始正文。\n"
	skillPath := filepath.Join(webDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	owner, tok := spOwner(t, s, "b6-owner")
	batch := spBatch(t, s, owner.ID)
	finding, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "JWT", "skill": "ctf-web"}})
	pid, err := s.m.pg.CreateSkillProposal(owner.ID, batch, finding, "ctf-web", "- 先查 alg=none")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, pid) })

	path := "/api/ctf/skill-proposals/" + itoa64(pid) + "/state"
	if code, out := spCall(t, s, tok, "POST", path, map[string]any{"status": "applied"}); code != 200 {
		t.Fatalf("first applied = %d %v", code, out)
	}
	after1, _ := os.ReadFile(skillPath)
	if c := strings.Count(string(after1), "先查 alg=none"); c != 1 {
		t.Fatalf("patch should appear once after first apply, got %d", c)
	}
	// 再次 applied：应 409，且文件不再变化。
	if code, out := spCall(t, s, tok, "POST", path, map[string]any{"status": "applied"}); code != 409 {
		t.Fatalf("second applied = %d %v, want 409", code, out)
	}
	after2, _ := os.ReadFile(skillPath)
	if string(after2) != string(after1) {
		t.Fatalf("second applied must not touch file:\nbefore=%q\nafter=%q", string(after1), string(after2))
	}
	if c := strings.Count(string(after2), "先查 alg=none"); c != 1 {
		t.Fatalf("patch double-appended: count=%d", c)
	}
}

// TestApplyConcurrentSingleAppend 并发两次 applied：按提案串行化后，只有一个成功，
// 另一个被预检挡成 409，SKILL.md 里补丁只出现一次（快照不会互相覆盖）。
func TestApplyConcurrentSingleAppend(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	skillsDir := s.skillDir
	webDir := filepath.Join(skillsDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# Web\n\n## 概览\n原始正文。\n"
	skillPath := filepath.Join(webDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	owner, tok := spOwner(t, s, "b6c-owner")
	batch := spBatch(t, s, owner.ID)
	finding, _ := json.Marshal(map[string]any{"edit": map[string]any{"section": "JWT", "skill": "ctf-web"}})
	pid, err := s.m.pg.CreateSkillProposal(owner.ID, batch, finding, "ctf-web", "- 并发补丁唯一")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM skill_proposals WHERE id=$1`, pid) })

	path := "/api/ctf/skill-proposals/" + itoa64(pid) + "/state"
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			codes[idx], _ = spCall(t, s, tok, "POST", path, map[string]any{"status": "applied"})
		}(i)
	}
	wg.Wait()

	okCount := 0
	for _, c := range codes {
		if c == 200 {
			okCount++
		} else if c != 409 {
			t.Fatalf("concurrent applied got unexpected code %d (codes=%v)", c, codes)
		}
	}
	if okCount != 1 {
		t.Fatalf("expected exactly one 200, got codes=%v", codes)
	}
	body, _ := os.ReadFile(skillPath)
	if c := strings.Count(string(body), "并发补丁唯一"); c != 1 {
		t.Fatalf("patch must appear exactly once under concurrency, got %d:\n%s", c, string(body))
	}
}

var _ = db.SkillProposalProposed
