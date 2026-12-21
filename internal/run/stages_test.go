package run_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// Stage two as a package (spec 017, slice 3): a made-up agent of two stages over the key of an issue.
// Stage one in shadow leaves its remarks on the object of the key; a week later stage two sees them with
// its event, reads an export too big for the model and hands it to a script by reference. Nothing of the
// agent, its fields or its system is in the core: the key comes from the hook, the fields from the package.
func TestStagesPackage(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	tracker := testmcp.Start(t, testmcp.Config{Read: []string{"get_export"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	p, problems := pkg.Load(os.DirFS("testdata/stages"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "stages-demo", Team: "demo"}, "1.0.0", "deadbeef", stored); err != nil {
		t.Fatal(err)
	}
	g := guardOver(t, pool, `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: tracker-token, ref: "env:CHARTER_SECRET_JIRA", origin: "`+tracker.URL+`"}
mcp_servers:
  - name: tracker
    url: `+tracker.URL+`/mcp
    refs: [tracker]
    auth: {type: header, scheme: Bearer, secret: tracker-token}
    read: {tracker: [get_export]}
access:
  - {agent: stages-demo, server: tracker, ref: tracker, functions: [get_export], via: loop}
scripts:
  pools:
    - {name: demo, agents: [stages-demo]}
`)
	q := &refQueue{}
	g.SetScripts(q)
	pad := strings.Repeat("case ", 60_000) + "TAIL-MARK"
	model := &stub.Model{Outputs: []string{
		`{"reply":"two remarks","state_ops":[{"op":"set","field":"review","value":"no error case; no limit case"}]}`,
		`{"reply":"covered"}`,
	}, ToolCalls: [][]stub.ToolCall{nil, {
		{Tool: "tracker.get_export", Args: `{"pad":"` + pad + `"}`},
		{Tool: "script.trace", Args: `{"export":"s1"}`},
	}}}
	eng, ch := engineWith(t, pool, model, g)
	hook := func(delivery, scenario string) string {
		t.Helper()
		env := envelope(delivery, "DOC-1")
		env.Connection, env.Trigger.Source = "qa", "issues"
		env.Payload = json.RawMessage(`{"issue":"DOC-1","text":"Login with a phone number"}`)
		id, _, err := eng.Accept(ctx, "stages-demo", scenario, env)
		if err != nil {
			t.Fatal(err)
		}
		if status := waitDone(t, pool, id); status != run.StatusOK {
			t.Fatalf("%s: %s, %q", scenario, status, runError(t, pool, id))
		}
		return id
	}

	first := hook("d1", "review")
	second := hook("d2", "cases")
	obj := objectOf(t, pool, first)
	if obj == "" || objectOf(t, pool, second) != obj {
		t.Fatal("both stages work on the object of the key")
	}
	if ch.PostCount() != 0 {
		t.Fatal("shadow without a shadow channel posts nothing")
	}
	var in stageInput
	if err := json.Unmarshal(model.Inputs[1], &in); err != nil || in.Object.State["review"] != "no error case; no limit case" || in.Event["issue"] != "DOC-1" {
		t.Fatalf("stage two sees the review with its event: %s", model.Inputs[1])
	}
	if res := model.ToolResults[len(model.ToolResults)-1]; !strings.HasSuffix(strings.TrimSuffix(res[0], `"`), "; full: s1]") {
		t.Fatalf("the model gets the export cut with its number: …%s", res[0][max(0, len(res[0])-80):])
	}
	if len(q.inputs) != 1 || len(q.inputs[0]) != 1 {
		t.Fatalf("calls of the script: %v", q.args)
	}
	got := q.inputs[0][0]
	sum := sha256.Sum256(got.Text)
	if got.Name != "export" || got.Ref != "s1" || !strings.Contains(string(got.Text), "TAIL-MARK") || hex.EncodeToString(sum[:]) != hex.EncodeToString(got.SHA256) {
		t.Fatalf("the script gets the export whole: %q %q, %d bytes", got.Name, got.Ref, len(got.Text))
	}
	for _, req := range model.Inputs {
		if strings.Contains(string(req), "TAIL-MARK") {
			t.Fatal("the tail of the export reached the model")
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'tool.script_call'
		AND data -> 'inputs' -> 0 ->> 'ref' = 's1'`, second); n != 1 {
		t.Fatalf("the journal of the call names its input: %d", n)
	}
}
