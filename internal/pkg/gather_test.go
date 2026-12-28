package pkg_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
)

// What the core gathers is declared as any function of the agent, and each case says what would have come.
func TestGatherLoad(t *testing.T) {
	const scn, input = "scenarios/classify/scenario.yml", "scenarios/classify/input.schema.json"
	const eval = "scenarios/classify/eval/cases/refund.yml"
	const good = `  gather:
    - id: past
      function: tracker.search
      args: {query: "status != Done", limit: 50}
      items: {path: "$.issues[*]", fields: {key: {path: $.key}}}
      total: $.total
      max: 50
`
	build := func(gather, cased string) fstest.MapFS {
		m := example(t)
		replace(m, "agent.yml", "  tools: []\n", "  tools: [{ref: tracker, functions: [search, close]}]\n")
		replace(m, scn, "  level: 1\n", "  level: 1\n"+gather)
		m[eval] = &fstest.MapFile{Data: append(append([]byte{}, m[eval].Data...), []byte(cased)...)}
		return m
	}
	const given = "gathered: {past: {items: [{key: OPS-1}], total: 1}}\n"
	p, problems := pkg.Load(build(good, given))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), `"gather":[{"id":"past","function":"tracker.search"`) {
		t.Errorf("compiled: %s", stored)
	}
	var kept run.Scenario
	for _, s := range p.Scenarios {
		kept.Gather = s.Spec.Gather
	}
	if got := kept.Reading(); len(got) != 1 || got[0] != "tracker.search" {
		t.Errorf("the scenario reads %v", got)
	}

	for name, tc := range map[string]struct{ from, to, cased, want string }{
		"a path that is no list":   {`"$.issues[*]"`, `"$.issues"`, given, "it ends with [*]"},
		"a path that is no path":   {"path: $.key", `path: "$..key"`, given, "items.fields.key: path $..key"},
		"not declared":             {"tracker.search", "wiki.search", given, `"wiki" is not declared in agent.yml`},
		"not allowed":              {"tracker.search", "tracker.list", given, `function "list" of tool "tracker" is not allowed`},
		"a script":                 {"tracker.search", "script.count", given, "a script of the package cannot be gathered yet"},
		"an unknown result":        {"max: 50", "max: 50\n      empty: {outcome: quiet}", given, `outcome "quiet" of gather.past is not among its outcomes`},
		"too many":                 {"max: 50", "max: 5000", given, "max"},
		"pages of two kinds":       {"max: 50", "max: 50\n      pages: {offset: {arg: a}, number: {arg: b}}", given, "pages"},
		"pages from no number":     {"max: 50", "max: 50\n      pages: {offset: {arg: query}}", given, "args.query is where to begin, a whole number"},
		"a next page from nowhere": {"max: 50", "max: 50\n      pages: {next: {arg: cursor, from: next}}", given, "pages.next.from"},
		"a key that is no path":    {"items: {path", "items: {key: id, path", given, "items.key"},
		"a case that says nothing": {"", "", "", "the case has no gathered.past"},
		"a case of another name":   {"", "", "gathered: {past: {items: []}, more: {items: []}}\n", "gathered.more: the scenario gathers nothing of that name"},
		"a case that cannot be":    {"", "", "gathered: {past: {items: [], total: 3}}\n", "there are 3 and gives none"},
	} {
		if _, problems := pkg.Load(build(strings.Replace(good, tc.from, tc.to, 1), tc.cased)); problems == nil || !strings.Contains(problems.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", name, tc.want, problems)
		}
	}
	paged := strings.Replace(good, "max: 50", "max: 500\n      pages: {offset: {arg: start_at}}", 1)
	if _, problems := pkg.Load(build(paged, "gathered: {past: {items: [{key: OPS-1}]}}\n")); problems != nil {
		t.Errorf("pages: %v", problems)
	}
	two := paged + strings.Replace(strings.Replace(strings.TrimPrefix(paged, "  gather:\n"), "id: past", "id: more", 1), "max: 500", "max: 501", 1)
	if _, problems := pkg.Load(build(two, "gathered: {past: {items: []}, more: {items: []}}\n")); problems == nil || !strings.Contains(problems.Error(), "at most 1000 records") {
		t.Errorf("too many together: %v", problems)
	}
	m := build(good, given)
	replace(m, input, `"properties": {`, `"properties": {"gathered": {"type": "object"},`)
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), `input_schema has a field "gathered"`) {
		t.Errorf("a field of the core: %v", problems)
	}
	m = build(strings.Replace(good, "max: 50", "max: 50\n      empty: {outcome: quiet}", 1), given)
	replace(m, scn, "{type: event, source: tickets}", "{type: message, source: tickets}")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "a person who wrote would stay without an answer") {
		t.Errorf("a silent answer to a person: %v", problems)
	}
}
