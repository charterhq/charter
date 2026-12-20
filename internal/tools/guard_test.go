package tools_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// An empty registry: the port is off and says what turns it on; List, Check and Call fail with it.
func TestEmptyRegistry(t *testing.T) {
	g := tools.New(tools.Config{})
	nc, off := driver.NotConfigured("tools", g)
	if !off || nc.Port != "tools" || len(nc.Missing) != 1 || nc.Missing[0] != "an integrations file (agentctl integrations apply)" {
		t.Fatalf("not configured %v %v", nc, off)
	}
	var e *driver.ErrNotConfigured
	s := driver.ToolScope{Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.get_issue"}}
	if _, err := g.For(s).List(tenant.Background()); !errors.As(err, &e) {
		t.Fatalf("list %v", err)
	}
	if err := g.Check(tenant.Background(), s, "jira.get_issue"); !errors.As(err, &e) {
		t.Fatalf("check %v", err)
	}
	if _, err := g.For(s).Call(tenant.Background(), "jira.get_issue", nil); !errors.As(err, &e) {
		t.Fatalf("call %v", err)
	}
}

// SC-001 of spec 021, tools.call: a run of an installation that does not let agents call tools is
// refused every call, scripts included, and is offered no tool; a scope without an organization (an
// evaluation, a check before a run) is not asked.
func TestToolsCallEntitlement(t *testing.T) {
	res := entitlementtest.NewResolver()
	res.Disable("tools.call")
	g := tools.New(tools.Config{Points: entitlement.NewPoints(res, nil)})
	ctx := tenant.Background()
	s := driver.ToolScope{Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.get_issue", "script.count"},
		Org: access.DefaultOrg, Owner: uuid.New()}
	for _, tool := range []string{"jira.get_issue", "script.count"} {
		var de *tools.DeniedError
		if err := g.Check(ctx, s, tool); !errors.As(err, &de) || de.Reason != tools.ReasonEntitlement {
			t.Errorf("check %s: %v", tool, err)
		}
		if _, err := g.For(s).Call(ctx, tool, nil); !errors.As(err, &de) || de.Reason != tools.ReasonEntitlement {
			t.Errorf("call %s: %v", tool, err)
		}
	}
	if list, err := g.For(s).List(ctx); err != nil || len(list.Defs) != 0 {
		t.Errorf("list: %v %v", list, err)
	}
	s.Org = uuid.Nil
	var nc *driver.ErrNotConfigured
	if err := g.Check(ctx, s, "jira.get_issue"); !errors.As(err, &nc) {
		t.Errorf("a scope without an organization is asked: %v", err)
	}
}
