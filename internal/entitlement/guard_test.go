package entitlement_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/entitlement"
)

// sources walks the Go sources of the core outside tests, by repo-relative path.
func sources(t *testing.T, fn func(rel string, f *ast.File)) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel), f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Every name of the registry guards an action: something outside the package uses it.
func TestEveryNameHasAPoint(t *testing.T) {
	vars := map[string]string{"AgentsCreate": "agents.create", "AgentsPublish": "agents.publish", "RunsStart": "runs.start",
		"ModelsTokens": "models.tokens", "ToolsCall": "tools.call", "WaitsCreate": "waits.create", "MembersAdd": "members.add"}
	if len(vars) != len(entitlement.Names()) {
		t.Fatalf("the test knows %d names, the registry has %d", len(vars), len(entitlement.Names()))
	}
	used := map[string]bool{}
	sources(t, func(rel string, f *ast.File) {
		if strings.HasPrefix(rel, "internal/entitlement/") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "entitlement" {
					used[sel.Sel.Name] = true
				}
			}
			return true
		})
	})
	for v, name := range vars {
		if !used[v] {
			t.Errorf("%s (%s) has no point in the core", name, v)
		}
	}
}

// FR-019: the core knows entitlements and limits, not plans, licenses or payments; those are the
// resolvers' and the subscribers' of other builds.
func TestCoreKnowsNoPlans(t *testing.T) {
	words := regexp.MustCompile(`(?i)(tariff|billing|stripe|licen[cs]e|pricing|paywall|subscriptionplan)`)
	sources(t, func(rel string, f *ast.File) {
		if !strings.HasPrefix(rel, "internal/") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && words.MatchString(id.Name) {
				t.Errorf("%s: %s – the core does not know plans and payments", rel, id.Name)
			}
			return true
		})
	})
}
