package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/gather"
)

// What a scenario has the core read before its model (spec 044): the records come in the input, whole and the same every
// time, and the model spends neither a step nor a thought on finding them.

// eventGathered tells what the run read before its model: {"sources": [{"id", "count", "total", "complete", "why", "absent"}]}.
const eventGathered = "run.gathered"

// kindGather is a step of the journal: one source, its calls are under it.
const kindGather = "gather"

// gathered is what a source came to, for the journal: without the records.
type gathered struct {
	ID       string   `json:"id"`
	Count    int      `json:"count"`
	Total    *int     `json:"total,omitempty"`
	Complete bool     `json:"complete"`
	Why      string   `json:"why,omitempty"`
	Absent   []string `json:"absent,omitempty"` // fields no record has
}

// gather reads the sources of the scenario into the input. A failure nothing repairs ends the run; one that may pass is
// an error, and the stage is repeated from its start.
func (e *Engine) gather(ctx context.Context, r runRow, w *stepWriter, input json.RawMessage) (json.RawMessage, *outcome, error) {
	if len(r.Scn.Gather) == 0 {
		return input, nil, nil
	}
	fail := func(id string, err error) (json.RawMessage, *outcome, error) {
		text := err.Error()
		if id != "" {
			id = " " + id
		}
		text = "gather" + id + ": " + text
		return nil, &outcome{next: Recording, status: StatusFailed, errText: text}, nil
	}
	g, ok := e.drv.Tools.(driver.Gatherer)
	if !ok {
		out := notConfigured(r.State, &driver.ErrNotConfigured{Port: "tools", Missing: []string{"an integrations registry"}})
		return nil, &out, nil
	}
	// half of the step: the other is for what the stage does besides, and for writing it
	gctx, cancel := ctx, context.CancelFunc(func() {})
	if at, ok := ctx.Deadline(); ok {
		gctx, cancel = context.WithTimeout(ctx, time.Until(at)/2)
	}
	defer cancel()
	scope := e.toolScope(r, driver.ViaGather)
	got, told, left := map[string]gather.Result{}, []gathered{}, gather.MaxPages-len(r.Scn.Gather)
	for _, s := range r.Scn.Gather {
		res, err := e.gatherOne(gctx, g, scope, w, s, &left)
		var ge *driver.GatherError
		var nc *driver.ErrNotConfigured
		switch {
		case errors.As(err, &nc):
			out := notConfigured(r.State, nc)
			return nil, &out, nil
		case errors.As(err, &ge) && ge.Kind != driver.GatherUnavailable:
			return fail(s.ID, err)
		case err != nil:
			return nil, nil, fmt.Errorf("gather %s: %w", s.ID, err)
		}
		got[s.ID] = res
		told = append(told, gathered{s.ID, res.Count, res.Total, res.Complete, res.Why, res.Absent})
	}
	full, err := gather.Into(input, got)
	if err != nil {
		return fail("", &driver.GatherError{Kind: driver.GatherBadAnswer, Text: err.Error()})
	}
	tell := func(ctx context.Context, tx pgx.Tx) error {
		return e.writeEvent(ctx, tx, journalEvent{Kind: eventGathered, RunID: &r.ID, StepSeq: stageSeq(r), Agent: r.Agent, Scenario: r.Scenario, Data: map[string]any{"sources": told}})
	}
	if id, ok := gather.EmptyOutcome(r.Scn.Gather, got); ok {
		return nil, &outcome{next: Recording, status: StatusOK, apply: func(ctx context.Context, tx pgx.Tx) error {
			if err := tell(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE runs SET input = $2 WHERE id = $1`, r.ID, []byte(e.mask.In(ctx).JSON(full))); err != nil {
				return err
			}
			if o, ok := r.Scn.outcome(id); ok {
				return setOutcome(ctx, tx, r.ID, o, SourceGather)
			}
			return nil
		}}, nil
	}
	return full, &outcome{next: Modeling, apply: tell}, nil
}

// gatherOne reads one source, page after page, and writes its step with a call for each. left is how many calls the run
// may still make past the first of each source.
func (e *Engine) gatherOne(ctx context.Context, g driver.Gatherer, scope driver.ToolScope, w *stepWriter, s gather.Source, left *int) (gather.Result, error) {
	step, reading := "gather-"+s.ID, s.Read()
	w.start(ctx, kindGather, step, s.ID, time.Time{}, string(reading.Args()))
	fail := func(err error) (gather.Result, error) {
		w.end(ctx, kindGather, step, s.ID, stepFailed, err.Error(), time.Time{}, "")
		return gather.Result{}, err
	}
	bad := func(err error) (gather.Result, error) {
		return fail(&driver.GatherError{Kind: driver.GatherBadAnswer, Text: s.Function + ": " + err.Error()})
	}
	for n, more := 1, true; more && (n == 1 || *left > 0); n++ {
		if n > 1 {
			*left--
		}
		args, call := reading.Args(), fmt.Sprintf("%s-%d", step, n)
		w.startUnder(ctx, step, kindToolCall, call, s.Function, time.Time{}, string(args))
		answer, err := g.Gather(ctx, scope, s.Function, args)
		if err != nil {
			w.end(ctx, kindToolCall, call, s.Function, stepFailed, err.Error(), time.Time{}, "")
			return fail(err) // half a list would look like a whole one
		}
		w.end(ctx, kindToolCall, call, s.Function, stepOK, "", time.Time{}, string(answer))
		if more, err = reading.Page(answer); err != nil {
			return bad(err)
		}
	}
	res, err := reading.Result()
	if err != nil {
		return bad(err)
	}
	out, _ := json.Marshal(res)
	w.end(ctx, kindGather, step, s.ID, stepOK, "", time.Time{}, string(out))
	return res, nil
}

// evalGathered is gather for an evaluation: what the case says, else a live reading with the access of whoever wrote the
// draft. ended is the result of a run that would not ask the model.
func (e *Engine) evalGathered(ctx context.Context, scn Scenario, input json.RawMessage, opts EvalOptions, scope driver.ToolScope) (full json.RawMessage, ended, problem string, err error) {
	if len(scn.Gather) == 0 {
		return input, "", "", nil
	}
	got, left := map[string]gather.Result{}, gather.MaxPages-len(scn.Gather)
	for _, s := range scn.Gather {
		var res gather.Result
		var err error
		if given, ok := opts.Gathered[s.ID]; ok {
			res, err = s.FromCase(given)
		} else if g, ok := e.drv.Tools.(driver.Gatherer); !ok {
			err = errors.New("the case does not say what was gathered")
		} else {
			res, err = e.gatherOne(ctx, g, scope, nil, s, &left)
		}
		if err != nil {
			return nil, "", "gather " + s.ID + ": " + err.Error(), nil
		}
		got[s.ID] = res
	}
	if full, err = gather.Into(input, got); err != nil {
		return nil, "", "gather: " + err.Error(), nil
	}
	ended, _ = gather.EmptyOutcome(scn.Gather, got)
	return full, ended, "", nil
}

// withGathered tells the model what the field with the gathered records is.
func withGathered(scn Scenario, instructions string) string {
	if len(scn.Gather) == 0 {
		return instructions
	}
	return instructions + gather.Note
}

// gatherFunctions are the functions the core reads by before the model.
func gatherFunctions(scn Scenario) []string {
	out := make([]string, 0, len(scn.Gather))
	for _, s := range scn.Gather {
		out = append(out, s.Function)
	}
	return out
}

// forgetGathered leaves the numbers of what a finished run gathered: the records live in the body of the step, as long as
// bodies do.
const forgetGathered = `UPDATE runs SET input = jsonb_set(input, '{gathered}', (SELECT jsonb_object_agg(k, v - 'items') FROM jsonb_each(input -> 'gathered') AS g(k, v)))
	WHERE id = $1 AND jsonb_typeof(input -> 'gathered') = 'object' AND input -> 'gathered' <> '{}'`

// gatherFailed says whether a run ended because its data could not be read.
func gatherFailed(text string) bool {
	text = strings.TrimPrefix(text, string(Preparing)+": ")
	return strings.HasPrefix(text, "gather ") || strings.HasPrefix(text, "gather: ")
}
