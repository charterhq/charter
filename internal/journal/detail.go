package journal

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
)

// sinceOverlap is how far back a poll with since looks again: a row written in a transaction that
// committed after the poll read still has its time from before.
const sinceOverlap = 15 * time.Second

// RunDetail is the row of a run with what only the detail shows.
type RunDetail struct {
	Run
	// Skills are the skills of the version the run ran on.
	Skills          []Skill `json:"skills"`
	Error           string  `json:"error"`
	TokensCached    int64   `json:"tokens_cached"`
	TokensReasoning int64   `json:"tokens_reasoning"`
	ToolCalls       int     `json:"tool_calls"`
	ToolErrors      int     `json:"tool_errors"`
	Provider        string  `json:"provider"`
	FinishReason    string  `json:"finish_reason"`
	Version         string  `json:"version"`
	ObjectKey       string  `json:"object_key"`
	StepCount       *int    `json:"step_count"`
	// Talk: the run answers in a talk of a person in the UI (conversation_id).
	Talk bool `json:"talk,omitempty"`
	// Shadow: the answer goes to the channel of the shadow alone, and nowhere when none is chosen.
	Shadow bool `json:"shadow,omitempty"`
	// ContentClosed: the run is of a talk of another person: what was said, the errors and the data of
	// the events are not given.
	ContentClosed bool `json:"content_closed,omitempty"`
}

// Wait is the last wait of a run.
type Wait struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Deadline time.Time `json:"deadline"`
	State    string    `json:"state"`
}

// Sum is what a step and the steps under it consumed.
type Sum struct {
	Cost        float64 `json:"cost"`
	TokensIn    int64   `json:"tokens_in"`
	TokensOut   int64   `json:"tokens_out"`
	CostUnknown bool    `json:"cost_unknown"`
}

