package access

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// What a caller sees by owner is always bounded by its organization (spec 021): every SQL text of the
// core outside this package that names owner_id = ANY(...) – the shape of a visibility condition –
// names org_id too. A query that forgot the organization would show the platform or an owner the
// agents of another one.
// manualOwners are the files that write a condition by owner of their own (spec 022, T030a): the
// stores of agents, whose queries number the scope as constants. Anything else takes access.
var manualOwners = map[string]bool{"internal/registry/store.go": true, "internal/run/catalog.go": true}

func TestOwnerVisibilityIsBoundedByOrganization(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/access/") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || !strings.Contains(lit.Value, "owner_id = ANY(") {
				return true
			}
			found++
			if !strings.Contains(lit.Value, "org_id") {
				t.Errorf("%s: a condition by owner without the organization: %s", rel, lit.Value)
			}
			if !manualOwners[rel] {
				t.Errorf("%s: a condition by owner of its own: take access.RowSeen, AgentSeen or ObjectSeen", rel)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no condition by owner found: the guard reads nothing")
	}
}
