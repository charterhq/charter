package run_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// sre is a package with one connection sre that launches scn from the event source alerts.
func sre(scn run.Scenario, status string, change func(*run.Package)) run.Package {
	scn.Triggers = []run.Trigger{{Type: "event", Source: "alerts"}}
	p := run.Package{Scenarios: map[string]run.Scenario{scn.Name: scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{scn.Name}, Status: status,
			Channels: map[string]string{"shadow": "sre-shadow"}, Triggers: map[string]run.ConnectionTrigger{"alerts": {}}}}}
	if change != nil {
		change(&p)
	}
	return p
}

// publishAs stores a version without a grant, as an owner's publication does; the version id.
func publishAs(t *testing.T, pool *pgxpool.Pool, version string, p run.Package) uuid.UUID {
	t.Helper()
	b, _ := json.Marshal(p)
	ctx := tenant.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: "alert-triage", Team: "sre"}, version, "sha-"+version, "", b, registry.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return uuid.MustParse(id)
}

// What a surface holds and when a version goes past it: a new action, a weaker approval, another reply
// channel, a new source, wider talkers, a new schedule or identity; a stricter approval and narrower
// talkers stay within.
func TestSurface(t *testing.T) {
	base := sre(act, run.ConnActive, nil)
	granted := run.SurfaceOf(base, "sre")
	if len(granted.Actions) != 1 || !granted.Actions[0].Approval || !granted.Actions[0].DistinctApprover || len(granted.Sources) != 1 {
		t.Fatalf("surface %+v", granted)
	}
	for name, c := range map[string]struct {
		change func(*run.Package)
		want   []string
	}{
		"the same": {nil, nil},
		"another prompt": {func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Instructions = "other"
			p.Scenarios["triage"] = s
		}, nil},
		"another function": {func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Action = "jira.delete_issue"
			p.Scenarios["triage"] = s
		}, []string{"actions"}},
		"no approval": {func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Approval = nil
			p.Scenarios["triage"] = s
		}, []string{"actions"}},
		"another reply channel": {func(p *run.Package) {
			c := p.Connections["sre"]
			c.Channels = map[string]string{"shadow": "sre-shadow", "reply": "elsewhere"}
			p.Connections["sre"] = c
		}, []string{"reply"}},
		"a new source": {func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Triggers = append(s.Triggers, run.Trigger{Type: "event", Source: "tickets"})
			p.Scenarios["triage"] = s
			c := p.Connections["sre"]
			c.Triggers = map[string]run.ConnectionTrigger{"alerts": {}, "tickets": {}}
			p.Connections["sre"] = c
		}, []string{"sources"}},
		"a schedule": {func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Triggers = append(s.Triggers, run.Trigger{Type: "schedule", Source: "daily", Schedule: "0 9 * * *"})
			p.Scenarios["triage"] = s
			c := p.Connections["sre"]
			c.Triggers = map[string]run.ConnectionTrigger{"alerts": {}, "daily": {}}
			p.Connections["sre"] = c
		}, []string{"schedules"}},
		"an identity": {func(p *run.Package) {
			p.Agent.Spec.Identities = []run.Identity{{System: "mattermost", Account: "bot"}}
		}, []string{"identities"}},
	} {
		got := run.Outside(run.SurfaceOf(sre(act, run.ConnActive, c.change), "sre"), granted)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: outside %v, want %v", name, got, c.want)
		}
	}
	// a stricter approval stays within a grant without one; talkers narrower than the grant too
	loose := run.SurfaceOf(sre(actNow(), run.ConnActive, nil), "sre")
	if got := run.Outside(granted, loose); len(got) != 0 {
		t.Fatalf("an approval added: %v", got)
	}
	web := func(users ...string) run.Package {
		return sre(advise, run.ConnActive, func(p *run.Package) {
			s := p.Scenarios["triage"]
			s.Triggers = []run.Trigger{{Type: "message", Source: "chat"}}
			p.Scenarios["triage"] = s
			c := p.Connections["sre"]
			c.Triggers = map[string]run.ConnectionTrigger{"chat": {Receiver: run.ReceiverWeb, Users: users}}
			p.Connections["sre"] = c
		})
	}
	two := run.SurfaceOf(web("ann", "bob"), "sre")
	if got := run.Outside(run.SurfaceOf(web("ann"), "sre"), two); len(got) != 0 {
		t.Fatalf("narrower talkers: %v", got)
	}
	if got := run.Outside(run.SurfaceOf(web("ann", "eve"), "sre"), two); !slices.Equal(got, []string{"sources", "talkers"}) {
		t.Fatalf("another talker: %v", got)
	}
	if got := run.Outside(run.SurfaceOf(web(), "sre"), two); !slices.Equal(got, []string{"sources", "talkers"}) {
		t.Fatalf("anyone instead of two: %v", got)
	}
}