// Step is a row of run_steps without its body; Body is the state of the body: stored, expired, none.
type Step struct {
	Seq             int64      `json:"seq"`
	ParentSeq       *int64     `json:"parent_seq"`
	Kind            string     `json:"kind"`
	State           string     `json:"state"`
	Entry           int        `json:"entry"`
	Attempt         int        `json:"attempt"`
	Status          string     `json:"status"`
	Name            string     `json:"name"`
	Error           string     `json:"error"`
	Model           *string    `json:"model"`
	Provider        *string    `json:"provider"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	TokensIn        *int64     `json:"tokens_in"`
	TokensOut       *int64     `json:"tokens_out"`
	TokensCached    *int64     `json:"tokens_cached"`
	TokensReasoning *int64     `json:"tokens_reasoning"`
	Cost            *float64   `json:"cost"`
	Body            string     `json:"body"`
	Sum             Sum        `json:"sum"`

	updated time.Time
}

// Event is a row of journal_events of the run.
type Event struct {
	ID      int64           `json:"id"`
	At      time.Time       `json:"at"`
	Kind    string          `json:"kind"`
	StepSeq *int64          `json:"step_seq"`
	Data    json.RawMessage `json:"data"`
}

// OutcomeView is a result of a run with its words from the current version of the agent (nil when it
// does not name the id any more), its source and time; Accepted says whether it became the result.
type OutcomeView struct {
	ID       string    `json:"id"`
	Label    *string   `json:"label"`
	Polarity string    `json:"polarity"`
	Source   string    `json:"source"`
	Accepted *bool     `json:"accepted,omitempty"`
	At       time.Time `json:"at"`
}

// RatingView is a row of the history of ratings: a person's thumb up or down, or a rating taken back
// (value null, revoked).
type RatingView struct {
	Person  string    `json:"person"`
	Value   *string   `json:"value"`
	At      time.Time `json:"at"`
	Revoked bool      `json:"revoked"`
}

// Skill is a skill of the version of a run: a folder of the package (Source empty) or of a skill
// source at a tag.
type Skill struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Digest  string `json:"digest"`
	// OwnerVersion is metadata.version of the skill's SKILL.md; empty for versions published before it.
	OwnerVersion string `json:"owner_version,omitempty"`
}

// Change is a step of the plan of a run: what it changes and what became of it.
type Change struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Function  string `json:"function"`
	Important bool   `json:"important"`
	// State and Reason are of run.StepState; Detail is the id of the step the reason is about, or what refused it.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// By is who decided on it: the list of the scenario, or the model while it worked; Target is what it changed then.
	By     string `json:"by"`
	Target string `json:"target,omitempty"`
}

// Detail is a run with its steps and the events of its journal.
type Detail struct {
	Run  RunDetail `json:"run"`
	Wait *Wait     `json:"wait"`
	// Changes are the steps of a run that makes several changes, in their order.
	Changes        []Change      `json:"changes,omitempty"`
	Outcome        *OutcomeView  `json:"outcome"`
	OutcomeHistory []OutcomeView `json:"outcome_history"`
	Ratings        []RatingView  `json:"ratings"`
	Steps          []Step        `json:"steps"`
	StepsTotal     int           `json:"steps_total"`
	StepsTruncated bool          `json:"steps_truncated"`
	Events         []Event       `json:"events"`
	Legacy         bool          `json:"legacy"`
	AsOf           time.Time     `json:"as_of"`
}

// Detail reads a run. With since only steps and events changed after since − 15s come; the sums
// still cover the whole run.
func (j *Reader) detail(ctx context.Context, scope access.Scope, id string, since *time.Time) (Detail, error) {
	d := Detail{OutcomeHistory: []OutcomeView{}, Ratings: []RatingView{}, Steps: []Step{}, Events: []Event{}}
	err := j.read(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&d.AsOf); err != nil {
			return err
		}
		r := &d.Run
		stuck, err := j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		q := &query{args: []any{id}}
		cols, open := runColumns(q, stuck), access.RunOpen("r", q.arg, scope)
		run, err := scanRun(tx.QueryRow(ctx, `
			SELECT `+cols+`, r.error, r.tokens_cached, r.tokens_reasoning, r.tool_calls, r.tool_errors, r.provider,
			       r.finish_reason, v.version, r.object_key, r.steps, coalesce(v.package -> 'skills', '[]'), NOT `+open+`, r.conversation_id IS NOT NULL, r.shadow
			FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id WHERE r.id = $1::uuid`, q.args...),
			&r.Error, &r.TokensCached, &r.TokensReasoning, &r.ToolCalls, &r.ToolErrors, &r.Provider, &r.FinishReason,
			&r.Version, &r.ObjectKey, &r.StepCount, &r.Skills, &r.ContentClosed, &r.Talk, &r.Shadow)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		r.Run = run
		if r.ContentClosed {
			r.Error = ""
		}
		d.Legacy = r.StepCount == nil
		if err := j.ratings(ctx, tx, id, &d); err != nil {
			return err
		}
		if err := j.outcomes(ctx, tx, id, &d); err != nil {
			return err
		}

		var w Wait
		err = tx.QueryRow(ctx, `SELECT id::text, kind, deadline, state FROM waits WHERE run_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, id).
			Scan(&w.ID, &w.Kind, &w.Deadline, &w.State)
		switch {
		case err == nil:
			d.Wait = &w
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}

		changes, err := tx.Query(ctx, `
			SELECT d.step, coalesce((SELECT a ->> 'title' FROM jsonb_array_elements(v.package -> 'scenarios' -> r.scenario -> 'actions') a WHERE a ->> 'id' = d.step), CASE WHEN d.step LIKE '~%' THEN coalesce(nullif(d.bound ->> 'function_title', ''), d.function) END, d.step),
			       d.function, coalesce(d.important, false), coalesce(d.state, ''), coalesce(d.reason, ''), CASE WHEN $2 AND d.state = 'refused' THEN '' ELSE coalesce(d.detail, '') END,
			       CASE WHEN d.step LIKE '~%' THEN 'model' ELSE 'list' END, CASE WHEN d.step LIKE '~%' THEN coalesce(d.bound ->> 'target', '') ELSE '' END
			FROM drafts d JOIN runs r ON r.id = d.run_id JOIN agent_versions v ON v.id = r.agent_version_id
			WHERE d.run_id = $1::uuid AND d.step IS NOT NULL ORDER BY d.idx NULLS FIRST, length(d.step), d.step`, id, r.ContentClosed)
		if err != nil {
			return err
		}
		if d.Changes, err = pgx.CollectRows(changes, pgx.RowToStructByPos[Change]); err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `
			SELECT s.seq, s.parent_seq, s.kind, s.state, s.entry, s.attempt, s.status, s.name, s.error, s.model, s.provider,
			       s.started_at, s.finished_at, s.tokens_in, s.tokens_out, s.tokens_cached, s.tokens_reasoning, s.cost, s.updated_at,
			       s.has_body, b.run_id IS NOT NULL
			FROM run_steps s LEFT JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq
			WHERE s.run_id = $1::uuid ORDER BY s.seq`, id)
		if err != nil {
			return err
		}
		var steps []Step
		for rows.Next() {
			var s Step
			var has, stored bool
			if err := rows.Scan(&s.Seq, &s.ParentSeq, &s.Kind, &s.State, &s.Entry, &s.Attempt, &s.Status, &s.Name, &s.Error,
				&s.Model, &s.Provider, &s.StartedAt, &s.FinishedAt, &s.TokensIn, &s.TokensOut, &s.TokensCached,
				&s.TokensReasoning, &s.Cost, &s.updated, &has, &stored); err != nil {
				rows.Close()
				return err
			}
			s.Body = bodyState(has, stored)
			if r.ContentClosed {
				s.Body, s.Error = bodyState(false, false), ""
			}
			steps = append(steps, s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		sums(steps)
		d.StepsTotal = len(steps)
		steps, d.StepsTruncated = shown(steps)
		for _, s := range steps {
			if since == nil || s.updated.After(since.Add(-sinceOverlap)) {
				d.Steps = append(d.Steps, s)
			}
		}

		eq, args := `SELECT id, at, kind, step_seq, data FROM journal_events WHERE run_id = $1::uuid ORDER BY id`, []any{id}
		if since != nil {
			eq, args = `SELECT id, at, kind, step_seq, data FROM journal_events WHERE run_id = $1::uuid AND at > $2 ORDER BY id`,
				[]any{id, since.Add(-sinceOverlap)}
		}
		evs, err := tx.Query(ctx, eq, args...)
		if err != nil {
			return err
		}
		defer evs.Close()
		for evs.Next() {
			var e Event
			if err := evs.Scan(&e.ID, &e.At, &e.Kind, &e.StepSeq, &e.Data); err != nil {
				return err
			}
			if r.ContentClosed {
				e.Data = json.RawMessage(`{}`)
			}
			d.Events = append(d.Events, e)
		}
		return evs.Err()
	})
	return d, err
}

