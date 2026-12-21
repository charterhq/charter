package run_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// scriptQueue stands in for the queue of script calls: it keeps what the guard gave it and answers with
// the count of the example and the event the queue writes.
type scriptQueue struct {
	mu     sync.Mutex
	scopes []driver.ToolScope
	fns    []driver.ScriptFunction
}

func (q *scriptQueue) Call(_ context.Context, s driver.ToolScope, f driver.ScriptFunction, _ json.RawMessage, _ []tools.ScriptInput) (tools.ScriptOutcome, error) {
	q.mu.Lock()
	q.scopes, q.fns = append(q.scopes, s), append(q.fns, f)
	q.mu.Unlock()
	return tools.ScriptOutcome{Output: json.RawMessage(`{"words": 9, "longest": "quick"}`),
		Events: []tools.ScriptEvent{{Kind: tools.EventScriptCall, Data: map[string]any{"digest": f.Digest, "duration_ms": 60}}}}, nil
}

func (q *scriptQueue) MaxArgs() int64 { return 1 << 20 }

func applyScriptsDemo(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newDB(t)
	p, problems := pkg.Load(os.DirFS("../../examples/scripts-demo"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Agent.Metadata
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: m.Name, Team: m.Team}, m.Version, "deadbeef", stored); err != nil {
		t.Fatal(err)
	}
	return pool
}

// The model loop of a run calls a package script: the guard offers script.wordcount to an agent of a
// pool, gives the queue the run, the version and the function with the files of its folder, writes the
// event of the call into the journal of the run, and the model reads the result. Outside a pool the
// function is not offered and nothing is queued.
func TestRunCallsScript(t *testing.T) {
	for _, inPool := range []bool{true, false} {
		pool := applyScriptsDemo(t)
		pools := "scripts:\n  pools:\n    - {name: demo, agents: [scripts-demo]}\n"
		if !inPool {
			pools = "scripts:\n  pools:\n    - {name: demo, agents: [someone-else]}\n"
		}
		g := guardOver(t, pool, "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: test}\n"+pools)
		q := &scriptQueue{}
		g.SetScripts(q)
		model := &stub.Model{Outputs: []string{`{"words": 9, "longest": "quick"}`},
			ToolCalls: [][]stub.ToolCall{{{Tool: "script.wordcount", Args: `{"text": "the quick brown fox jumps over the lazy dog"}`}}}}
		eng, _ := engineWith(t, pool, model, g)
		env := envelope("d1", "t1")
		env.Trigger.Source, env.Connection = "texts", "demo"
		env.Payload = json.RawMessage(`{"text": "the quick brown fox jumps over the lazy dog"}`)
		id, _, err := eng.Accept(tenant.Background(), "scripts-demo", "count", env)
		if err != nil {
			t.Fatal(err)
		}
		status := waitDone(t, pool, id)
		offered := len(model.Defs) > 0 && slices.Contains(model.Defs[0], "script.wordcount")
		if !inPool {
			if offered || len(q.scopes) != 0 {
				t.Fatalf("outside a pool: offered %v, calls %d", model.Defs, len(q.scopes))
			}
			continue
		}
		if status != run.StatusOK {
			t.Fatalf("status %q, error %q", status, runError(t, pool, id))
		}
		if !offered || len(q.scopes) != 1 {
			t.Fatalf("in a pool: offered %v, calls %d", model.Defs, len(q.scopes))
		}
		s, f := q.scopes[0], q.fns[0]
		if s.RunID != id || s.Version != "1.2.0" || s.Via != driver.ViaLoop || s.Agent != "scripts-demo" {
			t.Fatalf("scope of the call: %+v", s)
		}
		files := []string{}
		for _, file := range f.Files {
			files = append(files, file.Path)
		}
		if f.Runtime != "python3" || f.Digest == "" || !slices.Contains(files, "wordcount.py") || !slices.Contains(files, "textlib.py") {
			t.Fatalf("function given to the queue: runtime %q digest %q files %v", f.Runtime, f.Digest, files)
		}
		if model.ToolResults[0][0] != `{"words": 9, "longest": "quick"}` {
			t.Fatalf("the model read %q", model.ToolResults[0][0])
		}
		if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'tool.script_call' AND data->>'function' = 'script.wordcount'`, id); n != 1 {
			t.Fatalf("events of the call in the journal: %d", n)
		}
	}
}
