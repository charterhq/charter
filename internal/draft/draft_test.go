package draft

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func f(p, c string) File { return File{Path: p, Content: c} }
func del(p string) File  { return File{Path: p, Deleted: true} }

func show(files []File) string {
	var out []string
	for _, x := range files {
		s := x.Path + "=" + x.Content
		if x.Deleted {
			s = "-" + x.Path
		}
		if x.Base {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestMerge(t *testing.T) {
	base := []File{f("a.md", "1"), f("b.bin", "\xff\x00"), f("c.md", "3")}
	for _, c := range []struct {
		name    string
		changes []File
		want    string
		diff    string
	}{
		{"nothing changed", nil, "a.md=1* b.bin=\xff\x00* c.md=3*", "[]"},
		{"a file replaced", []File{f("a.md", "2")}, "a.md=2 b.bin=\xff\x00* c.md=3*", "[{a.md M}]"},
		{"written as it was", []File{f("a.md", "1")}, "a.md=1* b.bin=\xff\x00* c.md=3*", "[]"},
		{"added and deleted", []File{f("d.md", "4"), del("c.md")}, "a.md=1* b.bin=\xff\x00* d.md=4", "[{c.md D} {d.md A}]"},
		{"deleted what is not there", []File{del("x.md")}, "a.md=1* b.bin=\xff\x00* c.md=3*", "[]"},
		{"a path from the root of the package", []File{f("./a.md", "2")}, "a.md=2 b.bin=\xff\x00* c.md=3*", "[{a.md M}]"},
	} {
		got, err := Merge(base, c.changes)
		if err != nil || show(got) != c.want {
			t.Errorf("%s: %q %v", c.name, show(got), err)
		}
		if d, err := Diff(base, c.changes); err != nil || fmt.Sprint(d) != c.diff {
			t.Errorf("%s: diff %v %v", c.name, d, err)
		}
	}
	for _, bad := range [][]File{{f("../x", "")}, {f("/etc/x", "")}, {f(".", "")}, {f("a.md", "1"), f("./a.md", "2")}} {
		if _, err := Merge(base, bad); err == nil {
			t.Errorf("%v is merged", bad)
		}
	}
}

func agent(version, rest string) string {
	return "metadata:\n  name: a\n  version: " + version + "\n" + rest
}

// The changes of a draft that kept the whole package, put over the base again, give the package.
func TestChanges(t *testing.T) {
	base := []File{f("agent.yml", agent("0.3.0", "x: 1\n")), f("a.md", "1"), f("b.md", "2")}
	now := []File{f("agent.yml", agent("0.4.0", "x: 1\n")), f("a.md", "9"), f("c.md", "3")}
	ch, err := Changes(base, now)
	if err != nil || show(ch) != "a.md=9 -b.md c.md=3" {
		t.Fatalf("%q %v", show(ch), err)
	}
	if got, _ := Merge(base, ch); show(got) != "a.md=9 agent.yml="+agent("0.3.0", "x: 1\n")+"* c.md=3" {
		t.Fatalf("%q", show(got))
	}
}

func TestRebase(t *testing.T) {
	base := []File{f("a", "1"), f("b", "1"), f("agent.yml", agent("0.3.0", "x: 1\n"))}
	for _, c := range []struct {
		name            string
		current         []File
		changes         []File
		kept, conflicts string
	}{
		{"only the draft changed it", base, []File{f("a", "2")}, "a=2", "[]"},
		{"only current changed another file", []File{f("a", "1"), f("b", "9"), base[2]}, []File{f("a", "2")}, "a=2", "[]"},
		{"both changed it", []File{f("a", "9"), f("b", "1"), base[2]}, []File{f("a", "2")}, "a=2", "[a]"},
		{"both made one change", []File{f("a", "2"), f("b", "1"), base[2]}, []File{f("a", "2")}, "", "[]"},
		{"current deleted what the draft changed", []File{f("b", "1"), base[2]}, []File{f("a", "2")}, "a=2", "[a]"},
		{"the draft deleted what current changed", []File{f("a", "9"), f("b", "1"), base[2]}, []File{del("a")}, "-a", "[a]"},
		{"both deleted it", []File{f("b", "1"), base[2]}, []File{del("a")}, "", "[]"},
		{"both added one path", append([]File{f("n", "9")}, base...), []File{f("n", "2")}, "n=2", "[n]"},
		{"current moved only the version of agent.yml", []File{f("a", "1"), f("b", "1"), f("agent.yml", agent("0.3.1", "x: 1\n"))},
			[]File{f("agent.yml", agent("0.3.0", "x: 2\n"))}, "agent.yml=" + agent("0.3.0", "x: 2\n"), "[]"},
	} {
		kept, conflicts, err := Rebase(base, c.current, c.changes)
		if err != nil || show(kept) != c.kept || fmt.Sprint(conflicts) != c.conflicts {
			t.Errorf("%s: kept %q, conflicts %v, %v", c.name, show(kept), conflicts, err)
		}
	}
}

// Both sides changed one file in different places: neither change is lost and nobody is asked. An agent went live
// in its settings while the draft got a function of a system.
func TestRebaseMerges(t *testing.T) {
	text := func(version, status, functions, more string) string {
		return "metadata:\n  name: a\n  version: " + version + "\n  status: " + status + "\nspec:\n  persona: persona.md\n  tools:\n    - {ref: jira, functions: [" + functions + "]}\n" + more
	}
	at := AgentFile
	for _, c := range []struct {
		name, path, base, current, mine string
		want                            string // "" – a conflict, the draft keeps its own
	}{
		{"other lines", at, text("0.1.3", "shadow", "get", ""), text("0.1.4", "active", "get", ""), text("0.1.3", "shadow", "get, search", ""), text("0.1.4", "active", "get, search", "")},
		{"one line", at, text("0.1.3", "shadow", "get", ""), text("0.1.4", "shadow", "get, assign", ""), text("0.1.3", "shadow", "get, search", ""), ""},
		{"lines side by side", "a.md", "1\n2\n3\n", "one\n2\n3\n", "1\ntwo\n3\n", ""},
		{"a line between them", "a.md", "1\n2\n3\n", "one\n2\n3\n", "1\n2\nthree\n", "one\n2\nthree\n"},
		{"added and taken away", "a.md", "1\n2\n3\n4\n5\n", "0\n1\n2\n3\n4\n5\n", "1\n2\n3\n4\n", "0\n1\n2\n3\n4\n"},
		{"added in one place", "a.md", "1\n2\n", "1\nx\n2\n", "1\ny\n2\n", ""},
		{"one change on both sides and one of each", "a.md", "1\n2\n3\n4\n5\n", "one\n2\n3\n4\nfive\n", "one\n2\nthree\n4\n5\n", "one\n2\nthree\n4\nfive\n"},
		{"no end of the last line", "a.md", "1\n2\n3", "one\n2\n3", "1\n2\nthree", "one\n2\nthree"},
		{"a key both added", at, text("0.1.3", "shadow", "get", ""), text("0.1.4", "shadow", "get", "x: 1\n"), "x: 2\n" + text("0.1.3", "shadow", "get", ""), ""},
		{"not a text", "a.bin", "1\n2\n\xff\n", "one\n2\n\xff\n", "1\n2\n\xfe\n", ""},
	} {
		kept, conflicts, err := Rebase([]File{f(c.path, c.base)}, []File{f(c.path, c.current)}, []File{f(c.path, c.mine)})
		want, open := c.want, 0
		if want == "" {
			want, open = c.mine, 1
		}
		if err != nil || len(conflicts) != open || show(kept) != c.path+"="+want {
			t.Errorf("%s: kept %q, conflicts %v, %v", c.name, show(kept), conflicts, err)
		}
	}
}

// Where one side alone changed a text, the merge is that side, whatever the change.
func TestMergeOneSide(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := func() string {
		var b strings.Builder
		for range r.IntN(8) {
			b.WriteString(string(rune('a'+r.IntN(3))) + "\n")
		}
		if r.IntN(3) == 0 {
			b.WriteString("end")
		}
		return b.String()
	}
	for range 5000 {
		base, x := text(), text()
		for _, sides := range [][2]string{{x, base}, {base, x}, {x, x}} {
			if got, ok := merge("a.md", base, sides[0], sides[1]); !ok || got != x {
				t.Fatalf("%q, %q: %q %v", base, sides, got, ok)
			}
		}
	}
}

func TestEdit(t *testing.T) {
	for _, c := range []struct{ content, old, new, want, err string }{
		{"be kind\nbe brief\n", "be brief", "be short", "be kind\nbe short\n", ""},
		{"one two", "two", "", "one ", ""},
		{"x x", "x", "y", "", "more than once"},
		{"aaa", "aa", "b", "", "more than once"},
		{"x", "z", "y", "", "not in the file"},
		{"x", "", "y", "", "empty"},
		{"x", "x", "x", "", "the same"},
	} {
		got, err := Edit(c.content, c.old, c.new)
		if got != c.want || (err != nil) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q %q→%q: %q %v", c.content, c.old, c.new, got, err)
		}
	}
}

// Only the number moves: comments, spaces, quotes and the ends of lines stay.
func TestSetVersion(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"# version: 0.0.1\nmetadata: # тут\n  version:   0.3.0   # was 0.3.0\n  name: a\nspec: {version: 0.3.0}\n",
			"# version: 0.0.1\nmetadata: # тут\n  version:   1.2.3   # was 0.3.0\n  name: a\nspec: {version: 0.3.0}\n"},
		{"metadata: {name: \"имя\", version: \"0.3.0\"}", "metadata: {name: \"имя\", version: \"1.2.3\"}"},
		{"metadata:\r\n  version: '0.3.0'\r\n", "metadata:\r\n  version: '1.2.3'\r\n"},
	} {
		if got, err := SetVersion(c.in, "1.2.3"); err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"", "metadata: {name: a}", "metadata: [", "metadata:\n  version: |\n    0.3.0\n", "metadata:\n  version: {a: 1}\n", "metadata:\n  version: \"0\\x2e3.0\"\n"} {
		if got, err := SetVersion(bad, "1.2.3"); err == nil {
			t.Errorf("%q gave %q", bad, got)
		}
	}
}

func TestNextVersion(t *testing.T) {
	for _, c := range []struct{ own, taken, want string }{
		{"0.3.0", "0.3.0", "0.3.1"},
		{"0.4.0", "0.3.0", "0.4.0"},
		{"0.3.1", "0.3.0 0.3.1", "0.3.2"},   // 0.3.0 was applied again, 0.3.1 is there with other files
		{"0.3.1", "0.3.0 0.3.10", "0.3.11"}, // by numbers, not by letters
		{"nonsense", "1.2.3", "1.2.4"},
		{"1.0.0-rc.1", "1.0.0-rc.1", "1.0.0"},
		{"1.0.0-rc.10", "1.0.0-rc.9", "1.0.0-rc.10"},
		{"1.0.0", "1.0.0-rc.1", "1.0.0"},
		{"1.0.0-rc.2", "1.0.0", "1.0.1"},
		{"0.1.0", "", "0.1.0"},
	} {
		got, err := NextVersion(c.own, strings.Fields(c.taken))
		if err != nil || got != c.want {
			t.Errorf("%s over %s: %s %v", c.own, c.taken, got, err)
		}
	}
	if _, err := NextVersion("1.0.0", []string{"x"}); err == nil {
		t.Error("a version of the agent that is not one passes")
	}
}
