package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/robfig/cron/v3"

	"github.com/charterhq/charter/internal/tenant"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// ParseSchedule parses a five-field cron or a descriptor (@hourly, @every 10m). A "CRON_TZ=Area/City "
// prefix sets the time zone of the schedule, otherwise loc is used.
func ParseSchedule(spec string, loc *time.Location) (cron.Schedule, error) {
	s, err := cronParser.Parse(spec)
	if err != nil {
		return nil, err
	}
	if ss, ok := s.(*cron.SpecSchedule); ok && ss.Location == time.Local && loc != nil {
		ss.Location = loc
	}
	return s, nil
}

type scheduleArgs struct{}

func (scheduleArgs) Kind() string { return "charter_schedule_tick" }

// InsertOpts: a failed tick is not retried, the next one covers its window.
func (scheduleArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

type scheduleWorker struct {
	river.WorkerDefaults[scheduleArgs]
	e *Engine
}

func (w *scheduleWorker) Work(ctx context.Context, _ *river.Job[scheduleArgs]) error {
	_, err := w.e.Tick(ctx)
	return err
}

// Due is a schedule occurrence the tick launched or found already launched.
type Due struct {
	Agent, Connection, Scenario, Source string
	At                                  time.Time
	RunID                               string
	Duplicate                           bool
}

// Tick launches the schedule triggers due since the lookback window began. Each occurrence has a
// fixed delivery ID, so a repeated tick, a second core or a restart do not launch it twice.
func (e *Engine) Tick(ctx context.Context) ([]Due, error) { return e.TickAt(ctx, e.now()) }

// TickAt is Tick at a given time.
func (e *Engine) TickAt(ctx context.Context, now time.Time) ([]Due, error) {
	var out []Due
	err := e.eachOrg(ctx, func(ctx context.Context, agents []string) error {
		conns, err := connectionVersionsOf(ctx, e.pool, agents, e.log.Warn)
		if err != nil {
			return err
		}
		for _, agent := range sortedNames(conns) {
			for _, c := range conns[agent] {
				out = append(out, e.tickConn(ctx, c.connVersion, now)...)
			}
		}
		return nil
	})
	return out, err
}

// eachOrg calls f in the context of each organization with the agents of its own (not the shared
// ones of the default organization: their work is of the default organization): work found over every
// organization is done in the organization it is of.
func (e *Engine) eachOrg(ctx context.Context, f func(ctx context.Context, agents []string) error) error {
	rows, err := e.pool.Query(tenant.System(ctx, tenant.Work), `SELECT org_id, array_agg(name ORDER BY name) FROM agents GROUP BY org_id ORDER BY org_id`)
	if err != nil {
		return err
	}
	type orgAgents struct {
		Org    uuid.UUID
		Agents []string
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orgAgents])
	if err != nil {
		return err
	}
	for _, o := range all {
		if err := f(tenant.With(ctx, o.Org), o.Agents); err != nil {
			return err
		}
	}
	return nil
}

// tickConn launches the schedule triggers of one connection due in the window.
func (e *Engine) tickConn(ctx context.Context, a connVersion, now time.Time) []Due {
	var out []Due
	// each connection by the version it runs on: a version waiting for a grant adds no schedule
	for _, d := range dueOccurrences(a.agent, a.only(), now.Add(-e.lookback), now, e.loc, e.log.Warn) {
		if before, err := e.beforeVersion(ctx, a, d); err != nil {
			e.log.Warn("schedule: the time of the version is not read, the next tick tries again", "agent", d.Agent, "err", err)
			continue
		} else if before {
			continue
		}
		ct := a.cv.Package.Connections[d.Connection].Triggers[d.Source]
		payload := json.RawMessage(`{}`)
		if len(ct.Input) > 0 {
			payload = ct.Input
		}
		env := Envelope{
			DeliveryID: fmt.Sprintf("%s/%s/%s/%s@%s", d.Agent, d.Connection, d.Scenario, d.Source, d.At.UTC().Format(time.RFC3339)),
			Trigger:    Trigger{Type: "schedule", Source: d.Source},
			Connection: d.Connection,
			Initiator:  Initiator{Kind: "system", ID: "scheduler"},
			Payload:    payload,
		}
		id, dup, err := e.Accept(ctx, d.Agent, d.Scenario, env)
		if err != nil {
			e.log.Warn("schedule: launch failed", "agent", d.Agent, "connection", d.Connection, "scenario", d.Scenario, "err", err)
			continue
		}
		d.RunID, d.Duplicate = id, dup
		if !dup {
			e.log.Info("schedule: launched", "agent", d.Agent, "connection", d.Connection, "scenario", d.Scenario,
				"source", d.Source, "at", d.At, "run_id", id)
		}
		out = append(out, d)
	}
	return out
}

// beforeVersion says whether an occurrence was due before the version the connection runs on was published, and no version
// of that time had it: the window looks back for what a core that was away missed, not for what nobody had asked for yet.
func (e *Engine) beforeVersion(ctx context.Context, a connVersion, d Due) (bool, error) {
	var early bool
	if err := e.pool.QueryRow(ctx, `SELECT created_at > $2 FROM agent_versions WHERE id = $1`, a.cv.VersionID, d.At).Scan(&early); err != nil || !early {
		return false, err
	}
	var stored json.RawMessage
	err := e.pool.QueryRow(ctx, `SELECT v.package FROM agent_versions v JOIN agent_versions now ON now.id = $1 AND now.agent = v.agent
		WHERE v.created_at <= $2 ORDER BY v.created_at DESC LIMIT 1`, a.cv.VersionID, d.At).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var p Package
	if err := json.Unmarshal(stored, &p); err != nil {
		return false, err
	}
	for _, was := range dueOccurrences(d.Agent, p, d.At.Add(-time.Second), d.At, e.loc, e.log.Warn) {
		if was.Connection == d.Connection && was.Scenario == d.Scenario && was.Source == d.Source {
			return false, nil
		}
	}
	return true, nil
}

// dueOccurrences lists schedule occurrences in (from, to] for the connections of a package.
func dueOccurrences(agent string, p Package, from, to time.Time, loc *time.Location, warn func(string, ...any)) []Due {
	var out []Due
	for _, s := range cronsOf(agent, p, loc, warn) {
		for at := s.schedule.Next(from); !at.IsZero() && !at.After(to); at = s.schedule.Next(at) {
			d := s.Due
			d.At = at
			out = append(out, d)
		}
	}
	return out
}

// startSchedule is a schedule trigger of a connection that is not paused; At of Due is empty.
type startSchedule struct {
	Due
	schedule cron.Schedule
}

// cronsOf are the schedules the connections of a package start by.
func cronsOf(agent string, p Package, loc *time.Location, warn func(string, ...any)) []startSchedule {
	var out []startSchedule
	for cname, c := range p.Connections {
		if c.Status == ConnPaused {
			continue
		}
		for _, sname := range c.Scenarios {
			for _, t := range p.Scenarios[sname].Triggers {
				ct, bound := c.Triggers[t.Source]
				if t.Type != "schedule" || !bound {
					continue
				}
				spec := t.Schedule
				if ct.Schedule != "" {
					spec = ct.Schedule
				}
				s, err := ParseSchedule(spec, loc)
				if err != nil {
					warn("schedule: bad cron", "agent", agent, "connection", cname, "scenario", sname, "cron", spec, "err", err)
					continue
				}
				out = append(out, startSchedule{Due: Due{Agent: agent, Connection: cname, Scenario: sname, Source: t.Source}, schedule: s})
			}
		}
	}
	return out
}
