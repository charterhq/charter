package trial_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
	"github.com/charterhq/charter/internal/trial"
)

// A key gone, a type changed – a change; a new key, null, an integer for a number – none.
func TestCompareShape(t *testing.T) {
	base := shapeOf(t, `{"items":[{"id":1,"amount":2.5,"title":"a","owner":null}],"total":3}`)
	for _, tc := range []struct {
		answer string
		want   []trial.Problem
	}{
		{`{"items":[{"id":7,"amount":3,"title":"b","owner":"x","extra":true}],"total":4,"page":2}`, nil},
		{`{"items":[],"total":0}`, nil},
		{`{"items":[{"id":1,"amount":"2.5","title":"a"}],"total":3}`, []trial.Problem{{Reason: "type", Path: "/items/[]/amount"}}},
		{`{"items":[{"id":1,"title":"a"}],"total":3}`, []trial.Problem{{Reason: "missing", Path: "/items/[]/amount"}}},
		{`{"deals":[]}`, []trial.Problem{{Reason: "missing", Path: "/items"}, {Reason: "missing", Path: "/total"}}},
		{`[1,2]`, []trial.Problem{{Reason: "type", Path: "/"}}},
	} {
		got := trial.CompareShape(base, shapeOf(t, tc.answer))
		if len(got) != len(tc.want) {
			t.Fatalf("%s: %+v, want %+v", tc.answer, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: %+v, want %+v", tc.answer, got, tc.want)
			}
		}
	}
}

func shapeOf(t *testing.T, answer string) json.RawMessage {
	t.Helper()
	s, ok := trial.Shape(json.RawMessage(answer))
	if !ok {
		t.Fatal(answer)
	}
	return s
}

// canaryDB is a published deal-digest whose integration crm has an access of its owner and a canary row
// with the baseline of the sample.
func canaryDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Background()
	owner := testdb.Account(t, pool, "https://id.example", uuid.NewString(), "owner")
	testdb.Agent(t, pool, "deal-digest", owner)
	fsys, err := publish.Files(files(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	l, problems, err := publish.FromFS(ctx, fsys, nil, nil, publish.FetchNone)
	if err != nil || len(problems) > 0 {
		t.Fatalf("fixture: %v %v", err, problems)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), 'deal-digest', '1.0.0', '', 'd', $1, now())`, []byte(l.Stored)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO integration_accesses (agent, integration, owner_account, origin, auth, check_path, ops_digest, state, set_by)
		VALUES ('deal-digest', 'crm', $1, 'https://crm.example.com', '{"type":"header","header":"Authorization","scheme":"Bearer"}',
		        '/api/v2/me', $2, 'ok', $1)`, owner, digest(t)); err != nil {
		t.Fatal(err)
	}
	base, _ := json.Marshal(map[string]trial.Baseline{"list_deals": {Shape: shapeOf(t, `{"items":[{"id":1,"amount":2.5}]}`),
		Expect: json.RawMessage(`{"type":"object","required":["items"]}`)}})
	if _, err := pool.Exec(ctx, `INSERT INTO integration_canaries (agent, integration, version, baseline) VALUES ('deal-digest', 'crm', '1.0.0', $1)`, base); err != nil {
		t.Fatal(err)
	}
	return pool, owner.String()
}

func answer(output string, status int) func(driver.ScriptFunction) tools.ScriptOutcome {
	return func(driver.ScriptFunction) tools.ScriptOutcome {
		return tools.ScriptOutcome{Output: json.RawMessage(output), Events: []tools.ScriptEvent{
			{Kind: tools.EventScriptNet, Data: map[string]any{"endpoint": "crm", "statuses": []int{status}}}}}
	}
}

type canaryRow struct {
	ok             *bool
	fails          int
	broken         bool
	problems       string
	next           time.Time
	generation     int64
	access, reason string
	snapshotBroken bool
}

func canaryState(t *testing.T, pool *pgxpool.Pool) canaryRow {
	t.Helper()
	var c canaryRow
	if err := pool.QueryRow(tenant.Background(), `
		SELECT c.ok, c.fails, c.broken, c.problems::text, c.next_at, s.generation, a.state, a.check_reason
		FROM integration_canaries c, integrations_state s, integration_accesses a
		WHERE c.agent = 'deal-digest' AND a.agent = c.agent AND a.integration = c.integration`).
		Scan(&c.ok, &c.fails, &c.broken, &c.problems, &c.next, &c.generation, &c.access, &c.reason); err != nil {
		t.Fatal(err)
	}
	return c
}

