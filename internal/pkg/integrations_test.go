package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

const crm = `  integrations:
    - name: crm
      title: Fake CRM
      host: https://api.crm.example
      auth: {type: header, header: Authorization, scheme: Bearer}
      check: /api/v2/me
      hint: Settings, API keys, a new key that reads deals.
      operations:
        - {id: me, kind: read, prefix: /api/v2/me, label: who the key is}
        - {id: deals, kind: read, prefix: /api/v2/deals, label: read deals}
      canaries:
        - {function: list_deals, args: {limit: 3}, sample: true}
  functions:
    - name: list_deals
      description: The newest deals
      integration: crm
      script: {path: scripts/list_deals.py}
      runtime: python3
`

// withIntegration is the example with an integration, its function and a scenario that declares it.
func withIntegration(t *testing.T, spec string) fstest.MapFS {
	t.Helper()
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n"+spec)
	replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 2\n  tools: [script.list_deals]\n")
	m["scripts/list_deals.py"] = &fstest.MapFile{Data: []byte("import charter_http\n")}
	return m
}

func TestIntegrationCompiles(t *testing.T) {
	p, problems := pkg.Load(withIntegration(t, crm))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		t.Fatal(err)
	}
	fns := st.Scenarios["classify"].Functions
	if len(fns) != 1 || fns[0].Integration != "crm" || len(fns[0].Endpoints) != 0 {
		t.Fatalf("functions: %+v", fns)
	}
	ins := st.Agent.Spec.Integrations
	if len(ins) != 1 || ins[0].Name != "crm" || len(ins[0].Operations) != 2 {
		t.Fatalf("integrations in the version: %+v", ins)
	}
}

func TestOpsDigest(t *testing.T) {
	in := pkg.Integration{Operations: []pkg.IntegrationOperation{
		{ID: "deals", Kind: "read", Prefix: "/api/v2/deals"}, {ID: "me", Kind: "read", Prefix: "/api/v2/me"}}}
	d := pkg.OpsDigest(in)
	if !strings.HasPrefix(d, "sha256:") {
		t.Fatalf("digest %q", d)
	}
	in.Operations[0], in.Operations[1] = in.Operations[1], in.Operations[0]
	if pkg.OpsDigest(in) != d {
		t.Fatal("the digest depends on the order of operations")
	}
	in.Operations[0].Prefix = "/api/v2"
	if pkg.OpsDigest(in) == d {
		t.Fatal("a wider prefix keeps the digest: an owner would not be asked again")
	}
	in.Operations[0].Prefix, in.Operations[0].Label = "/api/v2/me", "another label"
	if pkg.OpsDigest(in) == d {
		t.Fatal("a label is part of what the owner agreed to")
	}
}

func TestUnderPrefix(t *testing.T) {
	for _, tc := range []struct {
		path, prefix string
		want         bool
	}{
		{"/api/v2/deals", "/api/v2/deals", true},
		{"/api/v2/deals/D-1", "/api/v2/deals", true},
		{"/api/v2/deals/D-1", "/api/v2/deals/", true},
		{"/api/v2/dealsx", "/api/v2/deals", false},
		{"/api/v2", "/api/v2/deals", false},
	} {
		if got := pkg.UnderPrefix(tc.path, tc.prefix); got != tc.want {
			t.Errorf("UnderPrefix(%q, %q) = %v", tc.path, tc.prefix, got)
		}
	}
}

