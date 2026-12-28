package run

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
)

// An agent's answer in a conversation about an object and in a talk is written as it goes. The row appears
// with the run (status running) and is an event of the stream; tool calls and reasoning the model shares come as
// parts while the step works ("message.part"); the final text and the brief writes close it (done), or
// the end of the run does (failed). People see what the agent does instead of a typing dot.
//
// Parts carry the names of the AI SDK UI message parts, so a stream in another format is a thin
// translation away.

// Part is one piece of an answer.
type Part struct {
	Type string `json:"type"` // text, reasoning, tool-call; file, link, quote in a person's message
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`
	// Tool is the package name "ref.function" of a called tool.
	Tool string `json:"tool,omitempty"`
	// State of a tool call: input-available, output-available, output-error.
	State     string          `json:"state,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     string          `json:"error,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	// A file a person attached (type file, ID is the file id) or a link (type link).
	Name string `json:"name,omitempty"`
	// Pasted: the file is a long text pasted into the message.
	Pasted    bool   `json:"pasted,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Size      int64  `json:"size,omitempty"`
	URL       string `json:"url,omitempty"`
	// Quote is an answer of a published agent the person shows (type quote, ID is its run).
	Quote *Quote `json:"quote,omitempty"`
	// Data of a part of type data: Name says what it is (unsavedPart).
	Data json.RawMessage `json:"data,omitempty"`
}

// unsavedPart names the word of the core under which an answer stands whose changes were not kept.
const unsavedPart = "unsaved"

func unsaved(problem string) Part {
	b, _ := json.Marshal(map[string]string{"problem": problem})
	return Part{Type: "data", ID: unsavedPart, Name: unsavedPart, Data: b}
}

// failurePart says why an answer that did not come did not: with StatusBudgetExceeded the person can ask for less.
const failurePart = "failure"

// partLimit caps the input and the output of a tool call in a part; the run trace keeps them whole.
const partLimit = 64 << 10

// briefWrite names the record of fields a run wrote to the object, drawn like any tool call.
const briefWrite = "brief.write"

// answerID is the message id of the answer to a run: one answer per run, the same on every retry.
func answerID(runID uuid.UUID) string { return "run-" + runID.String() }

// openAnswer writes the answer a run is about to give, empty and running, in the transaction that
// takes the person's message.
func openAnswer(ctx context.Context, tx pgx.Tx, agent string, env Envelope, runID uuid.UUID) error {
	m := MessageView{MessageID: answerID(runID), Conversation: env.Conversation.ID, Role: "agent", Author: agent,
		RunID: runID.String(), Fields: []string{}, Status: "running", Parts: []Part{}}
	if err := tx.QueryRow(ctx, `
		INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, run_id, message_id, status)
		VALUES ($1, $2, $3, 'agent', $1, '', $4, $5, 'running') RETURNING seq, created_at`,
		agent, env.Connection, m.Conversation, runID, m.MessageID).Scan(&m.Seq, &m.At); err != nil {
		return err
	}
	to, _ := streamOf(env)
	_, err := to.append(ctx, tx, "message", m)
	return err
}

// progress turns what a step reports into parts of the run's answer; nil when nobody watches.
func (e *Engine) progress(ctx context.Context, r runRow) func(driver.StepEvent) {
	if _, ok := streamOf(r.Env); !ok || r.Env.Conversation == nil {
		return nil
	}
	return func(ev driver.StepEvent) {
		p, ok := stepPart(ev)
		if !ok {
			return
		}
		if err := e.putPart(ctx, r, p); err != nil {
			slog.Warn("answer part not saved", "run_id", r.ID, "part", p.ID, "err", err)
		}
	}
}

func stepPart(ev driver.StepEvent) (Part, bool) {
	switch ev.Kind {
	case driver.ModelReasoned:
		return Part{Type: "reasoning", ID: ev.ID, Text: ev.Text}, ev.Text != ""
	case driver.ToolCalled:
		p := Part{Type: "tool-call", ID: ev.ID, Tool: ev.Tool, State: "input-available"}
		p.Input, p.Truncated = capJSON(ev.Input, partLimit)
		return p, true
	case driver.ToolAnswered:
		p := Part{Type: "tool-call", ID: ev.ID, Tool: ev.Tool, State: "output-available"}
		if ev.Error != "" {
			p.State, p.Error = "output-error", ev.Error
		} else {
			out := ev.Output
			if ev.Tool == ConnectTool {
				out = withoutKeys(out)
			}
			p.Output, p.Truncated = capJSON(out, partLimit)
		}
		return p, true
	}
	return Part{}, false
}

// capJSON keeps a value under limit; a longer one becomes the start of its text.
func capJSON(v json.RawMessage, limit int) (json.RawMessage, bool) {
	if len(v) == 0 {
		return nil, false
	}
	if len(v) <= limit && json.Valid(v) {
		return v, false
	}
	s := string(v)
	if len(s) > limit {
		s = s[:limit]
	}
	b, _ := json.Marshal(s)
	return b, len(v) > limit
}

// putPart adds a part to the running answer of a run, or replaces the part with the same id: a tool
// call's result replaces the call and keeps its input.
func (e *Engine) putPart(ctx context.Context, r runRow, p Part) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := own(ctx, tx, r); err != nil {
		return err
	}
	if err := putPartTx(ctx, tx, r, p); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func putPartTx(ctx context.Context, tx pgx.Tx, r runRow, p Part) error {
	var raw []byte
	var msgID, conv string
	err := tx.QueryRow(ctx, `SELECT parts, message_id, conversation FROM conversation_messages
		WHERE run_id = $1 AND role = 'agent' AND status = 'running' FOR UPDATE`, r.ID).Scan(&raw, &msgID, &conv)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the answer is closed already, or there is none to write to
	}
	if err != nil {
		return err
	}
	var parts []Part
	if err := json.Unmarshal(raw, &parts); err != nil {
		return err
	}
	if i := slices.IndexFunc(parts, func(x Part) bool { return x.ID == p.ID && x.Type == p.Type }); i >= 0 {
		if p.Input == nil {
			p.Input, p.Truncated = parts[i].Input, p.Truncated || parts[i].Truncated
		}
		parts[i] = p
	} else {
		parts = append(askedAgain(parts, p), p)
	}
	b, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE conversation_messages SET parts = $2 WHERE run_id = $1 AND role = 'agent'`, r.ID, b); err != nil {
		return err
	}
	to, _ := streamOf(r.Env)
	_, err = to.append(ctx, tx, "message.part", map[string]any{"message_id": msgID, "conversation": conv, "run_id": r.ID.String(), "part": p})
	return err
}

