package tenant

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Where the core may leave the organization of its work (spec 022, A48): over every organization
// (System), keeping the label of the connection (Keep), without one for the infrastructure of the pool
// (Infra), or choosing the organization itself (With). A new place is a decision: it is added here with
// its reason, and a reviewer sees it.
var allowed = map[string][]string{
	"System": {
		"internal/run/intake.go", // IntakeLookup: the organization of the agent a message or a button is for
		"internal/api/status.go", // Installation: the number of organizations in the status
	},
	"Keep": {
		"internal/api/auth.go", // the caller of a request is found before its organization
	},
	"Infra": {
		"internal/db/db.go",           // Ping at open, the checks and grants of migrations
		"internal/api/api.go",         // /healthz pings the pool
		"internal/api/events.go",      // LISTEN of the events of objects
		"internal/scripts/service.go", // LISTEN of the calls of scripts
	},
	"With": {
		"internal/api/api.go",    // a request works in the organization of its caller
		"internal/run/intake.go", // a message works in the organization of its agent
		"internal/run/steps.go",  // a job of a step or a wait works in the organization of its run
		"internal/run/canary.go", // a job of canaries works in the organization of the agent
		"internal/testdb/testdb.go",
		"cmd/journalgen/main.go", // the generator reads as the platform of the default organization
	},
}

func TestWhitelist(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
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
		if strings.HasPrefix(rel, "internal/tenant/") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "tenant" {
				return true
			}
			files, listed := allowed[sel.Sel.Name]
			if !listed {
				return true
			}
			found[sel.Sel.Name]++
			if !slices.Contains(files, rel) {
				t.Errorf("%s: tenant.%s outside its list: add the place with its reason to whitelist_test.go", rel, sel.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range allowed {
		if found[name] == 0 {
			t.Errorf("no tenant.%s found: the guard reads nothing", name)
		}
	}
}
