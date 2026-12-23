package run

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/schema"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

// Bounds of a webhook (spec 026).
const (
	// WebhookBodyMax is the largest body a webhook takes.
	WebhookBodyMax = 1 << 20
	// webhookKeepBody is the largest body kept with its event: a larger one is not replayed.
	webhookKeepBody = 256 << 10
	// webhookKeepBodies is how many bodies a webhook keeps, the latest.
	webhookKeepBodies = 50
	webhookKeepDays   = 14
	// a minute of a webhook: a mass edit in a system sends hundreds of events, most of them not wanted
	webhookReceiveMax = 600
	webhookStartMax   = 60
	// an event about an object this soon after the agent changed something for it may be one the agent
	// caused; so many of them in a row are held
	loopWindow = 2 * time.Minute
	loopMax    = 10
	// webhookTrialMax is how many events of a webhook of a draft are tried a day: each spends the model
	webhookTrialMax = 20

	webhookDetailMax = 500
)

// Outcomes of an event.
const (
	EventAccepted  = "accepted"
	EventDuplicate = "duplicate"
	EventFiltered  = "filtered"
	EventRejected  = "rejected"
	EventHeld      = "held"
	// of a draft: the event was tried, or kept for the one who writes the draft while it does not load
	EventTrial  = "trial"
	EventSample = "sample"
)

// Reasons of an event that started nothing.
const (
	ReasonNotJSON      = "not_json"
	ReasonMissingField = "missing_field"
	ReasonInputSchema  = "input_schema"
	ReasonUnused       = "unused"
	ReasonPaused       = "paused"
	ReasonStopped      = "stopped"
	ReasonOrganization = "organization"
	ReasonEntitled     = "entitlement"
	ReasonLimit        = "limit"
	ReasonLoop         = "loop"
)

var (
	// ErrWebhookBusy means the webhook took its number of events this minute.
	ErrWebhookBusy = errors.New("too many events, try later")
	// ErrNoWebhookEvent means there is no such event of the webhook.
	ErrNoWebhookEvent = errors.New("no such event")
	// ErrBodyGone means the event is kept without its body: there is nothing to run again.
	ErrBodyGone = errors.New("the body of the event is not kept any more")
)

// Webhook is an address that takes events of one source of an agent, or of the draft Object of one, as its
// key says.
type Webhook struct {
	ID                        uuid.UUID
	Agent, Connection, Source string
	Object                    uuid.UUID
	Mode                      string
	Hash                      []byte
}

func (w Webhook) target() webhook.Target {
	return webhook.Target{Agent: w.Agent, Object: w.Object, Connection: w.Connection, Source: w.Source}
}

// EventResult is what became of an event.
type EventResult struct {
	ID      uuid.UUID `json:"event"`
	Outcome string    `json:"outcome"`
	Reason  string    `json:"reason,omitempty"`
}

// taken is an event on its way into the journal of a webhook.
type taken struct {
	EventResult
	detail   string
	event    eventmap.Event
	headers  http.Header
	body     []byte
	keep     bool // the body
	replayOf *uuid.UUID
	// keySource is where the key of the object came from (KeyOrigin); "" when a header named it.
	keySource    string
	requestID    *string
	by           *uuid.UUID
	countStarted bool
	// trials are the scenarios of a draft the event is tried on, then what was started
	scenarios []string
	trials    []uuid.UUID
}

// goes says the event is to start something: runs, or trials of a draft.
func (t *taken) goes() bool { return t.Outcome == EventAccepted || t.Outcome == EventTrial }

func (t *taken) end(outcome, reason, detail string) {
	t.Outcome, t.Reason = outcome, reason
	if r := []rune(detail); len(r) > webhookDetailMax {
		detail = string(r[:webhookDetailMax])
	}
	t.detail = detail
}

