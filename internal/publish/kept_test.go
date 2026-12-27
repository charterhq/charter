package publish_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// A script people wrote stays theirs while the draft leaves it and the way it is started alone; any change
// makes it code of a model, which is refused as before (spec 025, FR-016).
func TestScriptsOfTheBase(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	src := os.DirFS("../../examples/scripts-demo")
	l, problems, err := publish.FromFS(ctx, src, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatal(problems, err)
	}
	var base []run.PublishFile
	if err := fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, p)
		base = append(base, run.PublishFile{Path: p, Content: string(b), Base: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m := l.Package.Agent.Metadata
	id, err := registry.ApplySource(ctx, pool, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: alice}, m.Version, "api", l.Source, l.Stored)
	if err != nil {
		t.Fatal(err)
	}
	p := &publish.Publisher{Pool: pool, Scripts: &publish.ScriptRules{Listen: true}}
	pub := run.Publication{ObjectAgent: "builder", ObjectID: uuid.New(), Owner: alice, Base: uuid.MustParse(id), BaseAgent: m.Name, BaseFiles: base}
	prepare := func(pub run.Publication, path, old, new string) string {
		t.Helper()
		files := append([]run.PublishFile{}, base...)
		hit := false
		for i, f := range files {
			c := f.Content
			if f.Path == "agent.yml" {
				c = strings.Replace(c, "version: "+m.Version, "version: 9.0.0", 1)
			}
			if f.Path == path {
				c, hit = strings.Replace(c, old, new, 1), strings.Contains(c, old)
			}
			files[i] = run.PublishFile{Path: f.Path, Content: c, Base: c == f.Content}
		}
		if path != "" && !hit {
			t.Fatalf("%q is not in %s", old, path)
		}
		_, err := p.Prepare(ctx, files, pub)
		if err == nil {
			return ""
		}
		return err.Error()
	}
	if e := prepare(pub, "persona.md", "\n", "\nBe kind.\n"); e != "" {
		t.Fatalf("a change beside the scripts: %s", e)
	}
	// what the check of the files warns of reaches the person who publishes
	files := []run.PublishFile{{Path: "systems/trackly.yml", Content: `title: Trackly
auth: {fields: [{name: key, secret: true}], headers: [{name: X-Api-Key, value: "{key}"}]}
check: {function: me, expect: "$.id"}
functions:
  me: {title: Me, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /me}, answer: {ids: {path: "$.d[*].id", list: true}, names: {path: "$.d[*].name", list: true}}}
`}}
	for _, f := range base {
		if f.Path == "agent.yml" {
			f.Content, f.Base = strings.Replace(f.Content, "version: "+m.Version, "version: 9.0.0", 1), false
		}
		files = append(files, f)
	}
	if s, err := p.Prepare(ctx, files, pub); err != nil || !strings.Contains(strings.Join(s.Warnings, "\n"), "ids, names are lists of the same records") ||
		strings.Contains(strings.Join(s.Warnings, "\n"), "not enforced") {
		t.Fatalf("warnings: %v %v", s.Warnings, err)
	}
	// the folder of the scripts is one: another function may import what changed, so it is taken for changed too
	if e := prepare(pub, "scripts/wordcount.py", "import", "import os\nimport"); !strings.Contains(e, "script_from_object") || !strings.Contains(e, "wordcount") {
		t.Fatalf("a script changed: %s", e)
	}
	// the files are the same, the way they are started is not
	if e := prepare(pub, "agent.yml", "wordcount.py", "netprobe.py"); !strings.Contains(e, "script_from_object") {
		t.Fatalf("another start: %q", e)
	}
	// what the base itself has from a model stays a model's
	var st pkg.Stored
	_ = json.Unmarshal(l.Stored, &st)
	for _, sc := range st.Scenarios {
		for i := range sc.Functions {
			sc.Functions[i].FromObject = true
		}
	}
	b, _ := json.Marshal(st)
	if _, err := pool.Exec(ctx, `UPDATE agent_versions SET package = $1`, b); err != nil {
		t.Fatal(err)
	}
	if e := prepare(pub, "persona.md", "\n", "\nBe kind.\n"); !strings.Contains(e, "script_from_object") {
		t.Fatalf("a model's script of the base: %q", e)
	}
}
