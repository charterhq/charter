package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

func loadCase(t *testing.T, yml string) pkg.Case {
	t.Helper()
	m := example(t)
	m["scenarios/classify/eval/cases/refund.yml"] = &fstest.MapFile{Data: []byte(yml)}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	return p.Scenarios["classify"].Cases[0]
}

func TestCaseAssert(t *testing.T) {
	c := loadCase(t, `
id: a
input: {ticket: {id: "1", subject: s, body: b}}
expected: {category: billing, meta: {lang: en}}
checks:
  - {path: queue, equals: billing}
  - {path: reason, matches: "(?i)refund"}
  - {path: tags, contains: urgent}
  - {path: items.0.n, equals: 2}
  - {path: draft, exists: false}
  - {path: files, matches: "status: shadow"}
  - {actions: []}
  - judged in words
`)
	// matches over a value that is not a string reads all of its JSON, however long
	out := json.RawMessage(`{"category": "billing", "queue": "billing", "reason": "Refund please", "tags": ["urgent"],
		"items": [{"n": 2}], "meta": {"lang": "en", "extra": 1},
		"files": [{"path": "agent.yml", "content": "` + strings.Repeat("x", 200) + `"}, {"path": "c.yml", "content": "status: shadow"}]}`)
	for _, r := range c.Assert(out, nil, nil) {
		if !r.Pass {
			t.Errorf("%s: %s", r.Check, r.Detail)
		}
	}
	if got := c.JudgeCriteria(); len(got) != 1 || got[0] != "judged in words" {
		t.Fatalf("judge criteria %v", got)
	}
	bad := json.RawMessage(`{"category": "bug", "queue": "l1", "reason": "x", "tags": [], "items": [], "draft": {}, "meta": {}, "files": []}`)
	for _, r := range c.Assert(bad, []string{"act"}, nil) {
		if r.Pass {
			t.Errorf("%s passed on a bad output", r.Check)
		}
	}
}

func TestCaseProblems(t *testing.T) {
	cases := []struct{ name, yml, want string }{
		{"no input", "id: a\n", "case has no input"},
		{"input against schema", "id: a\ninput: {ticket: 5}\n", "input does not match input_schema"},
		{"missing input file", "id: a\ninput_file: nope.json\n", "input_file nope.json is missing"},
		{"outcome with a path", "id: a\ninput: {ticket: {id: '1', subject: s, body: b}}\nchecks:\n  - {path: q, outcome: x}\n", "takes no path"},
		{"two assertions", "id: a\ninput: {ticket: {id: '1', subject: s, body: b}}\nchecks:\n  - {path: q, equals: 1, exists: true}\n", "exactly one"},
		{"no path", "id: a\ninput: {ticket: {id: '1', subject: s, body: b}}\nchecks:\n  - {equals: 1}\n", "needs a path"},
		{"bad regexp", "id: a\ninput: {ticket: {id: '1', subject: s, body: b}}\nchecks:\n  - {path: q, matches: '('}\n", "matches"},
		{"unknown key", "id: a\ninput: {ticket: {id: '1', subject: s, body: b}}\nexpect: {}\n", "unknown field"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			m["scenarios/classify/eval/cases/refund.yml"] = &fstest.MapFile{Data: []byte(c.yml)}
			_, problems := pkg.Load(m)
			if !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got:\n%v", c.want, problems)
			}
		})
	}
}

// A catalog next to the cases stands in for the catalog of the installation, unless a case brings its own.
func TestCasesDefaultCatalog(t *testing.T) {
	m := example(t)
	m["scenarios/classify/eval/catalog.md"] = &fstest.MapFile{Data: []byte("# default catalog")}
	m["scenarios/classify/eval/own.md"] = &fstest.MapFile{Data: []byte("# own catalog")}
	m["scenarios/classify/eval/cases/own.yml"] = &fstest.MapFile{Data: []byte("id: own\ncatalog_file: own.md\ninput: {ticket: {id: T-2, subject: s, body: b}}\nchecks: [\"anything\"]\n")}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	for _, c := range p.Scenarios["classify"].Cases {
		want := "# default catalog"
		if c.ID == "own" {
			want = "# own catalog"
		}
		if c.Catalog != want {
			t.Fatalf("case %s catalog %q", c.ID, c.Catalog)
		}
	}
}

// An outcome check compares the result the model named; null asks for none.
func TestCaseAssertOutcome(t *testing.T) {
	c := loadCase(t, `
id: a
input: {ticket: {id: "1", subject: s, body: b}}
checks:
  - {outcome: resolved}
`)
	none := loadCase(t, `
id: a
input: {ticket: {id: "1", subject: s, body: b}}
checks:
  - {outcome: null}
`)
	said, other := "resolved", "escalated"
	out := json.RawMessage(`{}`)
	for _, tc := range []struct {
		c    pkg.Case
		got  *string
		pass bool
	}{{c, &said, true}, {c, &other, false}, {c, nil, false}, {none, nil, true}, {none, &said, false}} {
		r := tc.c.Assert(out, nil, tc.got)
		if len(r) != 1 || r[0].Pass != tc.pass {
			t.Errorf("%v with %v: %+v", tc.c.Checks, tc.got, r)
		}
	}
}

// A check may ask for a tool the model has to call.
func TestCaseCalled(t *testing.T) {
	var c pkg.Case
	if err := json.Unmarshal([]byte(`{"id": "a", "checks": [{"called": "charter.files"}]}`), &c); err != nil {
		t.Fatal(err)
	}
	if r := c.AssertCalled([]string{"charter.files"}); len(r) != 1 || !r[0].Pass || len(c.Assert(json.RawMessage(`{}`), nil, nil)) != 0 {
		t.Errorf("called: %+v", r)
	}
	if r := c.AssertCalled(nil); len(r) != 1 || r[0].Pass {
		t.Errorf("not called: %+v", r)
	}
	var no pkg.Case
	if err := json.Unmarshal([]byte(`{"id": "a", "checks": [{"not_called": "charter.files"}]}`), &no); err != nil {
		t.Fatal(err)
	}
	if r := no.AssertCalled([]string{"charter.links"}); len(r) != 1 || !r[0].Pass || len(no.Assert(json.RawMessage(`{}`), nil, nil)) != 0 {
		t.Errorf("must not call, did not: %+v", r)
	}
	if r := no.AssertCalled([]string{"charter.files"}); len(r) != 1 || r[0].Pass {
		t.Errorf("must not call, called: %+v", r)
	}
}
