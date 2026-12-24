package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// ConnectedMessage starts the id of the message the core writes when everything an answer asked to connect is
// connected; the run of that answer follows. A client sends no such id.
const ConnectedMessage = "connected:"

// connectedPart names the part of that message: what is connected now, in the order it was asked for.
const connectedPart = "connected"

// ConnectedItem is a connection of that message: Title is for people, Name for the model.
type ConnectedItem struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Title string `json:"title"`
}

func connectedData(items []ConnectedItem) Part {
	b, _ := json.Marshal(map[string][]ConnectedItem{"items": items})
	return Part{Type: "data", ID: connectedPart, Name: connectedPart, Data: b}
}

// connectedText is the same for the model and for its history. What to do stands in the message itself: any agent
// that asks for connections goes on, and no instruction has to speak of it.
func connectedText(items []ConnectedItem) string {
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Name
	}
	return "[Charter: connected: " + strings.Join(names, ", ") +
		". All you asked for is there and allowed, do not ask for it again: say so in one sentence and go on with the next step.]"
}

// Connected gives the agent of the conversation its turn when a person has just connected the system or the access
// name and it was the last one the latest answer asked for: nobody has to say that they are through. The turn is
// of who connected it, under the limits of a message, and there is one for an answer whatever comes twice. It
// returns the run, "" when there is nothing to go on with.
func (e *Engine) Connected(ctx context.Context, objectID, kind, name string, who audit.Actor, groups []string) (string, error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return "", err
	}
	if o.ArchivedAt != nil {
		return "", nil
	}
	if p, err := preparationNow(ctx, e.pool, o.ID); err != nil || p != nil && p.State == PrepareRunning {
		return "", err
	}
	conv, answer, asked, err := e.askedLast(ctx, o.ID, kind, name)
	if err != nil || answer == "" {
		return "", err
	}
	items, err := e.allConnected(ctx, o, asked)
	if err != nil || items == nil {
		return "", err
	}
	id, _, dup, err := e.Say(ctx, objectID, conv, ConnectedMessage+answer, who.Name, groups, connectedText(items),
		Attachments{Account: who.Account, connected: items})
	if err != nil || dup {
		return "", err
	}
	return id, nil
}

// askedLast is the open conversation about the object whose last message is an answer with a card for this
// connection, not connected when it was asked for: the conversation, the run and all it asked to connect. The card
// stands before the words of the answer are written; a turn that begins then waits for their end.
func (e *Engine) askedLast(ctx context.Context, object uuid.UUID, kind, name string) (conv, answer string, asked []connectAsk, err error) {
	rows, err := e.pool.Query(ctx, `
		SELECT c.id::text, m.run_id::text, m.parts FROM conversations c
		CROSS JOIN LATERAL (SELECT seq, role, status, run_id, parts FROM conversation_messages
			WHERE conversation = c.id::text ORDER BY seq DESC LIMIT 1) m
		WHERE c.object_id = $1 AND c.archived_at IS NULL AND m.role = 'agent' AND m.status IN ('running', 'done') AND m.run_id IS NOT NULL
		ORDER BY m.seq DESC`, object)
	if err != nil {
		return "", "", nil, err
	}
	type last struct {
		Conv, Run string
		Parts     []byte
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[last])
	if err != nil {
		return "", "", nil, err
	}
	for _, l := range all {
		var parts []Part
		if err := json.Unmarshal(l.Parts, &parts); err != nil {
			return "", "", nil, err
		}
		if asked, ok := asksOf(parts, kind, name); ok {
			return l.Conv, l.Run, asked, nil
		}
	}
	return "", "", nil, nil
}

// asksOf are the systems and accesses the parts of an answer ask to connect, each once; ok says that one of them
// is this one and that something was left to do about it: the key, the word of the owner, or its place in the
// draft (Scenario). A webhook is not among them: its event comes when it comes.
func asksOf(parts []Part, kind, name string) (asked []connectAsk, ok bool) {
	for _, p := range parts {
		if p.Type != "tool-call" || p.Tool != ConnectTool || p.State != "output-available" {
			continue
		}
		var in connectAsk
		if json.Unmarshal(p.Input, &in) != nil || in.Kind != ConnectSystem && in.Kind != ConnectAccess {
			continue
		}
		var out connection
		if in.Kind == kind && in.Name == name && (json.Unmarshal(p.Output, &out) != nil || out.State != "ok" || out.Scenario != "") {
			ok = true
		}
		// asked again with more functions: the later card is the one people see complete
		if i := slices.IndexFunc(asked, func(a connectAsk) bool { return a.Kind == in.Kind && a.Name == in.Name }); i >= 0 {
			asked[i].Functions = append(asked[i].Functions, in.Functions...)
			continue
		}
		asked = append(asked, in)
	}
	return asked, ok
}

// allConnected is what was asked for when all of it is connected now, nil when something is not.
func (e *Engine) allConnected(ctx context.Context, o objectRow, asked []connectAsk) ([]ConnectedItem, error) {
	_, _, now, err := e.connectionStates(ctx, o.Agent, o.ID.String())
	var broken *trialFailure
	if err != nil && !errors.As(err, &broken) { // a draft that makes no package yet has its agreements all the same
		return nil, err
	}
	var items []ConnectedItem
	for _, a := range asked {
		wish := a.wish()
		i := slices.IndexFunc(now, func(c connection) bool { return c.Kind == a.Kind && c.Name == a.Name })
		ok := i >= 0 && now[i].State == "ok" && !slices.ContainsFunc(wish.Functions, func(f string) bool {
			return !slices.ContainsFunc(now[i].Functions, func(s SystemFunctionState) bool { return s.Name == f && s.State == "ok" })
		})
		if !ok && a.Kind == ConnectSystem && len(wish.Functions) > 0 && e.systems != nil {
			use, err := e.WishedSystem(ctx, o.ID, wish)
			var refused *ConnectError
			if errors.As(err, &refused) {
				return nil, nil
			} else if err != nil {
				return nil, err
			}
			// a place in the package still to be written waits for the word of the owner, whatever the key says
			st, err := e.systems.State(ctx, use)
			if err != nil {
				return nil, err
			}
			ok = st.State == "ok" && (use.Placement == nil || len(use.Placement.Files) == 0)
		}
		if !ok {
			return nil, nil
		}
		title := a.Name
		if a.Kind == ConnectSystem {
			if y, err := e.catalogSystem(ctx, a.Name); err == nil && y.Title != "" {
				title = y.Title
			}
		}
		items = append(items, ConnectedItem{Kind: a.Kind, Name: a.Name, Title: title})
	}
	return items, nil
}
