package integration_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func systemsFile(systems string) string {
	return "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: prod}\nsystems:\n" + systems
}

const tracker = `  - name: tracker
    title: Tracker
    category: tasks
    about: Issues of the team
    mcp: {url: "http://mcp-tracker:8000/mcp", plain_http: true, call_timeout: 1m, list_ttl: 1m}
    addresses: ["https://tracker.example.com/"]
    isolated_keys: true
    auto: true
    auth:
      hint: "Profile, tokens"
      fields: [{name: key, secret: true}]
      headers:
        - {name: X-Tracker-Token, value: "{key}"}
        - {name: X-Tracker-Url, value: "{address}"}
    check: {function: list_projects, args: {limit: 1}, expect: "$.projects"}
    functions:
      list_projects: {title: "List projects", effect: read}
      get_issue: {title: "Read an issue", effect: read}
      assign_issue: {title: "Assign an issue", effect: change, undo: true, target: issue_key, expect: "$.issue.key"}
      close_issue: {title: "Close an issue", effect: change, expect: "$.issue.key"}
      delete_issue: {title: "Delete an issue", effect: change, allowed: false, reason: "people delete issues"}
`

// Systems of the file go to the registry whole; what an owner may let an agent do follows from the marks,
// and a mark that is not there keeps the function closer.
func TestSystems(t *testing.T) {
	pool := testdb.New(t)
	res, e := apply(t, pool, systemsFile(tracker), platform, integration.Options{})
	if e != nil || !res.Applied || !slices.Equal(res.Diff.Systems.Added, []string{"tracker"}) {
		t.Fatalf("apply: %+v %+v", res, e)
	}
	if r := res.Systems[0]; !slices.Equal(r.Reads, []string{"get_issue", "list_projects"}) || !slices.Equal(r.Changes, []string{"assign_issue", "close_issue"}) ||
		!slices.Equal(r.Auto, []string{"assign_issue"}) || !slices.Equal(r.Closed, []string{"delete_issue"}) || !slices.Equal(r.Orgs, []string{"default"}) {
		t.Fatalf("report: %+v", r)
	}
	systems, err := integration.SystemsOf(tenant.Background(), pool)
	if err != nil || len(systems) != 1 {
		t.Fatalf("systems: %v %v", systems, err)
	}
	s := systems[0]
	if s.Origin != "http://mcp-tracker:8000" || !slices.Equal(s.Addresses, []string{"https://tracker.example.com"}) || s.CallTimeout.Seconds() != 60 || s.Category != "tasks" || s.About != "Issues of the team" {
		t.Fatalf("system: %+v", s)
	}
	if ok, why := s.Allowed("delete_issue"); ok || why != "people delete issues" {
		t.Fatalf("a closed function: %v %q", ok, why)
	}
	if ok, _ := s.Allowed("drop_project"); ok {
		t.Fatal("a function the file does not name is open")
	}

	// the same file again changes nothing; one changed mark is a change of the revision
	if res, e = apply(t, pool, systemsFile(tracker), platform, integration.Options{}); e != nil || !res.Unchanged {
		t.Fatalf("again: %+v %+v", res, e)
	}
	noisy := strings.Replace(tracker, "isolated_keys: true", "retries_changes: true", 1)
	if res, e = apply(t, pool, systemsFile(noisy), platform, integration.Options{}); e != nil || !slices.Equal(res.Diff.Systems.Changed, []string{"tracker"}) {
		t.Fatalf("change: %+v %+v", res, e)
	}
	if r := res.Systems[0]; len(r.Changes) != 0 || len(r.Reads) != 2 {
		t.Fatalf("a server that repeats changes keeps them open: %+v", r)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "only one owner") }) {
		t.Fatalf("no isolated_keys without a warning: %v", res.Warnings)
	}
	if _, e = apply(t, pool, systemsFile("  []\n"), platform, integration.Options{}); e != nil {
		t.Fatalf("drop: %+v", e)
	}
	if systems, _ = integration.SystemsOf(tenant.Background(), pool); len(systems) != 0 {
		t.Fatalf("systems left: %v", systems)
	}
}

