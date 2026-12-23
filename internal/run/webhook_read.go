package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/webhook"
)

// States of a webhook as its owner sees it.
const (
	WebhookNoKey    = "no_key"
	WebhookWaiting  = "waiting" // a key and no event since
	WebhookOK       = "ok"
	WebhookRejected = "rejected" // the last event the agent wanted was not understood
	WebhookHeld     = "held"     // it was understood and started nothing
	WebhookUnused   = "unused"   // the version that works takes no such events
)

// WebhookKey is what people see of a key.
type WebhookKey struct {
	Mode       string     `json:"mode"`
	SetBy      string     `json:"set_by,omitempty"`
	SetAt      time.Time  `json:"set_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// WebhookInfo is a webhook of an agent: of every event source that takes a body as it is sent.
type WebhookInfo struct {
	Connection    string      `json:"connection"`
	Source        string      `json:"source"`
	State         string      `json:"state"`
	ID            *uuid.UUID  `json:"id"`
	Key           *WebhookKey `json:"key"`
	LastRefusedAt *time.Time  `json:"last_refused_at"`
	// DroppedAt is when an event was last refused over the number a minute takes.
	DroppedAt *time.Time    `json:"dropped_at"`
	LastEvent *WebhookEvent `json:"last_event"`
	// Event is the map of the source, null when the body is the input as it is; InputSchema is what the
	// first scenario takes.
	Event       *eventmap.Spec  `json:"event"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// Warnings: no_delivery_id – a repeated delivery runs again; no_object_key – a loop is not seen;
	// input_changed – the last event that started runs was read another way than the next will be;
	// transferred – the former owner of the agent knows the key.
	Warnings []string `json:"warnings"`
}

// WebhookEvent is an event in the list: without its body.
type WebhookEvent struct {
	ID        uuid.UUID   `json:"id"`
	At        time.Time   `json:"at"`
	Outcome   string      `json:"outcome"`
	Reason    string      `json:"reason,omitempty"`
	Detail    string      `json:"detail,omitempty"`
	ObjectKey string      `json:"object_key,omitempty"`
	Sender    string      `json:"sender,omitempty"`
	Runs      []uuid.UUID `json:"runs"`
	// Trials are the trials of an event of a draft.
	Trials    []uuid.UUID `json:"trials"`
	BodyBytes int         `json:"body_bytes"`
	HasBody   bool        `json:"has_body"`
	ReplayOf  *uuid.UUID  `json:"replay_of,omitempty"`
}

const eventColumns = `ev.id, ev.at, ev.outcome, ev.reason, ev.detail, ev.object_key, ev.sender, ev.run_ids, ev.trial_ids, ev.body_bytes, ev.body IS NOT NULL, ev.replay_of`

func scanEvent(row pgx.Row, more ...any) (WebhookEvent, error) {
	var ev WebhookEvent
	err := row.Scan(append([]any{&ev.ID, &ev.At, &ev.Outcome, &ev.Reason, &ev.Detail, &ev.ObjectKey, &ev.Sender, &ev.Runs, &ev.Trials, &ev.BodyBytes,
		&ev.HasBody, &ev.ReplayOf}, more...)...)
	return ev, err
}

// TakesEvents says whether the latest or the working version of the agent has the source and takes its
// body as it is sent.
func (e *Engine) TakesEvents(ctx context.Context, t webhook.Target) (bool, error) {
	all, err := e.Webhooks(ctx, t)
	return slices.ContainsFunc(all, func(w WebhookInfo) bool {
		return w.Connection == t.Connection && w.Source == t.Source && w.State != WebhookUnused
	}), err
}