func TestIntegrationAuthWays(t *testing.T) {
	for _, tc := range []struct{ name, auth, check string }{
		{"header", `{type: header, header: X-N8N-API-KEY}`, "/api/v2/me"},
		{"template", `{type: header, header: Authorization, template: 'OAuth oauth_consumer_key="{key}", oauth_token="{token}"', fields: [{name: key}, {name: token}]}`, "/api/v2/me"},
		{"basic field", `{type: basic, fields: [{name: username, secret: false}, {name: key}]}`, "/api/v2/me"},
		{"basic fixed", `{type: basic, username: reader}`, "/api/v2/me"},
		{"query", `{type: query, param: key}`, "/api/v2/me?fields=id"},
		{"path", `{type: path, base: "/rest/{user}/{key}", fields: [{name: user, secret: false}, {name: key}]}`, "/api/v2/me"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := strings.Replace(crm, "{type: header, header: Authorization, scheme: Bearer}", tc.auth, 1)
			spec = strings.Replace(spec, "check: /api/v2/me", "check: "+tc.check, 1)
			if _, problems := pkg.Load(withIntegration(t, spec)); problems != nil {
				t.Fatal(problems)
			}
		})
	}
}

func TestIntegrationProblems(t *testing.T) {
	swap := func(old, new string) string { return strings.Replace(crm, old, new, 1) }
	for _, tc := range []struct {
		name, spec, want string
		edit             func(fstest.MapFS)
	}{
		{"bad name", swap("name: crm", "name: CRM"), "does not match pattern", nil},
		{"no title", swap("title: Fake CRM", `title: " "`), "needs a title", nil},
		{"http host", swap("https://api.crm.example", "http://api.crm.example"), "not an https address", nil},
		{"prefix root", swap("prefix: /api/v2/deals", "prefix: /"), "the whole system", nil},
		{"prefix dotdot", swap("prefix: /api/v2/deals", "prefix: /api/../admin"), "has a . or .. segment", nil},
		{"prefix placeholder", swap("prefix: /api/v2/deals", "prefix: '/api/{id}'"), "plain path", nil},
		{"write", swap("{id: deals, kind: read,", "{id: deals, kind: write,"), "kind", nil},
		{"twice", swap("{id: me, kind: read,", "{id: deals, kind: read,"), "operation deals is named twice", nil},
		{"check outside", swap("check: /api/v2/me", "check: /admin/me"), "is under no operation", nil},
		{"check relative", swap("check: /api/v2/me", "check: api/v2/me"), "pattern", nil},
		{"unknown way", swap("type: header, header: Authorization, scheme: Bearer", "type: oauth"), "type", nil},
		{"header without name", swap("type: header, header: Authorization, scheme: Bearer", "type: header"), "needs header", nil},
		{"scheme and template", swap("scheme: Bearer", `scheme: Bearer, template: "x {key}"`), "scheme and template together", nil},
		{"template unknown field", swap("scheme: Bearer", `template: "OAuth k={key}, t={token}"`), "names {token}", nil},
		{"path without secret", swap("type: header, header: Authorization, scheme: Bearer",
			`type: path, base: "/rest/{user}", fields: [{name: user, secret: false}, {name: key}]`), "puts no secret field", nil},
		{"query without param", swap("type: header, header: Authorization, scheme: Bearer", "type: query"), "needs param", nil},
		{"basic without user", swap("type: header, header: Authorization, scheme: Bearer", "type: basic"), "needs username", nil},
		{"header with base", swap("scheme: Bearer", "scheme: Bearer, base: /x"), "base does not go with type header", nil},
		{"no secret field", swap("scheme: Bearer", "scheme: Bearer, fields: [{name: key, secret: false}]"), "needs a secret field", nil},
		{"unknown integration", swap("integration: crm", "integration: erp"), "no integration erp", nil},
		{"with endpoints", swap("integration: crm", "integration: crm\n      endpoints: [wiki]"), "integration and endpoints together", nil},
		{"canary of nothing", swap("function: list_deals", "function: nope"), "not a function of integration crm", nil},
		{"no sample", swap("sample: true", "sample: false"), "needs a canary with sample: true", nil},
		{"expect missing", swap("sample: true}", "sample: true, expect: canaries/deals.json}"), "canaries/deals.json", nil},
		{"expect not json", swap("sample: true}", "sample: true, expect: canaries/deals.json}"), "is not JSON", func(m fstest.MapFS) {
			m["canaries/deals.json"] = &fstest.MapFile{Data: []byte("{not json")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := withIntegration(t, tc.spec)
			if tc.edit != nil {
				tc.edit(m)
			}
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), tc.want) {
				t.Fatalf("got %v, want %q", problems, tc.want)
			}
		})
	}
}

