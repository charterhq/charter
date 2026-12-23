package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/entitlement"
)

// Trials on real inputs (spec 031): what an agent does on what its systems and people sent, before it works.
// The cases of the package are made up by whoever wrote it and are no real inputs.

// Why a trial was started.
const (
	OriginEvent   = "event"   // an event of a draft came
	OriginCase    = "case"    // a person tried a case of the package
	OriginPrepare = "prepare" // a preparation came to its end
	OriginAsked   = "asked"   // a person gave the input or named the event
)

// realInputsMax is how many inputs a preparation tries; realEventsRead how many events it looks through for them.
const (
	realInputsMax  = 5
	realEventsRead = 60
)

// TrialUnread is the reason of a trial whose event the package cannot read.
const TrialUnread = "unread"

// realInput is an input a system or a person sent, read by the package as it is now.
type realInput struct {
	connection, scenario string
	input                json.RawMessage
	event                uuid.UUID // uuid.Nil: a person gave it
	at                   time.Time
	// unread says why the package cannot read the event; the input is then what was sent.
	unread string
}

func inputDigest(input json.RawMessage) string {
	var v any
	if json.Unmarshal(input, &v) == nil {
		if b, err := json.Marshal(v); err == nil { // the same whatever the spaces and the order of keys
			input = b
		}
	}
	h := sha256.Sum256(input)
	return hex.EncodeToString(h[:])
}

// realInputs are the inputs of the draft to try, at most max: what people gave first, then the latest events,
// one for each thing they are about. An event the package leaves out is none. When it reads none of the events
// of a source, the latest of them tells so.
func (e *Engine) realInputs(ctx context.Context, q Querier, object uuid.UUID, d draftPackage, max int) ([]realInput, error) {
	var out []realInput
	seen := map[string]bool{}
	since := e.now().Add(-time.Duration(e.webhookEventDays()) * 24 * time.Hour)
	add := func(in realInput) {
		k := in.connection + "/" + in.scenario + "/" + inputDigest(in.input)
		if len(out) < max && !seen[k] {
			seen[k] = true
			out = append(out, in)
		}
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (connection, scenario, input_digest) connection, scenario, input, coalesce(input_at, created_at) AS at FROM trials
		WHERE object_id = $1 AND origin = 'asked' AND event_id IS NULL AND coalesce(input_at, created_at) > $2
		ORDER BY connection, scenario, input_digest, created_at DESC`, object, since)
	if err != nil {
		return nil, err
	}
	given, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (in realInput, err error) {
		return in, r.Scan(&in.connection, &in.scenario, &in.input, &in.at)
	})
	if err != nil {
		return nil, err
	}
	for i := len(given) - 1; i >= 0; i-- {
		if c := d.Connections[given[i].connection]; c.enables(given[i].scenario) {
			add(given[i])
		}
	}

	type sent struct {
		id                 uuid.UUID
		at                 time.Time
		connection, source string
		body               []byte
		headers            http.Header
	}
	// the webhooks of the draft of a published agent are of that agent
	rows, err = q.Query(ctx, `SELECT ev.id, ev.at, w.connection, w.source, ev.body, ev.headers FROM webhook_events ev JOIN webhooks w ON w.id = ev.webhook_id
		WHERE (w.object_id = $1 OR $2 <> '' AND w.agent = $2 AND w.object_id IS NULL) AND w.org_id = charter_org()
		  AND ev.body IS NOT NULL AND ev.replay_of IS NULL AND ev.outcome <> 'duplicate' AND ev.at > $3
		ORDER BY ev.at DESC, ev.id DESC LIMIT $4`, object, d.published, since, realEventsRead)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (s sent, err error) {
		return s, r.Scan(&s.id, &s.at, &s.connection, &s.source, &s.body, &s.headers)
	})
	if err != nil {
		return nil, err
	}
	about := map[string]bool{}
	read, unread := map[string]bool{}, map[string]realInput{}
	var order []string
	for _, s := range events {
		scenarios, ct := eventRoute(d.Package, s.connection, s.source)
		if len(scenarios) == 0 {
			continue
		}
		from := s.connection + "/" + s.source
		t := &taken{body: s.body, headers: s.headers}
		if err := e.readFor(d.Package, scenarios, ct, t); err != nil {
			return nil, err
		}
		if t.Outcome == EventFiltered {
			read[from] = true // it is read, and is not for this agent
			continue
		}
		if t.Outcome != "" {
			if _, ok := unread[from]; !ok && json.Valid(s.body) {
				order = append(order, from)
				unread[from] = realInput{connection: s.connection, scenario: scenarios[0], input: s.body, event: s.id, at: s.at, unread: t.detail}
			}
			continue
		}
		read[from] = true
		key := t.event.ObjectKey
		if key == "" {
			key = inputDigest(s.body)
		}
		if about[from+"/"+key] {
			continue
		}
		about[from+"/"+key] = true
		for _, name := range scenarios {
			add(realInput{connection: s.connection, scenario: name, input: t.event.Input, event: s.id, at: s.at})
		}
	}
	for _, from := range order {
		if !read[from] {
			add(unread[from])
		}
	}
	return out, nil
}

// TryInputs tries the draft on its real inputs in tx, for the one who made it: the trials read other systems with
// their accesses, whoever asks. An input tried on the same files already is not tried again: its trial is
// among the answer. held says why some were not started, a limit say.
func (e *Engine) TryInputs(ctx context.Context, tx pgx.Tx, object uuid.UUID, origin, prepare string) (ids []uuid.UUID, held string, err error) {
	d, err := e.draftPackage(ctx, object, false)
	var broken *trialFailure
	if errors.As(err, &broken) {
		return nil, broken.detail, nil
	}
	if err != nil {
		return nil, "", err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "trials:"+object.String()); err != nil {
		return nil, "", err
	}
	inputs, err := e.realInputs(ctx, tx, object, d, realInputsMax)
	if err != nil {
		return nil, "", err
	}
	for _, in := range inputs {
		id, err := e.tryInput(ctx, tx, object, d, in, origin, prepare)
		var denied *entitlement.Denied
		if errors.As(err, &denied) {
			return ids, denied.Error(), nil
		}
		if err != nil {
			return nil, "", err
		}
		ids = append(ids, id)
	}
	return ids, "", nil
}

// tryInput starts a trial of one input, or gives the one of it on the same files.
func (e *Engine) tryInput(ctx context.Context, tx pgx.Tx, object uuid.UUID, d draftPackage, in realInput, origin, prepare string) (uuid.UUID, error) {
	if e.mask != nil {
		in.input = e.mask.In(ctx).JSON(in.input) // as it is kept: a kept one is tried again too
	}
	files, digest := filesDigest(d.files), inputDigest(in.input)
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM trials WHERE object_id = $1 AND connection = $2 AND scenario = $3 AND input_digest = $4 AND digest = $5
		AND (state IN ('queued', 'done') OR state = 'running' AND started_at > $6) ORDER BY created_at DESC LIMIT 1`,
		object, in.connection, in.scenario, digest, files, e.now().Add(-trialTimeout)).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	r := TrialRequest{Object: object, Connection: in.connection, Scenario: in.scenario, Input: in.input, By: d.creator,
		Origin: origin, EventID: in.event, Prepare: prepare, InputAt: in.at, files: files}
	if in.unread != "" {
		return e.unreadTrial(ctx, tx, r, in.unread)
	}
	return e.StartTrial(ctx, tx, r)
}

