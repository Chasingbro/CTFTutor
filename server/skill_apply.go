package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// skillProposalApplyMaxBytes 限制补丁总长，与门禁的 patch 上限一致（2000 字节），
// 避免把超大文本写进 SKILL.md。
const skillProposalApplyMaxBytes = 2000

var (
	errSkillFileMissing   = errors.New("技能文件不存在")
	errSkillRollbackDrift = errors.New("技能正文已被外部修改，拒绝回滚以免覆盖人工编辑")
)

// resolveSkillFilePath 把技能名映射为 skills/<name>/SKILL.md 的绝对路径，
// 拒绝任何越界（技能名带路径分隔符 / ..）的情况——技能名来自数据库，不可信。
//
// 仅做词法约束不够：合法名字下若 skills/<name> 是指向目录外的 symlink/junction，
// 读写会落到外部目录。因此对已存在的前缀做 EvalSymlinks，把真实路径再与真实
// skills 根比较；不存在的部分（首次创建）沿用词法结果。
func resolveSkillFilePath(skillsDir, skill string) (string, error) {
	skill = strings.TrimSpace(skill)
	if skillsDir == "" || skill == "" {
		return "", fmt.Errorf("技能目录或技能名为空")
	}
	base := filepath.Clean(skillsDir)
	if skill != filepath.Base(skill) || skill == "." || skill == ".." {
		return "", fmt.Errorf("非法技能名 %q", skill)
	}
	p := filepath.Join(base, skill, "SKILL.md")
	rel, err := filepath.Rel(base, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("技能路径越界")
	}
	// 真实路径校验：解析 base 与待写入目录的符号链接，确认最终仍在 base 之内。
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("解析 skills 根目录失败: %w", err)
	}
	dir := filepath.Dir(p)
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		relReal, relErr := filepath.Rel(realBase, realDir)
		if relErr != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("技能目录经链接逃逸出 skills 根目录")
		}
	}
	return p, nil
}

// applySkillPatchBody 把补丁以「追加小节」的形式拼到正文末尾：
// 补丁本身是若干行 markdown（不含 frontmatter），整体作为一个新段落追加。
// 返回写入后的完整正文，便于落盘并计算指纹。
func applySkillPatchBody(preBody, patch, section string) string {
	body := strings.TrimRight(preBody, "\n")
	var b strings.Builder
	b.WriteString(body)
	if body != "" {
		b.WriteString("\n\n")
	}
	heading := strings.TrimSpace(section)
	if heading != "" && !strings.HasPrefix(heading, "#") {
		heading = "## " + heading
	}
	if heading != "" {
		b.WriteString(heading)
		b.WriteString("\n\n")
	}
	b.WriteString(strings.TrimSpace(patch))
	b.WriteString("\n")
	return b.String()
}