// WebhookRefused notes that somebody came to the webhook without its key, at most once a minute: it is
// the usual reason of silence.
func (e *Engine) WebhookRefused(ctx context.Context, w Webhook) error {
	_, err := e.pool.Exec(ctx, `UPDATE webhooks SET last_refused_at = now()
		WHERE id = $1 AND (last_refused_at IS NULL OR last_refused_at < now() - interval '1 minute')`, w.ID)
	return err
}

// TakeEvent writes an event whose key is proven into the journal of the webhook with what becomes of
// it, and queues its runs. The headers and the body come without the key. The answer is given before
// the runs are made: the sender only needs to know the event is kept.
func (e *Engine) TakeEvent(ctx context.Context, w Webhook, h http.Header, body []byte) (EventResult, error) {
	t := &taken{headers: h, body: body, countStarted: true}
	if err := e.read(ctx, w, t); err != nil {
		return EventResult{}, err
	}
	busy := false
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var received, started int
		if err := tx.QueryRow(ctx, `UPDATE webhooks SET
				window_received = CASE WHEN window_at > now() - interval '1 minute' THEN window_received + 1 ELSE 1 END,
				window_started = CASE WHEN window_at > now() - interval '1 minute' THEN window_started ELSE 0 END,
				window_at = CASE WHEN window_at > now() - interval '1 minute' THEN window_at ELSE now() END,
				last_used_at = now()
			WHERE id = $1 RETURNING window_received, window_started`, w.ID).Scan(&received, &started); err != nil {
			return err
		}
		if received > webhookReceiveMax {
			busy = true
			_, err := tx.Exec(ctx, `UPDATE webhooks SET dropped_at = now() WHERE id = $1`, w.ID)
			return err
		}
		if t.goes() && t.event.DeliveryID != "" {
			var seen bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM webhook_events WHERE webhook_id = $1 AND delivery_id = $2 AND outcome IN ('accepted', 'trial'))`,
				w.ID, t.event.DeliveryID).Scan(&seen); err != nil {
				return err
			}
			if seen {
				t.end(EventDuplicate, "", "")
			}
		}
		if t.Outcome == EventAccepted && started >= webhookStartMax {
			t.end(EventHeld, ReasonLimit, "")
		}
		if t.Outcome == EventAccepted && t.event.ObjectKey != "" {
			var chain int
			err := tx.QueryRow(ctx, `UPDATE agent_acts SET chain = CASE WHEN at > now() - $3::interval THEN chain + 1 ELSE 0 END
				WHERE agent = $1 AND object_key = $2 AND org_id = charter_org() RETURNING chain`, w.Agent, t.event.ObjectKey, loopWindow).Scan(&chain)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if chain >= loopMax {
				t.end(EventHeld, ReasonLoop, "")
			}
		}
		if err := e.tryEvent(ctx, tx, w, t); err != nil {
			return err
		}
		return e.keepEvent(ctx, tx, w, t)
	})
	if err != nil {
		return EventResult{}, err
	}
	if busy {
		return EventResult{}, ErrWebhookBusy
	}
	return t.EventResult, nil
}

// read says what an event is to the version that works now, before anything is written. An error is of
// the core: the event is not judged.
func (e *Engine) read(ctx context.Context, w Webhook, t *taken) error {
	t.ID = uuid.New()
	if e.mask != nil {
		if json.Valid(t.body) {
			t.body = e.mask.In(ctx).JSON(t.body)
		} else {
			t.body = []byte(e.mask.In(ctx).String(string(t.body)))
		}
	}
	if w.Object != uuid.Nil {
		return e.readDraft(ctx, w, t)
	}
	cv, scenarios, ct, err := e.webhookRoute(ctx, w)
	if err != nil {
		return err
	}
	if len(scenarios) == 0 {
		t.keep = true
		t.end(EventRejected, ReasonUnused, "")
		return nil
	}
	if err := e.readFor(cv.Package, scenarios, ct, t); err != nil || t.Outcome != "" {
		return err
	}
	reason, err := e.webhookHeld(ctx, w, cv)
	if err != nil {
		return err
	}
	if reason != "" {
		t.end(EventHeld, reason, "")
		return nil
	}
	t.end(EventAccepted, "", "")
	return nil
}

// readDraft is read for the draft of an object, as its files are now.
func (e *Engine) readDraft(ctx context.Context, w Webhook, t *taken) error {
	t.keep = true
	d, err := e.draftPackage(ctx, w.Object, false)
	var broken *trialFailure
	if errors.As(err, &broken) {
		t.end(EventSample, "", broken.detail)
		return nil
	}
	if err != nil {
		return err
	}
	scenarios, ct := eventRoute(d.Package, w.Connection, w.Source)
	if len(scenarios) == 0 {
		t.end(EventRejected, ReasonUnused, "")
		return nil
	}
	if err := e.readFor(d.Package, scenarios, ct, t); err != nil || t.Outcome != "" {
		return err
	}
	t.scenarios = scenarios
	t.end(EventTrial, "", "")
	return nil
}

// tryEvent starts the trials of an event of a draft, within the number a day takes. One a person runs again is
// neither held by the number nor counted: they sit and wait for its answer.
func (e *Engine) tryEvent(ctx context.Context, tx pgx.Tx, w Webhook, t *taken) error {
	if t.Outcome != EventTrial {
		return nil
	}
	var today int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook_events WHERE webhook_id = $1 AND outcome = 'trial' AND request_id IS NULL AND at > now() - interval '1 day'`, w.ID).Scan(&today); err != nil {
		return err
	}
	if today >= webhookTrialMax && t.requestID == nil {
		t.end(EventHeld, ReasonLimit, "")
		return nil
	}
	for _, name := range t.scenarios {
		id, err := e.StartTrial(ctx, tx, TrialRequest{Object: w.Object, Connection: w.Connection, Scenario: name, Input: t.event.Input, Event: true, EventID: t.ID})
		var denied *entitlement.Denied
		if errors.As(err, &denied) {
			if len(t.trials) == 0 {
				t.end(EventHeld, ReasonEntitled, denied.Error())
			}
			return nil
		}
		if err != nil {
			return err
		}
		t.trials = append(t.trials, id)
	}
	return nil
}

