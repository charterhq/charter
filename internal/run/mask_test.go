package run_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

// SC-006: a secret of any setting, in any of its encodings, never reaches the errors of steps and runs,
// the journal events (S1a), the bodies of steps and the instructions (S1t) – whether it comes from a
// tool answer, a model call, an error of the model or a failed action, also when it sits on the edge
// where a body is clipped.
func TestSecretsNeverReachTheJournal(t *testing.T) {
	canary := func(n int) string { return fmt.Sprintf("Canary%02d-x/y+z=w&q", n) } // 16+ characters, no colon
	settings := []struct{ name, value, secret string }{
		{"CHARTER_MODEL_KEY", canary(1), canary(1)},
		{"CHARTER_BIFROST_KEY", canary(2), canary(2)},
		{"CHARTER_SECRET_MCP_AGENT_A", canary(3), canary(3)},
		{"CHARTER_API_TOKENS", "ops:" + canary(4), canary(4)},
		{"CHARTER_MM_TOKEN", canary(5), canary(5)},
		{"CHARTER_MM_BOTS", "bot:" + canary(6), canary(6)},
		{"CHARTER_APPROVAL_SECRET", canary(7), canary(7)},
		{"CHARTER_OIDC_CLIENT_SECRET", canary(8), canary(8)},
		{"CHARTER_CH_PASSWORD", canary(9), canary(9)},
		{"CHARTER_CH_URL", "http://reader:" + url.QueryEscape(canary(10)) + "@ch:8123", canary(10)},
		{"CHARTER_DATABASE_URL", "postgres://charter:" + url.QueryEscape(canary(11)) + "@db/charter", canary(11)},
	}
	for _, s := range settings {
		t.Setenv(s.name, s.value)
	}
	secrets, err := config.Secrets()
	if err != nil {
		t.Fatal(err)
	}
	forms := func(s string) []string {
		q, _ := json.Marshal(s)
		return []string{s, strings.Trim(string(q), `"`), url.QueryEscape(s), base64.StdEncoding.EncodeToString([]byte(s))}
	}

	pool := newDB(t)
	scn := actNow()
	scn.Instructions = "rules " + strings.Join(forms(canary(7)), " ")
	applyAgent(t, pool, scn)
	ctx := tenant.Background()
	var ids []string
	for i := range 50 {
		s := settings[i%len(settings)].secret
		form := forms(s)[i%4]
		text := "leak " + form + " end"
		model := &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}
		drv, tools, _, _ := stub.Set(model)
		switch i % 3 {
		case 0: // the answer of a tool the model called, what a model call added and answered, a body clipped at the secret
			q, _ := json.Marshal(text)
			edge, _ := json.Marshal(strings.Repeat("p", 1024-len(`"`)-len("leak ")-4) + text)
			model.Steps = [][]driver.StepEvent{cat(
				[]driver.StepEvent{{Kind: driver.ModelCallStarted, ID: "m1", Call: &driver.ModelCall{Messages: []driver.CallMessage{
					{Role: "user", Source: driver.SourceFeedback, Text: text}}}},
					{Kind: driver.ModelCallEnded, ID: "m1", Call: &driver.ModelCall{Response: &driver.CallMessage{Role: "assistant", Source: driver.SourceModel, Text: text}}}},
				tool("1", "metrics.query", text),
				toolOut("2", "logs.search", `{"q":`+string(q)+`}`, string(q)),
				toolOut("3", "logs.search", `{}`, string(edge)))}
		case 1: // the model fails, then answers
			model.Errors = []error{fmt.Errorf("%w: %s", driver.ErrRejected, text)}
		case 2: // the action fails
			tools.Failures = map[string][]error{"jira.create_issue": {&driver.ToolError{Text: text}}}
		}
		cfg := testConfig()
		cfg.Masker = secret.NewSet(secrets)
		cfg.MaxBody = 1024
		eng, err := run.New(pool, drv, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		id, _, _ := eng.Accept(ctx, "alert-triage", "triage", replied(fmt.Sprintf("d%d", i), fmt.Sprintf("fp%d", i)))
		waitDone(t, pool, id)
		_ = eng.Stop(ctx)
		ids = append(ids, id)

		var masked int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND error LIKE '%[masked]%'`, id).Scan(&masked)
		var runErr string
		_ = pool.QueryRow(ctx, `SELECT error FROM runs WHERE id = $1`, id).Scan(&runErr)
		if masked == 0 && !strings.Contains(runErr, "[masked]") {
			t.Fatalf("run %d (path %d): the secret was not masked anywhere; run error %q", i, i%3, runErr)
		}
	}
	var bodies, masked int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE strpos(coalesce(input, '') || coalesce(output, ''), '[masked]') > 0)
		FROM run_step_bodies`).Scan(&bodies, &masked); err != nil || bodies == 0 || masked == 0 {
		t.Fatalf("bodies %d, masked %d, %v", bodies, masked, err)
	}
	for _, s := range settings {
		for _, f := range forms(s.secret) {
			var n int
			if err := pool.QueryRow(ctx, `
				SELECT (SELECT count(*) FROM run_steps WHERE strpos(error, $1) > 0) +
				       (SELECT count(*) FROM runs WHERE strpos(error, $1) > 0) +
				       (SELECT count(*) FROM journal_events WHERE strpos(data::text, $1) > 0) +
				       (SELECT count(*) FROM run_step_bodies WHERE strpos(coalesce(input, '') || coalesce(output, ''), $1) > 0) +
				       (SELECT count(*) FROM run_instructions WHERE strpos(text, $1) > 0)`, f).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				t.Fatalf("%s as %q found in %d rows", s.name, f, n)
			}
		}
	}
}
