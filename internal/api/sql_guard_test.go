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
	// logging in: there is no caller yet, so there is no scope to cut by
	"auth.go:callback":      "the first login creates the account and binds the roles named before it",
	"auth.go:login":         "a login starts before there is a caller",
	"auth.go:logout":        "ends the session of the cookie, whoever it is",
	"auth.go:session":       "reads the session that makes the caller",
	"auth.go:tokenLogin":    "opens a session for a platform token, before there is a caller",
	"auth.go:openSession":   "writes the session a login opened",
	"api.go:auth":           "the owner of a bearer token is read to build the caller, before there is a scope",
	"api.go:serviceAccount": "the service account is read once, before there is a scope",
	"api.go:tokenCaller":    "who a bearer token is and its organization are read before there is a scope",
	"api.go:ready":          "the readiness check pings the database and reads nothing",
	"status.go:status":      "the cores of the installation, for the platform's status: they belong to no organization",
	"status.go:tenancy":     "the role of the core and the number of organizations, for the platform's status (spec 022)",
	// building a store hands it the pool; the store takes the scope on every call
	"accounts.go:accounts":      "builds the store of accounts",
	"agents.go:agents":          "builds the store of agents",
	"entitlements.go:usage":     "builds the store of what limits use; it reads the caller's organization only",
	"entitlements.go:overrides": "builds the store of overrides; it reads and writes the caller's organization only",
	"webhooks.go:webhooks":      "builds the store of the keys of webhooks; the agent is checked visible to the caller before every call",
	// the one check of objects and the streams that ask it again
	"objects.go:objectVisible": "the one check of objects: access.ObjectVisible",
	"events.go:hub":            "the event hub listens on its own connection and sends only to streams that passed the check",
	"events.go:stillVisible":   "reads the session and access.ObjectVisible again for a long stream",
	// the registry of integrations and the secrets: the platform's own, behind platformOnly or the
	// appliers; nothing in them belongs to an owner
	"integrations.go:applyIntegrations":  "the platform or CHARTER_REGISTRY_APPLIERS apply the whole registry",
	"integrations.go:integrationAccess":  "the registry of integrations, read after the agent is checked visible to the caller",
	"integrations.go:integrationEvents":  "events of the registry, for the platform only",
	"integrations.go:integrationServers": "servers of the registry, for the platform only",
	"packages.go:forgetSkill":            "snapshots of skill sources, for the platform only",
	"secrets.go:changeValues":            "secrets of the installation, for the platform only",
	"secrets.go:getSecret":               "secrets of the installation, for the platform only",
	"secrets.go:listSecrets":             "secrets of the installation, for the platform only",
	"secrets.go:rekeySecrets":            "secrets of the installation, for the platform only",
	"denied.go:auditDenied":              "writes a refusal of rights to the audit log, reads nothing",
	"audit.go:feed":                      "the audit log: of the organization of the request to its administrators, of the installation to its operator",
	"audit.go:export":                    "the audit log: of the organization of the request to its administrators, of the installation to its operator",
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
	for k, why := range sqlExceptions {
		if len(strings.Fields(why)) < 3 {
			t.Errorf("sqlExceptions: %s needs a reason why it stays outside a store", k)
		}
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