// readFor maps the event and checks it against the scenarios it would start: t.Outcome is set when it starts
// none.
func (e *Engine) readFor(p Package, scenarios []string, ct ConnectionTrigger, t *taken) error {
	// a package that keeps no bodies in the journal keeps none here
	t.keep = !slices.ContainsFunc(scenarios, func(n string) bool { return p.Scenarios[n].NoJournalBodies })
	if err := e.mapEvent(t, ct); err != nil {
		return err
	}
	if t.Outcome != "" {
		return nil
	}
	for _, name := range scenarios {
		scn := p.Scenarios[name]
		if ByObjectKey(scn, Envelope{Trigger: Trigger{Type: "event"}}) {
			// the core makes the input of such a scenario around the event and checks it in the run
			if !usableObjectKey(t.event.ObjectKey) {
				t.end(EventRejected, ReasonMissingField, "object_key: scenario "+name+" works on the object of its event")
				return nil
			}
			continue
		}
		if len(scn.InputSchema) == 0 {
			continue
		}
		if problems := schema.Check(scn.InputSchema, t.event.Input); len(problems) > 0 {
			t.end(EventRejected, ReasonInputSchema, strings.Join(problems, "; "))
			return nil
		}
	}
	return nil
}

// webhookRoute is what the events of w start in the version that works now: nothing when the agent,
// the connection or the source is gone or takes another format.
func (e *Engine) webhookRoute(ctx context.Context, w Webhook) (ConnVersion, []string, ConnectionTrigger, error) {
	cv, err := ConnectionVersion(ctx, e.pool, w.Agent, w.Connection)
	if errors.Is(err, ErrNoVersion) || errors.Is(err, ErrNoConnection) || errors.Is(err, ErrAgentNotFound) {
		return cv, nil, ConnectionTrigger{}, nil
	}
	if err != nil {
		return cv, nil, ConnectionTrigger{}, err
	}
	out, ct := eventRoute(cv.Package, w.Connection, w.Source)
	return cv, out, ct, nil
}

