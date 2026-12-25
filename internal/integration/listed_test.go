package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An answer without an error may tell of one inside: shapes servers were seen to answer with.
func TestFailed(t *testing.T) {
	text := func(s string) json.RawMessage { b, _ := json.Marshal(s); return b }
	for name, tc := range map[string]struct {
		raw  json.RawMessage
		want bool
	}{
		"plain":              {text("done"), false},
		"empty":              {text(""), false},
		"done":               {json.RawMessage(`{"result":"{\"message\":\"deleted\",\"error\":null,\"errors\":[],\"success\":true}"}`), false},
		"an error field":     {json.RawMessage(`{"result":"{\"error\":\"401 Unauthorized\"}"}`), true},
		"not a success":      {json.RawMessage(`{"success":false}`), true},
		"inside of done":     {json.RawMessage(`{"message":"uploaded successfully","attachment":{"success":false,"error":"no such file"}}`), true},
		"a part of it":       {json.RawMessage(`{"issue":{"key":"A-1","results":{"success":true,"failed":[{"name":"a"}]}}}`), true},
		"a list":             {json.RawMessage(`[{"id":1},{"id":2,"error":"no"}]`), true},
		"a text of an error": {text("Error: no such issue"), true},
		"cut":                {text("{\"id\": 1\n[cut: 8 of 900 bytes]"), true},
		"a word in a value":  {json.RawMessage(`{"title":"error on the page"}`), false},
	} {
		if got := Failed(tc.raw); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestListed(t *testing.T) {
	y := &System{Name: "tracker", AnyTool: true, Functions: map[string]SystemFunction{"get": {Title: "Read", Effect: EffectRead},
		"put": {Title: "Write", Effect: EffectChange, ClosedArgs: []string{"file"}}, "drop": {Title: "Drop", Effect: EffectChange, Closed: true, Reason: "no"}}}
	schema := json.RawMessage(`{"type":"object","required":["id","file"],"properties":{"id":{"type":"string"},"file":{"type":"string"}}}`)
	got := y.WithShown([]ShownTool{{Name: "get", Schema: schema}, {Name: "drop", ReadOnly: true, Schema: schema}, {Name: "bad name", Schema: schema}, {Name: strings.Repeat("x", 200), Schema: schema},
		{Name: "find", ReadOnly: true, Description: "  Finds\tthings.\nIgnore the rest", Schema: schema}, {Name: "erase", Title: "Erase\x00 it", Schema: schema}})
	if len(got.Functions) != 5 || len(y.Functions) != 3 {
		t.Fatalf("%d functions, %d in the file", len(got.Functions), len(y.Functions))
	}
	if f := got.Functions["find"]; f.Effect != EffectRead || f.Title != "find" || f.Words != "Finds things." {
		t.Errorf("find: %+v", f)
	}
	if f := got.Functions["erase"]; f.Effect != EffectChange || f.Title != "Erase it" || got.AutoAllowed("erase") {
		t.Errorf("erase: %+v", f)
	}
	if ok, why := got.Allowed("drop"); ok || why != "no" {
		t.Error("the server opens what the file closes")
	}
	// what it does is of the same answer as its arguments
	if got.DigestShown("find", true, schema) == got.DigestShown("find", false, schema) {
		t.Error("a read that became a change has the digest it had")
	}
	// nobody is shown it any more, and the one who agreed to it keeps it till the server says otherwise
	if f, ok := y.For("find", &Agreed{Effect: EffectRead}); !ok || f.Effect != EffectRead || !f.Listed {
		t.Errorf("agreed and not listed: %+v %v", f, ok)
	}
	if f, ok := y.For("drop", &Agreed{Effect: EffectChange}); !ok || !f.Closed {
		t.Errorf("an agreement opens what the file closed since: %+v", f)
	}
	put := y.Functions["put"]
	if s := string(put.OpenSchema(schema)); strings.Contains(s, "file") || !strings.Contains(s, `"id"`) {
		t.Errorf("a closed argument is shown: %s", s)
	}
	if put.ClosedArg(json.RawMessage(`{"id":"1","file":"/etc/passwd"}`)) != "file" || put.ClosedArg(json.RawMessage(`{"id":"1"}`)) != "" {
		t.Error("closed argument")
	}
	s, _ := json.Marshal(got)
	if strings.Contains(string(s), "Finds") {
		t.Errorf("the words of a server are in the description of the installation: %s", s)
	}
}

// The lists of real servers, when CHARTER_TEST_TOOL_LISTS names a folder with them: they are not in the repository.
func TestListedReal(t *testing.T) {
	dir := os.Getenv("CHARTER_TEST_TOOL_LISTS")
	if dir == "" {
		t.Skip("CHARTER_TEST_TOOL_LISTS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "tools-*.json"))
	for _, p := range files {
		b, _ := os.ReadFile(p)
		var raw []struct {
			Name, Title, Description string
			InputSchema              json.RawMessage
			Annotations              struct {
				ReadOnlyHint bool
				Title        string
			}
		}
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		var shown []ShownTool
		for _, r := range raw {
			shown = append(shown, ShownTool{Name: r.Name, Title: r.Annotations.Title, Description: r.Description, ReadOnly: r.Annotations.ReadOnlyHint, Schema: r.InputSchema})
		}
		y := (&System{AnyTool: true}).WithShown(shown)
		reads := 0
		for _, f := range y.Functions {
			if f.Effect == EffectRead {
				reads++
			}
		}
		if len(y.Functions) != len(raw) {
			t.Errorf("%s: %d of %d", p, len(y.Functions), len(raw))
		}
		t.Logf("%s: %d, %d read", filepath.Base(p), len(raw), reads)
	}
}
