package run

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

// MemoryView is how much of a conversation its agent remembers, for people.
type MemoryView struct {
	Conversation string `json:"conversation"`
	// Used is the share of the budget the notes and the messages after them take, from 0 to 1.
	Used float64 `json:"used"`
	// BoundarySeq: messages up to it the agent does not read word for word; nil – it reads all of them.
	BoundarySeq *int64 `json:"boundary_seq"`
	// Missing: some of the messages up to the boundary are not in the notes either.
	Missing bool `json:"missing"`
	// Summary is not in the event: the log of events keeps no copy of it.
	Summary   *Notes     `json:"summary,omitempty"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// TalkMemory is the memory of a talk.
func (e *Engine) TalkMemory(ctx context.Context, id string) (MemoryView, error) {
	t, err := e.talkRow(ctx, e.pool, id)
	if err != nil {
		return MemoryView{}, err
	}
	return e.memoryView(ctx, t.Agent, t.Connection, t.ID)
}

// ConversationMemory is the memory of a conversation about an object.
func (e *Engine) ConversationMemory(ctx context.Context, objectID, convID string) (MemoryView, error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return MemoryView{}, err
	}
	if _, err := conversationOf(ctx, e.pool, o.ID, convID); err != nil {
		return MemoryView{}, err
	}
	return e.memoryView(ctx, o.Agent, o.Connection, convID)
}

// memoryView measures a conversation the way its next answer reads it, by the scenario that answered last. An agent without
// memory, or one that has not answered yet, has nothing to tell.
func (e *Engine) memoryView(ctx context.Context, agent, connection, conversation string) (MemoryView, error) {
	v := MemoryView{Conversation: conversation}
	var memory, class string
	err := e.pool.QueryRow(ctx, `
		SELECT coalesce(s.scn ->> 'memory', ''), coalesce(s.scn ->> 'model_class', '')
		FROM conversation_messages m JOIN runs r ON r.id = m.run_id JOIN agent_versions a ON a.id = r.agent_version_id
		CROSS JOIN LATERAL (SELECT a.package -> 'scenarios' -> r.scenario AS scn) s
		WHERE m.agent = $1 AND m.connection = $2 AND m.conversation = $3 AND r.state = 'done' ORDER BY m.seq DESC LIMIT 1`,
		agent, connection, conversation).Scan(&memory, &class)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !remembers(Scenario{Memory: memory}) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	m, err := e.memoryOf(ctx, e.pool, agent, connection, conversation)
	if err != nil {
		return v, err
	}
	budget := e.historyBudget(class)
	past := pastTurns{budget: max(budget-m.notes.cost(), budget/2)}
	r := runRow{Agent: agent, Connection: connection, Env: Envelope{Conversation: &Conversation{ID: conversation}}}
	if err := e.readPast(ctx, r, math.MaxInt64, m.through, &past); err != nil {
		return v, err
	}
	used := m.notes.cost()
	for _, t := range past.turns {
		used += t.cost(budget / 4)
	}
	v.Used = min(1, float64(used)/float64(budget))
	v.Summary, v.Missing = m.notes, past.full
	if m.notes != nil {
		v.BoundarySeq, v.UpdatedAt = &m.through, &m.updated
	}
	if past.full {
		v.Used = 1
		if n := len(past.turns); n > 0 {
			before := past.turns[n-1].seq - 1
			v.BoundarySeq = &before
		}
	}
	return v, nil
}

// tellMemory tells the people who follow the conversation how full it is, once there is something to tell.
func (e *Engine) tellMemory(ctx context.Context, a memoryArgs, folded bool) error {
	r, err := e.load(ctx, a.RunID)
	if err != nil {
		return err
	}
	to, ok := streamOf(r.Env)
	if !ok {
		return nil // a channel: nobody follows it here
	}
	v, err := e.memoryView(ctx, a.Agent, a.Connection, a.Conversation)
	if err != nil || !folded && v.Used < tellAt/100.0 {
		return err
	}
	v.Summary = nil
	return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := to.append(ctx, tx, "memory", v)
		return err
	})
}
