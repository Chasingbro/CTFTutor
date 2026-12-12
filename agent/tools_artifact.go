package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/db"
)

// registerArtifact 让 agent 给工作区里的一份产物补上「它是什么」。
// 扫描能保证不漏文件，但读不懂用途；审计复盘靠的正是这层说明。
func (t *ToolSet) registerArtifact() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "register_artifact",
		Description: "登记本次任务工作区里的一份产物（脚本、payload、响应体、题解草稿等）并说明用途，供赛后审计复盘。" +
			"未登记的文件仍会出现在审计索引里，但没有用途说明。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":        map[string]any{"type": "string", "description": "相对任务工作区根目录的路径，如 i12/exploit.py"},
				"purpose":     map[string]any{"type": "string", "description": "这份产物是什么、用来干什么"},
				"unique_code": map[string]any{"type": "string", "description": "所属题号（可选）"},
				"sensitive":   map[string]any{"type": "boolean", "description": "是否含 cookie/token/凭据等敏感内容；不确定就填 true"},
			},
			"required": []any{"path", "purpose"},
		},
		Run: func(_ context.Context, raw json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			if t.ts == nil || t.ts.DB() == nil {
				return actool.Errorf("exploration store unavailable"), nil
			}
			if t.workspaceRoot == "" {
				return actool.Errorf("workspace root unavailable"), nil
			}
			var in struct {
				Path       string `json:"path"`
				Purpose    string `json:"purpose"`
				UniqueCode string `json:"unique_code"`
				Sensitive  bool   `json:"sensitive"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return actool.Errorf("invalid input: " + err.Error()), nil
			}
			rel, err := safeWorkspaceRel(t.workspaceRoot, in.Path)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			purpose := strings.TrimSpace(in.Purpose)
			if purpose == "" {
				return actool.Errorf("purpose required"), nil
			}
			full := filepath.Join(t.workspaceRoot, filepath.FromSlash(rel))
			info, err := os.Stat(full)
			if err != nil || info.IsDir() {
				return actool.Errorf("file not found in task workspace: " + rel), nil
			}
			hash, sniffSensitive := db.InspectWorkspaceFile(full, info.Size())
			intentID, inferredCode := db.InferWorkspaceSemantics(rel)
			code := strings.ToLower(strings.TrimSpace(in.UniqueCode))
			if code == "" {
				code = inferredCode
			}
			e := db.WorkspaceIndexEntry{
				TaskID:     t.taskID,
				RelPath:    rel,
				SizeBytes:  info.Size(),
				SHA256:     hash,
				MTime:      info.ModTime(),
				Kind:       "file",
				IntentID:   intentID,
				UniqueCode: code,
				Purpose:    purpose,
				Sensitive:  in.Sensitive || sniffSensitive || db.WorkspaceNameLooksSensitive(rel),
				Source:     "agent",
			}
			if err := t.ts.DB().UpsertWorkspaceIndexAgent(e); err != nil {
				return actool.Errorf("register_artifact failed: " + err.Error()), nil
			}
			out, _ := json.Marshal(map[string]any{
				"ok": true, "path": rel, "sensitive": e.Sensitive,
			})
			return actool.Text(string(out)), nil
		},
	})
}

// safeWorkspaceRel 把模型给的路径收敛成「留在工作区内」的相对路径。
// 只接受相对路径，并拒绝任何逃出 root 的清洗结果。
func safeWorkspaceRel(root, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("path required")
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) {
		return "", errors.New("path must be relative to the task workspace")
	}
	clean := filepath.Clean(filepath.FromSlash(raw))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", errors.New("path must stay inside the task workspace")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", errors.New("invalid workspace root")
	}
	abs, err := filepath.Abs(filepath.Join(rootAbs, clean))
	if err != nil {
		return "", errors.New("invalid path")
	}
	if !strings.HasPrefix(abs, rootAbs+string(os.PathSeparator)) {
		return "", errors.New("path must stay inside the task workspace")
	}
	return filepath.ToSlash(clean), nil
}
