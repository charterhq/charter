package draft

import (
	"strings"
	"testing"
)

func scenario(spec string) string {
	return "apiVersion: charter.dev/v1\nkind: Scenario\nmetadata: {name: sort}\nspec:\n  autonomy: act\n" + spec + "  # a word of a person\n  eval: eval/\n"
}

// What was one action is a list of one step that means the same. The rest of the file stays to the byte.
func TestUpgradeActions(t *testing.T) {
	const step = `  actions: [{id: add_comment, title: tracker.add_comment, function: tracker.add_comment, `
	for name, tc := range map[string]struct{ from, to string }{
		"by itself": {"  action: tracker.add_comment\n  action_input: comment\n", step + "input: comment, confirm: none}]\n"},
		"asked for": {"  action: tracker.add_comment\n  approval: {required: true}\n", step + "confirm: person}]\n"},
		"with a question": {"  action: tracker.add_comment\n  approval: {required: true, timeout: 4h}\n",
			"  approval: {timeout: 4h}\n" + step + "confirm: person}]\n"},
		"a question in a block": {"  approval:\n    required: true\n    timeout: 4h\n  action: tracker.add_comment\n",
			"  approval:\n    timeout: 4h\n" + step + "confirm: person}]\n"},
		"a question nobody is asked": {"  action: tracker.add_comment\n  approval: {required: false, timeout: 4h}\n", step + "confirm: none}]\n"},
		"no action at all":           {"  approval: {required: false}\n", ""},
		"today's form":               {"  actions:\n    - {id: a, title: b, function: tracker.x, confirm: none}\n", "  actions:\n    - {id: a, title: b, function: tracker.x, confirm: none}\n"},
	} {
		got := Upgrade([]File{f("scenarios/sort/scenario.yml", scenario(tc.from)), f("persona.md", "action: x")})
		text := got[0].Content
		// the list stands last in its block: compared without the place
		if tc.to != "" && strings.Contains(tc.to, step) {
			line := tc.to[strings.Index(tc.to, "  actions:"):]
			if !strings.Contains(text, line) {
				t.Errorf("%s: no %s in\n%s", name, line, text)
			}
			text, tc.to = strings.Replace(text, line, "", 1), strings.Replace(tc.to, line, "", 1)
		}
		if text != scenario(tc.to) {
			t.Errorf("%s:\n%s\nwant\n%s", name, text, scenario(tc.to))
		}
		if got[1].Content != "action: x" {
			t.Errorf("%s: another file: %q", name, got[1].Content)
		}
		if again := Upgrade(got); again[0].Content != got[0].Content {
			t.Errorf("%s: twice:\n%s", name, again[0].Content)
		}
	}
}

func TestUpgradeRenderOutcomeAndCases(t *testing.T) {
	got := Upgrade([]File{
		f("scenarios/sort/scenario.yml", scenario("  action: tracker.add_comment\n  action_input: c\n  action_outcome: done\n  action_render:\n    - field: body\n      template: b.tmpl\n")),
		f("scenarios/sort/eval/cases/a.yml", "id: a\nchecks:\n  - {action: true}\n  - {path: x, equals: 1}\n"),
		f("scenarios/sort/eval/cases/b.yml", "id: b\nchecks:\n  - action: false\n"),
		f("scenarios/other/eval/cases/c.yml", "id: c\nchecks:\n  - {action: true}\n"),
	})
	steps := Steps(got[0].Content)
	if len(steps) != 1 || steps[0].ID != "add_comment" || steps[0].Input != "c" || len(steps[0].Templates) != 1 || steps[0].Drawn[0] != "body" || strings.Contains(got[0].Content, "action_") {
		t.Errorf("%+v\n%s", steps, got[0].Content)
	}
	if got[1].Content != "id: a\nchecks:\n  - {actions: [add_comment]}\n  - {path: x, equals: 1}\n" {
		t.Errorf("a: %s", got[1].Content)
	}
	if !strings.Contains(got[2].Content, "actions: []") && !strings.Contains(got[2].Content, "action: false") {
		t.Errorf("b: %s", got[2].Content)
	}
	if got[3].Content != "id: c\nchecks:\n  - {action: true}\n" {
		t.Errorf("another scenario: %s", got[3].Content)
	}
}
