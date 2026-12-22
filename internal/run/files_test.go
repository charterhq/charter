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