// eventRoute is the scenarios a source of a package starts by events taken as a system sends them.
func eventRoute(p Package, connection, source string) ([]string, ConnectionTrigger) {
	out, ct := eventScenarios(p, connection, source)
	if !takesBody(ct) {
		return nil, ct
	}
	return out, ct
}

// eventScenarios are the scenarios an event of the source starts, whatever its receiver.
func eventScenarios(p Package, connection, source string) ([]string, ConnectionTrigger) {
	c := p.Connections[connection]
	ct, bound := c.Triggers[source]
	if !bound {
		return nil, ct
	}
	var out []string
	for _, s := range c.Scenarios {
		if slices.ContainsFunc(p.Scenarios[s].Triggers, func(t Trigger) bool { return t.Type == "event" && t.Source == source }) {
			out = append(out, s)
		}
	}
	return out, ct
}

// takesBody says whether a source takes a body as a system sends it: another receiver is a format of a
// driver, whose events come by /v1/hooks.
func takesBody(ct ConnectionTrigger) bool { return ct.Receiver == "" || ct.Receiver == "raw" }

func (e *Engine) mapEvent(t *taken, ct ConnectionTrigger) error {
	if ct.Event == nil {
		if !json.Valid(t.body) {
			t.end(EventRejected, ReasonNotJSON, "")
			return nil
		}
		t.event = eventmap.Event{Wanted: true, Input: t.body, ObjectKey: t.headers.Get("X-Charter-Object-Key"), DeliveryID: t.headers.Get("X-Charter-Delivery-Id")}
		return nil
	}
	m, err := eventmap.Compile(*ct.Event)
	if err != nil {
		return err // the package was checked when it was published
	}
	t.event, err = m.Apply(t.body, t.headers)
	t.keySource = ct.Event.KeySource()
	var missing *eventmap.MissingError
	switch {
	case errors.Is(err, eventmap.ErrNotJSON):
		t.end(EventRejected, ReasonNotJSON, "")
	case errors.As(err, &missing):
		t.end(EventRejected, ReasonMissingField, missing.Error())
	case err != nil:
		return err
	case !t.event.Wanted:
		t.end(EventFiltered, "", "")
	}
	return nil
}

// webhookHeld says why the agent starts nothing now, "" when it does.
func (e *Engine) webhookHeld(ctx context.Context, w Webhook, cv ConnVersion) (string, error) {
	if cv.Mode == EffPaused {
		return ReasonPaused, nil
	}
	off, err := e.held(ctx, e.pool, w.Agent, w.Connection, false)
	switch {
	case err != nil || off == "":
		return "", err
	case strings.Contains(off, "_organization"):
		return ReasonOrganization, nil
	case strings.HasPrefix(off, "off_"):
		return ReasonStopped, nil
	}
	return ReasonPaused, nil
}

