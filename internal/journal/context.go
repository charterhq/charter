package journal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/gather"

	"github.com/charterhq/charter/internal/audit"
)

// ErrNotModelCall means the step is not a call of the model: only those have a context.
var ErrNotModelCall = errors.New("the step is not a call of the model")

// maxContext is how much text the context of a call carries: the run input and the calls.
const maxContext = 2 << 20

// CallContext is what a model call saw, as far as the journal kept it: the instructions, the run
// input and the calls of the same attempt of the stage up to it. It is never the exact request: the
// schema of the answer the driver adds, the tool definitions and the text of files are not kept, so
// Partial is always true.
type CallContext struct {
	Instructions   *string       `json:"instructions"`
	Input          *string       `json:"input"`
	InputTruncated bool          `json:"input_truncated"`
	Calls          []ContextCall `json:"calls"`
	Dropped        int           `json:"dropped"`
	Partial        bool          `json:"partial"`
}

// ContextCall is the body of one call of the model with the results of tools put in place of their
// references. Truncated says the beginning of its input was cut to fit the context.
type ContextCall struct {
	Seq       int64   `json:"seq"`
	Input     *string `json:"input"`
	Output    *string `json:"output"`
	Truncated bool    `json:"truncated,omitempty"`
}

// Context reads the context of model call seq of run id and records the read in the audit.
func (j *Reader) callContext(ctx context.Context, actor audit.Actor, id string, seq int64) (CallContext, error) {
	if _, err := uuid.Parse(id); err != nil {
		return CallContext{}, ErrNotFound
	}
	c := CallContext{Calls: []ContextCall{}, Partial: true}
	err := j.read(ctx, func(tx pgx.Tx) error {
		var kind, name string
		var parent *int64
		err := tx.QueryRow(ctx, `SELECT kind, name, parent_seq FROM run_steps WHERE run_id = $1::uuid AND seq = $2`, id, seq).
			Scan(&kind, &name, &parent)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStepNotFound
		}
		if err != nil {
			return err
		}
		if kind != "model_call" || parent == nil {
			return ErrNotModelCall
		}
		if name == "memory" {
			// the notes of the conversation (spec 040): a call of its own, which has read neither the input of the run nor its calls
			c.Calls = []ContextCall{{Seq: seq}}
			err := tx.QueryRow(ctx, `SELECT input, output FROM run_step_bodies WHERE run_id = $1::uuid AND seq = $2`, id, seq).Scan(&c.Calls[0].Input, &c.Calls[0].Output)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}

		var input *string
		if err := tx.QueryRow(ctx, `
			SELECT i.text, r.input::text FROM runs r LEFT JOIN run_instructions i ON i.hash = r.instructions_hash
			WHERE r.id = $1::uuid`, id).Scan(&c.Instructions, &input); err != nil {
			return err
		}

		// the calls of the same attempt of the stage up to this one; the first decides on the input
		rows, err := tx.Query(ctx, `
			SELECT s.seq, b.run_id IS NOT NULL, b.input, b.output
			FROM run_steps s LEFT JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq
			WHERE s.run_id = $1::uuid AND s.parent_seq = $2 AND s.kind = 'model_call' AND s.name <> 'memory' AND s.seq <= $3
			ORDER BY s.seq`, id, *parent, seq)
		if err != nil {
			return err
		}
		var calls []ContextCall
		firstStored := false
		for rows.Next() {
			var cc ContextCall
			var stored bool
			if err := rows.Scan(&cc.Seq, &stored, &cc.Input, &cc.Output); err != nil {
				rows.Close()
				return err
			}
			if len(calls) == 0 {
				firstStored = stored
			}
			calls = append(calls, cc)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if input != nil {
			whole, err := withGathered(ctx, tx, id, *input)
			if err != nil {
				return err
			}
			input = &whole
		}
		if firstStored && input != nil {
			text, cut := clipTail(j.mask(ctx, *input), j.opt.MaxBody)
			c.Input, c.InputTruncated = &text, cut
		}

		tools, err := toolResults(ctx, tx, id, calls)
		if err != nil {
			return err
		}
		for i := range calls {
			if calls[i].Input != nil {
				in := expandRefs(*calls[i].Input, tools)
				calls[i].Input = &in
			}
		}
		c.Calls, c.Dropped = fit(calls, c.Input, &c.InputTruncated)
		return nil
	})
	if err != nil {
		return CallContext{}, err
	}
	if err := j.audit(ctx, actor, audit.JournalContext, id+"/"+strconv.FormatInt(seq, 10),
		map[string]any{"calls": len(c.Calls), "input": c.Input != nil}); err != nil {
		return CallContext{}, err
	}
	return c, nil
}

