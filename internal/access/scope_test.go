package access

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestZeroScopeSeesNothing(t *testing.T) {
	var s Scope
	if s.Platform() || len(s.Owners()) != 0 || s.Account() != uuid.Nil || s.Token() != "" {
		t.Fatalf("zero scope: %+v", s)
	}
	if s.SeesOwner(uuid.New()) || s.SeesOwner(uuid.Nil) {
		t.Fatal("the zero scope sees an owner")
	}
}

func TestScopes(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	a := ForAccount(alice)
	if a.Platform() || a.Account() != alice || !a.SeesOwner(alice) || a.SeesOwner(bob) || a.SeesOwner(uuid.Nil) {
		t.Fatalf("account scope: %+v", a)
	}
	a.Owners()[0] = bob // the owners are a copy
	if a.SeesOwner(bob) {
		t.Fatal("Owners gave away the inner slice")
	}
	p := ForPlatform(alice)
	if !p.Platform() || p.Account() != alice || !p.SeesOwner(bob) || len(p.Owners()) != 0 {
		t.Fatalf("platform scope: %+v", p)
	}
	s := ForService("hook")
	if s.Platform() || s.Token() != "hook" || s.Account() != uuid.Nil || s.SeesOwner(alice) {
		t.Fatalf("service scope: %+v", s)
	}
}

// Only internal/api builds a scope: a store or the engine that made one up would widen what a
// caller sees past the one place that decides it.
func TestOnlyTheAPIBuildsScopes(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ctors := map[string]bool{"ForPlatform": true, "ForAccount": true, "ForService": true}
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
		// cmd/journalgen measures the journal over every run: a tool of the bench, not a path of the API
		if strings.HasPrefix(rel, "internal/api/") || strings.HasPrefix(rel, "internal/access/") || strings.HasPrefix(rel, "cmd/journalgen/") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && ctors[sel.Sel.Name] {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "access" {
					t.Errorf("%s calls access.%s: only internal/api builds a scope", rel, sel.Sel.Name)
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
