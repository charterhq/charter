package journal

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The activity of agents for the section "Agents" (spec 012): what goes on now and what went on in
// 24 hours, by agent and scenario. Four queries for any number of agents: the stuck runs (cached, as
// the journal's), the open runs with their waits, the day, and the last finished run of each agent.

// Statuses of a finished run as the state of an agent counts them (data-model.md): failed ones break
// it, neutral ones do not count at all.
const (
	failedStatuses  = `('failed', 'invalid', 'budget_exceeded')`
	neutralStatuses = `('cancelled', 'suspended', 'skipped')`
)

// ScenarioActivity is what goes on in one scenario of an agent.
type ScenarioActivity struct {
	Running   int        `json:"running"`
	Stuck     int        `json:"stuck"`
	Waiting   int        `json:"waiting"`
	DayRuns   int        `json:"day_runs"`
	DayFailed int        `json:"day_failed"`
	LastRunAt *time.Time `json:"last_run_at"`
}

// Finished is the last finished run of an agent that counts (not cancelled, suspended or skipped).
type Finished struct {
	RunID  string    `json:"run_id"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// Day is the runs of an agent in 24 hours and the failed ones among them.
type Day struct {
	Runs   int `json:"runs"`
	Failed int `json:"failed"`
}

// Open is the runs of an agent going on now: all, stuck, and waiting for a person (open waits).
type Open struct {
	Running int `json:"running"`
	Stuck   int `json:"stuck"`
	Waiting int `json:"waiting"`
}

// AgentActivity is what goes on in an agent: the sums over its scenarios, its last run and its last
// finished one.
type AgentActivity struct {
	Day          Day
	Open         Open
	LastRunAt    *time.Time
	LastFinished *Finished
	Scenarios    map[string]*ScenarioActivity
}

// Activity is the activity of the agents named that the scope sees, by agent; an agent it does not
// see, or without runs, has an empty one. ErrUnavailable when the journal does not answer in time.
func (s *Scoped) Activity(ctx context.Context, agents []string) (map[string]*AgentActivity, error) {
	out := make(map[string]*AgentActivity, len(agents))
	for _, a := range agents {
		out[a] = &AgentActivity{Scenarios: map[string]*ScenarioActivity{}}
	}
	if len(agents) == 0 {
		return out, nil
	}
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
	scn := func(a, name string) *ScenarioActivity {
		act := out[a]
		if act.Scenarios[name] == nil {
			act.Scenarios[name] = &ScenarioActivity{}
		}
		return act.Scenarios[name]
	}
	err := s.j.read(ctx, func(tx pgx.Tx) error {
		stuck, err := s.j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		// open runs: running, stuck and waiting for a person, by scenario
		rows, err := tx.Query(ctx, `
			SELECT r.agent, r.scenario, count(*), count(*) FILTER (WHERE r.id::text = ANY($5::text[])), count(w.id)
			FROM runs r LEFT JOIN waits w ON w.run_id = r.id AND w.state = 'open' AND w.kind = 'approval'
			WHERE r.state <> 'done' AND r.agent = ANY($1) AND `+seen+`
			GROUP BY 1, 2`, agents, org, platform, owners, stuck)
		if err != nil {
			return err
		}
		for rows.Next() {
			var a, name string
			var running, st, waiting int
			if err := rows.Scan(&a, &name, &running, &st, &waiting); err != nil {
				rows.Close()
				return err
			}
			sa := scn(a, name)
			sa.Running, sa.Stuck, sa.Waiting = running, st, waiting
			o := &out[a].Open
			o.Running += running
			o.Stuck += st
			o.Waiting += waiting
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// the day: runs and failed ones of 24 hours, by scenario (the covering index of the journal)
		rows, err = tx.Query(ctx, `
			SELECT r.agent, r.scenario, count(*), count(*) FILTER (WHERE r.state = 'done' AND r.status IN `+failedStatuses+`),
			       max(r.received_at)
			FROM runs r
			WHERE r.received_at >= now() - interval '24 hours' AND r.agent = ANY($1) AND `+seen+`
			GROUP BY 1, 2`, agents, org, platform, owners)
		if err != nil {
			return err
		}
		for rows.Next() {
			var a, name string
			var runs, failed int
			var last time.Time
			if err := rows.Scan(&a, &name, &runs, &failed, &last); err != nil {
				rows.Close()
				return err
			}
			sa := scn(a, name)
			sa.DayRuns, sa.DayFailed, sa.LastRunAt = runs, failed, &last
			out[a].Day.Runs += runs
			out[a].Day.Failed += failed
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// the last run of each agent and its last finished one that counts (by agent and time)
		rows, err = tx.Query(ctx, `
			SELECT a.name, lr.received_at, lf.id::text, lf.status, lf.at
			FROM unnest($1::text[]) a(name)
			LEFT JOIN LATERAL (SELECT r.received_at FROM runs r WHERE r.agent = a.name AND `+seen+`
			                   ORDER BY r.received_at DESC LIMIT 1) lr ON true
			LEFT JOIN LATERAL (SELECT r.id, r.status, coalesce(r.finished_at, r.received_at) AS at FROM runs r
			                   WHERE r.agent = a.name AND r.state = 'done' AND r.status NOT IN `+neutralStatuses+` AND `+seen+`
			                   ORDER BY r.received_at DESC LIMIT 1) lf ON true`, agents, org, platform, owners)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			var last *time.Time
			var id, status *string
			var at *time.Time
			if err := rows.Scan(&a, &last, &id, &status, &at); err != nil {
				return err
			}
			out[a].LastRunAt = last
			if id != nil {
				out[a].LastFinished = &Finished{RunID: *id, Status: *status, At: *at}
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