// toolResults reads the outputs of the tool steps the calls refer to.
func toolResults(ctx context.Context, tx pgx.Tx, id string, calls []ContextCall) (map[int64]*string, error) {
	var seqs []int64
	for _, c := range calls {
		if c.Input == nil {
			continue
		}
		seqs = append(seqs, refs(*c.Input)...)
	}
	out := make(map[int64]*string, len(seqs))
	if len(seqs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT seq, output FROM run_step_bodies WHERE run_id = $1::uuid AND seq = ANY($2)`, id, seqs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var text *string
		if err := rows.Scan(&seq, &text); err != nil {
			return nil, err
		}
		out[seq] = text
	}
	return out, rows.Err()
}

// withGathered puts the records the core read before the model back into the input: a finished run keeps their numbers
// alone, and the records live in the bodies of the steps. Without the body – its time is over, or bodies are off – the
// input says so: numbers alone would look as if the model saw nothing else.
func withGathered(ctx context.Context, tx pgx.Tx, id, input string) (string, error) {
	var in map[string]json.RawMessage
	var got map[string]map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &in) != nil || in[gather.Field] == nil || json.Unmarshal(in[gather.Field], &got) != nil {
		return input, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (s.name) s.name, b.output FROM run_steps s LEFT JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq
		WHERE s.run_id = $1::uuid AND s.kind = 'gather' AND s.status = 'ok' ORDER BY s.name, s.seq DESC`, id)
	if err != nil {
		return "", err
	}
	bodies := map[string]*string{}
	var name string
	var body *string
	if _, err := pgx.ForEachRow(rows, []any{&name, &body}, func() error { bodies[name] = body; return nil }); err != nil {
		return "", err
	}
	for id, r := range got {
		if r["items"] != nil {
			continue
		}
		var whole map[string]json.RawMessage
		if b := bodies[id]; b != nil && json.Unmarshal([]byte(*b), &whole) == nil && whole["items"] != nil {
			got[id] = whole
			continue
		}
		r["items"] = json.RawMessage(`"not kept"`)
	}
	if in[gather.Field], err = json.Marshal(got); err != nil {
		return "", err
	}
	out, err := json.Marshal(in)
	return string(out), err
}

// ref is a reference in the input of a model call: {"ref": "run.input"} or {"ref": "step", "seq": N}.
type ref struct {
	Ref string `json:"ref"`
	Seq int64  `json:"seq"`
}

// refs lists the steps an input of a model call refers to.
func refs(input string) []int64 {
	var items []ref
	if json.Unmarshal([]byte(input), &items) != nil {
		return nil
	}
	var out []int64
	for _, it := range items {
		if it.Ref == "step" && it.Seq > 0 {
			out = append(out, it.Seq)
		}
	}
	return out
}

// expandRefs puts the result of each tool step in place of its reference: a tool message with the
// text kept in the body of that step, or null when the body is gone. The run input stays a reference:
// it comes once, in CallContext.Input.
func expandRefs(input string, tools map[int64]*string) string {
	var items []json.RawMessage
	if json.Unmarshal([]byte(input), &items) != nil {
		return input
	}
	changed := false
	for i, raw := range items {
		var r ref
		if json.Unmarshal(raw, &r) != nil || r.Ref != "step" {
			continue
		}
		msg, _ := json.Marshal(map[string]any{"role": "tool", "source": "tool", "seq": r.Seq, "text": tools[r.Seq]})
		items[i], changed = msg, true
	}
	if !changed {
		return input
	}
	out, _ := json.Marshal(items)
	return string(out)
}

// fit keeps the context within maxContext: the chosen call always (the beginning of its input cut if
// it alone is over), then the run input (its beginning cut to the room left), then older calls from
// the newest while they fit. It returns the calls kept in seq order and how many were dropped.
func fit(calls []ContextCall, input *string, inputCut *bool) ([]ContextCall, int) {
	if len(calls) == 0 {
		return []ContextCall{}, 0
	}
	size := func(c ContextCall) int { return strLen(c.Input) + strLen(c.Output) }
	last := calls[len(calls)-1]
	if size(last) > maxContext {
		out := strLen(last.Output)
		if out > maxContext {
			text, _ := clipHead(*last.Output, maxContext)
			last.Output, out = &text, maxContext
		}
		if last.Input != nil {
			text, _ := clipHead(*last.Input, maxContext-out)
			last.Input = &text
		}
		last.Truncated = true
	}
	room := maxContext - size(last)
	if input != nil {
		if len(*input) > room {
			*input, _ = clipHead(*input, room)
			*inputCut = true
		}
		room -= len(*input)
	}
	kept := []ContextCall{last}
	i := len(calls) - 2
	for ; i >= 0 && size(calls[i]) <= room; i-- {
		room -= size(calls[i])
		kept = append(kept, calls[i])
	}
	for l, r := 0, len(kept)-1; l < r; l, r = l+1, r-1 {
		kept[l], kept[r] = kept[r], kept[l]
	}
	return kept, i + 1
}

func strLen(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

// clipHead keeps the end of text within n bytes on a rune boundary: the newest part of a context is
// at its end.
func clipHead(text string, n int) (string, bool) {
	if len(text) <= n {
		return text, false
	}
	cut := len(text) - max(n, 0)
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return text[cut:], true
}

// clipTail keeps the beginning of text within n bytes on a rune boundary, as a body is kept.
func clipTail(text string, n int) (string, bool) {
	if len(text) <= n {
		return text, false
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}
