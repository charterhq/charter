package run

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

// Turn is a past message of a conversation as the model sees it.
type Turn struct {
	Role   string    `json:"role"` // user, agent
	Author string    `json:"author,omitempty"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	// Files and links of the message, with memory: object.
	Files []FileRef `json:"files,omitempty"`
	Links []string  `json:"links,omitempty"`
	// Quote is the answer of a published agent the message showed.
	Quote *Quote `json:"quote,omitempty"`
	seq   int64
	names []string // of the files of the message
	// pasted are the ids of the texts pasted into it
	pasted []string
}

// MessageInput is the run input of a message trigger. The scenario input schema describes this shape.
type MessageInput struct {
	Conversation string `json:"conversation"`
	Message      struct {
		Author string    `json:"author"`
		Text   string    `json:"text"`
		Files  []FileRef `json:"files,omitempty"`
		Links  []string  `json:"links,omitempty"`
		// Quote is an answer of the published agent the draft changes: what is wrong with it is in Text.
		Quote *Quote `json:"quote,omitempty"`
	} `json:"message"`
	// History holds earlier messages of the conversation, oldest first; with memory: thread or object.
	History []Turn `json:"history"`
	// Earlier is there when the history does not begin where the conversation does.
	Earlier *Earlier `json:"earlier,omitempty"`
	// Object is the business object the conversation is about, with memory: object: its whole state
	// and what it lacks. Every conversation about the object sees it; the history is the conversation's own.
	Object *ObjectInput `json:"object,omitempty"`
}

// saveUserMessage records the incoming message with the run that answers it. In a conversation about
// an object it is also an event of the object, with the run accepted.
func saveUserMessage(ctx context.Context, tx pgx.Tx, agent string, env Envelope, runID uuid.UUID) (about string, err error) {
	c := env.Conversation
	m := MessageView{MessageID: c.MessageID, Conversation: c.ID, Role: "user", Author: c.Author, Text: c.Text,
		RunID: runID.String(), Fields: []string{}}
	if err := tx.QueryRow(ctx, `
		INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, run_id, message_id)
		VALUES ($1, $2, $3, 'user', $4, $5, $6, $7) RETURNING seq, created_at`,
		agent, env.Connection, c.ID, c.Author, c.Text, runID, c.MessageID).Scan(&m.Seq, &m.At); err != nil {
		return "", err
	}
	if len(c.Files) > 0 || len(c.Links) > 0 || c.Quote != nil || len(c.Connected) > 0 {
		parts, err := bindFiles(ctx, tx, c, m.Seq)
		if err != nil {
			return "", err
		}
		if c.Quote != nil {
			parts = append(parts, Part{Type: "quote", ID: c.Quote.RunID, Quote: c.Quote})
		}
		if len(c.Connected) > 0 {
			parts = append(parts, connectedData(c.Connected))
		}
		b, err := json.Marshal(parts)
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE conversation_messages SET parts = $2 WHERE seq = $1`, m.Seq, b); err != nil {
			return "", err
		}
		m.Parts = parts
	}
	to, ok := streamOf(env)
	if !ok {
		return "", nil
	}
	if _, err := to.append(ctx, tx, "message", m); err != nil {
		return "", err
	}
	if err := runEvent(ctx, tx, to, runID, c.ID, "", "accepted", "", ""); err != nil {
		return "", err
	}
	if about = titleOf(c.Text); about == "" {
		for _, p := range m.Parts {
			if about = titleOf(p.Name + p.URL); about != "" {
				break
			}
		}
	}
	return about, openAnswer(ctx, tx, agent, env, runID)
}