// Every mistake of a system is refused at its path: a key that would leak, a check that proves nothing, a
// change nobody could tell is done.
func TestSystemsRefused(t *testing.T) {
	pool := testdb.New(t)
	for _, tc := range []struct{ name, from, to, path string }{
		{"plain http unmarked", ", plain_http: true", "", ".mcp.url"},
		{"https marked plain", "http://mcp-tracker:8000", "https://mcp.example.com", ".mcp.plain_http"},
		{"key in the address", "http://mcp-tracker", "http://u:p@mcp-tracker", ".mcp.url"},
		{"reserved name", "name: tracker\n", "name: charter\n", ".name"},
		{"no title", "title: Tracker", `title: ""`, ".title"},
		{"plain address of the system", "https://tracker.example.com/", "http://tracker.example.com/", ".addresses[0]"},
		{"address nobody named", `addresses: ["https://tracker.example.com/"]`, "addresses: []", ".auth.headers[1].value"},
		{"field nobody entered", `value: "{key}"`, `value: "{token}"`, ".auth.headers[0].value"},
		{"key in no header", `value: "{key}"`, `value: "x"`, ".auth.headers"},
		{"host header", "X-Tracker-Url", "Host", ".auth.headers[1].name"},
		{"loose brace", `value: "{key}"`, `value: "{key}}"`, ".auth.headers[0].value"},
		{"check by a change", "check: {function: list_projects", "check: {function: close_issue", ".check.function"},
		{"check of a function not there", "check: {function: list_projects", "check: {function: nope", ".check.function"},
		{"check without a path", `, expect: "$.projects"`, "", ".check.expect"},
		{"effect unknown", "get_issue: {title: \"Read an issue\", effect: read}", "get_issue: {title: x, effect: maybe}", ".functions.get_issue.effect"},
		{"function without words", `title: "Read an issue", `, "", ".functions.get_issue.title"},
		{"change without an answer", `{title: "Close an issue", effect: change, expect: "$.issue.key"}`, `{title: x, effect: change}`, ".functions.close_issue.expect"},
		{"closed without a reason", `, reason: "people delete issues"`, "", ".functions.delete_issue.reason"},
		{"a read that is undone", `"Read an issue", effect: read`, `"Read an issue", effect: read, undo: true`, ".functions.get_issue"},
		{"every function", "get_issue:", `"*":`, ".functions.*"},
		{"a name of a read", `"Read an issue", effect: read`, `"Read an issue", effect: read, show: {id: {function: list_projects, items: "$", match: "$.id", title: "$.name"}}`, ".functions.get_issue"},
		{"a name by a change", "target: issue_key,", `target: issue_key, show: {id: {function: close_issue, items: "$", match: "$.id", title: "$.name"}},`, ".functions.assign_issue.show.id.function"},
		{"a name without a place", "target: issue_key,", `target: issue_key, show: {id: {function: list_projects, items: "$", match: "$.id"}},`, ".functions.assign_issue.show.id.title"},
		{"target and recipient", "target: issue_key", "target: issue_key, recipient: {arg: to}", ".functions.assign_issue"},
		{"target not an argument", "target: issue_key,", "target: issue_key, args: {assignee: who},", ".functions.assign_issue.target"},
		{"category", "category: tasks", "category: " + strings.Repeat("x", 41), ".category"},
		{"about", "about: Issues of the team", `about: "two\nlines"`, ".about"},
		{"organization", "    auto: true\n", "    auto: true\n    orgs: [Beta Team]\n", ".orgs[0]"},
	} {
		if !strings.Contains(tracker, tc.from) {
			t.Fatalf("%s: %q is not in the file", tc.name, tc.from)
		}
		_, e := apply(t, pool, systemsFile(strings.Replace(tracker, tc.from, tc.to, 1)), platform, integration.Options{DryRun: true})
		if e == nil || !slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return p.Path == "systems[0]"+tc.path }) {
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
	if _, e := apply(t, pool, systemsFile(tracker+tracker), platform, integration.Options{DryRun: true}); e == nil ||
		!slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return p.Path == "systems[1].name" }) {
		t.Errorf("a name twice: %+v", e)
	}
}

// A message may go without asking only because its recipient is named; without auto nothing does.
func TestSystemsAuto(t *testing.T) {
	pool := testdb.New(t)
	message := strings.Replace(tracker, "      close_issue:", `      post_message: {title: "Post", effect: change, expect: "$.id", recipient: {arg: channel, lookup: {function: get_issue, arg: channel, path: "$.name"}}}`+"\n      close_issue:", 1)
	res, e := apply(t, pool, systemsFile(message), platform, integration.Options{DryRun: true})
	if e != nil || !slices.Equal(res.Systems[0].Auto, []string{"assign_issue", "post_message"}) {
		t.Fatalf("message: %+v %+v", res, e)
	}
	res, e = apply(t, pool, systemsFile(strings.Replace(message, "    auto: true\n", "", 1)), platform, integration.Options{DryRun: true})
	if e != nil || len(res.Systems[0].Auto) != 0 {
		t.Fatalf("without auto: %+v %+v", res, e)
	}
}