// keepEvent writes the event and, when it is accepted, the job that makes its runs, in one
// transaction: an event the sender was told of is never lost.
func (e *Engine) keepEvent(ctx context.Context, tx pgx.Tx, w Webhook, t *taken) error {
	var body, input []byte
	var headers any
	if t.keep && len(t.body) <= webhookKeepBody {
		body, headers = t.body, t.headers
	}
	if body == nil {
		headers = nil
	}
	accepted := t.Outcome == EventAccepted
	var processed *time.Time
	if accepted {
		input = t.event.Input
	} else {
		now := e.now()
		processed = &now
	}
	sender := t.headers.Get("User-Agent")
	if len(sender) > 200 {
		sender = strings.ToValidUTF8(sender[:200], "")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO webhook_events
			(id, webhook_id, outcome, reason, detail, object_key, delivery_id, sender, headers, body, body_bytes, input, processed_at, replay_of, request_id, by_account, trial_ids, key_source)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		t.ID, w.ID, t.Outcome, t.Reason, t.detail, t.event.ObjectKey, t.event.DeliveryID, sender, headers, body, len(t.body), input,
		processed, t.replayOf, t.requestID, t.by, append([]uuid.UUID{}, t.trials...), t.keySource); err != nil {
		return err
	}
	if body != nil {
		if _, err := tx.Exec(ctx, `UPDATE webhook_events SET body = NULL, headers = NULL WHERE id IN (
			SELECT id FROM webhook_events WHERE webhook_id = $1 AND body IS NOT NULL ORDER BY at DESC, id DESC OFFSET $2)`,
			w.ID, webhookKeepBodies); err != nil {
			return err
		}
	}
	if !accepted {
		return nil
	}
	if t.countStarted {
		if _, err := tx.Exec(ctx, `UPDATE webhooks SET window_started = window_started + 1 WHERE id = $1`, w.ID); err != nil {
			return err
		}
	}
	_, err := e.client.InsertTx(ctx, tx, webhookArgs{Event: t.ID, Org: tenant.Org(ctx)}, nil)
	return err
}

// KeyOrigin names where the key of the object of an event came from: the webhook and the paths of its body. An
// owner lets an agent change without asking only what such a key names. "" – the caller named the key.
func KeyOrigin(connection, source, paths string) string {
	if paths == "" {
		return ""
	}
	return connection + "/" + source + ": " + paths
}

type webhookArgs struct {
	Event uuid.UUID `json:"event"`
	Org   uuid.UUID `json:"org"`
}

func (webhookArgs) Kind() string { return "charter_webhook_event" }

type webhookWorker struct {
	river.WorkerDefaults[webhookArgs]
	e *Engine
}

// Work makes the runs of an accepted event, one for every scenario its source starts. A repeated job
// finds the runs it has made by their deliveries.
func (wk *webhookWorker) Work(ctx context.Context, job *river.Job[webhookArgs]) error {
	e := wk.e
	ctx = tenant.With(ctx, tenant.JobOrg(job.Args.Org))
	var w Webhook
	var delivery, object, keySource string
	var input []byte
	var at time.Time
	err := e.pool.QueryRow(ctx, `SELECT w.id, coalesce(w.agent, ''), w.connection, w.source, ev.delivery_id, ev.object_key, ev.key_source, ev.input, ev.at
		FROM webhook_events ev JOIN webhooks w ON w.id = ev.webhook_id WHERE ev.id = $1 AND ev.processed_at IS NULL`, job.Args.Event).
		Scan(&w.ID, &w.Agent, &w.Connection, &w.Source, &delivery, &object, &keySource, &input, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // done, or gone with its agent
	}
	if err != nil {
		return err
	}
	if delivery == "" {
		delivery = job.Args.Event.String() // the sender names no delivery: every event is a new one
	}
	_, scenarios, _, err := e.webhookRoute(ctx, w)
	if err != nil {
		return err
	}
	outcome, reason, detail := EventAccepted, "", ""
	runs := []uuid.UUID{}
	if len(scenarios) == 0 {
		outcome, reason = EventRejected, ReasonUnused
	}
	for _, name := range scenarios {
		id, _, err := e.Accept(ctx, w.Agent, name, Envelope{DeliveryID: "wh/" + w.ID.String() + "/" + name + "/" + delivery,
			Trigger: Trigger{Type: "event", Source: w.Source}, Connection: w.Connection, Object: Object{Key: object},
			Initiator: Initiator{Kind: "system", ID: "webhook"}, ReceivedAt: at, Payload: input, Webhook: w.ID.String(),
			KeySource: KeyOrigin(w.Connection, w.Source, keySource)})
		var denied *entitlement.Denied
		switch {
		case err == nil:
			runs = append(runs, uuid.MustParse(id))
		case errors.As(err, &denied):
			outcome, reason, detail = EventHeld, ReasonEntitled, denied.Error()
		case errors.Is(err, ErrPaused):
			outcome, reason = EventHeld, ReasonPaused
		case errors.Is(err, ErrNotEnabled), errors.Is(err, ErrNoConnection), errors.Is(err, ErrNoVersion), errors.Is(err, ErrAgentNotFound):
			outcome, reason = EventRejected, ReasonUnused
		case errors.Is(err, ErrNoObjectKey), errors.Is(err, ErrNoObjectSpec):
			outcome, reason, detail = EventRejected, ReasonMissingField, err.Error()
		default:
			return err
		}
	}
	if len(runs) > 0 {
		outcome, reason, detail = EventAccepted, "", ""
	}
	_, err = e.pool.Exec(ctx, `UPDATE webhook_events SET outcome = $2, reason = $3, detail = $4, run_ids = $5, input = NULL, processed_at = now()
		WHERE id = $1`, job.Args.Event, outcome, reason, detail, runs)
	return err
}

