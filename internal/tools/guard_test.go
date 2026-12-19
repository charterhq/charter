package tools_test

import (
	"context"
	"errors"
	"testing"

	"github.com/charterhq/charter/internal/driver"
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
	if _, err := g.For(s).List(context.Background()); !errors.As(err, &e) {
		t.Fatalf("list %v", err)
	}
	if err := g.Check(context.Background(), s, "jira.get_issue"); !errors.As(err, &e) {
		t.Fatalf("check %v", err)
	}
	if _, err := g.For(s).Call(context.Background(), "jira.get_issue", nil); !errors.As(err, &e) {
		t.Fatalf("call %v", err)
	}
}
