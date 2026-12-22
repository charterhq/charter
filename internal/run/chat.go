package run

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
)

// ChatDraft is an object of the agent that writes agents, in the list of the chat.
type ChatDraft struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Stage string `json:"stage"`
	// Agent is the agent the object is the draft of, or whose current version was published from it, when
	// the caller sees it.
	Agent     *string   `json:"agent"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ChatConversation is a conversation without its messages: about a draft, or a talk with an agent.
type ChatConversation struct {
	ID     string `json:"id"`
	Object string `json:"object,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Title  string `json:"title"`
	// UpdatedAt is when the last message came, or when the conversation was opened.
	UpdatedAt time.Time `json:"updated_at"`
	// Running says a run that answers it is under way.
	Running bool `json:"running"`
	// Waiting says a run of the talk waits for a person.
	Waiting bool `json:"waiting,omitempty"`
}

// ChatFilter selects a page of drafts: the objects of Agent through Connection where Member has a role.
type ChatFilter struct {
	Agent, Connection string
	Member            uuid.UUID
	Before            *ObjectCursor
	Limit             int
}

// ChatPage lists drafts, most recently updated first, and the open conversations about them, the last
// spoken in first. Two queries, however many drafts there are.
func (e *Engine) ChatPage(ctx context.Context, scope access.Scope, f ChatFilter) ([]ChatDraft, []ChatConversation, error) {
	var args access.Args
	where := "o.agent = " + args.Arg(f.Agent) + " AND o.connection = " + args.Arg(f.Connection) +
		" AND o.archived_at IS NULL AND EXISTS (SELECT 1 FROM object_members m WHERE m.object_id = o.id AND m.account_id = " + args.Arg(f.Member) + "::uuid)" +
		" AND " + access.ObjectSeen("o", args.Arg, scope)
	if f.Before != nil {
		where += " AND (o.updated_at, o.id::text) < (" + args.Arg(f.Before.UpdatedAt) + "::timestamptz, " + args.Arg(f.Before.ID) + ")"
	}
	// an agent is of the draft while its current version came from it: a later one from elsewhere takes it away
	seen := access.AgentSeen("a", args.Arg, scope)
	made := `coalesce((SELECT a.name FROM agent_drafts d JOIN agents a ON a.name = d.agent AND a.org_id = d.org_id
		WHERE d.object_id = o.id AND ` + seen + `), (SELECT a.name FROM agent_versions v JOIN agents a ON a.name = v.agent AND a.org_id = v.org_id
		WHERE v.source_object = o.id AND v.applied_at IS NOT NULL AND ` + seen + `
		  AND NOT EXISTS (SELECT 1 FROM agent_versions n WHERE n.agent = v.agent AND n.org_id = v.org_id AND n.applied_at > v.applied_at)
		ORDER BY v.applied_at DESC LIMIT 1))`
	rows, err := e.pool.Query(ctx, `SELECT o.id::text, o.title, o.stage, `+made+`, o.updated_at FROM objects o
		WHERE `+where+` ORDER BY o.updated_at DESC, o.id::text DESC LIMIT `+args.Arg(f.Limit), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	drafts, ids := []ChatDraft{}, []string{}
	for rows.Next() {
		var d ChatDraft
		if err := rows.Scan(&d.ID, &d.Title, &d.Stage, &d.Agent, &d.UpdatedAt); err != nil {
			return nil, nil, err
		}
		drafts, ids = append(drafts, d), append(ids, d.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	talks := []ChatConversation{}
	if len(ids) == 0 {
		return drafts, talks, nil
	}
	rows, err = e.pool.Query(ctx, `
		SELECT c.id::text, c.object_id::text, c.title, coalesce(l.at, c.created_at) AS updated_at,
		       EXISTS (SELECT 1 FROM conversation_messages m JOIN runs r ON r.id = m.run_id
		               WHERE m.agent = $2 AND m.connection = $3 AND m.conversation = c.id::text AND r.state <> 'done')
		FROM conversations c LEFT JOIN LATERAL (
		    SELECT m.created_at AS at FROM conversation_messages m
		    WHERE m.agent = $2 AND m.connection = $3 AND m.conversation = c.id::text ORDER BY m.seq DESC LIMIT 1) l ON true
		WHERE c.object_id = ANY($1::uuid[]) AND c.archived_at IS NULL
		ORDER BY updated_at DESC, c.id`, ids, f.Agent, f.Connection)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ChatConversation
		if err := rows.Scan(&c.ID, &c.Object, &c.Title, &c.UpdatedAt, &c.Running); err != nil {
			return nil, nil, err
		}
		talks = append(talks, c)
	}
	return drafts, talks, rows.Err()
}
