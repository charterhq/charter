package run

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/driver"
)

type fixedFiles FileSet

func (f fixedFiles) ReadFiles(context.Context, string) (FileSet, error) { return FileSet(f), nil }

// The model reads the package with the changes made so far: the list, a file by parts at whole characters.
func TestFilesPort(t *testing.T) {
	long := strings.Repeat("я", filesPart) // two bytes each: 64 KiB is the middle of the text
	p := filesPort{ScopedTools: noTools{}, files: fixedFiles{Agent: "a", Base: "0.3.0",
		Files:   []PublishFile{{Path: "agent.yml", Content: "x"}, {Path: "b.bin", Content: "\xff\x00"}, {Path: "long.md", Content: "a" + long}},
		Changes: []draft.Change{{Path: "agent.yml", Status: "M"}, {Path: "gone.md", Status: "D"}}}}
	ctx := context.Background()
	l, err := p.List(ctx)
	if err != nil || len(l.Defs) != 1 || l.Defs[0].Name != FilesTool || !l.Defs[0].ReadOnlyHint {
		t.Fatalf("%+v %v", l, err)
	}
	got, err := p.Call(ctx, FilesTool, nil)
	want := `{"agent":"a","files":[{"path":"gone.md","size":0,"status":"D"},{"path":"agent.yml","size":1,"status":"M"},` +
		`{"path":"b.bin","size":2,"binary":true},{"path":"long.md","size":131073}],"published":"0.3.0"}`
	if err != nil || string(got) != want {
		t.Fatalf("%s %v", got, err)
	}
	text, next := "", 0
	for range 3 {
		args, _ := json.Marshal(map[string]any{"path": "./long.md", "offset": next})
		b, err := p.Call(ctx, FilesTool, args)
		if err != nil {
			t.Fatal(err)
		}
		var part struct {
			Content string
			Next    int
		}
		_ = json.Unmarshal(b, &part)
		text += part.Content
		if next = part.Next; next == 0 {
			break
		}
	}
	if text != "a"+long || next != 0 {
		t.Fatalf("%d bytes read, next %d", len(text), next)
	}
	for _, bad := range []string{`{"path":"b.bin"}`, `{"path":"nope"}`, `{"path":"../x"}`, `{"path":"long.md","offset":2}`, `{"path":"long.md","offset":999999}`, `[]`} {
		var te *driver.ToolError
		if _, err := p.Call(ctx, FilesTool, json.RawMessage(bad)); !errors.As(err, &te) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// one the model made up: it is told so, the run goes on
	var te *driver.ToolError
	if _, err := p.Call(ctx, "jira.get_issue", nil); !errors.As(err, &te) {
		t.Errorf("another tool: %v", err)
	}
}

// The model gets a text once: what came with its input or was read in the attempt is not given again, what
// it does not have or what changed since is.
func TestFilesPortGivesATextOnce(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("k", filesPart+10)
	files := []PublishFile{{Path: "agent.yml", Content: "agent"}, {Path: "persona.md", Content: "new"}, {Path: "knowledge/long.md", Content: long}}
	for name, input := range map[string]string{
		"new agent": `{"object":{"state":{"work":"sorts","cases":[{"id":"c1"}],"package":[{"id":"f1","path":"agent.yml","content":"agent"},` +
			`{"id":"f2","path":"persona.md","content":"old"},{"id":"f3","path":"knowledge/long.md","size":65546,"note":"long"}]}}}`,
		"published": `{"object":{"state":{},"files":[{"path":"agent.yml","size":5,"content":"agent"},{"path":"persona.md","size":3,"content":"old"},` +
			`{"path":"knowledge/long.md","size":65546}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			port := func(refs bool) func(args string) string {
				p := filesPort{ScopedTools: noTools{}, files: fixedFiles{Files: files}, had: hadOf(json.RawMessage(input)), scope: driver.ToolScope{Refs: refs}}
				return func(args string) string {
					b, err := p.Call(ctx, FilesTool, json.RawMessage(args))
					if err != nil {
						t.Fatal(err)
					}
					var out struct{ Already, Content string }
					_ = json.Unmarshal(b, &out)
					if out.Already != "" {
						return out.Already
					}
					return "given"
				}
			}
			call := port(false)
			for _, c := range []struct{ args, want string }{
				{`{}`, hadInput},                     // every name is in the input
				{`{"path":"./agent.yml"}`, hadInput}, // so is this text
				{`{"path":"persona.md"}`, "given"},   // somebody changed it since
				{`{"path":"persona.md"}`, hadRead},
				{`{"path":"knowledge/long.md"}`, "given"}, // only its size came
				{`{"path":"knowledge/long.md","offset":65536}`, "given"},
				{`{"path":"knowledge/long.md","offset":65536}`, hadRead},
			} {
				if got := call(c.args); got != c.want {
					t.Errorf("%s: %s, want %s", c.args, got, c.want)
				}
			}
			// a new attempt has nothing but its input
			if got := port(false)(`{"path":"persona.md"}`); got != "given" {
				t.Errorf("new attempt: %s", got)
			}
			// a run that quotes by number needs an answer that has one
			if got := port(true)(`{"path":"agent.yml"}`); got != "given" {
				t.Errorf("with numbers: %s", got)
			}
		})
	}
	// calls of one answer go at once: one of them gets the text
	p := filesPort{ScopedTools: noTools{}, files: fixedFiles{Files: files}, had: hadOf(nil)}
	given := make(chan bool, 8)
	for range cap(given) {
		go func() {
			b, _ := p.Call(ctx, FilesTool, json.RawMessage(`{"path":"agent.yml"}`))
			given <- strings.Contains(string(b), `"content"`)
		}()
	}
	n := 0
	for range cap(given) {
		if <-given {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the text was given %d times", n)
	}
}

// The input carries the package: what the agent is first, and only the texts that fit.
func TestInputFiles(t *testing.T) {
	big := strings.Repeat("k", filesInput-6)
	list := inputFiles(FileSet{Files: []PublishFile{{Path: "a.bin", Content: "\xff"}, {Path: "agent.yml", Content: "agent"},
		{Path: "knowledge/big.md", Content: big}, {Path: "scenarios/s/eval/cases/c.yml", Content: "case"}, {Path: "persona.md", Content: "me"}},
		Changes: []draft.Change{{Path: "gone.md", Status: "D"}}})
	var got []string
	for _, f := range list {
		s := f.Path
		if f.Content != nil {
			s += "+"
		}
		got = append(got, s)
	}
	if want := "agent.yml+ gone.md persona.md+ a.bin knowledge/big.md scenarios/s/eval/cases/c.yml+"; strings.Join(got, " ") != want {
		t.Fatalf("%v", got)
	}
}
