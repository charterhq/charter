package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// QuoteRef names an answer of a published agent that its person shows in the draft of the agent: "fix this"
// (spec 025). The client only names it, the core reads what was said, so a quote is always what happened.
type QuoteRef struct {
	Conversation string
	Run          string
	// Account is who quotes: only the person of a talk takes it out of there.
	Account uuid.UUID
	// Omit is what the person keeps to themselves: question, answer or ids of calls.
	Omit []string
}

// Quote is what was said and done in one run of a talk, as it was when quoted. It stays in the draft
// after the talk is gone; whoever may change the agent reads it.
type Quote struct {
	Agent    string      `json:"agent"`
	RunID    string      `json:"run_id"`
	Question string      `json:"question,omitempty"`
	Answer   string      `json:"answer,omitempty"`
	Calls    []QuoteCall `json:"calls,omitempty"`
}

// QuoteCall is a function the agent called on the way to the answer, or its action.
type QuoteCall struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Input     json.RawMessage `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     string          `json:"error,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// ErrQuote means there is no such answer to quote here: the talk is not of the person, it is with
// another agent than the draft changes, the answer is not written yet or nothing of it is left.
var ErrQuote = errors.New("no such answer to quote in this draft")

// quoteLimit caps the input and the output of a quoted call: the model reads the quote with every message
// of the thread.
const quoteLimit = 8 << 10

// quote reads the answer ref names for the draft of a published agent.
func (e *Engine) quote(ctx context.Context, objectID uuid.UUID, ref QuoteRef) (*Quote, error) {
	conv, err1 := uuid.Parse(ref.Conversation)
	run, err2 := uuid.Parse(ref.Run)
	if err1 != nil || err2 != nil || ref.Account == uuid.Nil {
		return nil, ErrQuote
	}
	link, err := linkOf(ctx, e.pool, objectID)
	if err != nil {
		return nil, err
	}
	if link == nil {
		return nil, ErrQuote
	}
	rows, err := e.pool.Query(ctx, `
		SELECT m.role, m.text, m.parts, m.status FROM conversation_messages m
		JOIN runs r ON r.id = m.run_id
		JOIN conversations c ON c.id = r.conversation_id
		WHERE m.run_id = $1 AND c.id = $2 AND c.object_id IS NULL AND c.account_id = $3 AND c.agent = $4
		ORDER BY m.seq`, run, conv, ref.Account, link.Agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	q := &Quote{Agent: link.Agent, RunID: run.String()}
	kept := func(id string) bool { return !slices.Contains(ref.Omit, id) }
	answered := false
	var said []string
	for rows.Next() {
		var role, text, status string
		var raw []byte
		if err := rows.Scan(&role, &text, &raw, &status); err != nil {
			return nil, err
		}
		if role == "user" {
			if kept("question") {
				q.Question = text
			}
			continue
		}
		if status == "running" {
			return nil, ErrQuote
		}
		answered = true
		if text != "" && kept("answer") {
			said = append(said, text)
		}
		var parts []Part
		if err := json.Unmarshal(raw, &parts); err != nil {
			return nil, err
		}
		for _, p := range parts {
			if p.Type != "tool-call" || p.Tool == briefWrite || !kept(p.ID) {
				continue
			}
			c := QuoteCall{ID: p.ID, Tool: p.Tool, Error: p.Error}
			var in, out bool
			c.Input, in = capJSON(p.Input, quoteLimit)
			c.Output, out = capJSON(p.Output, quoteLimit)
			c.Truncated = p.Truncated || in || out
			q.Calls = append(q.Calls, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	q.Answer = strings.Join(said, "\n\n")
	if !answered || q.Question == "" && q.Answer == "" && len(q.Calls) == 0 {
		return nil, ErrQuote
	}
	return q, nil
}

// size is about how much of the model's input the quote takes.
func (q *Quote) size() int {
	if q == nil {
		return 0
	}
	n := len(q.Question) + len(q.Answer)
	for _, c := range q.Calls {
		n += len(c.Input) + len(c.Output) + len(c.Error)
	}
	return n
}

// partQuote is the quote among the parts of a message.
func partQuote(raw []byte) *Quote {
	var parts []Part
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	for _, p := range parts {
		if p.Type == "quote" {
			return p.Quote
		}
	}
	return nil
}
