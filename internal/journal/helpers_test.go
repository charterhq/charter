package journal_test

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// stand is a database with agents and a reader of its journal.
type stand struct {
	t    *testing.T
	pool *pgxpool.Pool
	j    *journal.Reader
	n    int
}

func newStand(t *testing.T, opt journal.Options) *stand {
	t.Helper()
	pool := testdb.New(t)
	for _, a := range []string{"alpha", "beta", "gamma"} {
		if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: a, Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	return &stand{t: t, pool: pool, j: journal.New(pool, opt)}
}

// run inserts a run; fields override the defaults (a finished ok event run of alpha an hour ago).
type run struct {
	Agent, Scenario, Status, State, Trigger, Model string
	Ago                                            time.Duration
	FailedSteps                                    int
	StateChangedAgo                                time.Duration
}

func (s *stand) add(r run) string {
	s.t.Helper()
	s.n++
	if r.Agent == "" {
		r.Agent = "alpha"
	}
	if r.Scenario == "" {
		r.Scenario = "s"
	}
	if r.State == "" {
		r.State = "done"
	}
	if r.Status == "" && r.State == "done" {
		r.Status = "ok"
	}
	if r.Trigger == "" {
		r.Trigger = "event"
	}
	if r.Model == "" {
		r.Model = "m1"
	}
	if r.Ago == 0 {
		r.Ago = time.Hour
	}
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", s.n)
	_, err := s.pool.Exec(tenant.Background(), `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, started_at,
		                  finished_at, trigger_type, model, failed_steps, steps, state_changed_at, updated_at)
		SELECT $1, v.id, $2, $3, 'c', '{}', $4, $5, now() - $6::interval, now() - $6::interval,
		       CASE WHEN $4 = 'done' THEN now() - $6::interval + interval '1 s' END, $7, $8, $9, 0,
		       now() - $10::interval, now() - $6::interval
		FROM agent_versions v WHERE v.agent = $2 ORDER BY v.applied_at DESC NULLS LAST LIMIT 1`,
		id, r.Agent, r.Scenario, r.State, r.Status, r.Ago.String(), r.Trigger, r.Model, r.FailedSteps, r.StateChangedAgo.String())
	if err != nil {
		s.t.Fatal(err)
	}
	return id
}

func filter(t *testing.T, q string) journal.Filter {
	t.Helper()
	v, err := url.ParseQuery(q)
	if err != nil {
		t.Fatal(err)
	}
	f, err := journal.ParseFilter(v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func ids(f journal.Feed) []string {
	out := make([]string, len(f.Runs))
	for i, r := range f.Runs {
		out[i] = r.ID
	}
	return out
}

// everything is the scope of the platform: the tests of the journal read every run.
var everything = access.ForPlatform(uuid.Nil)
