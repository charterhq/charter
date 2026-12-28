package run_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

var placeCode = regexp.MustCompile(`\d{6}`)

// newAgentDraft is an object of alice with the files of a new agent, whose package names its live channel alone and
// starts by an event and by a timetable the connection sets over that of the scenario.
func newAgentDraft(t *testing.T) (*run.Engine, *stub.Channel, *pgxpool.Pool, run.ObjectView) {
	t.Helper()
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	eng, ch := startPublisherOn(t, pool, &stub.Model{})
	obj, err := eng.CreateObject(tenant.Background(), "alert-triage", "platform", "a new agent", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]string
	for _, f := range exampleFiles(t, "ticket-triage", func(p, c string) string {
		switch p {
		case "connections/support.yml":
			c = strings.Replace(c, ", shadow: support-triage-shadow", "", 1)
			c = strings.Replace(c, "    tickets: {receiver: raw}\n", "    tickets: {receiver: raw}\n    daily: {schedule: \"CRON_TZ=Europe/Berlin 0 9 * * 1-5\", input: {ticket: {id: \"T-1\", subject: s, body: b}}}\n", 1)
		case "scenarios/classify/scenario.yml":
			c = strings.Replace(c, "  triggers:\n", "  triggers:\n    - {type: schedule, source: daily, schedule: \"0 1 * * *\"}\n", 1)
		}
		return c
	}) {
		items = append(items, map[string]string{"id": f.Path, "path": f.Path, "content": f.Content})
	}
	raw, _ := json.Marshal(items)
	v, err := eng.EditState(tenant.Background(), obj.ID, map[string]run.FieldEdit{"work": {Value: []byte(`"sorts tickets"`)}, "package": {Value: raw}}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return eng, ch, pool, v
}

// provePlace proves a channel by its code for the draft.
func provePlace(t *testing.T, eng *run.Engine, ch *stub.Channel, object, channel string) {
	t.Helper()
	h := run.Holder{Object: uuid.MustParse(object)}
	if err := eng.SendPlaceCode(tenant.Background(), h, channel); err != nil {
		t.Fatal(err)
	}
	m, _ := ch.LastPost()
	if err := eng.ConfirmPlace(tenant.Background(), h, channel, placeCode.FindString(m.Text), as("alice")); err != nil {
		t.Fatal(err)
	}
}

func openWait(t *testing.T, eng *run.Engine, object string, not string) run.WaitView {
	t.Helper()
	var w run.WaitView
	waitFor(t, "the wait of the publication", func() bool {
		v, err := eng.GetObject(tenant.Background(), object)
		if err != nil || len(v.Waits) != 1 || v.Waits[0].ID == not {
			return false
		}
		w = v.Waits[0]
		return true
	})
	return w
}

// The channel of the answers in shadow is chosen with the publication: people confirm it with the rest, another
// choice is another confirmation, one version is made, and the draft has nothing left to publish.
func TestPublishWithPlace(t *testing.T) {
	eng, ch, pool, obj := newAgentDraft(t)
	ctx := tenant.Background()
	first, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	was := openWait(t, eng, obj.ID, "")
	if p := was.Summary.Places; len(p) != 1 || p[0].Connection != "support" || p[0].Channel != "" || !p[0].Needed || p[0].Reply != "support-triage" || p[0].ReplyTitle != "" {
		t.Fatalf("places before a choice: %+v", p)
	}
	if s := was.Summary.Schedules; len(s) != 1 || s[0].Cron != "0 9 * * 1-5" || s[0].TZ != "Europe/Berlin" || s[0].Scenario != "classify" {
		t.Fatalf("the timetable is the one of the connection: %+v", s)
	}

	places := map[string]string{"support": "team"}
	if _, err := eng.StartTransitionWith(ctx, obj.ID, "published", obj.Rev, places, as("alice")); !errors.Is(err, run.ErrPlaceNotConfirmed) {
		t.Fatalf("a channel nobody proved: %v", err)
	}
	provePlace(t, eng, ch, obj.ID, "team")
	if _, err := eng.StartTransitionWith(ctx, obj.ID, "published", obj.Rev, map[string]string{"elsewhere": "team"}, as("alice")); publishCode(err) != "invalid" {
		t.Fatalf("a connection the package has not: %v", err)
	}
	if got := openWait(t, eng, obj.ID, ""); got.ID != was.ID {
		t.Fatal("a refusal closed the wait")
	}
	runID, err := eng.StartTransitionWith(ctx, obj.ID, "published", obj.Rev, places, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, first); status != run.StatusCancelled {
		t.Errorf("the first publication: %s", status)
	}
	now := openWait(t, eng, obj.ID, was.ID)
	if now.Fingerprint == was.Fingerprint {
		t.Error("the place is not among what is confirmed")
	}
	if p := now.Summary.Places[0]; p.Channel != "team" || p.Title != "Name of team" {
		t.Errorf("the place: %+v", p)
	}
	if _, err := eng.StartTransitionWith(ctx, obj.ID, "published", obj.Rev, places, as("alice")); !errors.Is(err, run.ErrTransitionBusy) {
		t.Errorf("the same place again: %v", err)
	}
	if err := eng.ResolveAsOwner(ctx, was.ID, as("alice"), was.Fingerprint, true, false); err == nil {
		t.Error("the wait of the earlier choice was answered")
	}
	if err := eng.ResolveAsOwner(ctx, now.ID, as("alice"), was.Fingerprint, true, false); err == nil {
		t.Error("the fingerprint of the earlier choice was taken")
	}
	if err := eng.ResolveAsOwner(ctx, now.ID, as("alice"), now.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("%s: %s", status, runError(t, pool, runID))
	}
	var versions int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM agent_versions WHERE agent = 'ticket-triage'`).Scan(&versions)
	cv, err := run.ConnectionVersion(ctx, pool, "ticket-triage", "support")
	if err != nil || versions != 1 || cv.Package.Connections["support"].Channels["shadow"] != "team" || cv.Place == nil || cv.Place.Channel != "team" {
		t.Fatalf("%d versions, %+v, place %+v: %v", versions, cv.Package.Connections["support"].Channels, cv.Place, err)
	}
	d, err := eng.GetAgentDraft(ctx, obj.ID)
	if err != nil || d.Stale || len(d.Files) != 0 {
		t.Fatalf("the draft after the publication: %+v %v", d, err)
	}
}

// One code is enough for the direct messages of a person: the next agent gets them without one, for that person,
// that channel and nobody else.
func TestDirectPlaceProvedOnce(t *testing.T) {
	eng, ch, pool, first := newAgentDraft(t)
	ctx := tenant.Background()
	second, err := eng.CreateObject(ctx, "alert-triage", "platform", "another", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	h := run.Holder{Object: uuid.MustParse(second.ID)}
	has := func(what, channel string, direct bool, who string, want bool) {
		t.Helper()
		if got, err := eng.HasPlace(ctx, h, channel, direct, as(who)); err != nil || (got != "") != want {
			t.Errorf("%s: %v %v, want %v", what, got, err, want)
		}
	}
	has("nothing is proved yet", "dm-alice", true, "alice", false)
	provePlace(t, eng, ch, first.ID, "dm-alice")
	provePlace(t, eng, ch, first.ID, "team")
	has("a channel of others is proved for each agent", "team", false, "alice", false)
	has("the login leads to other direct messages now", "dm-alice-2", true, "alice", false)
	has("another person", "dm-alice", true, "bob", false)
	has("without an account", "dm-alice", true, "nobody", false)
	has("the same person and channel", "dm-alice", true, "alice", true)
	has("and the right stays", "dm-alice", false, "alice", true)
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'channel.confirm' AND details ->> 'by' = 'direct_proved' AND actor_kind = 'person'`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows of the log: %v", rows, err)
	}
}
