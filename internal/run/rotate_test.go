package run_test

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// Story 3.3, SC-004: the key is rotated at the server and in its backend; the first call after it gets
// 401, the core reads the key again, and the next call of the same step carries the new value.
func TestKeyRotatedAfter401(t *testing.T) {
	const old, rotated = "jira-token-old-012345", "jira-token-new-012345"
	t.Setenv("CHARTER_SECRET_JIRA", old)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"s": old}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.get_issue"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, jiraRegistry(jira.URL, ""))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.get_issue"}}, {{Tool: "jira.get_issue"}, {Tool: "jira.get_issue"}}}}
	eng, _ := engineWith(t, pool, model, g)
	ctx := tenant.Background()
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK || jira.Count("get_issue") != 1 {
		t.Fatalf("before the rotation: %s, calls %d", status, jira.Count("get_issue"))
	}
	t.Setenv("CHARTER_SECRET_JIRA", rotated)
	jira.SetKeys(map[string]string{"s": rotated})
	id, _, _ = eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("after the rotation: %s %q", status, runError(t, pool, id))
	}
	res := model.ToolResults[1]
	if len(res) != 2 || !strings.Contains(res[0], "not sent") || strings.HasPrefix(res[1], "error") || jira.Count("get_issue") != 2 {
		t.Fatalf("results %v, calls %d", res, jira.Count("get_issue"))
	}
}

// An action whose server refuses the key even after it is read again: one more attempt, then failed,
// and the server did nothing.
func TestActionKeyRefusedTwice(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": "another-key-0123456789"}})
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action, approval: any}\n"))
	eng, _ := engineWith(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed || runError(t, pool, id) != "not sent: the server refused the key" {
		t.Fatalf("status %s %q", status, runError(t, pool, id))
	}
	if n := count(t, pool, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = 'executing'`, id); n != 2 || jira.Count("create_issue") != 0 {
		t.Fatalf("attempts of the action %d, calls %d", n, jira.Count("create_issue"))
	}
}