// Webhooks lists the webhooks of an agent: the event sources of its working versions, and what has a
// key and is used no more. The caller checks that the agent may be seen.
//
// Of a draft (t.Object) they are the event sources of its package that the published agent it changes does not
// have: those keep their own. While the draft makes no package only what has a key is listed. t names the
// agent or the draft alone.
func (e *Engine) Webhooks(ctx context.Context, t webhook.Target) ([]WebhookInfo, error) {
	type conn struct {
		name string
		p    Package
	}
	var conns []conn
	taken, broken := map[string]bool{}, false
	agent := t.Agent
	if t.Object != uuid.Nil {
		d, err := e.draftPackage(ctx, t.Object, false)
		var failure *trialFailure
		if broken = errors.As(err, &failure); err != nil && !broken {
			return nil, err
		}
		if agent = d.published; agent != "" {
			of, err := e.Webhooks(ctx, webhook.Target{Agent: agent})
			if err != nil {
				return nil, err
			}
			for _, w := range of {
				taken[w.Connection+"/"+w.Source] = w.State != WebhookUnused
			}
		}
		for _, name := range sortedNames(d.Connections) {
			conns = append(conns, conn{name, d.Package})
		}
	} else {
		states, err := e.ConnectionStates(ctx, agent)
		if err != nil {
			return nil, err
		}
		for _, st := range states {
			cv, err := ConnectionVersion(ctx, e.pool, agent, st.Name)
			if err != nil {
				return nil, err
			}
			conns = append(conns, conn{st.Name, cv.Package})
		}
	}
	out := []WebhookInfo{}
	for _, st := range conns {
		c := st.p.Connections[st.name]
		for _, src := range sortedNames(c.Triggers) {
			ct := c.Triggers[src]
			if !takesBody(ct) || !hasTrigger(st.p, c, "event", src) || taken[st.name+"/"+src] {
				continue
			}
			w := WebhookInfo{Connection: st.name, Source: src, State: WebhookNoKey, Event: ct.Event, Warnings: []string{}}
			_, w.InputSchema = sourceOf(st.p, st.name, src)
			if ct.Event != nil && len(ct.Event.DeliveryID) == 0 {
				w.Warnings = append(w.Warnings, "no_delivery_id")
			}
			if ct.Event != nil && len(ct.Event.ObjectKey) == 0 {
				w.Warnings = append(w.Warnings, "no_object_key")
			}
			out = append(out, w)
		}
	}
	of, object := t.Of()
	rows, err := e.pool.Query(ctx, `
		SELECT w.id, w.connection, w.source, w.key_mode, coalesce(a.username, ''), w.key_set_at, w.last_used_at, w.last_refused_at, w.dropped_at,
		       (SELECT outcome FROM webhook_events ev WHERE ev.webhook_id = w.id AND ev.at >= w.key_set_at AND ev.outcome NOT IN ('duplicate', 'filtered', 'sample')
		        ORDER BY ev.at DESC, ev.id DESC LIMIT 1),
		       w.transferred_at IS NOT NULL,
		       (SELECT r.agent_version_id FROM webhook_events ev JOIN runs r ON r.id = ev.run_ids[1]
		        WHERE ev.webhook_id = w.id AND ev.at >= w.key_set_at ORDER BY ev.at DESC, ev.id DESC LIMIT 1)
		FROM webhooks w LEFT JOIN accounts a ON a.id = w.key_set_by
		WHERE w.agent IS NOT DISTINCT FROM $1::text AND w.object_id IS NOT DISTINCT FROM $2::uuid AND w.org_id = charter_org()
		ORDER BY w.connection, w.source`, of, object)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ranOn := map[int]uuid.UUID{} // the version the last runs of a webhook went on
	for rows.Next() {
		var id uuid.UUID
		var transferred bool
		var version *uuid.UUID
		var conn, src, by string
		var mode, last *string
		var set, used, refused, dropped *time.Time
		if err := rows.Scan(&id, &conn, &src, &mode, &by, &set, &used, &refused, &dropped, &last, &transferred, &version); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(out, func(w WebhookInfo) bool { return w.Connection == conn && w.Source == src })
		if i < 0 {
			if mode == nil {
				continue
			}
			state := WebhookUnused
			if broken {
				state = WebhookWaiting // which sources the draft has is not known now
			}
			out = append(out, WebhookInfo{Connection: conn, Source: src, State: state, Warnings: []string{}})
			i = len(out) - 1
		}
		w := &out[i]
		w.ID, w.LastRefusedAt, w.DroppedAt = &id, refused, dropped
		if mode == nil {
			continue
		}
		w.Key = &WebhookKey{Mode: *mode, SetBy: by, SetAt: *set, LastUsedAt: used}
		if transferred {
			w.Warnings = append(w.Warnings, "transferred")
		}
		if version != nil && w.State != WebhookUnused {
			ranOn[i] = *version
		}
		switch {
		case w.State == WebhookUnused:
		case last != nil && *last == EventRejected:
			w.State = WebhookRejected
		case last != nil && *last == EventHeld:
			w.State = WebhookHeld
		case used == nil:
			w.State = WebhookWaiting
		default:
			w.State = WebhookOK
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, version := range ranOn {
		p, err := packageOf(ctx, e.pool, version)
		if err != nil {
			return nil, err
		}
		if ev, schema := sourceOf(p, out[i].Connection, out[i].Source); !sameJSON(ev, out[i].Event) || !sameJSON(schema, out[i].InputSchema) {
			out[i].Warnings = append(out[i].Warnings, "input_changed")
		}
	}
	for i := range out {
		if out[i].ID == nil {
			continue
		}
		ev, err := scanEvent(e.pool.QueryRow(ctx, `SELECT `+eventColumns+` FROM webhook_events ev WHERE ev.webhook_id = $1
			ORDER BY ev.at DESC, ev.id DESC LIMIT 1`, *out[i].ID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[i].LastEvent = &ev
	}
	return out, nil
}

// sourceOf is how a source of a package reads an event: its map and what its first scenario takes.
func sourceOf(p Package, connection, source string) (*eventmap.Spec, json.RawMessage) {
	c := p.Connections[connection]
	for _, name := range c.Scenarios {
		if s := p.Scenarios[name]; slices.ContainsFunc(s.Triggers, func(t Trigger) bool { return t.Type == "event" && t.Source == source }) {
			return c.Triggers[source].Event, s.InputSchema
		}
	}
	return c.Triggers[source].Event, nil
}

func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

const ofTarget = `ev.webhook_id = (SELECT w.id FROM webhooks w WHERE ` + webhook.Row + `)`

// WebhookEvents lists the events of a webhook, the latest first, those before the event named.
func (e *Engine) WebhookEvents(ctx context.Context, t webhook.Target, before uuid.UUID, limit int) ([]WebhookEvent, error) {
	rows, err := e.pool.Query(ctx, `SELECT `+eventColumns+` FROM webhook_events ev WHERE `+ofTarget+`
		AND ($5 = '00000000-0000-0000-0000-000000000000'::uuid OR (ev.at, ev.id) < (SELECT at, id FROM webhook_events WHERE id = $5))
		ORDER BY ev.at DESC, ev.id DESC LIMIT $6`, t.Args(before, limit)...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (WebhookEvent, error) { return scanEvent(r) })
	if out == nil {
		out = []WebhookEvent{}
	}
	return out, err
}

// WebhookEventBody is an event with what was sent, for a person who opened it: a row of the audit log.
func (e *Engine) WebhookEventBody(ctx context.Context, t webhook.Target, id uuid.UUID, by audit.Actor) (ev WebhookEvent, h http.Header, body []byte, err error) {
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var err error
		ev, err = scanEvent(tx.QueryRow(ctx, `SELECT `+eventColumns+`, ev.headers, ev.body FROM webhook_events ev WHERE `+ofTarget+` AND ev.id = $5`,
			t.Args(id)...), &h, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoWebhookEvent
		}
		if err != nil || body == nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.WebhookBody, t.String(), map[string]any{"event": id}))
	})
	return ev, h, body, err
}

// ClearWebhook deletes what was sent with the events of a webhook; the list of them stays. An event on
// its way to its runs keeps its input until they are made.
func (e *Engine) ClearWebhook(ctx context.Context, t webhook.Target, by audit.Actor) error {
	return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE webhook_events ev SET body = NULL, headers = NULL, detail = '' WHERE `+ofTarget+` AND ev.body IS NOT NULL`,
			t.Args()...)
		if err != nil {
			return err
		}
		// an input of a trial is what was sent, read by the package
		if _, err := tx.Exec(ctx, `DELETE FROM trials t USING webhook_events ev WHERE (t.event_id = ev.id OR t.id = ANY (ev.trial_ids)) AND `+ofTarget, t.Args()...); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.WebhookClear, t.String(), map[string]any{"events": tag.RowsAffected()}))
	})
}