// bodySHA256 返回正文的 hex 指纹，用于回滚前校验「文件仍是当初写入的那份」。
func bodySHA256(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// writeSkillBody 原子写回：先写临时文件再 rename，避免半截文件。
func writeSkillBody(path, body string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".skill-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// snapshotSkillFile 读取提案目标技能文件的当前完整正文，作为一次改盘操作的
// 撤销点。文件不存在时返回空正文（若后续 revert 命中「未落过盘」会放行）。
func (s *Server) snapshotSkillFile(p *db.SkillProposal) (path, body string, err error) {
	path, err = resolveSkillFilePath(s.skillDir, p.Skill)
	if err != nil {
		return "", "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, "", nil
		}
		return "", "", err
	}
	return path, string(raw), nil
}

// applySkillProposalToDisk 把提案的补丁追加进 skills/<skill>/SKILL.md，并把
// reconcileSkillApplyState 在服务启动时对账技能补丁的崩溃窗口：扫描「磁盘已落盘、
// 但状态仍是 proposed」的提案（基线三列非空但状态未推进），把磁盘还原到 pre_apply_body。
// 这样崩溃留下的半应用不会污染离线知识库（补丁未获 applied 认可）。
//
// 只还原「当前文件仍等于当初写入的 applied_body_sha256」的情况：若文件已被人工或
// 后续改动覆盖，指纹不符，只记录不覆盖，避免抹掉新内容。
func (s *Server) reconcileSkillApplyState() error {
	list, err := s.m.pg.ListHalfAppliedSkillProposals()
	if err != nil {
		return err
	}
	for _, h := range list {
		if strings.TrimSpace(h.Path) == "" {
			continue
		}
		cur, rerr := os.ReadFile(h.Path)
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				// 文件没了：清掉基线，避免下次再被判半应用。
				_ = s.m.pg.SetSkillProposalApplyBaseline(h.ID, "", "", "")
				continue
			}
			log.Printf("[skill-apply] reconcile #%d 读取 %s 失败: %v", h.ID, h.Path, rerr)
			continue
		}
		if bodySHA256(string(cur)) != h.AppliedSHA {
			// 文件已被改动，不动它；清基线使其不再反复被判半应用。
			log.Printf("[skill-apply] reconcile #%d 文件已被改动，跳过还原", h.ID)
			_ = s.m.pg.SetSkillProposalApplyBaseline(h.ID, "", "", "")
			continue
		}
		if werr := writeSkillBody(h.Path, h.PreBody); werr != nil {
			log.Printf("[skill-apply] reconcile #%d 还原 %s 失败: %v", h.ID, h.Path, werr)
			continue
		}
		// 还原后清基线，提案回到「从未应用」的干净状态。
		_ = s.m.pg.SetSkillProposalApplyBaseline(h.ID, "", "", "")
		log.Printf("[skill-apply] reconcile #%d 已还原崩溃窗口的半应用补丁", h.ID)
	}
	return nil
}

// applySkillProposalToDisk 把提案的补丁追加进 skills/<skill>/SKILL.md，并把
// 回滚基线（路径 / 旧正文 / 写入后指纹）存进提案行。门禁已保证补丁形态合法，
// 这里再做一次大小上限校验作为纵深防御。
//
// 崩溃窗口：本函数先写盘、再写基线，随后调用方再改 DB 状态。若进程在「写盘后、
// 改状态前」崩溃，磁盘已追加补丁但状态仍是 proposed。启动时 reconcileSkillApplyState
// 会据此还原（基线非空 + 状态仍 proposed = 半应用）。
func (s *Server) applySkillProposalToDisk(p *db.SkillProposal) error {
	if len(p.Patch) > skillProposalApplyMaxBytes {
		return fmt.Errorf("补丁超过 %d 字节上限", skillProposalApplyMaxBytes)
	}
	path, err := resolveSkillFilePath(s.skillDir, p.Skill)
	if err != nil {
		return err
	}
	preRaw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errSkillFileMissing
		}
		return err
	}
	preBody := string(preRaw)
	section := ""
	if f, ok := parseProposalSection(p.Finding); ok {
		section = f
	}
	newBody := applySkillPatchBody(preBody, p.Patch, section)
	if err := writeSkillBody(path, newBody); err != nil {
		return err
	}
	return s.m.pg.SetSkillProposalApplyBaseline(p.ID, path, preBody, bodySHA256(newBody))
}

// revertSkillProposalOnDisk 把 SKILL.md 还原成 apply 前的正文；若当前文件已被
// 人工改成别的内容（指纹不符），拒绝覆盖，返回 errSkillRollbackDrift。
func (s *Server) revertSkillProposalOnDisk(p *db.SkillProposal) error {
	path, preBody, appliedSha, err := s.m.pg.SkillProposalApplyBaseline(p.ID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" || appliedSha == "" {
		// 未落过盘（历史提案或纯记账）：没有可还原的内容，直接放行状态迁移。
		return nil
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errSkillFileMissing
		}
		return err
	}
	if bodySHA256(string(cur)) != appliedSha {
		return errSkillRollbackDrift
	}
	return writeSkillBody(path, preBody)
}

// parseProposalSection 从 finding JSON 里取 edit.section（用于落盘时的小节标题），
// 取不到返回 ("", false)。
func parseProposalSection(finding json.RawMessage) (string, bool) {
	var f struct {
		Edit struct {
			Section string `json:"section"`
		} `json:"edit"`
	}
	if len(finding) == 0 || json.Unmarshal(finding, &f) != nil {
		return "", false
	}
	sec := strings.TrimSpace(f.Edit.Section)
	return sec, sec != ""
}
