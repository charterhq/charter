package run

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/object"
)

// A file sent under a new id replaces the one of its path when the model has seen that one and says nothing of
// it by its id; else the refusal names both ids.
func TestSameFiles(t *testing.T) {
	fields := []object.Field{{Name: "package", Files: true, Collection: true}, {Name: "cases", Collection: true}}
	long := strings.Repeat("k", longKnowledge+1)
	state := func() map[string]any {
		return map[string]any{"package": []any{
			map[string]any{"id": "f1", "path": "agent.yml", "content": "old"},
			map[string]any{"id": "f2", "path": "knowledge/long.md", "content": long},
		}}
	}
	put := func(id, path string) object.Op {
		v, _ := json.Marshal(map[string]string{"path": path, "content": "new"})
		return object.Op{Op: "put", Field: "package", ID: id, Value: v}
	}
	fromFile := put("f9", "knowledge/long.md")
	fromFile.From = &object.From{File: "a"}
	for name, c := range map[string]struct {
		ops  []object.Op
		want string // the ids after
	}{
		"the same path":             {[]object.Op{put("n1", "./agent.yml")}, "f1"},
		"its own id":                {[]object.Op{put("f1", "agent.yml")}, "f1"},
		"another path":              {[]object.Op{put("n1", "persona.md")}, "n1"},
		"moved to a taken path":     {[]object.Op{put("f2", "agent.yml")}, "f2"},
		"the old one is named":      {[]object.Op{{Op: "remove", Field: "package", ID: "f1"}, put("n1", "agent.yml")}, "f1 n1"},
		"two new ones":              {[]object.Op{put("n1", "agent.yml"), put("n2", "agent.yml")}, "f1 n2"},
		"a text it has not seen":    {[]object.Op{put("n1", "knowledge/long.md")}, "n1"},
		"a copy of a file sent":     {[]object.Op{fromFile}, "f9"},
		"a field that has no files": {[]object.Op{{Op: "put", Field: "cases", ID: "c1", Value: json.RawMessage(`{"path":"agent.yml"}`)}}, "c1"},
	} {
		before, _ := json.Marshal(c.ops)
		var ids []string
		for _, op := range sameFiles(fields, state(), c.ops) {
			ids = append(ids, op.ID)
		}
		if got := strings.Join(ids, " "); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		if after, _ := json.Marshal(c.ops); string(after) != string(before) {
			t.Errorf("%s: the answer itself was changed", name)
		}
	}
	st := state()
	if ps := twice(fields, st); len(ps) != 0 {
		t.Fatalf("%v", ps)
	}
	st["package"] = append(st["package"].([]any), map[string]any{"id": "n2", "path": "./agent.yml", "content": "x"})
	if ps := twice(fields, st); len(ps) != 1 || !strings.Contains(ps[0], "agent.yml is there twice, as f1 and as n2") {
		t.Fatalf("%v", ps)
	}
}

// A refused answer with changes is to be sent again whole; one without them has nothing to lose.
func TestFeedback(t *testing.T) {
	if got := feedback("bad", json.RawMessage(`{"reply":"x","state_ops":[{"op":"set","field":"work","value":"a"}]}`)); len(got) != 2 || got[0] != "bad" || !strings.Contains(got[1], "nothing of that answer was saved") {
		t.Errorf("%v", got)
	}
	for _, out := range []string{`{"reply":"x","state_ops":[]}`, `{"verdict":"noise"}`, `not json`, ``} {
		if got := feedback("bad", json.RawMessage(out)); len(got) != 1 {
			t.Errorf("%s: %v", out, got)
		}
	}
}
