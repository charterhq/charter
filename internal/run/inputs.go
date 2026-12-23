package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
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

// realInputsMax is how many inputs a preparation tries, givenKept how many of them stay for what people gave when
// there are events too; realEventsRead how many events of a webhook it looks through, realEventsPage at a time.
const (
	realInputsMax  = 5
	givenKept      = 3
	realEventsRead = 300
	realEventsPage = 30
	runsRead       = 2000 // runs of the agent a page looks through for those of its source
)

// Why some inputs were not tried, for people who see the draft: a reason and no detail, which is of the creator.
const (
	HeldPackage = "package" // the files make no package
	HeldLimit   = "limit"   // a limit of the starts of runs
	HeldError   = "error"
)

// TrialUnread is the reason of a trial whose event the package cannot read.
const TrialUnread = "unread"

// realInput is an input a system or a person sent, read by the package as it is now.
type realInput struct {
	connection, scenario string
	input                json.RawMessage
	event, run           uuid.UUID // where it came from, one of them; neither: a person gave it
	at                   time.Time
	// unread says why the package cannot read the event; the input is then what was sent.
	unread string
}

// keptInput is an input as a trial keeps it: without what the installation masks.
func (e *Engine) keptInput(ctx context.Context, input json.RawMessage) json.RawMessage {
	if e.mask == nil {
		return input
	}
	return e.mask.In(ctx).JSON(input)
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

// realInputs are the inputs of the draft to try, at most max: what people gave, the latest first, then the events,
// which keep their place beside many of the former: up to max-givenKept of them. Of the events every source has its
// latest, then they go by time, one for each thing they are about. An event the package leaves out is none. When
// it reads none of the events of a source, the latest of them tells so.
func (e *Engine) realInputs(ctx context.Context, q Querier, object uuid.UUID, d draftPackage, max int) ([]realInput, error) {
	since := e.now().Add(-time.Duration(e.webhookEventDays()) * 24 * time.Hour)
	rows, err := q.Query(ctx, `SELECT connection, scenario, input, at FROM (
			SELECT DISTINCT ON (connection, scenario, input_digest) connection, scenario, input, coalesce(input_at, created_at) AS at FROM trials
			WHERE object_id = $1 AND origin = 'asked' AND event_id IS NULL AND run_id IS NULL AND coalesce(input_at, created_at) > $2
			ORDER BY connection, scenario, input_digest, created_at DESC) l ORDER BY at DESC`, object, since)
	if err != nil {
		return nil, err
	}
	given, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (in realInput, err error) {
		return in, r.Scan(&in.connection, &in.scenario, &in.input, &in.at)
	})
	if err != nil {
		return nil, err
	}
	given = slices.DeleteFunc(given, func(in realInput) bool { return !d.Connections[in.connection].enables(in.scenario) })

	// the webhooks of the draft of a published agent are of that agent
	rows, err = q.Query(ctx, `SELECT id, connection, source FROM webhooks w
		WHERE (w.object_id = $1 OR $2 <> '' AND w.agent = $2 AND w.object_id IS NULL) AND w.org_id = charter_org() ORDER BY w.id`, object, d.published)
	if err != nil {
		return nil, err
	}
	hooks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (h inputHook, err error) {
		return h, r.Scan(&h.id, &h.connection, &h.source)
	})
	if err != nil {
		return nil, err
	}
	sources := []inputSource{}
	for _, h := range hooks {
		if scenarios, ct := eventRoute(d.Package, h.connection, h.source); len(scenarios) > 0 {
			sources = append(sources, inputSource{inputHook: h, scenarios: scenarios, trigger: ct, page: webhookPage})
		}
	}
	// what came to the agent by /v1/hooks is in the runs it started; its runs are read for its owner alone
	var owner bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() AND owner_id = $2)`, d.published, d.creator).Scan(&owner); err != nil {
		return nil, err
	}
	if owner {
		for _, conn := range sortedNames(d.Connections) {
			for _, source := range sortedNames(d.Connections[conn].Triggers) {
				scenarios, ct := eventScenarios(d.Package, conn, source)
				if len(scenarios) == 0 {
					continue
				}
				if !takesBody(ct) {
					ct.Event = nil // the driver has read the event: the payload of the run is the input
				}
				sources = append(sources, inputSource{inputHook: inputHook{connection: conn, source: source}, scenarios: scenarios, trigger: ct, page: runsPage(d.published)})
			}
		}
	}
	var latest, rest []realInput
	for _, s := range sources {
		first, more, err := e.sentInputs(ctx, q, d, s, since, max)
		if err != nil {
			return nil, err
		}
		latest, rest = append(latest, first...), append(rest, more...)
	}
	byTime := func(a, b realInput) int { return b.at.Compare(a.at) }
	slices.SortStableFunc(latest, byTime)
	slices.SortStableFunc(rest, byTime)
	seen := map[string]bool{}
	pick := func(list []realInput, max int) (out []realInput) {
		for _, in := range list {
			k := in.connection + "/" + in.scenario + "/" + inputDigest(in.input)
			if len(out) < max && !seen[k] {
				seen[k] = true
				out = append(out, in)
			}
		}
		return out
	}
	events := pick(append(latest, rest...), max)
	kept := pick(given, max)
	if n := len(kept) + len(events) - max; n > 0 {
		fewer := min(n, len(kept)-min(len(kept), givenKept)) // of what people gave, not under givenKept
		kept = kept[:len(kept)-fewer]
		events = events[:min(len(events), max-len(kept))]
	}
	return append(kept, events...), nil
}

// inputHook is a webhook whose events are inputs of a draft.
type inputHook struct {
	id                 uuid.UUID
	connection, source string
}

// inputSource is where events of one source are read from: its webhook, or the runs they started.
type inputSource struct {
	inputHook
	scenarios []string
	trigger   ConnectionTrigger
	page      func(ctx context.Context, q Querier, h inputHook, since time.Time, after *sentEvent) ([]sentEvent, error)
}

// sentEvent is an event as it was sent; id is of the event of a webhook, or of the run when run is true.
type sentEvent struct {
	id      uuid.UUID
	run     bool
	at      time.Time
	body    []byte
	headers http.Header
}

// webhookPage are the next events of a webhook, the latest first.
func webhookPage(ctx context.Context, q Querier, h inputHook, since time.Time, after *sentEvent) ([]sentEvent, error) {
	at, id := pageAfter(after)
	rows, err := q.Query(ctx, `SELECT ev.id, ev.at, ev.body, ev.headers FROM webhook_events ev
		WHERE ev.webhook_id = $1 AND ev.body IS NOT NULL AND ev.replay_of IS NULL AND ev.outcome <> 'duplicate' AND ev.at > $2
		  AND ($3::timestamptz IS NULL OR (ev.at, ev.id) < ($3, $4))
		ORDER BY ev.at DESC, ev.id DESC LIMIT $5`, h.id, since, at, id, realEventsPage)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (s sentEvent, err error) {
		return s, r.Scan(&s.id, &s.at, &s.body, &s.headers)
	})
}

// runsPage are the next events of a source of the agent that came by /v1/hooks, from the runs they started. An
// event of a webhook is left out, also when its body was cleared there; so is one of a scenario that keeps no
// bodies, and one a limit refused. One event starts a run of every scenario of its source: they have one time
// or nearly so, and are one input by its key or its body.
func runsPage(agent string) func(ctx context.Context, q Querier, h inputHook, since time.Time, after *sentEvent) ([]sentEvent, error) {
	return func(ctx context.Context, q Querier, h inputHook, since time.Time, after *sentEvent) ([]sentEvent, error) {
		at, id := pageAfter(after)
		rows, err := q.Query(ctx, `SELECT r.id, r.received_at, r.object_key, r.envelope->'payload' FROM (
				SELECT id, received_at, object_key, envelope, agent_version_id, scenario FROM runs
				WHERE agent = $1 AND org_id = charter_org() AND trigger_type = 'event' AND connection = $2 AND conversation_id IS NULL AND received_at > $3
				  AND ($4::timestamptz IS NULL OR (received_at, id) < ($4, $5))
				ORDER BY received_at DESC, id DESC LIMIT $6) r JOIN agent_versions v ON v.id = r.agent_version_id
			WHERE r.envelope->'trigger'->>'source' = $7 AND coalesce(r.envelope->>'webhook', '') = '' AND NOT r.envelope ? 'denied'
			  AND coalesce(r.envelope->'payload', 'null') <> 'null' AND length((r.envelope->'payload')::text) <= $8
			  AND NOT coalesce((v.package->'scenarios'->r.scenario->>'no_journal_bodies')::boolean, false)
			ORDER BY r.received_at DESC, r.id DESC LIMIT $9`,
			agent, h.connection, since, at, id, runsRead, h.source, webhookKeepBody, realEventsPage)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (sentEvent, error) {
			s := sentEvent{run: true, headers: http.Header{}}
			var key string
			err := r.Scan(&s.id, &s.at, &key, &s.body)
			if key != "" {
				s.headers.Set("X-Charter-Object-Key", key)
			}
			return s, err
		})
	}
}

func pageAfter(s *sentEvent) (*time.Time, uuid.UUID) {
	if s == nil {
		return nil, uuid.Nil
	}
	return &s.at, s.id
}

// sentInputs are the inputs of the latest events of one source: first of the latest one, more of up to max-1
// others. It reads on past the events the package leaves out, up to realEventsRead of them.
func (e *Engine) sentInputs(ctx context.Context, q Querier, d draftPackage, h inputSource, since time.Time, max int) (first, more []realInput, err error) {
	scenarios := h.scenarios
	about := map[string]bool{}
	var unread *realInput
	var last *sentEvent
	for looked := 0; looked < realEventsRead && len(about) < max; {
		page, err := h.page(ctx, q, h.inputHook, since, last)
		if err != nil {
			return nil, nil, err
		}
		for _, s := range page {
			if len(about) == max {
				break
			}
			t := &taken{body: s.body, headers: s.headers}
			if err := e.readFor(d.Package, scenarios, h.trigger, t); err != nil {
				return nil, nil, err
			}
			if s.run && !t.keep {
				continue // the draft keeps no bodies: none of them is copied from a run either
			}
			event, run := s.id, uuid.Nil
			if s.run {
				event, run = run, event
			}
			if t.Outcome == EventFiltered {
				continue // not for this agent: says nothing of whether it reads those that are
			}
			if t.Outcome != "" {
				if unread == nil && json.Valid(s.body) {
					unread = &realInput{connection: h.connection, scenario: scenarios[0], input: s.body, event: event, run: run, at: s.at, unread: t.detail}
				}
				continue
			}
			key := t.event.ObjectKey
			if key == "" {
				key = inputDigest(s.body)
			}
			if about[key] {
				continue
			}
			about[key] = true
			for _, name := range scenarios {
				in := realInput{connection: h.connection, scenario: name, input: t.event.Input, event: event, run: run, at: s.at}
				if len(about) == 1 {
					first = append(first, in)
				} else {
					more = append(more, in)
				}
			}
		}
		if len(page) < realEventsPage {
			break
		}
		looked, last = looked+len(page), &page[len(page)-1]
	}
	if len(about) == 0 && unread != nil {
		first = []realInput{*unread}
	}
	return first, more, nil
}

// TryInputs tries the draft on its real inputs in tx, for the one who made it: the trials read other systems with
// their accesses, whoever asks. An input tried on the same files already is not tried again: its trial is
// among the answer. held says why some were not started: HeldLimit and the rest.
func (e *Engine) TryInputs(ctx context.Context, tx pgx.Tx, object uuid.UUID, origin, prepare string) (ids []uuid.UUID, held string, err error) {
	d, err := e.draftPackage(ctx, object, false)
	var broken *trialFailure
	if errors.As(err, &broken) {
		return nil, HeldPackage, nil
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
			return ids, HeldLimit, nil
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
	in.input = e.keptInput(ctx, in.input)
	files, digest := filesDigest(d.files), inputDigest(in.input)
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM trials WHERE object_id = $1 AND connection = $2 AND scenario = $3 AND input_digest = $4 AND digest = $5
		AND (state IN ('queued', 'done') OR state = 'running' AND started_at > $6) ORDER BY created_at DESC LIMIT 1`,
		object, in.connection, in.scenario, digest, files, e.now().Add(-trialTimeout)).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	r := TrialRequest{Object: object, Connection: in.connection, Scenario: in.scenario, Input: in.input, By: d.creator,
		Origin: origin, EventID: in.event, RunID: in.run, Prepare: prepare, InputAt: in.at, files: files}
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
			state, reason, detail, finished_at, run_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'failed', $13, $14, now(), $15)`, id, r.Object, r.Connection, r.Scenario, r.Input, r.By,
		r.Origin, orNull(r.EventID), r.Prepare, inputDigest(r.Input), r.InputAt, r.files, TrialUnread, why, orNull(r.RunID))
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
		p.TrialsHeld = HeldError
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

// draftTrialsMax is how many inputs of a draft are shown with what came of them.
const draftTrialsMax = 10

// InputTrial is the latest trial of a real input. Key is what its event is about.
type InputTrial struct {
	Trial
	Key string
}

// DraftTrials are the latest trials of the real inputs of a draft, the input that came last first. They show what
// was read with the accesses of the creator: the caller gives them to nobody else.
func (e *Engine) DraftTrials(ctx context.Context, object uuid.UUID) ([]InputTrial, error) {
	rows, err := e.pool.Query(ctx, `SELECT id, key FROM (
			SELECT DISTINCT ON (t.connection, t.scenario, CASE WHEN coalesce(ev.object_key, r.object_key, '') <> '' THEN 'key:' || coalesce(ev.object_key, r.object_key) ELSE t.input_digest END)
				t.id, coalesce(ev.object_key, r.object_key, '') AS key, coalesce(t.input_at, t.created_at) AS at
			FROM trials t LEFT JOIN webhook_events ev ON ev.id = t.event_id LEFT JOIN runs r ON r.id = t.run_id
			WHERE t.object_id = $1 AND t.org_id = charter_org() AND t.origin IN ('event', 'prepare', 'asked')
			ORDER BY t.connection, t.scenario, CASE WHEN coalesce(ev.object_key, r.object_key, '') <> '' THEN 'key:' || coalesce(ev.object_key, r.object_key) ELSE t.input_digest END, t.created_at DESC) l
		ORDER BY at DESC, id LIMIT $2`, object, draftTrialsMax)
	if err != nil {
		return nil, err
	}
	type found struct {
		id  uuid.UUID
		key string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (f found, err error) { return f, r.Scan(&f.id, &f.key) })
	if err != nil {
		return nil, err
	}
	out := []InputTrial{}
	for _, f := range list {
		t, err := e.GetTrial(ctx, f.id)
		if errors.Is(err, ErrNoTrial) {
			continue // its time was up meanwhile
		}
		if err != nil {
			return nil, err
		}
		out = append(out, InputTrial{Trial: t, Key: f.key})
	}
	return out, nil
}

// TryDraft is TryInputs on the word of the person who made the draft, for one that is not prepared: the draft of
// a published agent.
func (e *Engine) TryDraft(ctx context.Context, object, by uuid.UUID) (ids []uuid.UUID, held string, err error) {
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var creator uuid.UUID
		// the draft first, then the lock of its trials: the order a preparation takes them in
		if err := tx.QueryRow(ctx, `SELECT coalesce(created_account, '00000000-0000-0000-0000-000000000000') FROM objects WHERE id = $1 AND org_id = charter_org() FOR UPDATE`,
			object).Scan(&creator); errors.Is(err, pgx.ErrNoRows) {
			return ErrObjectNotFound
		} else if err != nil {
			return err
		}
		if by == uuid.Nil || creator != by {
			return ErrTrialNotOwner
		}
		ids, held, err = e.TryInputs(ctx, tx, object, OriginPrepare, "")
		return err
	})
	return ids, held, err
}