// A grant holds a version: a version past its surface waits and the granted one keeps running live;
// a version within it runs; a connection without a grant runs in shadow on the journal only; a revoked
// grant closes the open waits of the connection and a live run does not act after it.
func TestConnectionVersion(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	b, _ := json.Marshal(sre(act, run.ConnActive, nil))
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	v1, err := run.ConnectionVersion(ctx, pool, "alert-triage", "sre")
	if err != nil || v1.Mode != run.EffActive || len(v1.Pending) != 0 || v1.Grant == nil || v1.Grant.Mode != run.GrantLive {
		t.Fatalf("agentd apply grants the connection: %+v %v", v1, err)
	}

	// the owner publishes a version with another function: it waits, 1.0.0 runs live
	publishAs(t, pool, "1.1.0", sre(act, run.ConnActive, func(p *run.Package) {
		s := p.Scenarios["triage"]
		s.Action = "jira.delete_issue"
		p.Scenarios["triage"] = s
	}))
	cv, err := run.ConnectionVersion(ctx, pool, "alert-triage", "sre")
	if err != nil || cv.VersionID != v1.VersionID || cv.Mode != run.EffActive || !slices.Equal(cv.Pending, []string{"actions"}) {
		t.Fatalf("a version past the surface: %+v %v", cv, err)
	}
	// then a version within the surface: it runs, and the one past it is no longer the latest
	v3 := publishAs(t, pool, "1.2.0", sre(act, run.ConnActive, func(p *run.Package) {
		s := p.Scenarios["triage"]
		s.Instructions = "be brief"
		p.Scenarios["triage"] = s
	}))
	if cv, _ = run.ConnectionVersion(ctx, pool, "alert-triage", "sre"); cv.VersionID != v3 || cv.Mode != run.EffActive || len(cv.Pending) != 0 {
		t.Fatalf("a version within the surface: %+v", cv)
	}
	states, err := run.ConnectionStates(ctx, pool, "alert-triage")
	if err != nil || len(states) != 1 || states[0].Declared != "active" || states[0].Effective != run.EffActive || states[0].Version != "1.2.0" {
		t.Fatalf("states %+v %v", states, err)
	}

	// a run waits for approval, the grant is revoked: the wait closes, the run does not act
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "approval", func() bool { _, ok := ch.LastApproval(); return ok })
	n, err := eng.RevokeConnection(ctx, "alert-triage", "sre", audit.Actor{Name: "ops"})
	if err != nil || n != 1 {
		t.Fatalf("revoke: %d %v", n, err)
	}
	if status := waitDone(t, pool, id); status == run.StatusOK || len(tools.Calls) != 0 {
		t.Fatalf("a run after the grant was revoked: %s, calls %v", status, tools.Calls)
	}
	if _, err := eng.RevokeConnection(ctx, "alert-triage", "sre", audit.Actor{Name: "ops"}); !errors.Is(err, run.ErrNoGrant) {
		t.Fatalf("a second revoke: %v", err)
	}

	// without a grant: shadow, the journal only, not even the shadow channel
	if cv, _ = run.ConnectionVersion(ctx, pool, "alert-triage", "sre"); cv.Mode != run.EffUngranted || !slices.Equal(cv.Pending, []string{"mode"}) {
		t.Fatalf("no grant: %+v", cv)
	}
	id, _, err = eng.Accept(ctx, "alert-triage", "triage", replied("d2", "fp2"))
	if err != nil {
		t.Fatal(err)
	}
	var shadow bool
	var reply *string
	_ = pool.QueryRow(ctx, `SELECT shadow, envelope -> 'reply' ->> 'channel' FROM runs WHERE id = $1`, id).Scan(&shadow, &reply)
	if !shadow || reply != nil {
		t.Fatalf("a run without a grant: shadow %v, reply %v", shadow, reply)
	}

	// the grant is given on the version that waits, not on another
	if _, err := eng.GrantConnection(ctx, "alert-triage", "sre", run.GrantRequest{Version: "1.0.0"}, audit.Actor{Name: "ops"}); !errors.Is(err, run.ErrVersionMismatch) {
		t.Fatalf("a grant on an old version: %v", err)
	}
	cv, err = eng.GrantConnection(ctx, "alert-triage", "sre", run.GrantRequest{Version: "1.2.0", Mode: run.GrantShadow}, audit.Actor{Name: "ops"})
	if err != nil || cv.Mode != run.EffShadow || !slices.Equal(cv.Pending, []string{"mode"}) {
		t.Fatalf("a shadow grant of an active connection: %+v %v", cv, err)
	}
	id, _, _ = eng.Accept(ctx, "alert-triage", "triage", replied("d3", "fp3"))
	_ = pool.QueryRow(ctx, `SELECT shadow, envelope -> 'reply' ->> 'channel' FROM runs WHERE id = $1`, id).Scan(&shadow, &reply)
	if !shadow || reply == nil || *reply != "sre-shadow" {
		t.Fatalf("a run of a shadow grant: shadow %v, reply %v", shadow, reply)
	}
}

