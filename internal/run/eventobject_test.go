package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// stagesPackage is an agent of two stages over one key of an event (spec 017): the first reads the work
// and writes notes, the second reads the notes. Connection sre is in shadow, ops is live.
func stagesPackage() run.Package {
	p := builderPackage()
	stage := func(name string, o run.ScenarioObject) run.Scenario {
		return run.Scenario{Name: name, Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: "event", Source: "alerts"}}, Object: &o}
	}
	p.Scenarios["review"] = stage("review", run.ScenarioObject{Reads: []string{"work"}, Writes: []string{"notes"}})
	p.Scenarios["cases"] = stage("cases", run.ScenarioObject{Reads: []string{"notes"}})
	p.Connections["sre"] = run.Connection{Name: "sre", Scenarios: []string{"review", "cases"}, Status: run.ConnShadow}
	p.Connections["ops"] = run.Connection{Name: "ops", Scenarios: []string{"review", "cases"}, Status: run.ConnActive}
	return p
}

func keyEnvelope(delivery, connection, key string) run.Envelope {
	env := envelope(delivery, key)
	env.Connection = connection
	return env
}

type stageInput struct {
	Object struct {
		ID    string         `json:"id"`
		Rev   int64          `json:"rev"`
		State map[string]any `json:"state"`
	} `json:"object"`
	Event map[string]any `json:"event"`
}

func lastInput(t *testing.T, model *stub.Model) stageInput {
	t.Helper()
	var in stageInput
	if err := json.Unmarshal(model.Inputs[len(model.Inputs)-1], &in); err != nil {
		t.Fatal(err)
	}
	return in
}

