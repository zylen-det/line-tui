package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Read receipts are sent only by line read: no other production code path may
// reach sendChatChecked or MarkReadContext.
func TestOnlyReadCommandSendsReadReceipts(t *testing.T) {
	allowed := map[string]map[string]bool{
		"SendChatChecked":        {"pkg/line/methods.go": true},
		"SendChatCheckedContext": {"pkg/line/methods.go": true, "internal/session/manager.go": true, "internal/messaging/read.go": true},
		"MarkReadContext":        {"internal/messaging/read.go": true, "internal/cli/read.go": true},
	}
	root := filepath.Join("..", "..")
	seen := make(map[string]bool)
	for _, dir := range []string{"cmd", "internal", "pkg/line", "pkg/e2ee"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			ast.Inspect(file, func(n ast.Node) bool {
				var name string
				switch v := n.(type) {
				case *ast.SelectorExpr:
					name = v.Sel.Name
				case *ast.Field:
					if len(v.Names) > 0 {
						name = v.Names[0].Name
					}
				case *ast.FuncDecl:
					name = v.Name.Name
				}
				if files, ok := allowed[name]; ok {
					seen[name] = true
					if !files[rel] {
						t.Errorf("%s references %s; only line read may send read receipts", rel, name)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for name := range allowed {
		if !seen[name] {
			t.Fatalf("scan did not find %s; update this test", name)
		}
	}
}
