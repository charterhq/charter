package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// objects gives the agents n objects for measuring the search (spec 018, US6): titles in both
// languages, some the same at several agents, one in twenty archived; the objects of every fourth
// agent have no members (only the owner of the agent and the platform see them), the others one or
// two of 20 made-up accounts. Two runs in five of an agent get the key of one of its objects, so a
// key finds runs. Keys are OBJ-<n>: filling twice skips the objects already there.
func objects(ctx context.Context, pool *pgxpool.Pool, n int) error {
	exec := func(what, sql string, args ...any) error {
		t := time.Now()
		tag, err := pool.Exec(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		log.Printf("%s: %d in %v", what, tag.RowsAffected(), time.Since(t).Round(time.Millisecond))
		return nil
	}
	if err := exec("member accounts", `
		INSERT INTO accounts (issuer, subject, username) SELECT 'bench', 'member-' || i, 'member-' || i FROM generate_series(1, 20) i
		ON CONFLICT (issuer, subject) DO NOTHING`); err != nil {
		return err
	}
	// the title is a template and a number of 200, so titles repeat at other agents; every 47th is a
	// plain word, the same at many agents
	if err := exec("objects", `
		WITH a AS (SELECT name, row_number() OVER (ORDER BY name) - 1 AS k, count(*) OVER () AS total FROM agents),
		v AS (SELECT DISTINCT ON (agent) agent, id FROM agent_versions ORDER BY agent, applied_at DESC),
		g AS (SELECT i FROM generate_series(0, $1::int - 1) i)
		INSERT INTO objects (id, agent, connection, key, title, agent_version_id, stage, created_by, created_at, updated_at, archived_at)
		SELECT gen_random_uuid(), a.name, 'conn-0', 'OBJ-' || (g.i / a.total),
		       CASE WHEN g.i % 47 = 0 THEN (ARRAY['Отчет', 'Report', 'Сверка', 'Invoice'])[1 + (g.i / 47) % 4]
		            ELSE replace((ARRAY[
		                'Отчет по выдачам за неделю %', 'Сверка платежей %', 'Инцидент INC-%: падение шлюза',
		                'Заявка на доступ %', 'Квартальный отчет Q% по рискам', 'Ёлка и ежик: тест буквы ё %',
		                'Invoice % for the north region', 'Weekly report %', 'Onboarding checklist %',
		                'Access request %', 'Release notes %', 'Incident review %'])[1 + g.i % 12], '%', ((g.i / 12) % 200)::text) END,
		       v.id, (ARRAY['draft', 'review', 'approved', 'done'])[1 + g.i % 4], 'journalgen',
		       now() - make_interval(hours => g.i % 2000), now() - make_interval(mins => g.i % 50000),
		       CASE WHEN g.i % 20 = 7 THEN now() - interval '1 day' END
		FROM g JOIN a ON a.k = g.i % a.total JOIN v ON v.agent = a.name
		ON CONFLICT (agent, connection, key, org_id) DO NOTHING`, n); err != nil {
		return err
	}
	if err := exec("object members", `
		WITH m AS (SELECT id, username, row_number() OVER (ORDER BY subject) - 1 AS k FROM accounts WHERE issuer = 'bench' AND subject LIKE 'member-%'),
		o AS (SELECT o.id, row_number() OVER (ORDER BY o.agent, o.key) - 1 AS i, a.k AS ak
		      FROM objects o JOIN (SELECT name, row_number() OVER (ORDER BY name) - 1 AS k FROM agents) a ON a.name = o.agent
		      WHERE o.created_by = 'journalgen')
		INSERT INTO object_members (object_id, person, role, added_by, account_id)
		SELECT o.id, m.username, CASE WHEN r = 0 THEN 'owner' ELSE 'member' END, 'journalgen', m.id
		FROM o, generate_series(0, 1) r, m
		WHERE o.ak % 4 <> 3 AND (r = 0 OR o.i % 3 = 0) AND m.k = (o.i + r * 7) % 20
		ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if err := exec("object keys of runs", `
		WITH c AS (SELECT agent, count(*) AS n FROM objects WHERE created_by = 'journalgen' GROUP BY agent)
		UPDATE runs r SET object_key = 'OBJ-' || (abs(hashtext(r.id::text)) % c.n)
		FROM c WHERE c.agent = r.agent AND r.object_key = '' AND abs(hashtext(r.id::text || 'k')) % 5 < 2`); err != nil {
		return err
	}
	return exec("vacuum", `VACUUM (ANALYZE) objects, object_members, runs`)
}

// measureSearch runs the queries of the palette over the objects 10 times to warm up, then 100 times,
// and prints the p50 and p95 for the platform, the owner of agent-01 and a member (spec 018, SC-004).
// It hands agent-01 to an account of its own, as -measure -owners does.
func measureSearch(ctx context.Context, pool *pgxpool.Pool) error {
	var owner, member uuid.UUID
	// an account is made over every organization, as a login makes it
	if err := pool.QueryRow(tenant.System(ctx, tenant.Login), `INSERT INTO accounts (issuer, subject, username) VALUES ('bench', 'search-owner', 'search-owner')
		ON CONFLICT (issuer, subject) DO UPDATE SET username = excluded.username RETURNING id`).Scan(&owner); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET owner_id = $1 WHERE name = (SELECT min(name) FROM agents)`, owner); err != nil {
		return err
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM accounts WHERE issuer = 'bench' AND subject = 'member-1'`).Scan(&member); err != nil {
		return fmt.Errorf("no member accounts: fill with -objects first: %w", err)
	}
	var someID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM objects ORDER BY updated_at LIMIT 1`).Scan(&someID); err != nil {
		return err
	}
	jp, err := db.OpenJournal(ctx, pool.Config().ConnString())
	if err != nil {
		return err
	}
	defer jp.Close()
	j := journal.New(jp, journal.Options{})
	scopes := []struct {
		name  string
		scope access.Scope
	}{{"platform", everything}, {"owner", access.ForAccount(owner)}, {"member", access.ForAccount(member)}}
	for _, q := range []string{"от", "Отчет", "report", "ежик", "INC-17", "zz-nothing", someID} {
		for _, sc := range scopes {
			do := func() error {
				_, err := j.For(sc.scope).Search(ctx, q, []string{"objects"})
				return err
			}
			for range 10 {
				if err := do(); err != nil {
					return fmt.Errorf("%q %s: %w", q, sc.name, err)
				}
			}
			var ms []float64
			for range 100 {
				t := time.Now()
				if err := do(); err != nil {
					return fmt.Errorf("%q %s: %w", q, sc.name, err)
				}
				ms = append(ms, float64(time.Since(t).Microseconds())/1000)
			}
			slices.Sort(ms)
			fmt.Printf("SC004 objects %-12.12q %-8s p50=%.1fms p95=%.1fms\n", q, sc.name, ms[50], ms[94])
		}
	}
	// the runs: by id, an object key, a delivery, a trace, a word of an error that is there and one that is not
	var runID, key, delivery, trace string
	if err := pool.QueryRow(ctx, `SELECT id::text, object_key, envelope->>'delivery_id', trace_id FROM runs
		WHERE object_key <> '' AND received_at > now() - interval '20 days' ORDER BY received_at DESC LIMIT 1`).Scan(&runID, &key, &delivery, &trace); err != nil {
		return err
	}
	for _, q := range []string{runID, key, delivery, trace, "403 Forbidden", "лимит", "zz-nothing"} {
		for _, sc := range scopes {
			do := func() error {
				_, err := j.For(sc.scope).Search(ctx, q, []string{"runs"})
				return err
			}
			for range 10 {
				if err := do(); err != nil {
					return fmt.Errorf("runs %q %s: %w", q, sc.name, err)
				}
			}
			var ms []float64
			for range 100 {
				t := time.Now()
				if err := do(); err != nil {
					return fmt.Errorf("runs %q %s: %w", q, sc.name, err)
				}
				ms = append(ms, float64(time.Since(t).Microseconds())/1000)
			}
			slices.Sort(ms)
			fmt.Printf("SC004 runs    %-12.12q %-8s p50=%.1fms p95=%.1fms\n", q, sc.name, ms[50], ms[94])
		}
	}
	return nil
}
