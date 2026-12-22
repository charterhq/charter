package run_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// A connection taken out of the live mode, by a revoke or by a grant of shadow, cuts the run that asks
// the model now; a run in shadow goes on.
func TestLiveModeGoneCutsTheModel(t *testing.T) {
	for name, off := range map[string]func(*run.Engine) error{
		"revoked": func(e *run.Engine) error {
			_, err := e.RevokeConnection(tenant.Background(), "alert-triage", "sre", audit.Actor{Name: "ops"})
			return err
		},
		"turned off by its owner": func(e *run.Engine) error {
			_, err := e.TurnOff(tenant.Background(), "alert-triage", "sre", audit.Actor{Name: "jane"})
			return err
		},
		"to shadow": func(e *run.Engine) error {
			_, err := e.GrantConnection(tenant.Background(), "alert-triage", "sre", run.GrantRequest{Version: "1.0.0", Mode: run.GrantShadow}, audit.Actor{Name: "ops"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newDB(t)
			applyPackage(t, pool, "1.0.0", sre(advise, run.ConnActive, nil))
			model := &stub.Model{Block: true}
			eng, _, ch, _ := startEngine(t, pool, model)
			id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the model", func() bool { return model.CallCount() == 1 })
			if err := off(eng); err != nil {
				t.Fatal(err)
			}
			if s := waitDone(t, pool, id); s != run.StatusCancelled || !strings.Contains(runError(t, pool, id), "no longer live") {
				t.Fatalf("status %s, error %q", s, runError(t, pool, id))
			}
			if ch.PostCount() != 0 {
				t.Errorf("%d posts", ch.PostCount())
			}
		})
	}
	t.Run("in shadow", func(t *testing.T) {
		pool := newDB(t)
		applyPackage(t, pool, "1.0.0", sre(advise, run.ConnShadow, nil))
		model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, Steps: [][]driver.StepEvent{{{Kind: "model_call"}}}, Pause: map[driver.StepEventKind]time.Duration{"model_call": time.Second}}
		eng, _, _, _ := startEngine(t, pool, model)
		id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the model", func() bool { return model.CallCount() == 1 })
		if _, err := eng.RevokeConnection(tenant.Background(), "alert-triage", "sre", audit.Actor{Name: "ops"}); err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("status %s: %s", s, runError(t, pool, id))
		}
	})
}

// A talk of an owner may be in shadow over a live connection: a revoke of the live mode leaves it alone.
func TestLiveModeGoneLeavesShadowRuns(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", sre(advise, run.ConnActive, nil))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, Steps: [][]driver.StepEvent{{{Kind: "model_call"}}}, Pause: map[driver.StepEventKind]time.Duration{"model_call": time.Second}}
	eng, _, _, _ := startEngine(t, pool, model)
	env := envelope("d1", "fp1")
	env.Shadow = true
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the model", func() bool { return model.CallCount() == 1 })
	if _, err := eng.RevokeConnection(tenant.Background(), "alert-triage", "sre", audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Fatalf("status %s: %s", s, runError(t, pool, id))
	}
}

// The grant goes while the model works and nothing cuts the run (the cut is missed, another replica):
// the next call with side effects is refused, and the run ends before it answers.
func TestLiveModeGoneStopsTheNextCall(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue", "jira.get_issue"}
	applyPackage(t, pool, "1.0.0", sre(scn, run.ConnActive, nil))
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, Steps: [][]driver.StepEvent{{{Kind: "model_call"}}}, Pause: map[driver.StepEventKind]time.Duration{"model_call": time.Second},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.get_issue", Args: `{}`}, {Tool: "jira.create_issue", Args: `{"s":"x"}`}}}}
	eng, ch := engineWith(t, pool, model, g)
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the model", func() bool { return model.CallCount() == 1 })
	exec(t, pool, `DELETE FROM connection_live WHERE agent = $1`, "alert-triage")
	if s := waitDone(t, pool, id); s != run.StatusSuspended || !strings.Contains(runError(t, pool, id), "before the answer") {
		t.Errorf("status %s, error %q", s, runError(t, pool, id))
	}
	if jira.Count("get_issue") != 1 || jira.Count("create_issue") != 0 {
		t.Errorf("get_issue %d, create_issue %d: a function to read goes through, one with side effects does not", jira.Count("get_issue"), jira.Count("create_issue"))
	}
	if ch.PostCount() != 0 {
		t.Errorf("%d posts", ch.PostCount())
	}
}

// What a run has done is still told: the grant goes between the action and its answer.
func TestLiveModeGoneAfterTheAction(t *testing.T) {
	pool := newDB(t)
	scn := act
	scn.Approval = nil
	applyPackage(t, pool, "1.0.0", sre(scn, run.ConnActive, nil))
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"a"}`}})
	ch.FailAt, ch.FailErr = 1, errors.New("the channel is away")
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", scn.Name, envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first post", func() bool { return ch.PostCalls() == 1 })
	exec(t, pool, `DELETE FROM connection_live WHERE agent = $1`, "alert-triage")
	if s := waitDone(t, pool, id); s != run.StatusOK || len(tools.Calls) != 1 || ch.PostCount() != 1 {
		t.Fatalf("status %s, %d actions, %d posts: %s", s, len(tools.Calls), ch.PostCount(), runError(t, pool, id))
	}
}