// A field of the system changes: the canary fails, three runs in a row make the integration broken, and
// the generation rises so the replicas see it; an answer of the old shape again repairs it.
func TestCanaryBroken(t *testing.T) {
	pool, _ := canaryDB(t)
	sc := &scripts{next: answer(`{"items":[{"id":1,"amount":"2.5"}]}`, 200)}
	r := &trial.Runner{Pool: pool, Scripts: sc}
	ctx := tenant.Background()
	start := canaryState(t, pool).generation
	for i := 1; i <= 3; i++ {
		if err := r.Canary(ctx, "deal-digest", "crm"); err != nil {
			t.Fatal(err)
		}
		c := canaryState(t, pool)
		if c.ok == nil || *c.ok || c.fails != i || c.broken != (i == 3) {
			t.Fatalf("run %d: %+v", i, c)
		}
		if c.problems != `[{"path": "/items/[]/amount", "canary": "list_deals", "reason": "type"}]` {
			t.Fatalf("problems: %s", c.problems)
		}
		if want := start + map[bool]int64{true: 1}[i == 3]; c.generation != want {
			t.Fatalf("run %d: generation %d, want %d", i, c.generation, want)
		}
		if time.Until(c.next) < 14*time.Minute {
			t.Fatalf("next run at %v", c.next)
		}
	}
	if len(sc.calls) != 3 || sc.calls[0] != "deal-digest/list_deals/canary@1.0.0" {
		t.Fatalf("calls %v", sc.calls)
	}
	sc.next = answer(`{"items":[{"id":2,"amount":3}],"page":1}`, 200)
	if err := r.Canary(ctx, "deal-digest", "crm"); err != nil {
		t.Fatal(err)
	}
	if c := canaryState(t, pool); !*c.ok || c.fails != 0 || c.broken || c.problems != "[]" || c.generation != start+2 {
		t.Fatalf("repaired: %+v", c)
	}
	// the schema the package expects is checked too
	sc.next = answer(`{"deals":[]}`, 200)
	_ = r.Canary(ctx, "deal-digest", "crm")
	if c := canaryState(t, pool); *c.ok || c.fails != 1 {
		t.Fatalf("expect: %+v", c)
	}
}

// The system refuses the key: the access is refused at once and the replicas see it.
func TestCanaryRefused(t *testing.T) {
	pool, _ := canaryDB(t)
	r := &trial.Runner{Pool: pool, Scripts: &scripts{next: answer(`{"error":"unauthorized"}`, 401)}}
	start := canaryState(t, pool).generation
	if err := r.Canary(tenant.Background(), "deal-digest", "crm"); err != nil {
		t.Fatal(err)
	}
	c := canaryState(t, pool)
	if c.access != "refused" || c.reason != "status_401" || c.generation != start+1 || c.fails != 1 || c.broken {
		t.Fatalf("refused: %+v", c)
	}
}

// Nothing ran – no runner, no pool of generated code: the run says nothing of the system and only moves
// the next time.
func TestCanaryInconclusive(t *testing.T) {
	pool, _ := canaryDB(t)
	for _, r := range []*trial.Runner{
		{Pool: pool},
		{Pool: pool, Scripts: &scripts{next: func(driver.ScriptFunction) tools.ScriptOutcome {
			return tools.ScriptOutcome{Failure: "runner_missing"}
		}}},
	} {
		if err := r.Canary(tenant.Background(), "deal-digest", "crm"); err != nil {
			t.Fatal(err)
		}
		if c := canaryState(t, pool); c.ok != nil || c.fails != 0 || time.Until(c.next) < 14*time.Minute {
			t.Fatalf("inconclusive: %+v", c)
		}
	}
}

// A builder that tries a draft of a published agent learns how the canaries of the published version go.
func TestTrialPublished(t *testing.T) {
	pool, _ := canaryDB(t)
	r := runner(t, setup{}, nil, nil)
	if res := result(t, r, `{}`); res.Integrations[0].Published != nil {
		t.Fatalf("without a database: %+v", res.Integrations[0].Published)
	}
	r.Pool = pool
	if p := result(t, r, `{}`).Integrations[0].Published; p == nil || p.State != "unchecked" || p.Version != "1.0.0" {
		t.Fatalf("before a run: %+v", p)
	}
	if _, err := pool.Exec(tenant.Background(), `UPDATE integration_canaries SET ok = false, fails = 3, broken = true,
		problems = '[{"canary":"list_deals","reason":"missing","path":"/items/[]/amount"}]', checked_at = now()`); err != nil {
		t.Fatal(err)
	}
	p := result(t, r, `{}`).Integrations[0].Published
	if p == nil || p.State != "broken" || p.Fails != 3 || len(p.Problems) != 1 || p.Problems[0].Path != "/items/[]/amount" || p.CheckedAt == "" {
		t.Fatalf("broken: %+v", p)
	}
}