// ReplayEvent runs a kept event again, by the version that works now: a person asked, so the limits
// and the count of a loop do not hold it. The same request asked twice runs it once.
func (e *Engine) ReplayEvent(ctx context.Context, target webhook.Target, event uuid.UUID, request string, by audit.Actor) (EventResult, error) {
	w := Webhook{Agent: target.Agent, Object: target.Object, Connection: target.Connection, Source: target.Source}
	t := &taken{replayOf: &event, requestID: &request}
	if by.Account != uuid.Nil {
		t.by = &by.Account
	}
	var body []byte
	var headers http.Header
	err := e.pool.QueryRow(ctx, `SELECT w.id, ev.body, ev.headers FROM webhook_events ev JOIN webhooks w ON w.id = ev.webhook_id
		WHERE `+webhook.Row+` AND ev.id = $5`, target.Args(event)...).Scan(&w.ID, &body, &headers)
	if errors.Is(err, pgx.ErrNoRows) {
		return EventResult{}, ErrNoWebhookEvent
	}
	if err != nil {
		return EventResult{}, err
	}
	if body == nil {
		return EventResult{}, ErrBodyGone
	}
	t.body, t.headers = body, headers
	if err := e.read(ctx, w, t); err != nil {
		return EventResult{}, err
	}
	t.event.DeliveryID = ""
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM webhooks WHERE id = $1 FOR UPDATE`, w.ID); err != nil {
			return err
		}
		var was EventResult
		err := tx.QueryRow(ctx, `SELECT id, outcome, reason FROM webhook_events WHERE webhook_id = $1 AND request_id = $2`, w.ID, request).
			Scan(&was.ID, &was.Outcome, &was.Reason)
		if err == nil {
			t.EventResult = was
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if t.event.ObjectKey != "" {
			if _, err := tx.Exec(ctx, `UPDATE agent_acts SET chain = 0 WHERE agent = $1 AND object_key = $2 AND org_id = charter_org()`,
				w.Agent, t.event.ObjectKey); err != nil {
				return err
			}
		}
		if err := e.tryEvent(ctx, tx, w, t); err != nil {
			return err
		}
		if err := e.keepEvent(ctx, tx, w, t); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.WebhookReplay, target.String(), map[string]any{"event": event, "outcome": t.Outcome}))
	})
	return t.EventResult, err
}

// acting notes that the action of the run is about to change something for its object.
func (e *Engine) acting(ctx context.Context, r runRow) error {
	_, err := e.pool.Exec(ctx, webhook.Acting, r.ID)
	return err
}
