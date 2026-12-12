package db

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// 工作区文件检查：扫描与 agent 登记共用同一套判定，避免两边对「敏感」的理解分叉。

const (
	// 超过这个大小只记 size+mtime，不算 sha256：全量哈希大文件会拖垮刷新。
	WorkspaceHashMaxBytes = 8 << 20
	// 敏感内容嗅探只读文件头，避免把整份抓包读进内存。
	WorkspaceSniffBytes = 64 << 10
)

var workspaceSensitiveNameRe = regexp.MustCompile(`(?i)(cookie|token|secret|password|passwd|credential|session|jwt|privkey|private[_-]?key)`)

var workspaceSensitiveExts = map[string]bool{
	".pem": true, ".key": true, ".p12": true, ".pfx": true, ".ovpn": true, ".kdbx": true,
}

var workspaceSensitiveContentRe = regexp.MustCompile(`(?i)(authorization\s*:|set-cookie\s*:|cookie\s*:|bearer\s+[a-z0-9._-]{8,}|benchmark_token|api[_-]?key\s*[=:]|passwo?rd\s*[=:]|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)

var workspaceIntentDirRe = regexp.MustCompile(`^i(\d+)$`)
var workspaceChallengeDirRe = regexp.MustCompile(`(?i)^chal-([a-z0-9][a-z0-9-]*)$`)

// InferWorkspaceSemantics 从相对路径推断意图与题号。agent 登记会覆盖这里的结果，
// 推断只是让「agent 没登记」的文件也有基本归属。
func InferWorkspaceSemantics(rel string) (intentID int64, uniqueCode string) {
	for _, seg := range strings.Split(rel, "/") {
		if m := workspaceIntentDirRe.FindStringSubmatch(seg); len(m) == 2 {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				intentID = n
			}
			continue
		}
		if m := workspaceChallengeDirRe.FindStringSubmatch(seg); len(m) == 2 {
			uniqueCode = strings.ToLower(m[1])
		}
	}
	return intentID, uniqueCode
}

// WorkspaceNameLooksSensitive 按文件名/扩展名判定敏感。
func WorkspaceNameLooksSensitive(rel string) bool {
	base := filepath.Base(rel)
	if workspaceSensitiveExts[strings.ToLower(filepath.Ext(base))] {
		return true
	}
	return workspaceSensitiveNameRe.MatchString(base)
}

// InspectWorkspaceFile 返回文件哈希（小文件才算）与是否含敏感内容。
// 内容只读前 WorkspaceSniffBytes，命中即判定，不做全文扫描。
func InspectWorkspaceFile(path string, size int64) (hash string, sensitive bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if size <= WorkspaceHashMaxBytes {
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			hash = hex.EncodeToString(h.Sum(nil))
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return hash, false
		}
	}
	buf := make([]byte, WorkspaceSniffBytes)
	n, _ := io.ReadFull(f, buf)
	return hash, workspaceSensitiveContentRe.Match(buf[:n])
}
