package server

import (
	"fmt"
	"net/http"
	"runtime"
	"testing"
)

// arenaAbsoluteFileRefs 返回当前运行平台上合法的原生绝对路径 file: 引用。路径都是
// 假的，创建/更新只落库引用字符串，不读取目标文件。
func arenaAbsoluteFileRefs() []string {
	if runtime.GOOS == "windows" {
		return []string{
			`file:D:\secrets\arena\pat.txt`,           // 盘符 + 反斜杠
			`file:D:/secrets/arena/pat.txt`,           // 盘符 + 正斜杠
			`file:D:\Program Files\arena pat\pat.txt`, // 含空格
			`file:D:/Program Files/arena pat/pat.txt`, // 含空格（正斜杠）
		}
	}
	return []string{
		"file:/var/tmp/arena-secrets/pat.txt",
		"file:/var/tmp/arena secrets/pat.txt",
	}
}

// TestArenaCredentialRefAcceptsPlatformAbsoluteFilePaths 覆盖 N1：Arena 的绝对路径
// 判定必须跟随运行平台，Windows 原生 file:D:\... 与 file:D:/... 都要能创建。
func TestArenaCredentialRefAcceptsPlatformAbsoluteFilePaths(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	for i, ref := range arenaAbsoluteFileRefs() {
		label := fmt.Sprintf("arena-abs-%d-%s", i, serverUniqueSuffix())
		code, out := do("POST", "/api/platform/accounts", map[string]any{
			"label": label, "adapter_key": "arena", "identity_kind": "pat", "credential_ref": ref,
		})
		if code != http.StatusOK {
			t.Fatalf("平台原生绝对路径 %q 应创建成功: %d %v", ref, code, out)
		}
		id := int64(out["id"].(float64))
		cleanupAccount(t, s, id)
		if _, _, got, _, _ := accountRow(t, s, id); got != ref {
			t.Fatalf("credential_ref 落库值被改写: want %q got %q", ref, got)
		}
	}
}

// TestArenaCredentialRefRejectsRelativeFilePaths 覆盖 N1 的另一半：Arena 继续拒绝
// 相对路径，且被拒请求不新增账号。
func TestArenaCredentialRefRejectsRelativeFilePaths(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	label := "arena-rel-" + serverUniqueSuffix()
	for _, ref := range []string{
		"file:secrets/arena.txt",
		"file:./secrets/arena.txt",
		`file:..\secrets\arena.txt`,
		"file:secrets",
	} {
		code, out := do("POST", "/api/platform/accounts", map[string]any{
			"label": label, "adapter_key": "arena", "identity_kind": "pat", "credential_ref": ref,
		})
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("arena 相对路径 %q 应 422: %d %v", ref, code, out)
		}
	}
	var created int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM platform_accounts WHERE label=$1`, label).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if created != 0 {
		t.Fatalf("被拒的相对路径仍新增了 %d 个账号", created)
	}
}

// TestCTF2CredentialRefKeepsRelativeFileReference 覆盖 N1 的兼容性回归：ctf2 解析器
// 历来直接 os.ReadFile 后缀，相对 file: 引用既可用就必须仍能创建与重供；通用安全层
// （裸 PAT、未知 scheme）继续拒绝。
func TestCTF2CredentialRefKeepsRelativeFileReference(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)

	id := createAccount(t, do, map[string]any{
		"identity_kind": "agent", "credential_ref": "file:secrets/ctf2.token", // 默认 ctf2
	})
	cleanupAccount(t, s, id)
	if _, _, ref, _, _ := accountRow(t, s, id); ref != "file:secrets/ctf2.token" {
		t.Fatalf("ctf2 相对 file: 引用创建后落库值不符: %q", ref)
	}

	// 重供同一 ref 与换成另一条相对 ref 都必须放行。
	for _, next := range []string{"file:secrets/ctf2.token", "file:secrets/ctf2-rotated.token"} {
		code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
			"credential_ref": next,
		})
		if code != http.StatusOK {
			t.Fatalf("ctf2 重供相对 file: 引用 %q 应成功: %d %v", next, code, out)
		}
		if _, _, ref, _, _ := accountRow(t, s, id); ref != next {
			t.Fatalf("ctf2 更新后 credential_ref 不符: want %q got %q", next, ref)
		}
	}

	// 通用安全层仍对 ctf2 生效：裸 PAT 与未知 scheme 不落库，既有引用不变。
	for _, bad := range []string{"ctf2_pat_9f3c2d", "vault:secret/ctf2"} {
		code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{
			"credential_ref": bad,
		})
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("ctf2 非法 credential_ref %q 应 422: %d %v", bad, code, out)
		}
		if _, _, ref, _, _ := accountRow(t, s, id); ref != "file:secrets/ctf2-rotated.token" {
			t.Fatalf("被拒更新改动了 ctf2 既有 credential_ref: %q", ref)
		}
	}
}
