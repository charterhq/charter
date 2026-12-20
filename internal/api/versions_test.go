package api_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The package and its versions (spec 012, T050, T051): a version from before files, then three with
// files through the API and agentd apply; what each changed; applying a version again changes nothing
// and gives an old one its files; one file with its content, cut at a whole character; a binary file
// without content; an unknown version 404.
func TestVersionsAndFiles(t *testing.T) {
	e := setup(t, run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"})
	ctx := tenant.Background()
	stored, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	file := func(path, content string) pkg.SourceFile {
		f, _ := pkg.SourceFiles(mapFS(map[string]string{path: content}))
		return f[0]
	}
	// 1.0.0 from before files
	if _, err := registry.ApplySource(ctx, e.pool, registry.Agent{Name: "v-demo", Team: "t"}, "1.0.0", "local", "src-1", stored); err != nil {
		t.Fatal(err)
	}
	long := "x" + strings.Repeat("ж", FileTextLimitRunes()+10) // past 256 KiB, a two-byte character cut by the limit
	store := &registry.Store{Pool: e.pool}
	platform := access.ForPlatform(testdb.Service(t, e.pool))
	pub := func(version string, files ...pkg.SourceFile) {
		t.Helper()
		if _, err := store.Publish(ctx, platform, registry.Agent{Name: "v-demo", Team: "t"}, version, "api", "src-"+version, stored, files,
			audit.Actor{Name: "ops"}); err != nil {
			t.Fatal(err)
		}
	}
	pub("1.1.0", file("agent.yml", "a"), file("persona.md", "p"), file("old.md", "o"))
	pub("1.2.0", file("agent.yml", "a2"), file("persona.md", "p"), file("new.md", "n"), file("long.md", long), file("logo.bin", "\xff\xfe\x00"))
	if _, err := registry.ApplySource(ctx, e.pool, registry.Agent{Name: "v-demo", Team: "t"}, "1.3.0", "local", "src-1.3.0", stored,
		file("agent.yml", "a2"), file("persona.md", "p3")); err != nil {
		t.Fatal(err)
	}
	// the same version again with other files keeps its own; 1.0.0 again takes them
	pub("1.2.0", file("agent.yml", "changed"), file("extra.md", "e"))
	if _, err := registry.ApplySource(ctx, e.pool, registry.Agent{Name: "v-demo", Team: "t"}, "1.0.0", "local", "src-1", stored, file("agent.yml", "zero")); err != nil {
		t.Fatal(err)
	}
	// 1.3.0 is the current one again (applied after 1.0.0)
	if _, err := registry.ApplySource(ctx, e.pool, registry.Agent{Name: "v-demo", Team: "t"}, "1.3.0", "local", "src-1.3.0", stored); err != nil {
		t.Fatal(err)
	}

	code, out := call(t, e, "GET", "/v1/agents/v-demo/versions", "cli-token", nil)
	if code != 200 || out["total"] != 4.0 {
		t.Fatalf("versions: %d %v", code, out)
	}
	got := map[string]map[string]any{}
	var order []string
	for _, x := range out["versions"].([]any) {
		v := x.(map[string]any)
		got[v["version"].(string)] = v
		order = append(order, v["version"].(string))
	}
	if fmt.Sprint(order) != "[1.3.0 1.2.0 1.1.0 1.0.0]" {
		t.Errorf("order by creation: %v", order)
	}
	changed := func(v string) string {
		var out []string
		for _, x := range got[v]["changed"].([]any) {
			c := x.(map[string]any)
			out = append(out, c["status"].(string)+" "+c["path"].(string))
		}
		return strings.Join(out, ", ")
	}
	if c := changed("1.2.0"); c != "M agent.yml, A logo.bin, A long.md, A new.md, D old.md" {
		t.Errorf("1.2.0 changed %s", c)
	}
	if c := changed("1.3.0"); c != "M persona.md, D logo.bin, D long.md, D new.md" {
		t.Errorf("1.3.0 changed %s", c)
	}
	// 1.0.0 took its files when applied again: 1.1.0 is compared with it; 1.0.0 is the first with files
	if changed("1.1.0") != "M agent.yml, A old.md, A persona.md" || changed("1.0.0") != "" || got["1.3.0"]["current"] != true || got["1.2.0"]["current"] != false ||
		got["1.2.0"]["published_by"] != "ops" || got["1.3.0"]["published_by"] != "" || got["1.0.0"]["has_files"] != true {
		t.Errorf("versions: %v", out["versions"])
	}

	_, files := call(t, e, "GET", "/v1/agents/v-demo/versions/1.2.0/files", "cli-token", nil)
	list, _ := json.Marshal(files["files"])
	if !strings.Contains(string(list), `"path":"agent.yml","sha256"`) || !strings.Contains(string(list), `"size":2}`) || strings.Contains(string(list), "content") {
		t.Errorf("1.2.0 files kept as first published, without content: %s", list)
	}
	if strings.Contains(string(list), "extra.md") {
		t.Errorf("a file of the second publication of 1.2.0 joined the first set: %s", list)
	}
	read := func(path string) map[string]any {
		_, f := call(t, e, "GET", "/v1/agents/v-demo/versions/1.2.0/files?path="+url.QueryEscape(path), "cli-token", nil)
		return f
	}
	if f := read("long.md"); f["truncated"] != true || !utf8.ValidString(f["content"].(string)) || len(f["content"].(string)) > 256<<10 {
		t.Errorf("long.md: truncated %v, %d bytes", f["truncated"], len(fmt.Sprint(f["content"])))
	}
	if f := read("logo.bin"); f["content"] != nil || f["size"] != 3.0 {
		t.Errorf("logo.bin: %v", f)
	}
	if code, _ := call(t, e, "GET", "/v1/agents/v-demo/versions/9.9.9/files", "cli-token", nil); code != 404 {
		t.Errorf("an unknown version: %d", code)
	}
	if code, _ := call(t, e, "GET", "/v1/agents/v-demo/versions/1.2.0/files?path=nope.md", "cli-token", nil); code != 404 {
		t.Errorf("an unknown file: %d", code)
	}
}

// FileTextLimitRunes is how many two-byte characters fill the limit of a text file.
func FileTextLimitRunes() int { return registry.FileTextLimit / 2 }

func mapFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	return m
}
