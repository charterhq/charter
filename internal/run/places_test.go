package run_test

import (
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// A connection without a grant writes to the shadow channel its owner proved and only there, by the common
// bot; a channel nobody proved gets nothing named. With a grant the agent speaks as its own account.
func TestShadowChannelWithoutGrant(t *testing.T) {
	for name, c := range map[string]struct {
		granted, proved  bool
		channel, account string
	}{
		"granted": {true, false, "sre-shadow", "triage-bot"},
		"proved":  {false, true, "sre-shadow", ""},
		"neither": {false, false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			pool, ctx := newDB(t), tenant.Background()
			applyPackage(t, pool, "1.0.0", sre(advise, run.ConnShadow, func(p *run.Package) {
				p.Agent.Spec.Identities = []run.Identity{{System: "chat", Account: "triage-bot"}}
			}))
			if !c.granted {
				exec(t, pool, `DELETE FROM connection_live WHERE agent = $1`, "alert-triage")
			}
			if c.proved {
				exec(t, pool, `INSERT INTO connection_places (agent, system, channel, confirmed_at) VALUES ($1, 'chat', 'sre-shadow', now())`, "alert-triage")
			}
			eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"x"}`}})
			id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
			if err != nil {
				t.Fatal(err)
			}
			if s := waitDone(t, pool, id); s != run.StatusOK {
				t.Fatalf("%s %s", s, runError(t, pool, id))
			}
			m, _ := ch.LastPost()
			if m.Target.Channel != c.channel || m.Identities["chat"] != c.account {
				t.Errorf("to %q as %q", m.Target.Channel, m.Identities["chat"])
			}
		})
	}
}
