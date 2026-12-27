package run

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tools"
)

// A step may take a value from the answer of a step before it: the number of the issue that one creates. Until the value is
// there, a mark of the core stands in its place. The model wrote its answer before the marks were made and never sees the id
// of its run they are made of, so a mark in the arguments is the core's.

// valueMark is the mark of a value, the same on every attempt and every core.
func valueMark(runID uuid.UUID, step, field string) string {
	return "charter-value-" + uuid.NewSHA1(runID, []byte("value/"+step+"."+field)).String()
}

// marksFor are the marks a template of the step sees as .steps.<id>.answer.<field>.
func (r runRow) marksFor() map[string]any {
	if r.Step == nil || len(r.Step.Reads) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, v := range r.Step.Reads {
		step, field, _ := strings.Cut(v, ".")
		if out[step] == nil {
			out[step] = map[string]any{"answer": map[string]any{}}
		}
		out[step].(map[string]any)["answer"].(map[string]any)[field] = valueMark(r.ID, step, field)
	}
	return out
}

// laterIn are the values the arguments of the step lack yet.
func (r runRow) laterIn(args json.RawMessage) []driver.LaterValue {
	if r.Step == nil || len(r.Step.From) == 0 && len(r.Step.Reads) == 0 {
		return nil
	}
	of := func(ref, arg string, whole bool) driver.LaterValue {
		step, field, _ := strings.Cut(ref, ".")
		return driver.LaterValue{Mark: valueMark(r.ID, step, field), Arg: arg, Whole: whole, Step: step, Field: field, Function: r.Scn.step(step).Function}
	}
	var out []driver.LaterValue
	for _, arg := range slices.Sorted(maps.Keys(r.Step.From)) {
		out = append(out, of(r.Step.From[arg], arg, true))
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(args, &fields)
	for _, arg := range slices.Sorted(maps.Keys(r.Step.Render)) {
		var text string
		if json.Unmarshal(fields[arg], &text) != nil {
			continue
		}
		for _, ref := range r.Step.Reads {
			if v := of(ref, arg, false); strings.Contains(text, v.Mark) {
				out = append(out, v)
			}
		}
	}
	return out
}

// markWords puts words of the core in the place of the marks, for whoever shows the arguments as they are.
func markWords(scn Scenario, args json.RawMessage, refs []driver.LaterValue) json.RawMessage {
	text := string(args)
	for _, v := range refs {
		words, _ := json.Marshal(laterWords(scn, v))
		text = strings.ReplaceAll(text, v.Mark, strings.Trim(string(words), `"`))
	}
	return json.RawMessage(text)
}

func laterWords(scn Scenario, v driver.LaterValue) string {
	return "[" + v.Field + ": known after " + strings.ReplaceAll(scn.step(v.Step).name(), `"`, "'") + "]"
}

// valueTools is the tools port that knows the values of an answer.
type valueTools interface {
	Fill(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage, values []tools.Known) (json.RawMessage, *driver.LaterValue, error)
	AnswerValues(ctx context.Context, s driver.ToolScope, tool string, answer json.RawMessage) map[string]any
}

// fillStep puts into the arguments of step i the values of the steps that are done. left are those still to come; lost is
// one that came unfit: the step does not go.
func (e *Engine) fillStep(ctx context.Context, r runRow, rows []changeRow, i int) (args json.RawMessage, left []driver.LaterValue, lost *driver.LaterValue, err error) {
	c := rows[i]
	args = c.Action
	var known []tools.Known
	for _, v := range c.Refs {
		j := slices.IndexFunc(rows, func(x changeRow) bool { return x.ID == v.Step })
		if j < 0 || rows[j].State != StepDone {
			left = append(left, v)
			continue
		}
		if v.Whole && targetFrom(c) == v.Step+"."+v.Field && !sameWay(c, rows[j]) {
			return nil, nil, &v, nil // it was created by another key or at another address: not the thing people agreed to
		}
		var answer json.RawMessage
		if err := e.pool.QueryRow(ctx, `SELECT result FROM drafts WHERE id = $1`, rows[j].Draft).Scan(&answer); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, nil, err
		}
		known = append(known, tools.Known{LaterValue: v, Answer: answer})
	}
	if len(known) == 0 {
		return args, left, nil, nil
	}
	p, ok := e.drv.Tools.(valueTools)
	if !ok {
		return nil, nil, &known[0].LaterValue, nil
	}
	args, lost, err = p.Fill(ctx, e.toolScope(r.only(r.Scn.step(c.ID), c.Draft), driver.ViaAction), c.Function, c.Action, known)
	if err != nil || lost != nil {
		return nil, nil, lost, err
	}
	return e.mask.In(ctx).JSON(args), left, nil, nil
}

func boundOf(c changeRow) (ch integration.Change) {
	if raw, ok := c.Bound.(json.RawMessage); ok {
		_ = json.Unmarshal(raw, &ch)
	}
	return ch
}

func targetFrom(c changeRow) string { return boundOf(c).TargetFrom }

// sameWay says whether two steps go by the same key to the same address of one system.
func sameWay(a, b changeRow) bool {
	x, y := boundOf(a), boundOf(b)
	return x.System != "" && x.System == y.System && x.Access == y.Access && x.Address == y.Address && x.KeyRev == y.KeyRev
}

// fillAsked puts the values that are there already into the steps a question is about: people see them and not a word that
// they are to come. It returns the steps as they are after it: one with an unfit value does not go.
func (e *Engine) fillAsked(ctx context.Context, r runRow, rows []changeRow, now []PlanStep) error {
	for i := range now {
		if now[i].State != StepWaiting || len(rows[i].Refs) == 0 {
			continue
		}
		args, left, lost, err := e.fillStep(ctx, r, rows, i)
		if err != nil {
			return err
		}
		if lost != nil {
			now[i].State, now[i].Reason, now[i].Detail = StepSkipped, WhyValue, lost.Step
			continue
		}
		if len(left) == len(rows[i].Refs) {
			continue
		}
		c := &rows[i]
		narrow := r.only(r.Scn.step(c.ID), c.Draft)
		narrow.Later = left
		need, out, stop, err := e.needOf(ctx, narrow, args)
		if err != nil {
			return err
		}
		if stop || need == nil {
			now[i].State, now[i].Reason, now[i].Detail = StepRefused, "", e.mask.In(ctx).String(strings.TrimPrefix(out.errText, "not done: "))
			continue
		}
		c.Action, c.Refs, c.Access, c.Bound, c.filled = args, left, need.access(), json.RawMessage(need.bound()), true
		if c.Fingerprint, err = Fingerprint(args); err != nil {
			return err
		}
	}
	return nil
}

// keepFilled writes what fillAsked put in, in the transaction that opens the question.
func keepFilled(ctx context.Context, tx pgx.Tx, rows []changeRow) error {
	for _, c := range rows {
		if !c.filled {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE drafts SET action = $2, refs = $3, fingerprint = $4, access_id = $5, bound = $6 WHERE id = $1 AND called_at IS NULL`,
			c.Draft, []byte(c.Action), refsJSON(c.Refs), c.Fingerprint, c.Access, c.Bound); err != nil {
			return err
		}
	}
	return nil
}

func refsJSON(refs []driver.LaterValue) []byte {
	if len(refs) == 0 {
		return nil
	}
	b, _ := json.Marshal(refs)
	return b
}

// laterText are the words of the marks, by mark.
func laterText(scn Scenario, refs []driver.LaterValue) map[string]string {
	if len(refs) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, v := range refs {
		out[v.Mark] = laterWords(scn, v)
	}
	return out
}