// A transition with an action, @publish too, does not act in shadow without a grant: the stage stays.
func TestTransitionInShadow(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM connection_live WHERE agent = 'alert-triage'`); err != nil {
		t.Fatal(err)
	}
	obj := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	runID, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	status := waitDone(t, pool, runID)
	var waits int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM waits WHERE run_id = $1`, runID).Scan(&waits)
	got, _ := eng.GetObject(ctx, obj.ID)
	if status != run.StatusOK || waits != 0 || got.Stage == "published" || versions(t, pool, "ticket-triage") != 0 {
		t.Fatalf("a transition in shadow: %s %q, waits %d, stage %s", status, runError(t, pool, runID), waits, got.Stage)
	}
}

// Without a grant nobody but the owner talks to the agent: no chat listens, MayTalk refuses everyone
// (the API lets the owner of the agent past it); with a grant the chat
// listens, and MayTalk lets people in once the agent is open.
func TestUngrantedTalk(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	p := sre(advise, run.ConnActive, func(p *run.Package) {
		s := p.Scenarios["triage"]
		s.Triggers = []run.Trigger{{Type: "message", Source: "chat"}, {Type: "message", Source: "web"}}
		p.Scenarios["triage"] = s
		c := p.Connections["sre"]
		c.Triggers = map[string]run.ConnectionTrigger{"chat": {}, "web": {Receiver: run.ReceiverWeb}}
		p.Connections["sre"] = c
		p.Agent.Spec.Identities = []run.Identity{{System: "chat", Account: "bot"}}
	})
	publishAs(t, pool, "1.0.0", p)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ls, err := eng.Listeners(ctx)
	if err != nil || len(ls) != 0 {
		t.Fatalf("listeners without a grant: %v %v", ls, err)
	}
	if err := eng.MayTalk(ctx, "alert-triage", "sre", talker("eve")); err == nil {
		t.Fatal("eve talks to an agent without a grant")
	}
	if _, err := eng.GrantConnection(ctx, "alert-triage", "sre", run.GrantRequest{Version: "1.0.0"}, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if ls, _ = eng.Listeners(ctx); len(ls) != 1 || ls[0].Source != "chat" {
		t.Fatalf("listeners with a grant: %v", ls)
	}
	if err := eng.MayTalk(ctx, "alert-triage", "sre", talker("eve")); !errors.Is(err, driver.ErrForbidden) {
		t.Fatalf("eve and a closed agent: %v", err)
	}
	testdb.OpenAgent(t, pool, "alert-triage")
	if err := eng.MayTalk(ctx, "alert-triage", "sre", talker("eve")); err != nil {
		t.Fatalf("eve with a grant and an open agent: %v", err)
	}
}
