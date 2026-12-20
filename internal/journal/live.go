package journal

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
)

// LiveRun is what the freshest running run of a scenario does now (spec 012, FR-003a): words of the
// journal only – the name of its last call of a function, else the step of the machine.
type LiveRun struct {
	RunID    string    `json:"run_id"`
	Doing    string    `json:"doing"`
	Step     int       `json:"step"`
	ElapsedS int       `json:"elapsed_s"`
	Cost     *float64  `json:"cost,omitempty"`
	Call     *LiveCall `json:"call"`
}

// LiveCall is the last call of a function by a run: the system (the part before the dot) and the function.
type LiveCall struct {
	System   string `json:"system"`
	Function string `json:"function"`
}

// Live is the freshest running run of each scenario of agent that goes on now, by scenario, and the
// last run of each of scenarios (nil – never): one query each for the agent, whatever the number of
// scenarios. The step is the count of calls of the model so far (runs.model_calls lags until the end
// of a stage); the cost lags by one call of the model and is not given when the journal does not know it.
func (s *Scoped) Live(ctx context.Context, agent string, scenarios []string) (map[string]*LiveRun, map[string]*time.Time, error) {
	live := map[string]*LiveRun{}
	last := map[string]*time.Time{}
	// $1 the agent, then the scope as a condition on runs r
	args := access.Args{agent}
	seen := access.RowSeen("r", args.Arg, s.scope)
	err := s.j.read(s.plan(ctx), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT ON (r.scenario) r.scenario, r.id::text, r.state,
			       extract(epoch FROM now() - coalesce(r.started_at, r.received_at))::int, r.cost, r.cost_unknown,
			       (SELECT count(*) FROM run_steps m WHERE m.run_id = r.id AND m.kind = 'model_call'), c.name
			FROM runs r
			LEFT JOIN LATERAL (SELECT s.name FROM run_steps s WHERE s.run_id = r.id AND s.kind IN ('tool_call', 'action')
			                   ORDER BY s.seq DESC LIMIT 1) c ON true
			WHERE r.agent = $1 AND r.state <> 'done' AND `+seen+`
			ORDER BY r.scenario, r.received_at DESC`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var scn, state string
			var l LiveRun
			var cost float64
			var unknown bool
			var call *string
			if err := rows.Scan(&scn, &l.RunID, &state, &l.ElapsedS, &cost, &unknown, &l.Step, &call); err != nil {
				rows.Close()
				return err
			}
			l.Doing = state
			if call != nil && *call != "" {
				l.Doing = *call
				sys, fn, ok := strings.Cut(*call, ".")
				if !ok {
					sys, fn = "", *call
				}
				l.Call = &LiveCall{System: sys, Function: fn}
			}
			if !unknown {
				l.Cost = &cost
			}
			live[scn] = &l
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		withScenarios := slices.Clone(args)
		names := withScenarios.Arg(scenarios)
		rows, err = tx.Query(ctx, `
			SELECT n.name, lr.received_at FROM unnest(`+names+`::text[]) n(name)
			LEFT JOIN LATERAL (SELECT r.received_at FROM runs r WHERE r.agent = $1 AND r.scenario = n.name AND `+seen+`
			                   ORDER BY r.received_at DESC LIMIT 1) lr ON true`, withScenarios...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var at *time.Time
			if err := rows.Scan(&name, &at); err != nil {
				return err
			}
			last[name] = at
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	return live, last, nil
}
