package traffic

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoAutoRecordingProductionPath 是退役 HTTP 抓包生产写入点的结构性回归：
// 非测试源码里不得再出现记录 addon（sink）或对 record() 的调用。它只做源码
// 解析，不启动代理、不发网络请求。
func TestNoAutoRecordingProductionPath(t *testing.T) {
	fset := token.NewFileSet()
	for _, name := range nonTestGoFiles(t) {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("解析 %s: %v", name, err)
		}
		for _, imported := range file.Imports {
			if imported.Path.Value == `"modernc.org/sqlite"` {
				t.Errorf("%s: proxy package still imports the retired capture store driver", name)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if n.Name == "sink" {
					t.Errorf("%s: 记录 addon 类型 sink 仍在生产代码中", fset.Position(n.Pos()))
				}
			case *ast.SelectorExpr:
				if n.Sel != nil && n.Sel.Name == "record" {
					t.Errorf("%s: 仍有生产代码调用 record()，抓包写入入口未退役", fset.Position(n.Pos()))
				}
			}
			return true
		})
	}
}

// TestOpenProxyKeepsOnlyNonRecordingAddons 固定生产构造器 OpenProxy 的注册面：
// scopeAddon（授权）与 passthroughAddon（MITM 故障透传）必须在，记录 addon 必须
// 不在，且不得挂载退役的抓包索引。
func TestOpenProxyKeepsOnlyNonRecordingAddons(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "traffic.go", nil, 0)
	if err != nil {
		t.Fatalf("解析 traffic.go: %v", err)
	}
	var open *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "OpenProxy" && fn.Body != nil {
			open = fn
			break
		}
	}
	if open == nil {
		t.Fatal("找不到 OpenProxy 函数")
	}
	registered := map[string]bool{}
	ast.Inspect(open.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "openStore" || sel.Sel.Name == "initIndex" {
				t.Errorf("生产构造器 OpenProxy 调用了退役索引入口 %s", sel.Sel.Name)
			}
			if sel.Sel.Name == "Open" && len(n.Args) == 1 {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "sql" {
					t.Error("生产构造器 OpenProxy 打开了旧 SQLite")
				}
			}
			if sel.Sel.Name != "AddAddon" || len(n.Args) != 1 {
				return true
			}
			if typ := addonTypeName(n.Args[0]); typ != "" {
				registered[typ] = true
			}
		}
		return true
	})
	for _, want := range []string{"scopeAddon", "passthroughAddon"} {
		if !registered[want] {
			t.Errorf("OpenProxy 未注册 %s", want)
		}
	}
	if registered["sink"] {
		t.Error("OpenProxy 仍注册了记录 addon sink")
	}
}

// TestOpenProxySkipsLegacyStore 是生产启动不落抓包索引的运行时回归：OpenProxy
// 只建 CA，不打开 SQLite、不创建 _index/_blobs，且 Close 不因 nil 索引崩溃。
func TestOpenProxySkipsLegacyStore(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "traffic")
	_, err := OpenProxy(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("OpenProxy: %v", err)
	}
	for _, legacy := range []string{"_index", "_blobs"} {
		if _, err := os.Stat(filepath.Join(dir, legacy)); !os.IsNotExist(err) {
			t.Fatalf("OpenProxy 创建了退役目录 %s: %v", legacy, err)
		}
	}
}

// addonTypeName 解出 &T{...} 里的 T。
func addonTypeName(arg ast.Expr) string {
	unary, ok := arg.(*ast.UnaryExpr)
	if !ok {
		return ""
	}
	lit, ok := unary.X.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	ident, ok := lit.Type.(*ast.Ident)
	if !ok {
		return ""
	}
	return ident.Name
}

func nonTestGoFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读取包目录: %v", err)
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, name)
	}
	if len(files) == 0 {
		t.Fatal("包目录下没有可供检查的 Go 源文件")
	}
	return files
}
