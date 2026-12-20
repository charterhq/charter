package run

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/driver"
)

// eventRunWarning is a journal event about the run itself, here: its bodies hit the limit.
const eventRunWarning = "run.warning"

// body is one side of a step body as it is kept: masked, then clipped to MaxBody.
type body struct {
	text      string
	bytes     int // size before clipping
	truncated bool
}

// keeps says whether the writer keeps bodies at all: off for the installation or for the agent.
func (e *Engine) keepsBodies(r runRow) bool { return !e.bodiesOff && !r.Scn.NoJournalBodies }

// clip masks text and clips it to MaxBody on a rune boundary.
func (w *stepWriter) clip(text string) body {
	text = w.e.mask.For(w.org).String(text)
	b := body{text: text, bytes: len(text)}
	if len(text) > w.e.maxBody {
		cut := w.e.maxBody
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		b.text, b.truncated = text[:cut], true
	}
	return b
}

// admit takes a body side into the budget of the run. Over the budget nothing more is kept and the
// stage ends with one run.warning; a run that was over it when the attempt loaded was warned already.
// The caller holds w.mu.
func (w *stepWriter) admit(text string) (body, bool) {
	if !w.bodies || text == "" {
		return body{}, false
	}
	b := w.clip(text)
	if w.overBudget || w.bodyBytes+int64(len(b.text)) > w.e.maxRunBodies {
		if !w.overBudget {
			w.overBudget, w.warn = true, true
		}
		return body{}, false
	}
	w.bodyBytes += int64(len(b.text))
	return b, true
}

// callInput is the body input of a model call: the messages it added, the run input and tool results
// as references (the input is in runs.input, a tool result in the body of its step). The caller
// holds w.mu.
func (w *stepWriter) callInput(msgs []driver.CallMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	items := make([]any, 0, len(msgs))
	for _, m := range msgs {
		switch m.Source {
		case driver.SourceInput:
			ref := map[string]any{"ref": "run.input"}
			if len(m.Files) > 0 {
				ref["files"] = m.Files
			}
			items = append(items, ref)
			continue
		case driver.SourceTool:
			if seq := w.seqs[m.ToolCallID]; seq > 0 {
				items = append(items, map[string]any{"ref": "step", "seq": seq})
				continue
			}
		}
		items = append(items, m)
	}
	raw, _ := json.Marshal(items)
	return string(raw)
}

// callOutput is the body output of a model call: its answer; nothing when the call failed.
func callOutput(resp *driver.CallMessage) string {
	if resp == nil {
		return ""
	}
	raw, _ := json.Marshal(resp)
	return string(raw)
}

// instructions keeps the instructions a model stage gives the model, once per masked text, and names
// them on the run. Both go with the next write of the attempt.
func (w *stepWriter) instructions(text string) {
	if w == nil || text == "" {
		return
	}
	text = w.e.mask.For(w.org).String(text)
	sum := sha256.Sum256([]byte(text))
	hash := hex.EncodeToString(sum[:])
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.bodies || w.broken {
		return
	}
	// used instructions get younger at most once a day: retention deletes by age alone
	w.queue = append(w.queue, queued{sql: `
		INSERT INTO run_instructions (hash, text) VALUES ($1, $2)
		ON CONFLICT (hash, org_id) DO UPDATE SET created_at = now()
		WHERE run_instructions.created_at < now() - interval '1 day'`, args: []any{hash, text}},
		queued{sql: `UPDATE runs SET instructions_hash = $2 WHERE id = $1 AND instructions_hash IS DISTINCT FROM $2`,
			args: []any{w.runID, hash}})
}

// startBodySQL records the start of a step with the input of its body, as insertStartedSQL does.
const startBodySQL = `
	WITH s AS (
		INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, started_at, finished_at, has_body)
		SELECT p.run_id, p.state, p.attempt, p.entry, $3, p.seq, 'running', $4, coalesce($5, now()), NULL, true
		FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE
		RETURNING run_id, seq),
	b AS (INSERT INTO run_step_bodies (run_id, seq, input, input_bytes, input_truncated) SELECT run_id, seq, $6, $7, $8 FROM s)
	SELECT seq FROM s`

// outputBodySQL keeps the output of the body of a step that exists, with or without its input.
const outputBodySQL = `
	WITH s AS (UPDATE run_steps SET has_body = true WHERE run_id = $1 AND seq = $2 RETURNING run_id, seq)
	INSERT INTO run_step_bodies (run_id, seq, output, output_bytes, output_truncated) SELECT run_id, seq, $3, $4, $5 FROM s
	ON CONFLICT (run_id, seq) DO UPDATE
	SET output = excluded.output, output_bytes = excluded.output_bytes, output_truncated = excluded.output_truncated`

// queueOutput queues the output of the body of a written step. The caller holds w.mu.
func (w *stepWriter) queueOutput(seq int64, text string) {
	b, ok := w.admit(text)
	if !ok {
		return
	}
	w.queue = append(w.queue, queued{sql: outputBodySQL, args: []any{w.runID, seq, b.text, b.bytes, b.truncated}})
}
