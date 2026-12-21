// Command journalgen fills a database with made-up runs for measuring the journal (spec 004, SC-001,
// SC-002) and measures its reads. A tool of development: it is not in the image.
//
//	journalgen -url postgres://... [-runs 1000000] [-days 90] [-steps 20] [-agents 20] [-models 5] [-big]
//	journalgen -url postgres://... -runs 50000 -agents 50 -section examples/ticket-triage   (spec 012: waits, grants, switches)
//	journalgen -url postgres://... -runs 1000000 -agents 50 -errors 0.05 -objects 10000   (spec 018: the search)
//	journalgen -url postgres://... -runs 0 -objects 10000   (objects on a filled stand)
//	journalgen -url postgres://... -measure
//	journalgen -url postgres://... -measure -search   (spec 018: p95 of the search of the palette)
//	journalgen -url postgres://... -measure -owners   (spec 016, SC-005: an owner of 1 and of 40 agents against the platform)
//	journalgen -url postgres://... -runs 50000 -agents 100 -orgs 100   (spec 022: the agents and their runs spread over 100 organizations)
//
// The reads are measured as the platform of the default organization, in its context: under a role the
// policies hold (charter_app) they read what the API of that organization reads.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// everything is the scope of the platform: the generator measures reads over every run.
// the platform of an installation with one organization, as the API builds it (spec 021)
var everything = access.ForAdmin(uuid.Nil)