// askedAgain are the parts without an earlier call that asked for the same connection as p, or for the same
// addresses: an attempt that asks again does not leave two cards.
func askedAgain(parts []Part, p Part) []Part {
	of := func(p Part) (kind, name string) {
		var in struct {
			Kind, Name string
			URLs       []string
		}
		switch p.Tool {
		case ConnectTool:
			_ = json.Unmarshal(p.Input, &in)
		case LinksTool:
			_ = json.Unmarshal(p.Input, &in)
			return LinksTool, strings.Join(in.URLs, "\n")
		}
		return in.Kind, in.Name
	}
	kind, name := of(p)
	if name == "" {
		return parts
	}
	return slices.DeleteFunc(parts, func(x Part) bool { k, n := of(x); return k == kind && n == name })
}

// resetAnswer clears the parts of an earlier attempt before the model runs again, so a retried step
// does not show its calls twice.
func (e *Engine) resetAnswer(ctx context.Context, r runRow) error {
	to, ok := streamOf(r.Env)
	if !ok || r.Env.Conversation == nil {
		return nil
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := own(ctx, tx, r); err != nil {
		return err
	}
	// a connection the model asked for and the links it read stay: people see its card, and the next attempt, which knows what the
	// call answered, does not make it again
	m, err := scanMessage(tx.QueryRow(ctx, `UPDATE conversation_messages SET parts = coalesce((SELECT jsonb_agg(p ORDER BY n)
			FROM jsonb_array_elements(parts) WITH ORDINALITY AS x(p, n) WHERE p ->> 'tool' = ANY($2) AND p ->> 'state' = 'output-available'), '[]')
		WHERE run_id = $1 AND role = 'agent' AND status = 'running' AND parts <> '[]'
		RETURNING `+messageColumns, r.ID, []string{ConnectTool, LinksTool}))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := to.append(ctx, tx, "message", m); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// closeAnswer ends an answer the run left running: done after a run that finished without answering,
// stopped after
// one people stopped, failed after one that broke. It is part of the transaction that ends the run.
func closeAnswer(ctx context.Context, tx pgx.Tx, to stream, runID uuid.UUID, status string) error {
	end, why := "failed", []Part{}
	switch status {
	case StatusBudgetExceeded:
		b, _ := json.Marshal(map[string]string{"status": status})
		why = append(why, Part{Type: "data", ID: failurePart, Name: failurePart, Data: b})
	case StatusOK:
		end = "done"
	case StatusCancelled:
		end = "stopped"
	}
	parts, err := json.Marshal(why)
	if err != nil {
		return err
	}
	m, err := scanMessage(tx.QueryRow(ctx, `UPDATE conversation_messages SET status = $2, parts = parts || $3::jsonb
		WHERE run_id = $1 AND role = 'agent' AND status = 'running' RETURNING `+messageColumns, runID, end, parts))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = to.append(ctx, tx, "message", m)
	return err
}

// finalParts are what the step's end adds to an answer: its text and the fields it wrote.
func finalParts(text string, fields []string) []Part {
	parts := []Part{{Type: "text", ID: "text", Text: text}}
	for _, f := range fields {
		in, _ := json.Marshal(map[string]string{"field": f})
		parts = append(parts, Part{Type: "tool-call", ID: "brief-" + f, Tool: briefWrite, State: "output-available", Input: in, Output: json.RawMessage(`{}`)})
	}
	return parts
}

const messageColumns = `seq, message_id, conversation, role, author, text, coalesce(run_id::text, ''), fields, created_at, status, parts`

func scanMessage(row pgx.Row) (MessageView, error) {
	var m MessageView
	var fields, parts []byte
	if err := row.Scan(&m.Seq, &m.MessageID, &m.Conversation, &m.Role, &m.Author, &m.Text, &m.RunID, &fields, &m.At, &m.Status, &parts); err != nil {
		return m, err
	}
	if err := json.Unmarshal(fields, &m.Fields); err != nil {
		return m, err
	}
	if err := json.Unmarshal(parts, &m.Parts); err != nil {
		return m, err
	}
	return m, nil
}
