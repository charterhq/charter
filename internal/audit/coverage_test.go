package audit_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/audit"
)

// Every action of the log has a test that does the action and reads its row back: a test function
// whose query of audit_log names the action ('auth.login' in the SQL), or whose query takes the action
// as a parameter (action = $1, action = ANY ($1)) and which names the action as a Go string. Tests of
// this package, which write made-up rows, do not count.
func TestEveryActionIsReadBack(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`action\s*(=|IN|=\s*ANY)\s*\(?\s*\$\d`)
	read := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") || filepath.Dir(path) == filepath.Join(root, "internal", "audit") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var queries, strs []string
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				if strings.Contains(s, "audit_log") {
					queries = append(queries, s)
				} else {
					strs = append(strs, s)
				}
				return true
			})
			for _, q := range queries {
				for _, a := range audit.Actions {
					if strings.Contains(q, "'"+string(a)+"'") {
						read[string(a)] = true
					}
				}
				if param.MatchString(q) {
					for _, s := range strs {
						read[s] = true
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audit.Actions {
		if !read[string(a)] {
			t.Errorf("%s: no test does it and reads its row of audit_log back", a)
		}
	}
}