func main() {
	dbURL := flag.String("url", os.Getenv("CHARTER_DATABASE_URL"), "database")
	runs := flag.Int("runs", 1_000_000, "runs")
	days := flag.Int("days", 90, "the window the runs spread over, days")
	steps := flag.Int("steps", 20, "steps under the stages per run")
	agents := flag.Int("agents", 20, "agents")
	models := flag.Int("models", 5, "models")
	big := flag.Bool("big", false, "add one run of 5000 steps (SC-002)")
	measure := flag.Bool("measure", false, "measure the reads of the journal instead of filling")
	searchOnly := flag.Bool("search", false, "with -measure: the search of the palette for the platform, an owner and a member (spec 018)")
	owners := flag.Bool("owners", false, "with -measure: the feed and the numbers of an owner of 1 and of 40 agents against the platform")
	sectionDir := flag.String("section", "", "after filling: give the agents this package, waits, grants and switches (spec 012)")
	errShare := flag.Float64("errors", 0.08, "the share of finished runs that failed with an error text (spec 018: 0.05 and 0.3)")
	nObjects := flag.Int("objects", 0, "after filling: objects with titles, members and archived ones; runs get their keys (spec 018)")
	orgs := flag.Int("orgs", 1, "organizations the agents spread over, the default one first (spec 022)")
	orgName := flag.String("org", "", "with -measure: the organization measured, by slug or id (the default one)")
	flag.Parse()
	ctx := tenant.With(context.Background(), everything.Org())
	pool, err := db.Open(ctx, *dbURL, 8)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if *orgName != "" {
		var id uuid.UUID
		if err := pool.QueryRow(tenant.System(ctx, tenant.Installation), `SELECT id FROM organizations WHERE slug = $1 OR id::text = $1`,
			*orgName).Scan(&id); err != nil {
			log.Fatalf("-org %s: %v", *orgName, err)
		}
		everything = everything.In(id)
		ctx = tenant.With(context.Background(), id)
	}
	if *measure && *searchOnly {
		if err := measureSearch(ctx, pool); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *measure && *owners {
		if err := measureOwners(ctx, pool); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *measure {
		if err := measureReads(ctx, pool); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := db.Migrate(ctx, pool); err != nil {
		log.Fatal(err)
	}
	start := time.Now()
	if err := organizations(ctx, pool, *orgs); err != nil {
		log.Fatal(err)
	}
	if *runs > 0 {
		if err := fill(ctx, pool, *runs, *days, *steps, *agents, *models, *errShare, *big); err != nil {
			log.Fatal(err)
		}
	}
	if *nObjects > 0 {
		if err := objects(ctx, pool, *nObjects); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("filled in %v", time.Since(start).Round(time.Second))
	if *sectionDir != "" {
		if err := section(ctx, pool, *sectionDir); err != nil {
			log.Fatal(err)
		}
	}
}

// fill makes the agents and the runs: spread evenly over the window with a daily wave (more by day
// than by night), most ok, the share errShare failed with an error text, some invalid or skipped, a
// few running; every run has its stages and steps, a trace in its envelope and in trace_id, and a
// delivery when an event started it.
func fill(ctx context.Context, pool *pgxpool.Pool, runs, days, steps, agents, models int, errShare float64, big bool) error {
	exec := func(what, sql string, args ...any) error {
		t := time.Now()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		log.Printf("%s: %v", what, time.Since(t).Round(time.Millisecond))
		return nil
	}
	// agent i goes to organization i mod N, the default one first: an installation of one organization
	// keeps every agent in it
	if err := exec("agents", `
		WITH o AS (SELECT id, row_number() OVER (ORDER BY id <> charter_default_org(), slug) - 1 AS k, count(*) OVER () AS n FROM organizations)
		INSERT INTO agents (name, team, owner_id, org_id)
		SELECT 'agent-' || lpad(i::text, 2, '0'), 'team', (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform'),
		       (SELECT o.id FROM o WHERE o.k = (i - 1) % o.n)
		FROM generate_series(1, $1) i
		ON CONFLICT DO NOTHING`, agents); err != nil {
		return err
	}
	if err := exec("versions", `
		INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		SELECT gen_random_uuid(), name, '1.0.0', 'gen', 'gen-' || name, '{"scenarios": {}}', now() FROM agents
		ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	const batch = 100_000
	for from := 0; from < runs; from += batch {
		n := min(batch, runs-from)
		if err := exec(fmt.Sprintf("runs %d–%d", from, from+n), `
			WITH v AS (SELECT v.id, v.agent, a.org_id, row_number() OVER (ORDER BY v.agent) - 1 AS k
			           FROM agent_versions v JOIN agents a ON a.name = v.agent),
			g AS (
				SELECT i, random() AS p, md5(i::text || 'trace') AS trace,
				       -- a daily wave: the hour of a run is pulled toward the afternoon
				       now() - make_interval(secs => ($2::float8 * 86400 * (i::float8 / $3::float8)) ) AS at
				FROM generate_series($1::int, $1::int + $4::int - 1) i)
			INSERT INTO runs (id, org_id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, started_at, finished_at,
			                  trigger_type, shadow, steps, state_changed_at, updated_at, tokens_in, tokens_out, cost, cost_unknown,
			                  model, provider, finish_reason, tool_calls, failed_steps, trace_id, error)
			SELECT gen_random_uuid(), v.org_id, v.id, v.agent, 'scenario-' || (i % 3), 'conn-' || (i % 4),
			       jsonb_build_object('trigger', jsonb_build_object('type', 'event', 'source', 'gen'), 'delivery_id', 'dlv-' || i,
			                          'trace', jsonb_build_object('trace_id', g.trace)),
			       CASE WHEN i < 50 THEN 'model' ELSE 'done' END,
			       CASE WHEN i < 50 THEN '' WHEN g.p < $7 THEN 'failed' WHEN g.p < 0.96 THEN 'ok' WHEN g.p < 0.98 THEN 'invalid' ELSE 'skipped' END,
			       g.at - make_interval(hours => (6 * sin(extract(hour FROM g.at) / 24.0 * 2 * pi()))::int), g.at,
			       CASE WHEN i >= 50 THEN g.at + make_interval(secs => 1 + (i % 30)) END,
			       (ARRAY['event', 'message', 'schedule', 'call', 'object'])[1 + i % 5], i % 50 = 0, $5::int, g.at, g.at,
			       800 + i % 4000, 100 + i % 900, (i % 100) / 10000.0, i % 97 = 0,
			       'model-' || (i % $6::int), 'provider', 'stop', i % 6, CASE WHEN i >= 50 AND g.p < $7 THEN 1 ELSE 0 END, g.trace,
			       CASE WHEN i >= 50 AND g.p < $7 THEN (ARRAY[
			           'input does not match the schema: field "amount" is required',
			           'model call failed: context deadline exceeded after 60s',
			           'tool jira.create_issue: 403 Forbidden',
			           'ответ модели не прошел проверку: нет поля "решение"',
			           'output validation: object stage "review" cannot follow "done"',
			           'script check_limits.py exited with code 1: лимит превышен'])[1 + i % 6] || ' (#' || (i % 1000) || ')' ELSE '' END
			FROM g JOIN v ON v.k = g.i % (SELECT count(*) FROM v)`, from, days, runs, n, steps, models, errShare); err != nil {
			return err
		}
	}
	if err := exec("deliveries", `
		INSERT INTO deliveries (agent, connection, source, delivery_id, run_id, received_at)
		SELECT agent, connection, 'gen', envelope->>'delivery_id', id, received_at FROM runs WHERE envelope->>'delivery_id' LIKE 'dlv-%'
		ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	// stages and steps: seven stages per run, the steps under the model stage
	if err := exec("stages", `
		INSERT INTO run_steps (run_id, state, attempt, outcome, status, started_at, finished_at)
		SELECT r.id, s.state, 1, s.next, 'ok', r.started_at, coalesce(r.finished_at, r.started_at)
		FROM runs r, (VALUES ('accepted', 'filtering'), ('filtering', 'preparing'), ('preparing', 'model'), ('model', 'validating'),
		                     ('validating', 'checking'), ('checking', 'responding'), ('responding', 'recording')) s(state, next)`); err != nil {
		return err
	}
	if err := exec("steps", `
		INSERT INTO run_steps (run_id, state, attempt, kind, parent_seq, status, name, model, tokens_in, tokens_out, cost, started_at, finished_at)
		SELECT p.run_id, 'model', 1, CASE WHEN k % 3 = 0 THEN 'model_call' ELSE 'tool_call' END, p.seq, 'ok',
		       CASE WHEN k % 3 = 0 THEN '' ELSE 'tool.f' || (k % 7) END, CASE WHEN k % 3 = 0 THEN 'model-1' END,
		       CASE WHEN k % 3 = 0 THEN 300 END, CASE WHEN k % 3 = 0 THEN 40 END, CASE WHEN k % 3 = 0 THEN 0.0003 END,
		       p.started_at, p.finished_at
		FROM run_steps p, generate_series(1, $1) k WHERE p.kind = 'stage' AND p.state = 'model'`, steps); err != nil {
		return err
	}
	if big {
		if err := exec("a run of 5000 steps", `
			INSERT INTO run_steps (run_id, state, attempt, kind, parent_seq, status, name, started_at, finished_at)
			SELECT p.run_id, 'model', 1, 'tool_call', p.seq, 'ok', 'tool.big', p.started_at, p.finished_at
			FROM (SELECT * FROM run_steps WHERE kind = 'stage' AND state = 'model' ORDER BY seq DESC LIMIT 1) p, generate_series(1, 5000)`); err != nil {
			return err
		}
	}
	return exec("vacuum", `VACUUM (ANALYZE) runs`)
}

// measureReads runs each read of the journal 10 times to warm up, then 100 times, and prints the p95
// and the plan of one run, for 24 hours and for 90 days.
func measureReads(ctx context.Context, pool *pgxpool.Pool) error {
	jp, err := db.OpenJournal(ctx, pool.Config().ConnString())
	if err != nil {
		return err
	}
	defer jp.Close()
	j := journal.New(jp, journal.Options{})
	// the windows end at the newest run: a stand filled days ago still has full windows
	var end time.Time
	if err := pool.QueryRow(ctx, `SELECT max(received_at) FROM runs`).Scan(&end); err != nil {
		return err
	}
	end = end.Add(time.Second)
	for _, period := range []string{"24h", "90d"} {
		d := map[string]time.Duration{"24h": 24 * time.Hour, "90d": 90 * 24 * time.Hour}[period]
		f, err := journal.ParseFilter(url.Values{"from": {end.Add(-d).Format(time.RFC3339)}, "to": {end.Format(time.RFC3339)}}, time.Now())
		if err != nil {
			return err
		}
		reads := map[string]func() error{
			"feed": func() error {
				_, err := j.For(everything).Feed(ctx, journal.FeedRequest{Filter: f, Limit: 50})
				return err
			},
			"facets": func() error {
				_, err := j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: f})
				return err
			},
			"stats": func() error {
				_, err := j.For(everything).Stats(ctx, f)
				return err
			},
			"histogram": func() error {
				_, err := j.For(everything).Histogram(ctx, journal.HistogramRequest{Filter: f, Group: "status"})
				return err
			},
		}
		for _, name := range []string{"feed", "facets", "stats", "histogram"} {
			read := reads[name]
			for range 10 {
				if err := read(); err != nil {
					return fmt.Errorf("%s %s: %w", name, period, err)
				}
			}
			var ms []float64
			for range 100 {
				t := time.Now()
				if err := read(); err != nil {
					return fmt.Errorf("%s %s: %w", name, period, err)
				}
				ms = append(ms, float64(time.Since(t).Microseconds())/1000)
			}
			slices.Sort(ms)
			fmt.Printf("SC001 %s %s p50=%.1fms p95=%.1fms max=%.1fms\n", name, period, ms[50], ms[94], ms[99])
		}
	}
	return measureOpen(ctx, pool, j)
}

// measureOpen opens 100 runs of the last 24 hours one by one, after 10 to warm up: the detail of a run
// as the screen of a run reads it (spec 022: the cost of the organization of a row).
func measureOpen(ctx context.Context, pool *pgxpool.Pool, j *journal.Reader) error {
	rows, err := pool.Query(ctx, `SELECT id::text FROM runs WHERE org_id = $1 ORDER BY received_at DESC LIMIT 110`, everything.Org())
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(ids) < 110 {
		return fmt.Errorf("the stand has %d runs, 110 or more are needed", len(ids))
	}
	var ms []float64
	for i, id := range ids {
		t := time.Now()
		if _, err := j.For(everything).Detail(ctx, id, nil); err != nil {
			return fmt.Errorf("open %s: %w", id, err)
		}
		if i >= 10 {
			ms = append(ms, float64(time.Since(t).Microseconds())/1000)
		}
	}
	slices.Sort(ms)
	fmt.Printf("SC001 open p50=%.1fms p95=%.1fms max=%.1fms\n", ms[50], ms[94], ms[99])
	return nil
}

// measureOwners hands agent-01 to one account and the next 40 agents to another, then measures the
// feed and the numbers of 24 hours and 30 days for each owner against the platform (spec 016, SC-005:
// an owner is not slower than the platform by more than 10%). It changes the owners of the stand.
func measureOwners(ctx context.Context, pool *pgxpool.Pool) error {
	var one, many uuid.UUID
	for _, a := range []struct {
		name string
		id   *uuid.UUID
	}{{"bench-one", &one}, {"bench-many", &many}} {
		// an account is made over every organization, as a login makes it
		if err := pool.QueryRow(tenant.System(ctx, tenant.Login), `INSERT INTO accounts (issuer, subject, username) VALUES ('bench', $1, $1)
			ON CONFLICT (issuer, subject) DO UPDATE SET username = excluded.username RETURNING id`, a.name).Scan(a.id); err != nil {
			return err
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agents`).Scan(&n); err != nil {
		return err
	}
	if n < 41 {
		return fmt.Errorf("the stand has %d agents, 41 or more are needed: fill with -agents 50", n)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE agents a SET owner_id = CASE WHEN o.k = 1 THEN $1::uuid WHEN o.k <= 41 THEN $2::uuid ELSE a.owner_id END
		FROM (SELECT name, row_number() OVER (ORDER BY name) AS k FROM agents) o WHERE o.name = a.name`, one, many); err != nil {
		return err
	}
	jp, err := db.OpenJournal(ctx, pool.Config().ConnString())
	if err != nil {
		return err
	}
	defer jp.Close()
	j := journal.New(jp, journal.Options{})
	var end time.Time
	if err := pool.QueryRow(ctx, `SELECT max(received_at) FROM runs`).Scan(&end); err != nil {
		return err
	}
	end = end.Add(time.Second)
	scopes := []struct {
		name  string
		scope access.Scope
	}{{"platform", everything}, {"owner-1", access.ForAccount(one)}, {"owner-40", access.ForAccount(many)}}
	for _, period := range []string{"24h", "30d"} {
		d := map[string]time.Duration{"24h": 24 * time.Hour, "30d": 30 * 24 * time.Hour}[period]
		f, err := journal.ParseFilter(url.Values{"from": {end.Add(-d).Format(time.RFC3339)}, "to": {end.Format(time.RFC3339)}}, time.Now())
		if err != nil {
			return err
		}
		for _, read := range []string{"feed", "stats"} {
			for _, sc := range scopes {
				do := func() error {
					var err error
					if read == "feed" {
						_, err = j.For(sc.scope).Feed(ctx, journal.FeedRequest{Filter: f, Limit: 50})
					} else {
						_, err = j.For(sc.scope).Stats(ctx, f)
					}
					return err
				}
				for range 10 {
					if err := do(); err != nil {
						return fmt.Errorf("%s %s %s: %w", read, period, sc.name, err)
					}
				}
				var ms []float64
				for range 100 {
					t := time.Now()
					if err := do(); err != nil {
						return fmt.Errorf("%s %s %s: %w", read, period, sc.name, err)
					}
					ms = append(ms, float64(time.Since(t).Microseconds())/1000)
				}
				slices.Sort(ms)
				fmt.Printf("SC005 %s %s %-8s p50=%.1fms p95=%.1fms\n", read, period, sc.name, ms[50], ms[94])
			}
		}
	}
	return nil
}

// organizations makes the installation have n organizations: the default one and bench-002…; none
// is removed.
func organizations(ctx context.Context, pool *pgxpool.Pool, n int) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO organizations (id, name, slug)
		SELECT gen_random_uuid(), 'bench ' || i, 'bench-' || lpad(i::text, 3, '0') FROM generate_series(2, $1) i
		ON CONFLICT (slug) DO NOTHING`, n)
	return err
}
