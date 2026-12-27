package run_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// chainPackage is the two-stage example with one hook: cases start after the review, and with act they
// write their result to the tracker.
func chainPackage(t *testing.T, act bool) []byte {
	t.Helper()
	m := fstest.MapFS{}
	for _, f := range stageFiles(t) {
		b, err := os.ReadFile("testdata/stages/" + f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		switch f {
		case "scenarios/cases/scenario.yml":
			s = strings.Replace(s, "{type: event, source: cases}", "{type: run, source: review}", 1)
			if act {
				s = strings.Replace(s, "  autonomy: advise\n", "  autonomy: act\n  actions: [{id: act, title: Do it, function: tracker.add_comment, confirm: none}]\n", 1)
			}
		case "agent.yml":
			s = strings.Replace(s, "functions: [get_export]", "functions: [get_export, add_comment]", 1)
		case "connections/qa.yml":
			s = strings.Replace(s, "    cases: {receiver: raw}\n", "", 1)
		}
		m[f] = &fstest.MapFile{Data: []byte(s)}
	}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func runOf(t *testing.T, pool *pgxpool.Pool, scenario string) string {
	t.Helper()
	var id string
	waitFor(t, "a run of "+scenario, func() bool {
		return pool.QueryRow(tenant.Background(), `SELECT id::text FROM runs WHERE scenario = $1`, scenario).Scan(&id) == nil
	})
	return id
}

func chainRegistry(url, access string) string {
	return `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: tracker-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + url + `"}
mcp_servers:
  - name: tracker
    url: ` + url + `/mcp
    refs: [tracker]
    auth: {type: header, scheme: Bearer, secret: tracker-token}
    read: {tracker: [get_export]}
access:
  - {agent: stages-demo, server: tracker, ref: tracker, functions: [add_comment], via: action, approval: any` + access + `}
scripts:
  pools:
    - {name: demo, agents: [stages-demo]}
`
}

// One event starts the review; the cases start by themselves after it, with the event of the review on
// its object. In shadow their action runs only when its access says in_shadow, and only for a connection
// the platform granted.
func TestScenarioAfterAnother(t *testing.T) {
	for _, tc := range []struct {
		name, access string
		granted, off bool
		calls        int
	}{
		{"shadow holds the action", "", true, false, 0},
		{"in_shadow lets it run", ", in_shadow: true", true, false, 1},
		{"one its owner turned off never acts", ", in_shadow: true", true, true, 0},
		{"a connection without a grant never acts", ", in_shadow: true", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CHARTER_SECRET_JIRA", toolKey)
			tracker := testmcp.Start(t, testmcp.Config{Read: []string{"get_export"}, Mutating: []string{"add_comment"}, Keys: map[string]string{"s": toolKey}})
			pool, ctx := newDB(t), tenant.Background()
			stored := chainPackage(t, true)
			if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "stages-demo", Team: "demo"}, "1.0.0", "deadbeef", stored); err != nil {
				t.Fatal(err)
			}
			if tc.off {
				if _, err := pool.Exec(ctx, `UPDATE connection_live SET off_by_owner = true`); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.granted {
				if _, err := pool.Exec(ctx, `DELETE FROM connection_live`); err != nil {
					t.Fatal(err)
				}
			}
			g := guardOver(t, pool, chainRegistry(tracker.URL, tc.access))
			model := &stub.Model{Outputs: []string{
				`{"reply":"two remarks","state_ops":[{"op":"set","field":"review","value":"no error case"}]}`, `{"reply":"covered"}`}}
			eng, _ := engineWith(t, pool, model, g)
			env := envelope("d1", "DOC-1")
			env.Connection, env.Trigger.Source = "qa", "issues"
			env.Payload = json.RawMessage(`{"issue":"DOC-1","text":"Login with a phone number"}`)
			first, _, err := eng.Accept(ctx, "stages-demo", "review", env)
			if err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, first); status != run.StatusOK {
				t.Fatalf("review: %s %q", status, runError(t, pool, first))
			}
			second := runOf(t, pool, "cases")
			if status := waitDone(t, pool, second); status != run.StatusOK {
				t.Fatalf("cases: %s %q", status, runError(t, pool, second))
			}
			var in stageInput
			if err := json.Unmarshal(model.Inputs[1], &in); err != nil || in.Object.State["review"] != "no error case" || in.Event["issue"] != "DOC-1" {
				t.Fatalf("the cases get the review and its event: %s", model.Inputs[1])
			}
			if n := tracker.Count("add_comment"); n != tc.calls {
				t.Fatalf("calls of the action: %d, want %d", n, tc.calls)
			}
			if n := count(t, pool, `SELECT count(*) FROM runs WHERE scenario <> $1`, "review"); n != 1 {
				t.Fatalf("runs after the review: %d", n)
			}
		})
	}
}

// A review that failed starts nothing.
func TestNothingAfterAFailedRun(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	stored := chainPackage(t, false)
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "stages-demo", Team: "demo"}, "1.0.0", "deadbeef", stored); err != nil {
		t.Fatal(err)
	}
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"other":1}`}})
	env := envelope("d1", "DOC-1")
	env.Connection, env.Trigger.Source = "qa", "issues"
	env.Payload = json.RawMessage(`{"issue":"DOC-1","text":"x"}`)
	id, _, err := eng.Accept(ctx, "stages-demo", "review", env)
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %s", status)
	}
	if n := count(t, pool, `SELECT count(*) FROM runs WHERE id <> $1`, id); n != 0 {
		t.Fatalf("runs after a failed one: %d", n)
	}
}

func stageFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	var walk func(dir string)
	walk = func(dir string) {
		es, err := os.ReadDir("testdata/stages/" + dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if e.IsDir() {
				walk(dir + e.Name() + "/")
			} else {
				out = append(out, dir+e.Name())
			}
		}
	}
	walk("")
	return out
}