// conversationInput waits for earlier messages of the same conversation to be answered and builds
// the input: one conversation is answered in order, different conversations in parallel.
func (e *Engine) conversationInput(ctx context.Context, r runRow) (json.RawMessage, error) {
	c := r.Env.Conversation
	var mySeq int64
	if err := e.pool.QueryRow(ctx, `SELECT seq FROM conversation_messages WHERE run_id = $1 AND role = 'user'`,
		r.ID).Scan(&mySeq); err != nil {
		return nil, err
	}
	if err := e.supersede(ctx, r, mySeq); err != nil {
		return nil, err
	}
	var busy bool
	if err := e.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM conversation_messages m JOIN runs x ON x.id = m.run_id
		               WHERE m.agent = $1 AND m.connection = $2 AND m.conversation = $3
		                 AND m.role = 'user' AND m.seq < $4 AND x.state <> 'done')`,
		r.Agent, r.Connection, c.ID, mySeq).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, river.JobSnooze(time.Second)
	}

	in := MessageInput{Conversation: c.ID, History: []Turn{}}
	in.Message.Author, in.Message.Text, in.Message.Links = c.Author, c.Text, c.Links
	in.Message.Quote = c.Quote
	if r.Scn.Memory == "object" && r.Env.Object.ID != "" {
		obj, err := e.objectInput(ctx, r.Env.Object.ID, r.Scn)
		if err != nil {
			return nil, err
		}
		in.Object = obj
	}
	if r.Scn.Memory == "thread" || r.Scn.Memory == "object" {
		m, err := e.memoryOf(ctx, e.pool, r.Agent, r.Connection, c.ID)
		if err != nil {
			return nil, err
		}
		budget := e.historyBudget(r.Scn.ModelClass)
		// notes made for a larger model leave the messages half of a smaller budget
		past := pastTurns{budget: max(budget-m.notes.cost(), budget/2)}
		if err := e.readPast(ctx, r, mySeq, m.through, &past); err != nil {
			return nil, err
		}
		in.History = past.take()
		if m.notes != nil || past.full {
			in.Earlier = &Earlier{Summary: m.notes, Missing: past.full}
			if m.notes != nil {
				in.Earlier.Until = &m.until
			}
		}
	}
	if r.Scn.Memory == "object" && r.Env.Object.ID != "" {
		var seqs []int64
		for _, t := range in.History {
			if t.Role == "user" {
				seqs = append(seqs, t.seq)
			}
		}
		if err := e.attachFiles(ctx, &in, mySeq, seqs); err != nil {
			return nil, err
		}
	}
	return json.Marshal(in)
}

// readPast reads the turns before the message of the run and after the ones in the notes, the newest first, until they are over or take the whole budget.
func (e *Engine) readPast(ctx context.Context, r runRow, mySeq, after int64, past *pastTurns) error {
	for before := int64(math.MaxInt64); ; {
		rows, err := e.pool.Query(ctx, `
			SELECT seq, role, author, text, created_at, parts FROM conversation_messages
			WHERE agent = $1 AND connection = $2 AND conversation = $3 AND seq < $5 AND seq > $7
			  AND (seq < $4 OR role = 'agent') -- turns are answered in order, so every agent reply is earlier than this turn
			  AND status = 'done' -- not the answer this run is writing, not one that broke
			ORDER BY seq DESC LIMIT $6`, r.Agent, r.Connection, r.Env.Conversation.ID, mySeq, before, historyPage, after)
		if err != nil {
			return err
		}
		n := 0
		for rows.Next() && !past.full {
			t, err := scanTurn(rows)
			if err != nil {
				rows.Close()
				return err
			}
			before = t.seq
			n++
			past.add(t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if past.full || n < historyPage {
			return nil
		}
	}
}

// scanTurn reads a message as a turn: seq, role, author, text, created_at, parts.
func scanTurn(row pgx.Row) (t Turn, err error) {
	var parts []byte
	if err := row.Scan(&t.seq, &t.Role, &t.Author, &t.Text, &t.At, &parts); err != nil {
		return t, err
	}
	if t.Role == "user" {
		t.Links, t.Quote, t.names, t.pasted = partLinks(parts), partQuote(parts), partFiles(parts), partPasted(parts)
	} else if wasUnsaved(parts) {
		t.Text += unsavedNote
	}
	return t, nil
}

// unsavedNote stands in the history after an answer whose changes were dropped: its words say they were made.
const unsavedNote = "\n\n[Charter: the changes of this answer were not saved, the files and the state are as before it]"

func wasUnsaved(raw []byte) bool {
	var parts []Part
	return json.Unmarshal(raw, &parts) == nil && slices.ContainsFunc(parts, func(p Part) bool { return p.Type == "data" && p.Name == unsavedPart })
}

// saveAgentMessage records the answer people saw, in the transaction that ends step 9. In a
// conversation about an object it carries the state paths the run changed and is an event of the object.
// deeds are the calls made on the way that the answer has not told of.
func saveAgentMessage(ctx context.Context, tx pgx.Tx, r runRow, text string, deeds ...Part) error {
	changed := []string{}
	if r.Env.Object.ID != "" {
		var err error
		if changed, err = runFields(ctx, tx, r.Env.Object.ID, r.ID); err != nil {
			return err
		}
	}
	fields, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	// the history keeps what the core says of the steps in its words, the parts have it as data under the answer
	shown := text
	var under []Part
	if i := slices.IndexFunc(deeds, func(p Part) bool { return p.Name == changesPart }); i >= 0 {
		shown, under = strings.TrimSpace(strings.TrimSuffix(text, deeds[i].Text)), []Part{deeds[i]}
		deeds = slices.Delete(slices.Clone(deeds), i, i+1)
	}
	final, err := json.Marshal(slices.Concat(deeds, finalParts(shown, changed), under))
	if err != nil {
		return err
	}
	// The answer the run opened gets its text and closes. Otherwise the row is new: in other
	// conversations, and for the second thing a run with an approval says (the draft, then the outcome).
	m, err := scanMessage(tx.QueryRow(ctx, `
		UPDATE conversation_messages SET text = $2, fields = $3, status = 'done', parts = parts || $4
		WHERE run_id = $1 AND role = 'agent' AND status = 'running'
		RETURNING `+messageColumns, r.ID, text, fields, final))
	if errors.Is(err, pgx.ErrNoRows) {
		m, err = scanMessage(tx.QueryRow(ctx, `
			INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, run_id, fields, status, parts)
			VALUES ($1, $2, $3, 'agent', $1, $4, $5, $6, 'done', $7)
			RETURNING `+messageColumns, r.Agent, r.Connection, r.Env.Conversation.ID, text, r.ID, fields, final))
	}
	if err != nil {
		return err
	}
	to, ok := streamOf(r.Env)
	if !ok {
		return nil
	}
	_, err = to.append(ctx, tx, "message", m)
	return err
}

// answerText is what goes into the history: the rendered message, else output.reply, else the output.
func answerText(m string, output json.RawMessage) string {
	if m != "" {
		return m
	}
	var o struct {
		Reply string `json:"reply"`
	}
	if json.Unmarshal(output, &o) == nil && o.Reply != "" {
		return o.Reply
	}
	return string(output)
}
