package journal

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	var org any = s.scope.Org()
	if s.scope.Everything() {
		org = nil
	}
	platform, owners := s.scope.Platform(), s.scope.Owners()
	if owners == nil {
		owners = []uuid.UUID{}
	}
	// the scope as a condition on runs r: $2 organization (NULL: everything), $3 platform, $4 owners (access.AgentSeen)
	const seen = `($2::uuid IS NULL OR r.agent IN (SELECT name FROM agents WHERE org_id = $2::uuid AND ($3 OR owner_id = ANY($4::uuid[]))))`
	err := s.j.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT ON (r.scenario) r.scenario, r.id::text, r.state,
			       extract(epoch FROM now() - coalesce(r.started_at, r.received_at))::int, r.cost, r.cost_unknown,
			       (SELECT count(*) FROM run_steps m WHERE m.run_id = r.id AND m.kind = 'model_call'), c.name
			FROM runs r
			LEFT JOIN LATERAL (SELECT s.name FROM run_steps s WHERE s.run_id = r.id AND s.kind IN ('tool_call', 'action')
			                   ORDER BY s.seq DESC LIMIT 1) c ON true
			WHERE r.agent = $1 AND r.state <> 'done' AND `+seen+`
			ORDER BY r.scenario, r.received_at DESC`, agent, org, platform, owners)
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
		rows, err = tx.Query(ctx, `
			SELECT n.name, lr.received_at FROM unnest($5::text[]) n(name)
			LEFT JOIN LATERAL (SELECT r.received_at FROM runs r WHERE r.agent = $1 AND r.scenario = n.name AND `+seen+`
			                   ORDER BY r.received_at DESC LIMIT 1) lr ON true`, agent, org, platform, owners, scenarios)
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
