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

// Where the core may leave the organization of its work (spec 022): over every organization
// (System), keeping the label of the connection (Keep), without one for the infrastructure of the pool
// (Infra), or choosing the organization itself (With). A new place is a decision: it is added here with
// its reason, and a reviewer sees it.
var allowed = map[string][]string{
	"System": {
		"internal/run/intake.go", // IntakeLookup: the organization of the agent a message or a button is for
		"internal/api/status.go", // Installation: the number of organizations in the status
		"internal/testdb/testdb.go",
		"internal/account/members.go",      // Login, Installation: an account added by its administrator, the organizations of the operator
		"internal/account/tokens.go",       // Login: the organizations of a caller
		"internal/account/account.go",      // Installation: the platform role and its row of the audit log
		"internal/api/auth.go",             // Login: the caller of a request and a login, before an organization
		"internal/entitlement/orgs.go",     // Startup: the limits of every organization
		"internal/accesses/systems.go",     // Installation: whether another owner of the installation has a system that takes one
		"internal/accesses/revoke.go",      // Cleanup: the sign-ins of every organization that became no key
		"internal/accesses/signin.go",      // IntakeLookup: the organization of a sign-in a browser comes back with; Work, Cleanup: those to renew, to tell of and that are over
		"internal/accesses/org_systems.go", // Installation: whether the installation has more than one organization
		"internal/budget/budget.go",        // Work: the calls of the keys of every organization
		"internal/integration/live.go",     // Startup: the registry with the accesses of every organization
		"internal/integration/status.go",   // Work: the checks of the registry
		"internal/secret/db.go",            // Installation: values of the installation and of the organization
		"internal/api/api.go",              // Installation: the secrets and the accounts of the installation
		"internal/api/denied.go",           // Installation: a refusal of a caller of no organization
		"internal/api/audit.go",            // Installation: the audit log of the installation, for the operator
		"internal/run/action_events.go",    // Work: the events of every organization to their subscribers
		"internal/run/canary.go",           // Work: the canaries that are due
		"internal/run/engine.go",           // Cleanup: the outbox and the cursors at start
		"internal/run/object.go",           // Cleanup: old events, idle objects, sessions
		"internal/run/orgstate.go",         // Work: the organizations that are stopped
		"internal/run/people.go",           // Work: the organizations whose addresses of the chat are checked
		"internal/run/retention.go",        // Cleanup: old runs and bodies
		"internal/run/schedule.go",         // Work: the agents of each organization
		"internal/run/takeover.go",         // Work: the jobs of lost cores, of every organization
		"internal/run/updatecheck.go",      // Installation: agentd check looks at the agents of every organization
		"internal/run/steps.go",            // Work: the outbox of the journal
		"internal/scripts/listener.go",     // Work: a runner takes calls of every organization
		"internal/replica/replica.go",      // Installation: the rows of the cores
		"internal/metrics/installation.go", // Installation: the queue, the cores and the runners, counted
		"internal/scripts/service.go",      // Cleanup, Installation: old calls, the status of runners
		"cmd/journalgen/main.go",           // Login, Installation: accounts of the measures, the organization of -org
		"cmd/agentd/main.go",               // Installation: the organization of --org
		"cmd/journalgen/objects.go",        // Login: the accounts of the measures of the search
	},
	"Keep": {},
	"Infra": {
		"internal/db/db.go",           // Ping at open, the checks and grants of migrations
		"internal/db/enter.go",        // the lock of the schema and the row of a core that starts
		"internal/db/link.go",         // the look whether the database is there
		"internal/api/api.go",         // /readyz pings the pool
		"internal/api/events.go",      // LISTEN of the events of objects
		"internal/scripts/service.go", // LISTEN of the calls of scripts
		"internal/account/members.go", // the role of the core in the database, for not_pool_ready
	},
	"With": {
		"internal/accesses/revoke.go", // each of them ends in its organization
		"internal/accesses/signin.go", // a browser that comes back, and what is renewed or told, works in the organization of the sign-in
		"internal/api/api.go",         // a request works in the organization of its caller
		"internal/api/operator.go",    // the operator sets the state of an organization it is no member of
		"internal/run/intake.go",      // a message works in the organization of its agent
		"internal/run/steps.go",       // a job of a step or a wait works in the organization of its run
		"internal/run/canary.go",      // a job of canaries works in the organization of the agent
		"internal/run/memory.go",      // a job of the memory works in the organization of the conversation
		"internal/run/drain.go",       // a core that stops asks after each run in its organization
		"internal/run/engine.go",      // a message of a listener works in the organization it names
		"internal/run/object.go",      // an idle object is archived in its organization
		"internal/run/orgstate.go",    // a stopped organization is cut in its own context
		"internal/run/schedule.go",    // the schedules of each organization are launched in it
		"internal/run/webhook.go",     // a job of an event works in the organization of its webhook
		"internal/run/takeover.go",    // a job of a lost core is taken over in the organization of its work
		"internal/run/trials.go",      // a job of a trial works in the organization of its draft or version
		"internal/scripts/proxy.go",   // the proxy of a call writes in the organization of the call
		"internal/run/people.go",      // the addresses of each organization are checked in it
		"internal/run/updatecheck.go", // agentd check reads each organization in its own transaction, read only
		"internal/testdb/testdb.go",
		"cmd/journalgen/main.go", // the generator reads as the platform of the default organization or of -org
		"cmd/agentd/main.go",     // agentd apply works in the organization of --org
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
	for name, files := range allowed {
		if found[name] == 0 && len(files) > 0 {
			t.Errorf("no tenant.%s found: the guard reads nothing", name)
		}
	}
}