// sums fills the sum of each step over its subtree in one pass from the last step back: a step is
// written after the stage it is under.
func sums(steps []Step) {
	at := make(map[int64]int, len(steps))
	for i, s := range steps {
		at[s.Seq] = i
	}
	for i := len(steps) - 1; i >= 0; i-- {
		s := &steps[i]
		if s.Cost != nil {
			s.Sum.Cost += *s.Cost
		} else if s.Kind == "model_call" {
			s.Sum.CostUnknown = true
		}
		if s.TokensIn != nil {
			s.Sum.TokensIn += *s.TokensIn
		}
		if s.TokensOut != nil {
			s.Sum.TokensOut += *s.TokensOut
		}
		if s.ParentSeq == nil {
			continue
		}
		if p, ok := at[*s.ParentSeq]; ok && p < i {
			ps := &steps[p].Sum
			ps.Cost += s.Sum.Cost
			ps.TokensIn += s.Sum.TokensIn
			ps.TokensOut += s.Sum.TokensOut
			ps.CostUnknown = ps.CostUnknown || s.Sum.CostUnknown
		}
	}
}

// Limits of the display rule: a run with more steps shows its stages, its failed steps with their
// ancestors and the last steps.
const (
	showAll  = 5000
	showLast = 1000
)

// shown applies the display rule to the steps of a run in seq order; the sums are already counted
// over all of them. It says whether steps were left out.
func shown(steps []Step) ([]Step, bool) {
	if len(steps) <= showAll {
		return steps, false
	}
	at := make(map[int64]int, len(steps))
	for i, s := range steps {
		at[s.Seq] = i
	}
	keep := make([]bool, len(steps))
	for i := len(steps) - showLast; i < len(steps); i++ {
		keep[i] = true
	}
	for i, s := range steps {
		if s.Kind == "stage" {
			keep[i] = true
		}
		if s.Status != "failed" {
			continue
		}
		// the step and every step above it; a parent is written before its child
		for j := i; ; {
			keep[j] = true
			p := steps[j].ParentSeq
			if p == nil {
				break
			}
			k, ok := at[*p]
			if !ok || k >= j {
				break
			}
			j = k
		}
	}
	out := make([]Step, 0, showLast+64)
	for i, s := range steps {
		if keep[i] {
			out = append(out, s)
		}
	}
	return out, true
}

// ratings reads the history of the ratings of the run, oldest first.
func (j *Reader) ratings(ctx context.Context, tx pgx.Tx, id string, d *Detail) error {
	rows, err := tx.Query(ctx, `
		SELECT person, CASE value WHEN 1 THEN 'up' WHEN -1 THEN 'down' END, at
		FROM run_ratings WHERE run_id = $1::uuid ORDER BY id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v RatingView
		if err := rows.Scan(&v.Person, &v.Value, &v.At); err != nil {
			return err
		}
		v.Revoked = v.Value == nil
		d.Ratings = append(d.Ratings, v)
	}
	return rows.Err()
}

// outcomes reads the result of the run and its history, oldest first.
func (j *Reader) outcomes(ctx context.Context, tx pgx.Tx, id string, d *Detail) error {
	rows, err := tx.Query(ctx, `SELECT outcome, polarity, source, accepted, at FROM run_outcomes WHERE run_id = $1::uuid ORDER BY id`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var o OutcomeView
		var acc bool
		if err := rows.Scan(&o.ID, &o.Polarity, &o.Source, &acc, &o.At); err != nil {
			rows.Close()
			return err
		}
		o.Accepted = &acc
		d.OutcomeHistory = append(d.OutcomeHistory, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	r := d.Run
	if r.Outcome != nil {
		o := OutcomeView{ID: *r.Outcome, Polarity: deref(r.OutcomePolarity), Source: deref(r.OutcomeSource)}
		if err := tx.QueryRow(ctx, `SELECT outcome_at FROM runs WHERE id = $1::uuid`, id).Scan(&o.At); err != nil {
			return err
		}
		d.Outcome = &o
	}
	if d.Outcome == nil && len(d.OutcomeHistory) == 0 {
		return nil
	}
	all, err := j.outcomeLabels(ctx, tx)
	if err != nil {
		return err
	}
	if d.Outcome != nil {
		d.Outcome.Label = label(all, r.Agent, d.Outcome.ID)
		d.Run.OutcomeLabel = d.Outcome.Label
	}
	for i := range d.OutcomeHistory {
		d.OutcomeHistory[i].Label = label(all, r.Agent, d.OutcomeHistory[i].ID)
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
