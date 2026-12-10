package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// sqlExceptions are the functions of internal/api that may reach the database pool themselves.
// Everything else goes through a store that takes an access.Scope, so a handler cannot read past the
// scope of its caller. Each entry says why it stays outside a store.
var sqlExceptions = map[string]string{
	// logging in: sessions and logins exist before there is a caller to scope
	"auth.go:callback":       "login",
	"auth.go:login":          "login",
	"auth.go:logout":         "login",
	"auth.go:session":        "login",
	"auth.go:tokenLogin":     "login",
	"auth.go:openSession":    "login",
	"api.go:serviceAccount":  "the service account is read once, before there is a scope",
	"api.go:Handler":         "the health check pings the database",
	"accounts.go:accounts":   "builds the store of accounts",
	"events.go:hub":          "the event hub listens on its own connection",
	"events.go:stillVisible": "to a store in slice 2",
	"hooks.go:waitRun":       "to a store in slice 2",
	// the registry of integrations and secrets is the platform's
	"integrations.go:applyIntegrations":  "platform registry",
	"integrations.go:integrationAccess":  "to a store in slice 2",
	"integrations.go:integrationEvents":  "platform registry",
	"integrations.go:integrationServers": "platform registry",
	"packages.go:forgetSkill":            "platform registry",
	"packages.go:publish":                "publication, checked by the publisher",
	"secrets.go:changeValues":            "platform secrets",
	"secrets.go:getSecret":               "platform secrets",
	"secrets.go:listSecrets":             "platform secrets",
	"secrets.go:rekeySecrets":            "platform secrets",
	"api.go:getRun":                      "to a store in slice 2",
	"api.go:listAgents":                  "to a store in slice 2",
	"api.go:listRuns":                    "to a store in slice 2",
	"api.go:setSwitch":                   "to a store in slice 2",
}

// TestSQLGuard: a handler of internal/api that queries the pool, hands it on or builds a store on it
// is a path past the scope of the caller. Only the functions of sqlExceptions may.
func TestSQLGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := path + ":" + fn.Name.Name
			// any use of the pool counts: a query, handing it on, a store built on it
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if e, ok := n.(ast.Expr); ok && isPool(e) {
					found[key] = true
				}
				return true
			})
		}
	}
	keys := make([]string, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := sqlExceptions[k]; !ok {
			t.Errorf("%s reaches the pool: go through a store that takes access.Scope", k)
		}
	}
	for k := range sqlExceptions {
		if !found[k] {
			t.Errorf("sqlExceptions names %s, which no longer reaches the pool: drop it", k)
		}
	}
}

// isPool is x.Pool for any x: the pool of the server.
func isPool(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Pool"
}