// unreadTrial writes the trial of an event the package cannot read: nothing runs, people see what is missing.
func (e *Engine) unreadTrial(ctx context.Context, tx pgx.Tx, r TrialRequest, why string) (uuid.UUID, error) {
	if e.mask != nil {
		why = e.mask.In(ctx).String(why)
	}
	id := uuid.New()
	_, err := tx.Exec(ctx, `INSERT INTO trials (id, object_id, connection, scenario, input, by_account, origin, event_id, prepare_id, input_digest, input_at, digest,
			state, reason, detail, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'failed', $13, $14, now())`, id, r.Object, r.Connection, r.Scenario, r.Input, r.By,
		r.Origin, orNull(r.EventID), r.Prepare, inputDigest(r.Input), r.InputAt, r.files, TrialUnread, why)
	return id, err
}

// tryPrepared tries the draft a preparation made ready. It never fails the preparation: what keeps the trials
// from starting is told beside them.
func (e *Engine) tryPrepared(ctx context.Context, tx pgx.Tx, object uuid.UUID, p *Preparation) error {
	if e.pkgs == nil {
		return nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	ids, held, err := e.TryInputs(ctx, sp, object, OriginPrepare, p.ID)
	if err != nil {
		e.log.Error("trials of a preparation", "object", object, "err", err)
		p.TrialsHeld = "error"
		return sp.Rollback(ctx)
	}
	p.TrialIDs, p.TrialsHeld = ids, held
	return sp.Commit(ctx)
}

// TrialsDone are the trials of a preparation, for everybody who sees the draft: how many, not what they say.
type TrialsDone struct {
	Total  int `json:"total"`
	Done   int `json:"done"`
	Failed int `json:"failed"`
}

func (e *Engine) trialsDone(ctx context.Context, q Querier, ids []uuid.UUID) (*TrialsDone, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := &TrialsDone{}
	return out, q.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'done'),
		count(*) FILTER (WHERE state = 'failed' OR state = 'running' AND started_at < $2) FROM trials WHERE id = ANY($1)`,
		ids, e.now().Add(-trialTimeout-time.Minute)).Scan(&out.Total, &out.Done, &out.Failed)
}
