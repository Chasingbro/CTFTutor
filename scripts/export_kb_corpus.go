//go:build ignore

// export_kb_corpus.go 将本地 Postgres published kb_nodes 导出为脱敏后的只读静态语料 JSONL
// （dist/kb-corpus/corpus.jsonl），供 Arena 托管镜像内的 search_local_kb 内存倒排检索使用（M1）。
//
// 用法：
//   1. 直连 Postgres：go run scripts/export_kb_corpus.go --dsn postgres://artex:...@127.0.0.1:5433/artex --out dist/kb-corpus/corpus.jsonl
//   2. 从 stdin/文件读原始 JSONL（适用于宿主端口受限时由 docker exec psql 管道传入）：
//      go run scripts/export_kb_corpus.go --input - --out dist/kb-corpus/corpus.jsonl
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Chasingbro/ctftutor/worker"
	"github.com/jackc/pgx/v5"
)

const maxCorpusBytes = 32 << 20

type rawNode struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Category string          `json:"category"`
	Name     string          `json:"name"`
	Aliases  []string        `json:"aliases"`
	Material json.RawMessage `json:"material"`
	Teaching json.RawMessage `json:"teaching"`
}

func main() {
	dsn := flag.String("dsn", "", "PostgreSQL DSN（只读查询 published kb_nodes）")
	input := flag.String("input", "", "原始行 JSONL 文件路径（'-' 表示 stdin，替代 --dsn）")
	outPath := flag.String("out", "dist/kb-corpus/corpus.jsonl", "输出脱敏语料 JSONL 路径")
	flag.Parse()

	if *dsn == "" && *input == "" {
		fmt.Fprintln(os.Stderr, "必须指定 --dsn 或 --input")
		os.Exit(2)
	}

	var rows []rawNode
	var err error
	if *input != "" {
		rows, err = readRawJSONL(*input)
	} else {
		rows, err = queryPostgres(context.Background(), *dsn)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取 kb_nodes 失败:", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建输出目录失败:", err)
		os.Exit(1)
	}
	tmpPath := *outPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建输出文件失败:", err)
		os.Exit(1)
	}

	w := bufio.NewWriter(f)
	written := 0
	totalBytes := 0
	for _, r := range rows {
		content := worker.SanitizeKBText(extractContent(r.Material, r.Teaching))
		name := worker.SanitizeKBText(strings.TrimSpace(r.Name))
		if name == "" && content == "" {
			continue
		}
		var aliases []string
		for _, a := range r.Aliases {
			if s := worker.SanitizeKBText(strings.TrimSpace(a)); s != "" {
				aliases = append(aliases, s)
			}
		}
		entry := worker.KBCorpusEntry{
			ID:       strings.TrimSpace(r.ID),
			Kind:     strings.TrimSpace(r.Kind),
			Category: strings.TrimSpace(r.Category),
			Name:     name,
			Aliases:  aliases,
			Content:  content,
		}
		line, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		line = append(line, '\n')
		if totalBytes+len(line) > maxCorpusBytes {
			fmt.Fprintf(os.Stderr, "达到 32MB 体积上限，截断于第 %d 条\n", written)
			break
		}
		if _, err := w.Write(line); err != nil {
			f.Close()
			_ = os.Remove(tmpPath)
			fmt.Fprintln(os.Stderr, "写入失败:", err)
			os.Exit(1)
		}
		totalBytes += len(line)
		written++
	}
	if err := w.Flush(); err != nil {
		f.Close()
		_ = os.Remove(tmpPath)
		fmt.Fprintln(os.Stderr, "flush 失败:", err)
		os.Exit(1)
	}
	_ = f.Close()
	if err := os.Rename(tmpPath, *outPath); err != nil {
		fmt.Fprintln(os.Stderr, "落盘重命名失败:", err)
		os.Exit(1)
	}
	fmt.Printf("exported %d published kb_nodes (%d bytes) -> %s\n", written, totalBytes, *outPath)
}

func queryPostgres(ctx context.Context, dsn string) ([]rawNode, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	q := `SELECT id, coalesce(kind,''), coalesce(category,''), coalesce(name,''),
	             coalesce(aliases, ARRAY[]::text[]), coalesce(material, '[]'::jsonb), coalesce(teaching, '{}'::jsonb)
	      FROM kb_nodes WHERE status = 'published' ORDER BY id`
	rows, err := conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []rawNode
	for rows.Next() {
		var r rawNode
		if err := rows.Scan(&r.ID, &r.Kind, &r.Category, &r.Name, &r.Aliases, &r.Material, &r.Teaching); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func readRawJSONL(path string) ([]rawNode, error) {
	var rd io.Reader
	if path == "-" {
		rd = os.Stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		rd = f
	}
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var out []rawNode
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r rawNode
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// extractContent 从 material / teaching JSONB 提取白名单可读文本（note/summary/body/content/steps 等）。
func extractContent(material, teaching json.RawMessage) string {
	var parts []string
	var collect func(v any)
	collect = func(v any) {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				parts = append(parts, s)
			}
		case []any:
			for _, item := range x {
				collect(item)
			}
		case map[string]any:
			for _, k := range []string{"note", "summary", "content", "body", "description", "pitfalls", "steps", "commands", "tips", "text"} {
				if val, ok := x[k]; ok {
					collect(val)
				}
			}
		}
	}
	for _, raw := range []json.RawMessage{material, teaching} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var parsed any
		if json.Unmarshal(raw, &parsed) == nil {
			collect(parsed)
		}
	}
	return strings.Join(parts, "\n")
}
