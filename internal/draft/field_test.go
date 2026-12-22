package draft

import (
	"errors"
	"testing"
)

func TestSetField(t *testing.T) {
	status, shadow := []string{"spec", "status"}, []string{"spec", "channels", "shadow"}
	for name, c := range map[string]struct {
		in    string
		keys  []string
		value string
		want  string
		line  int
		was   string // "" – the place was not there
	}{
		"comments and spaces stay": {"# status: x\nspec: # тут\n  status:   shadow   # was active\n  agent: a\n", status, "active",
			"# status: x\nspec: # тут\n  status:   active   # was active\n  agent: a\n", 3, "  status:   shadow   # was active"},
		"quotes stay":  {"spec:\n  status: \"shadow\"\n", status, "active", "spec:\n  status: \"active\"\n", 2, "  status: \"shadow\""},
		"single quote": {"spec:\n  status: 'shadow'\n", status, "it's", "spec:\n  status: 'it''s'\n", 2, "  status: 'shadow'"},
		"value in one line": {"spec: {agent: \"имя\", status: shadow}\n", status, "active",
			"spec: {agent: \"имя\", status: active}\n", 1, "spec: {agent: \"имя\", status: shadow}"},
		"ends of lines": {"spec:\r\n  agent: a\r\n", shadow, "ops",
			"spec:\r\n  channels:\r\n    shadow: ops\r\n  agent: a\r\n", 2, ""},
		"key added under its block": {"spec:\n    channels: # where\n        # the team\n        reply: team\n    status: shadow\n", shadow, "ops",
			"spec:\n    channels: # where\n        shadow: ops\n        # the team\n        reply: team\n    status: shadow\n", 3, ""},
		"empty block":             {"spec:\n  channels:\n  status: shadow\n", shadow, "ops", "spec:\n  channels:\n    shadow: ops\n  status: shadow\n", 3, ""},
		"empty block in one line": {"spec:\n  channels: {}   # none\n", shadow, "ops", "spec:\n  channels: {shadow: ops}   # none\n", 2, "  channels: {}   # none"},
		"block in one line":       {"spec: {имя: 1, channels: {reply: a}}\n", shadow, "#b", "spec: {имя: 1, channels: {shadow: \"#b\", reply: a}}\n", 1, "spec: {имя: 1, channels: {reply: a}}"},
		"blocks in one line":      {"spec: {status: shadow}\n", shadow, "ops", "spec: {channels: {shadow: ops}, status: shadow}\n", 1, "spec: {status: shadow}"},
		"no end of line":          {"spec:\n  channels:", shadow, "ops", "spec:\n  channels:\n    shadow: ops\n", 3, ""},
		"a value to be quoted":    {"spec:\n  channels:\n    shadow: ops\n", shadow, "#ops: a", "spec:\n  channels:\n    shadow: \"#ops: a\"\n", 3, "    shadow: ops"},
		"a word YAML reads as something else": {"spec:\n  channels:\n    shadow: ops\n", shadow, "true",
			"spec:\n  channels:\n    shadow: \"true\"\n", 3, "    shadow: ops"},
	} {
		got, line, err := SetField(c.in, c.keys, c.value)
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v", name, got, err)
			continue
		}
		was := ""
		if line.Before != nil {
			was = *line.Before
		}
		if line.Line != c.line || was != c.was {
			t.Errorf("%s: line %d, was %q", name, line.Line, was)
		}
	}
}

func TestSetFieldSame(t *testing.T) {
	in := "spec:\n  status: active\n"
	if got, line, err := SetField(in, []string{"spec", "status"}, "active"); err != nil || got != in || line != nil {
		t.Errorf("%q %v %v", got, line, err)
	}
}

// What cannot be changed in its place is refused: the file is never written anew.
func TestSetFieldUnsupported(t *testing.T) {
	for name, in := range map[string]string{
		"alias":              "x: &c\n  reply: a\nspec:\n  channels: *c\n",
		"anchor":             "spec:\n  channels: &c\n    shadow: a\ny: *c\n",
		"anchor of a value":  "spec:\n  channels:\n    shadow: &c a\ny: *c\n",
		"merge":              "x: &c\n  shadow: a\nspec:\n  channels:\n    <<: *c\n",
		"text of many lines": "spec:\n  channels:\n    shadow: |\n      a\n",
		"folded plain":       "spec:\n  channels:\n    shadow: a\n      b\n",
		"escape":             "spec:\n  channels:\n    shadow: \"\\x61\"\n",
		"tag":                "spec:\n  channels:\n    shadow: !!str a\n",
		"no spec":            "metadata:\n  name: a\n",
		"a list on the way":  "spec:\n  channels: [a]\n",
	} {
		got, _, err := SetField(in, []string{"spec", "channels", "shadow"}, "ops")
		if name == "merge" {
			// the key of the connection wins over the merged one: a line of its own is right
			if err != nil || got != "x: &c\n  shadow: a\nspec:\n  channels:\n    shadow: ops\n    <<: *c\n" {
				t.Errorf("%s: %q %v", name, got, err)
			}
			continue
		}
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	for _, bad := range []string{"", "a", "spec: [", "spec:\n  status: a\n  status: b\n"} {
		if got, _, err := SetField(bad, []string{"spec", "status"}, "active"); err == nil {
			t.Errorf("%q gave %q", bad, got)
		}
	}
}
