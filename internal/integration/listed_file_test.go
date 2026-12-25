package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const openFile = `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: t}
systems:
  - name: tracker
    title: Tracker
    mcp: {url: "https://mcp.example.com/mcp"}
    isolated_keys: true
    tools: all
    auth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: "{key}"}]}
    check: {function: me, expect: "$.id"}
    functions:
      me: {title: "Whose key", effect: read}
      put: {title: "Write", effect: change, target: id, expect: "$.id", closed_args: [file]}
`

func TestOpenServerInTheFile(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	apply := func(file string) (*integration.Result, error) {
		return integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{})
	}
	for name, tc := range map[string][3]string{
		"another word":     {"tools: all", "tools: some", "systems[0].tools"},
		"closes the key":   {"closed_args: [file]", "closed_args: [id]", "closed_args"},
		"closes an empty":  {"closed_args: [file]", `closed_args: [""]`, "closed_args"},
		"no server for it": {`mcp: {url: "https://mcp.example.com/mcp"}`, `own_address: true`, "systems[0].tools"},
	} {
		_, err := apply(strings.Replace(openFile, tc[0], tc[1], 1))
		b, _ := json.Marshal(err)
		if err == nil || !strings.Contains(string(b)+err.Error(), tc[2]) {
			t.Errorf("%s: %v %s", name, err, b)
		}
	}
	if _, err := apply(openFile); err != nil {
		t.Fatal(err)
	}
	load := func() *integration.System {
		t.Helper()
		s, err := integration.LoadSnapshot(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return s.Systems["tracker"]
	}
	generation := func() (n int64) {
		if err := pool.QueryRow(ctx, `SELECT generation FROM integrations_state`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	schema := func(def string) json.RawMessage {
		return json.RawMessage(`{"type":"object","properties":{"q":{"type":"string","default":"` + def + `"}}}`)
	}
	find, drop := integration.ShownTool{Name: "find", ReadOnly: true, Schema: schema("a,b")}, integration.ShownTool{Name: "drop", Schema: schema("x")}
	keep := func(whole bool, shown ...integration.ShownTool) bool {
		t.Helper()
		ok, err := integration.KeepShown(ctx, pool, load(), shown, whole)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	before := generation()
	if !keep(true, find, drop) || generation() != before+1 || len(load().Functions) != 4 {
		t.Fatalf("the first list: generation %d after %d, %d functions", generation(), before, len(load().Functions))
	}
	// the same list, an empty one and other defaults of a read write nothing: a server says those anew at each start
	again := find
	again.Schema = schema("b,a")
	if keep(true, drop, again) || keep(true) || keep(false, find) || generation() != before+1 {
		t.Error("a list that is no other raises the generation")
	}
	// a call adds and takes nothing; a key a person has just proved shows what is gone
	if keep(false, find); len(load().Functions) != 4 {
		t.Error("a shorter list of a call took a function away")
	}
	if !keep(true, find) || len(load().Functions) != 3 {
		t.Error("what is gone is still listed")
	}
	// an apply of the same file sees no change, and another server has no list yet
	r, err := apply(openFile)
	if err != nil || len(r.Diff.Systems.Changed) != 0 {
		t.Errorf("the list of the server is a change of the file: %+v %v", r, err)
	}
	old := load()
	if _, err := apply(strings.Replace(openFile, "mcp.example.com", "mcp2.example.com", 1)); err != nil {
		t.Fatal(err)
	}
	if len(load().Functions) != 2 {
		t.Error("the list of the server before is shown for the new one")
	}
	if ok, err := integration.KeepShown(ctx, pool, old, []integration.ShownTool{drop}, true); err != nil || ok {
		t.Errorf("a core with the older file writes its list: %v %v", ok, err)
	}
}
