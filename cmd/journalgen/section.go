package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
)

// section turns the made-up agents into a stand of the agents section (spec 012): every version
// carries the package in dir (its scenarios and connections), the runs take its first scenario, and
// the agents differ in turn – one stopped, one with an open wait, one declaring active and granted
// live, one granted shadow, one declaring active without a grant (it waits for the grant); every
// seventh has a newer version past the surface of its grant, every eleventh is stopped on its
// connection only. Run it on a fresh database: filling twice doubles the runs.
func section(ctx context.Context, pool *pgxpool.Pool, dir string) error {
	l, problems, err := publish.FromFS(ctx, os.DirFS(dir), nil, nil, publish.FetchNone)
	if problems != nil {
		return fmt.Errorf("package %s has problems:\n%w", dir, problems)
	}
	if err != nil {
		return err
	}
	var p run.Package
	if err := json.Unmarshal(l.Stored, &p); err != nil {
		return err
	}
	if len(p.Scenarios) == 0 || len(p.Connections) == 0 {
		return fmt.Errorf("package %s: a scenario and a connection are needed", dir)
	}
	scenario := sortedKeys(p.Scenarios)[0]
	conn := sortedKeys(p.Connections)[0]
	// the variants change the stored package as JSON, so what run.Package does not decode (the card of
	// the agent: its description) stays: a newer version whose reply channel moved, the surface of the
	// grant does not hold it; the same package declaring its connections active
	variant := func(change func(c map[string]any)) ([]byte, error) {
		var raw map[string]any
		if err := json.Unmarshal(l.Stored, &raw); err != nil {
			return nil, err
		}
		conns, _ := raw["connections"].(map[string]any)
		for _, c := range conns {
			change(c.(map[string]any))
		}
		return json.Marshal(raw)
	}
	newerJSON, err := variant(func(c map[string]any) {
		ch, _ := c["channels"].(map[string]any)
		if ch == nil {
			ch = map[string]any{}
			c["channels"] = ch
		}
		reply, _ := ch["reply"].(string)
		ch["reply"] = reply + "-next"
	})
	if err != nil {
		return err
	}
	activeJSON, err := variant(func(c map[string]any) { c["status"] = run.ConnActive })
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_versions SET package = $1`, []byte(l.Stored)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runs SET scenario = $1, connection = $2`, scenario, conn); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM waits WHERE state = 'open'; DELETE FROM switches; DELETE FROM connection_live`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT v.agent, v.id FROM agent_versions v WHERE v.version = '1.0.0' ORDER BY v.agent`)
		if err != nil {
			return err
		}
		type ver struct {
			agent string
			id    uuid.UUID
		}
		var vs []ver
		for rows.Next() {
			var v ver
			if err := rows.Scan(&v.agent, &v.id); err != nil {
				return err
			}
			vs = append(vs, v)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		by := audit.System("journalgen")
		surface, err := json.Marshal(run.SurfaceOf(p, conn))
		if err != nil {
			return err
		}
		for k, v := range vs {
			switch k % 5 {
			case 0:
				// every other one is paused instead of stopped
				state, why := "off_owner", "made up: stopped"
				if k%10 == 5 {
					state, why = "paused_owner", "made up: paused"
				}
				if _, err := tx.Exec(ctx, `INSERT INTO switches (agent, state, reason, changed_by) VALUES ($1, $2, $3, 'journalgen')`, v.agent, state, why); err != nil {
					return err
				}
			case 1:
				if _, err := tx.Exec(ctx, `
					WITH r AS (UPDATE runs SET state = 'approving' WHERE id = (
						SELECT id FROM runs WHERE agent = $1 AND state NOT IN ('done') ORDER BY received_at DESC LIMIT 1) RETURNING id)
					, d AS (INSERT INTO drafts (id, run_id, action, fingerprint, initiator)
					        SELECT gen_random_uuid(), r.id, '{"function": "jira.create_issue"}', 'fp-' || r.id, 'journalgen' FROM r RETURNING id, run_id)
					INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
					SELECT gen_random_uuid(), d.run_id, 'approval', d.id, now() + interval '1 day', 'cancel', 'open' FROM d`, v.agent); err != nil {
					return err
				}
			}
			if k%5 == 2 || k%5 == 4 {
				if _, err := tx.Exec(ctx, `UPDATE agent_versions SET package = $2 WHERE id = $1`, v.id, activeJSON); err != nil {
					return err
				}
			}
			mode := ""
			switch k % 5 {
			case 2:
				mode = run.GrantLive
			case 1, 3:
				mode = run.GrantShadow
			}
			if mode != "" {
				if _, err := tx.Exec(ctx, `
					INSERT INTO connection_live (agent, connection, version_id, mode, reply_redirect, surface, approved_by, approved_at)
					VALUES ($1, $2, $3, $4, true, $5, `+serviceAccount+`, now())`, v.agent, conn, v.id, mode, surface); err != nil {
					return err
				}
			}
			if k%7 == 0 {
				if _, err := tx.Exec(ctx, `
					INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
					VALUES (gen_random_uuid(), $1, '1.1.0', 'gen', 'gen-next-' || $1, $2, now() + interval '1 second')
					ON CONFLICT DO NOTHING`, v.agent, newerJSON); err != nil {
					return err
				}
			}
			if k%11 == 4 {
				if _, err := tx.Exec(ctx, `INSERT INTO switches (agent, connection, state, reason, changed_by) VALUES ($1, $2, 'off_owner', 'made up: one connection', 'journalgen')`, v.agent, conn); err != nil {
					return err
				}
			}
		}
		log.Printf("section: %d agents on %s (scenario %s, connection %s)", len(vs), l.Package.Agent.Metadata.Name, scenario, conn)
		// the section switches agents off and on: made up, and said so
		return audit.Write(ctx, tx, by.Entry(audit.Switch, "", map[string]any{"agents": len(vs), "generated": true}))
	})
}

// serviceAccount is the service account in SQL, as in internal/run.
const serviceAccount = `(SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')`

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
