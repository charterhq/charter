package pkg_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

// The checks of the result and the drawn action fields: templates that exist and parse, a counted
// array of the output schema, a field drawn once, an action to draw for.
func TestChecksLoad(t *testing.T) {
	const scn = "scenarios/classify/scenario.yml"
	const dir = "scenarios/classify/"
	// the example checks its result already: each case starts from a scenario without checks
	withChecks := func(m fstest.MapFS, spec string) {
		replace(m, scn, "  checks: {template: checks.tmpl}\n", "")
		delete(m, dir+"checks.tmpl")
		replace(m, scn, "  level: 1\n", "  level: 1\n"+spec)
	}
	t.Run("ok", func(t *testing.T) {
		m := example(t)
		withChecks(m, "  checks: {template: checks.tmpl}\n")
		m[dir+"checks.tmpl"] = &fstest.MapFile{Data: []byte(`{{ if eq .output.queue "l1" }}l1 is closed{{ end }}{{ with quote .output.reason "input" "knowledge" }}{{ . }}{{ end }}`)}
		p, problems := pkg.Load(m)
		if problems != nil {
			t.Fatal(problems)
		}
		stored, err := pkg.Compile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(stored), "l1 is closed") {
			t.Fatal("the checks template is not in the compiled package")
		}
	})
	for _, c := range []struct {
		name, spec, file, text, want string
	}{
		{"missing template", "  checks: {template: checks.tmpl}\n", "", "", "checks template is missing"},
		{"template does not parse", "  checks: {template: checks.tmpl}\n", "checks.tmpl", "{{ if }", "checks template does not parse"},
		{"count of no array", "  checks: {template: checks.tmpl, count: {items: reason, by: x}}\n", "checks.tmpl", "", "checks.count: reason is not a top-level array"},
		{"field drawn twice", "  actions: [{id: a, title: A, function: tracker.x, confirm: none, render: [{field: body, template: body.tmpl}, {field: body, template: body.tmpl}]}]\n", "body.tmpl", "x", "action a: render draws body twice"},
		{"render template missing", "  actions: [{id: a, title: A, function: tracker.x, confirm: none, render: [{field: body, template: body.tmpl}]}]\n", "", "", "render body template is missing"},
		{"quote of an unknown tool", "  checks: {template: checks.tmpl}\n", "checks.tmpl", `{{ quote .output.reason "tracker.get_issue" }}`, `quote: "tracker.get_issue" is not "input", "knowledge" or a tool of the scenario`},
		{"quote of a field", "  checks: {template: checks.tmpl}\n", "checks.tmpl", `{{ quote .output.reason .output.queue }}`, "quote: a source is a string or (source ...)"},
		{"thread in checks", "  checks: {template: checks.tmpl}\n", "checks.tmpl", `a{{ thread }}b`, "checks template: thread is allowed only in the response template"},
		{"thread in render", "  actions: [{id: a, title: A, function: tracker.x, confirm: none, render: [{field: body, template: body.tmpl}]}]\n", "body.tmpl", `a{{ thread }}b`, "render body template: thread is allowed only in the response template"},
		{"source of an unknown tool", "  checks: {template: checks.tmpl}\n", "checks.tmpl", `{{ quote .output.reason (source "wiki.get_page" "id" "1") }}`, `source: "wiki.get_page" is not a tool of the scenario`},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			withChecks(m, c.spec)
			if c.file != "" {
				m[dir+c.file] = &fstest.MapFile{Data: []byte(c.text)}
			}
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
}