// A scenario declares the trial of the core with @trial: it stays in the compiled tools as it is; an
// unknown built-in and the ref of the core in spec.tools are refused.
func TestBuiltinTrial(t *testing.T) {
	m := withIntegration(t, crm)
	replace(m, "scenarios/classify/scenario.yml", "  tools: [script.list_deals]\n", "  tools: [script.list_deals, \"@trial\"]\n")
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	_ = json.Unmarshal(stored, &st)
	if tools := st.Scenarios["classify"].Tools; strings.Join(tools, ",") != "script.list_deals,@trial" {
		t.Fatalf("tools %v", tools)
	}
	m = withIntegration(t, crm)
	replace(m, "scenarios/classify/scenario.yml", "  tools: [script.list_deals]\n", "  tools: [script.list_deals, \"@nope\"]\n")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "no such built-in function") {
		t.Fatalf("@nope: %v", problems)
	}
	m = withIntegration(t, crm)
	replace(m, "agent.yml", "  tools: []\n", "  tools: [{ref: charter}]\n")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "reserved for functions of the core") {
		t.Fatalf("ref charter: %v", problems)
	}
}

const crmFile = `integration:
  name: crm
  title: Fake CRM
  host: https://api.crm.example
  auth: {type: header, header: Authorization, scheme: Bearer}
  check: /api/v2/me
  operations:
    - {id: deals, kind: read, prefix: /api/v2/deals, label: read deals}
    - {id: me, kind: read, prefix: /api/v2/me, label: who the key is}
  canaries:
    - {function: list_deals, args: {limit: 3}, sample: true}
functions:
  - name: list_deals
    description: The newest deals
    script: {path: scripts/list_deals.py}
    runtime: python3
`

// An integration in its own folder: the core adds it and its functions to the spec, as if agent.yml declared
// them; notes lie beside it.
func TestIntegrationFolder(t *testing.T) {
	folder := func(content string) fstest.MapFS {
		m := example(t)
		replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 2\n  tools: [script.list_deals]\n")
		m["scripts/list_deals.py"] = &fstest.MapFile{Data: []byte("import charter_http\n")}
		m["integrations/crm/integration.yml"] = &fstest.MapFile{Data: []byte(content)}
		m["integrations/crm/evidence.md"] = &fstest.MapFile{Data: []byte("deals: docs, section Deals\n")}
		return m
	}
	p, problems := pkg.Load(folder(crmFile))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	_ = json.Unmarshal(stored, &st)
	fns := st.Scenarios["classify"].Functions
	if len(st.Agent.Spec.Integrations) != 1 || len(fns) != 1 || fns[0].Integration != "crm" || fns[0].Access == nil {
		t.Fatalf("integrations %+v functions %+v", st.Agent.Spec.Integrations, fns)
	}
	if _, problems := pkg.Load(folder(strings.Replace(crmFile, "check: /api/v2/me", "check: /api/v3/me", 1))); problems == nil ||
		!strings.Contains(problems.Error(), "integrations/crm/integration.yml") {
		t.Errorf("a problem names the file: %v", problems)
	}
	for want, content := range map[string]string{
		"the folder is named after the integration": strings.Replace(crmFile, "name: crm", "name: sales", 1),
		"reads through other":                       strings.Replace(crmFile, "runtime: python3", "runtime: python3\n    integration: other", 1),
		"kind":                                      strings.Replace(crmFile, "kind: read", "kind: write", 1),
	} {
		_, problems := pkg.Load(folder(content))
		if problems == nil || !strings.Contains(problems.Error(), want) {
			t.Errorf("%s: %v", want, problems)
		}
	}
	m := folder(crmFile)
	delete(m, "integrations/crm/integration.yml")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "holds integration.yml") {
		t.Errorf("a folder without the file: %v", problems)
	}
}