// A system is open to the organizations the file names: the default one without a word, none by accident.
func TestSystemsOfOrganizations(t *testing.T) {
	pool := testdb.New(t)
	beta := uuid.New()
	if _, err := pool.Exec(tenant.System(tenant.Background(), tenant.Installation), `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	other := func(name, orgs string) string {
		return strings.Replace(strings.Replace(tracker, "name: tracker\n", "name: "+name+"\n", 1), "    auto: true\n", "    auto: true\n"+orgs, 1)
	}
	all := tracker + other("wiki", "    orgs: [beta]\n") + other("chat", "    orgs: \"*\"\n") + other("nobody", "    orgs: []\n")
	if _, e := apply(t, pool, systemsFile(all), platform, integration.Options{}); e != nil {
		t.Fatalf("apply: %+v", e)
	}
	for _, tc := range []struct {
		org  uuid.UUID
		want []string
	}{{uuid.MustParse("00000000-0000-0000-0000-000000000001"), []string{"chat", "tracker"}}, {beta, []string{"chat", "wiki"}}} {
		systems, err := integration.SystemsOf(testdb.Ctx(t, tc.org), pool)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range systems {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("organization %s sees %v, want %v", tc.org, got, tc.want)
		}
	}
}

// A server that asks for no key: nobody enters one, so there is nothing to prove and nothing to mix. A system with a key
// is written as before.
func TestSystemsKeyless(t *testing.T) {
	pool := testdb.New(t)
	auth := tracker[strings.Index(tracker, "    auth:\n"):strings.Index(tracker, "    functions:\n")]
	open := strings.Replace(strings.Replace(tracker, auth, "    auth: {type: none}\n", 1), "    isolated_keys: true\n", "", 1)
	res, e := apply(t, pool, systemsFile(open), platform, integration.Options{})
	if e != nil || len(res.Warnings) != 0 {
		t.Fatalf("apply: %+v %+v", res, e)
	}
	systems, err := integration.SystemsOf(tenant.Background(), pool)
	if err != nil || len(systems) != 1 || !systems[0].Keyless() || !systems[0].IsolatedKeys || len(systems[0].Auth.Fields) != 0 {
		t.Fatalf("system: %+v %v", systems, err)
	}
	for name, tc := range map[string]struct{ from, to, path string }{
		"a field":          {"auth: {type: none}", `auth: {type: none, fields: [{name: key, secret: true}]}`, ".auth"},
		"another kind":     {"auth: {type: none}", "auth: {type: oauth}", ".auth.type"},
		"half a check":     {"auth: {type: none}", "auth: {type: none}\n    check: {function: get_issue}", ".check.expect"},
		"links":            {"auth: {type: none}", `auth: {type: none}` + "\n    links: [{url: \"/x/{id}\", read: {function: get_issue, args: {issue_key: \"{id}\"}, text: \"$.a\"}}]", ".links"},
		"without a server": {`    mcp: {url: "http://mcp-tracker:8000/mcp", plain_http: true, call_timeout: 1m, list_ttl: 1m}` + "\n", "", ".check.function"},
	} {
		if !strings.Contains(open, tc.from) {
			t.Fatalf("%s: %q is not in the file", name, tc.from)
		}
		_, e := apply(t, pool, systemsFile(strings.Replace(open, tc.from, tc.to, 1)), platform, integration.Options{DryRun: true})
		if e == nil || !slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return strings.HasPrefix(p.Path, "systems[0]"+tc.path) }) {
			t.Errorf("%s: %+v", name, e)
		}
	}
	// beside a core that would ask people for a key
	if _, err := pool.Exec(tenant.System(tenant.Background(), tenant.Installation), `INSERT INTO core_replicas (id, host, version, schema, state) VALUES (gen_random_uuid(), 'old', 'v0', 84, 'running')`); err != nil {
		t.Fatal(err)
	}
	if _, e := apply(t, pool, systemsFile(strings.Replace(open, "title: Tracker", "title: Ours", 1)), platform, integration.Options{}); e == nil || e.Code != "core_updating" {
		t.Errorf("beside an earlier core: %+v", e)
	}
	if _, e := apply(t, pool, systemsFile(tracker), platform, integration.Options{}); e != nil {
		t.Fatalf("a system with a key waits for nobody: %+v", e)
	}
	// an organization has its own by the name: the earlier core would send its keys to the server of the file
	add := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(tenant.System(tenant.Background(), tenant.Installation), sql); err != nil {
			t.Fatal(err)
		}
	}
	add(`INSERT INTO org_systems (org_id, name, spec, proof) SELECT id, 'tracker', '{}', 'none' FROM organizations LIMIT 1`)
	named := systemsFile(strings.Replace(tracker, "title: Tracker", "title: Theirs", 1))
	if _, e := apply(t, pool, named, platform, integration.Options{}); e == nil || e.Code != "core_updating" {
		t.Errorf("a name of an organization beside an earlier core: %+v", e)
	}
	add(`DELETE FROM core_replicas`)
	if res, e := apply(t, pool, named, platform, integration.Options{}); e != nil || !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "tracker: an organization added") }) {
		t.Errorf("a name of an organization: %+v %+v", res, e)
	}
	var spec string
	if err := pool.QueryRow(tenant.Background(), `SELECT spec::text FROM integration_systems`).Scan(&spec); err != nil || strings.Contains(spec, `"none"`) {
		t.Errorf("a system with a key is written another way: %s %v", spec, err)
	}
}
