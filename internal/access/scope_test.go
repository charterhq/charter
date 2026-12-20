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
	if s.Platform() || len(s.Owners()) != 0 || s.Account() != uuid.Nil || s.Token() != "" || s.Org() != uuid.Nil {
		t.Fatalf("zero scope: %+v", s)
	}
	if s.SeesAgent(uuid.Nil, uuid.New()) || s.SeesAgent(DefaultOrg, uuid.Nil) {
		t.Fatal("the zero scope sees an agent")
	}
	var a Args
	if got := AgentSeen("a", a.Arg, s); got != "false" {
		t.Fatalf("the zero scope sees agents: %s", got)
	}
}

func TestScopes(t *testing.T) {
	alice, bob, other := uuid.New(), uuid.New(), uuid.New()
	a := ForAccount(alice)
	if a.Platform() || a.Account() != alice || a.Org() != DefaultOrg || !a.SeesAgent(DefaultOrg, alice) ||
		a.SeesAgent(DefaultOrg, bob) || a.SeesAgent(DefaultOrg, uuid.Nil) || a.SeesAgent(other, alice) {
		t.Fatalf("account scope: %+v", a)
	}
	a.Owners()[0] = bob // the owners are a copy
	if a.SeesAgent(DefaultOrg, bob) {
		t.Fatal("Owners gave away the inner slice")
	}
	p := ForPlatform(alice)
	if !p.Platform() || p.Account() != alice || !p.SeesAgent(DefaultOrg, bob) || len(p.Owners()) != 0 {
		t.Fatalf("platform scope: %+v", p)
	}
	if p.SeesAgent(other, bob) || !p.In(other).SeesAgent(other, bob) || p.In(other).SeesAgent(DefaultOrg, bob) {
		t.Fatal("the platform sees past its organization")
	}
	s := ForService("hook")
	if s.Platform() || s.Token() != "hook" || s.Account() != uuid.Nil || s.SeesAgent(DefaultOrg, alice) {
		t.Fatalf("service scope: %+v", s)
	}
}

func TestAgentSeen(t *testing.T) {
	alice := uuid.New()
	var a Args
	if got := AgentSeen("x", a.Arg, ForPlatform(alice)); got != "(x.org_id = $1::uuid)" || a[0] != DefaultOrg {
		t.Fatalf("platform: %s %v", got, a)
	}
	a = nil
	if got := AgentSeen("x", a.Arg, ForAccount(alice)); got != "(x.org_id = $1::uuid AND x.owner_id = ANY($2::uuid[]))" {
		t.Fatalf("account: %s", got)
	}
	a = nil
	if got := AgentSeen("x", a.Arg, ForService("hook")); got != "false" {
		t.Fatalf("service: %s", got)
	}
}

// A row of an organization is seen by its own org_id (spec 022), the platform of the only organization
// included: no scope reads every row; an owner by the agents it owns in its organization.
func TestRowSeen(t *testing.T) {
	alice := uuid.New()
	var a Args
	if got := RowSeen("r", a.Arg, ForPlatform(alice)); got != "(r.org_id = $1::uuid)" || a[0] != DefaultOrg {
		t.Fatalf("platform: %s %v", got, a)
	}
	a = nil
	want := "(r.org_id = $1::uuid AND r.agent IN (SELECT sa.name FROM agents sa WHERE sa.org_id = $1::uuid AND sa.owner_id = ANY($2::uuid[])))"
	if got := RowSeen("r", a.Arg, ForAccount(alice)); got != want || len(a) != 2 {
		t.Fatalf("account: %s %v", got, a)
	}
	a = nil
	if got := RowSeen("r", a.Arg, ForService("hook")); got != "false" || len(a) != 0 {
		t.Fatalf("service: %s", got)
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
