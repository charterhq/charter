package run_test

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

func gatewayFile(gw, direct string) string {
	f := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: gateway-agent-key, ref: "env:CHARTER_SECRET_MCP_AGENT_{agent}", origin: "` + gw + `"}
  - {name: gateway-fallback-key, ref: "env:CHARTER_SECRET_MCP__FALLBACK", origin: "` + gw + `"}
mcp_servers:
  - name: gateway
    url: ` + gw + `/mcp
    refs: "*"
    naming: {separator: "-"}
    auth: {type: agent_header, header: Authorization, scheme: Bearer, secret: gateway-agent-key, fallback: gateway-fallback-key}
    read:
      jira: [get_issue, search]
`
	if direct != "" {
		f += `  - {name: jira-direct, url: "` + direct + `/mcp", refs: [jira], auth: {type: none}, read: {jira: [get_issue]}}
`
	}
	f += `access:
  - {agent: alert-triage, server: ` + map[bool]string{true: "jira-direct", false: "gateway"}[direct != ""] + `, ref: jira, functions: [create_issue], via: loop}
  - {agent: alert-triage, server: ` + map[bool]string{true: "jira-direct", false: "gateway"}[direct != ""] + `, ref: jira, functions: [add_comment], via: action, approval: any}
`
	return f
}

// Story 2.2, SC-003: the gateway is a server of the registry; the agent calls a function with side
// effects in the loop with its own key; functions the gateway adds later stay hidden without access;
// an action with approval: any runs without an approval. Story 2.4: a direct server takes its ref over.
func TestGatewayAsServer(t *testing.T) {
	t.Setenv("CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE", "own-key-0123456789")
	t.Setenv("CHARTER_SECRET_MCP__FALLBACK", "fallback-key-0123456789")
	gw := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue", "add_comment", "delete_issue"},
		Gateway: true, Refs: []string{"jira"}, Keys: map[string]string{"alert-triage": "own-key-0123456789", "fallback": "fallback-key-0123456789"}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.*"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, gatewayFile(gw.URL, ""))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue", Args: `{"s":"x"}`}}}}
	eng, _ := engineWith(t, pool, model, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s %q", status, runError(t, pool, id))
	}
	if gw.Count("jira-create_issue") != 1 || !strings.Contains(strings.Join(gw.Agents(), ","), "alert-triage") {
		t.Fatalf("gateway calls %v agents %v", gw.Calls(), gw.Agents())
	}
	if got := strings.Join(model.Defs[0], ","); got != "jira.create_issue,jira.get_issue,jira.search" {
		t.Fatalf("the model sees %s", got)
	}
}

func TestGatewayActionApprovalAny(t *testing.T) {
	t.Setenv("CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE", "own-key-0123456789")
	t.Setenv("CHARTER_SECRET_MCP__FALLBACK", "fallback-key-0123456789")
	gw := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"add_comment"}, Gateway: true, Refs: []string{"jira"},
		Keys: map[string]string{"alert-triage": "own-key-0123456789", "fallback": "fallback-key-0123456789"}})
	pool := newDB(t)
	scn := actNow()
	scn.Action = "jira.add_comment"
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, gatewayFile(gw.URL, ""))
	eng, _ := engineWith(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK || gw.Count("jira-add_comment") != 1 {
		t.Fatalf("status %s %q, calls %v", status, runError(t, pool, id), gw.Calls())
	}
}

func TestDirectServerTakesRef(t *testing.T) {
	t.Setenv("CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE", "own-key-0123456789")
	t.Setenv("CHARTER_SECRET_MCP__FALLBACK", "fallback-key-0123456789")
	gw := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Gateway: true, Refs: []string{"jira"}})
	direct := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.get_issue", "jira.create_issue"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, gatewayFile(gw.URL, direct.URL))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{{{Tool: "jira.get_issue"}, {Tool: "jira.create_issue"}}}}
	eng, _ := engineWith(t, pool, model, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s %q", status, runError(t, pool, id))
	}
	if direct.Count("get_issue") != 1 || direct.Count("create_issue") != 1 || len(gw.Calls()) != 0 {
		t.Fatalf("direct %v gateway %v", direct.Calls(), gw.Calls())
	}
}