func objectOf(t *testing.T, pool *pgxpool.Pool, runID string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(tenant.Background(), `SELECT coalesce(object_id::text, '') FROM runs WHERE id = $1`, runID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if env := ""; id != "" {
		_ = pool.QueryRow(tenant.Background(), `SELECT envelope -> 'object' ->> 'id' FROM runs WHERE id = $1`, runID).Scan(&env)
		if env != id {
			t.Fatalf("the envelope names object %q, the run %q", env, id)
		}
	}
	return id
}

// Stage one in shadow writes its notes on the object of the key, stage two a week later sees them with
// its event; another key, another connection and another organization see nothing of it.
func TestEventObjectStages(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", stagesPackage())
	model := &stub.Model{Outputs: []string{
		`{"reply":"two gaps","state_ops":[{"op":"set","field":"notes","value":"two gaps"}]}`,
		`{"reply":"cases"}`, `{"reply":"cases"}`, `{"reply":"cases"}`,
	}}
	eng, _, ch, _ := startEngine(t, pool, model)
	ctx := tenant.Background()

	first, _, err := eng.Accept(ctx, "alert-triage", "review", keyEnvelope("d1", "sre", "DOC-1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, first); status != run.StatusOK {
		t.Fatalf("stage one: %s", status)
	}
	var shadow bool
	if err := pool.QueryRow(ctx, `SELECT (envelope ->> 'shadow')::boolean FROM runs WHERE id = $1`, first).Scan(&shadow); err != nil || !shadow {
		t.Fatalf("stage one runs in shadow: %v %v", shadow, err)
	}
	if ch.PostCount() != 0 {
		t.Fatal("shadow without a shadow channel posts nothing")
	}
	obj := objectOf(t, pool, first)
	snap, err := eng.GetObject(ctx, obj)
	if err != nil || snap.State["notes"] != "two gaps" || snap.Key != "DOC-1" || snap.Title != "DOC-1" {
		t.Fatalf("the object of the key: %+v %v", snap, err)
	}
	if len(snap.Actions) != 0 {
		t.Fatalf("a scenario of an event is no action of the object: %+v", snap.Actions)
	}

	second, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d2", "sre", "DOC-1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, second); status != run.StatusOK {
		t.Fatalf("stage two: %s", status)
	}
	in := lastInput(t, model)
	if objectOf(t, pool, second) != obj || in.Object.State["notes"] != "two gaps" || len(in.Object.State) != 1 ||
		in.Event["alertname"] != "DiskFull" {
		t.Fatalf("stage two sees the notes and its event: %s", model.Inputs[len(model.Inputs)-1])
	}

	other, _, _ := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d3", "sre", "DOC-2"))
	waitDone(t, pool, other)
	if in := lastInput(t, model); len(in.Object.State) != 0 || objectOf(t, pool, other) == obj {
		t.Fatalf("another key: %s", model.Inputs[len(model.Inputs)-1])
	}
	live, dup, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d2", "ops", "DOC-1"))
	if err != nil || dup {
		t.Fatalf("the same delivery in another connection: %v %v", err, dup)
	}
	waitDone(t, pool, live)
	if in := lastInput(t, model); len(in.Object.State) != 0 || objectOf(t, pool, live) == obj {
		t.Fatalf("another connection: %s", model.Inputs[len(model.Inputs)-1])
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM objects WHERE agent = 'alert-triage' AND key LIKE 'DOC-%'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("objects: %d %v", n, err)
	}
	beta := uuid.New()
	if _, err := pool.Exec(tenant.System(context.Background(), tenant.Installation),
		`INSERT INTO organizations (id, name, slug) VALUES ($1, 'beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(stagesPackage())
	inBeta := tenant.With(context.Background(), beta)
	if _, err := registry.Apply(inBeta, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "abc123", b); err != nil {
		t.Fatal(err)
	}
	theirs, _, err := eng.Accept(inBeta, "alert-triage", "cases", keyEnvelope("d2", "sre", "DOC-1"))
	if err != nil {
		t.Fatal(err)
	}
	var theirObj string
	if err := pool.QueryRow(inBeta, `SELECT object_id::text FROM runs WHERE id = $1`, theirs).Scan(&theirObj); err != nil || theirObj == obj {
		t.Fatalf("one key in two organizations: %q %v", theirObj, err)
	}
	if _, err := eng.GetObject(inBeta, obj); err == nil {
		t.Fatal("another organization reads the object")
	}
}

// Twenty events with one new key at once make one object with one event of its creation.
func TestEventObjectRace(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", stagesPackage())
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ctx := tenant.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("race-"+string(rune('a'+i)), "sre", "DOC-9"))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var objects, made int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT o.id), count(e.*) FROM objects o
		LEFT JOIN object_events e ON e.object_id = o.id AND e.type = 'object'
		WHERE o.key = 'DOC-9'`).Scan(&objects, &made); err != nil || objects != 1 || made != 1 {
		t.Fatalf("%d objects, %d events of creation: %v", objects, made, err)
	}
}

// A launch without a usable key, a repeated delivery and a paused connection make no object; a
// scenario without spec.object runs as before; an archived object comes back.
func TestEventObjectRefusals(t *testing.T) {
	pool := newDB(t)
	p := stagesPackage()
	p.Scenarios["plain"] = withTriggers(advise, alertsTrigger)
	p.Connections["sre"] = run.Connection{Name: "sre", Scenarios: []string{"review", "cases", "plain"}, Status: run.ConnShadow}
	p.Connections["paused"] = run.Connection{Name: "paused", Scenarios: []string{"cases"}, Status: run.ConnPaused}
	applyPackage(t, pool, "1.0.0", p)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"ok"}`, `{"reply":"x"}`, `{"reply":"x"}`}})
	ctx := tenant.Background()

	for _, key := range []string{"", strings.Repeat("k", 513), "bad\xffkey"} {
		if _, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d-"+key, "sre", key)); !errors.Is(err, run.ErrNoObjectKey) {
			t.Errorf("key %q: %v", key, err)
		}
	}
	plain, _, err := eng.Accept(ctx, "alert-triage", "plain", keyEnvelope("d-plain", "sre", ""))
	if err != nil {
		t.Fatalf("a scenario without spec.object needs no key: %v", err)
	}
	if status := waitDone(t, pool, plain); status != run.StatusOK || objectOf(t, pool, plain) != "" {
		t.Fatalf("plain: %s", status)
	}
	if _, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d-paused", "paused", "DOC-P")); !errors.Is(err, run.ErrPaused) {
		t.Fatalf("paused: %v", err)
	}
	first, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d-same", "sre", "DOC-A"))
	if err != nil {
		t.Fatal(err)
	}
	if again, dup, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d-same", "sre", "DOC-B")); err != nil || !dup || again != first {
		t.Fatalf("a repeated delivery: %q %v %v", again, dup, err)
	}
	var keys []string
	rows, _ := pool.Query(ctx, `SELECT key FROM objects ORDER BY key`)
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		keys = append(keys, k)
	}
	rows.Close()
	if strings.Join(keys, ",") != "DOC-A" {
		t.Fatalf("objects made: %v", keys)
	}
	waitDone(t, pool, first)

	obj := objectOf(t, pool, first)
	if _, err := pool.Exec(ctx, `UPDATE objects SET archived_at = now() WHERE id = $1`, obj); err != nil {
		t.Fatal(err)
	}
	back, _, err := eng.Accept(ctx, "alert-triage", "cases", keyEnvelope("d-back", "sre", "DOC-A"))
	if err != nil || objectOf(t, pool, back) != obj {
		t.Fatalf("an archived object: %v", err)
	}
	waitDone(t, pool, back)
	if snap, _ := eng.GetObject(ctx, obj); snap.ArchivedAt != nil {
		t.Fatal("the event takes the object out of the archive")
	}
	unarchived := false
	for _, e := range events(t, eng, obj) {
		var d struct {
			Archived *bool `json:"archived"`
		}
		_ = json.Unmarshal(e.Data, &d)
		unarchived = unarchived || (e.Type == "object" && d.Archived != nil && !*d.Archived)
	}
	if !unarchived {
		t.Fatalf("no event of the archive taken off: %v", eventTypes(events(t, eng, obj)))
	}
}

// A field the scenario does not write sends it back once and fails it; the state is left.
func TestEventObjectWrites(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", stagesPackage())
	bad := `{"reply":"x","state_ops":[{"op":"set","field":"work","value":"rewritten"}]}`
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{bad, bad}})
	ctx := tenant.Background()
	id, _, err := eng.Accept(ctx, "alert-triage", "review", keyEnvelope("d1", "sre", "DOC-1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %s", status)
	}
	if snap, _ := eng.GetObject(ctx, objectOf(t, pool, id)); snap.State["work"] != nil {
		t.Fatalf("state %v", snap.State)
	}
}

// A wait for the approval of a scenario that reads work outlives notes another stage of the key writes
// (024 must not close it either: the fields cross nothing it read).
func TestEventObjectWaitOutlivesWrites(t *testing.T) {
	pool := newDB(t)
	p := stagesPackage()
	fix := act
	fix.Name, fix.Memory = "fix", "object"
	fix.Triggers = []run.Trigger{alertsTrigger}
	fix.Object = &run.ScenarioObject{Reads: []string{"work"}}
	p.Scenarios["fix"] = fix
	p.Connections["ops"] = run.Connection{Name: "ops", Scenarios: []string{"review", "fix"}, Status: run.ConnActive}
	applyPackage(t, pool, "1.0.0", p)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{
		`{"summary":"Disk full on db01"}`,
		`{"reply":"x","state_ops":[{"op":"set","field":"notes","value":"seen"}]}`,
	}})
	ctx := tenant.Background()
	env := keyEnvelope("d-fix", "ops", "DOC-1")
	env.Reply = &driver.Target{Channel: "alerts", Thread: "root"}
	waiting, _, err := eng.Accept(ctx, "alert-triage", "fix", env)
	if err != nil {
		t.Fatal(err)
	}
	var wait, fp string
	waitFor(t, "approval request", func() bool {
		r, ok := ch.LastApproval()
		wait, fp = r.WaitID, r.Fingerprint
		return ok
	})
	review, _, err := eng.Accept(ctx, "alert-triage", "review", keyEnvelope("d-review", "ops", "DOC-1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, review); status != run.StatusOK {
		t.Fatalf("review: %s", status)
	}
	if state, _ := runState(t, pool, waiting); state != string(run.Approving) {
		t.Fatalf("the wait after notes were written: %s", state)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatalf("the wait still answers: %v", err)
	}
}
