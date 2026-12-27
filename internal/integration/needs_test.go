package integration

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
)

// What an owner connected with a key counts as given: a scenario that only reads a system asks the platform
// for nothing, and a change still does.
func TestSystemsInAccess(t *testing.T) {
	org := uuid.New()
	key := access.AgentKey{Org: org, Name: "helper"}
	snap := &Snapshot{
		SystemOrgs: map[uuid.UUID]string{org: "acme"},
		Systems: map[string]*System{"tracker": {Name: "tracker", Title: "Tracker", Orgs: []string{"acme"}, Functions: map[string]SystemFunction{
			"get_issue":    {Effect: EffectRead},
			"assign_issue": {Effect: EffectChange},
		}}},
		SystemConnections: map[string]*SystemConnection{},
	}
	read := PublishedScenario{Name: "read", Tools: []string{"tracker.get_issue"}}
	act := PublishedScenario{Name: "act", Tools: []string{"tracker.get_issue"}, Actions: []PublishedAction{{Function: "tracker.assign_issue", Approval: true}}}

	sa := scenarioAccess(snap, key, read)
	if len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonNotConnectedSystem || !sa.Missing[0].System || len(sa.Read) != 1 {
		t.Fatalf("nobody connected it yet: %+v", sa)
	}
	if n := snap.LiveNeeds(key, []PublishedScenario{read}); len(n) != 0 {
		t.Errorf("a read is no need of the platform: %+v", n)
	}

	c := &SystemConnection{Agent: "helper", Org: org, System: "tracker", State: ConnectionOK, Secrets: []string{"key"}, Functions: map[string]Agreed{
		"get_issue": {Digest: "a", Effect: EffectRead}, "assign_issue": {Digest: "b", Effect: EffectChange, Mode: ModeApproval},
	}}
	snap.SystemConnections[accessKeyOf(key.Norm(), "tracker")] = c
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 0 || len(sa.Visible[PathLoop]) != 1 {
		t.Errorf("connected and agreed: %+v", sa)
	}
	if n := snap.LiveNeeds(key, []PublishedScenario{read, act}); len(n) != 0 {
		t.Errorf("a change the owner agreed to needs nobody else: %+v", n)
	}
	loop := PublishedScenario{Name: "loop", Tools: []string{"tracker.assign_issue"}}
	if n := snap.LiveNeeds(key, []PublishedScenario{loop}); len(n) != 1 || n[0].Reason != ReasonLoopChange {
		t.Errorf("a change among the tools of a model: %+v", n)
	}
	snap.SystemStops = map[string][]Stop{"tracker": {{Org: uuid.New()}}}
	if n := snap.LiveNeeds(key, []PublishedScenario{act}); len(n) != 0 {
		t.Errorf("stopped in another organization: %+v", n)
	}
	snap.SystemStops["tracker"][0].Org = org
	if n := snap.LiveNeeds(key, []PublishedScenario{act}); len(n) != 1 || n[0].Reason != ReasonStopped {
		t.Errorf("stopped here: %+v", n)
	}
	snap.SystemStops = nil

	y := snap.Systems["tracker"]
	y.Owner = OwnerFile
	snap.SystemClosed = map[orgSystem]map[string]bool{{org, "tracker"}: {"assign_issue": true}}
	if n := snap.LiveNeeds(key, []PublishedScenario{act}); len(n) != 1 || n[0].Reason != ReasonClosedByAdmin || !strings.Contains(n[0].Ask, "administrator") {
		t.Errorf("closed by an administrator: %+v", n)
	}
	snap.SystemClosed = nil

	c.Seen = map[string]string{"get_issue": "other"}
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonFunctionChanged {
		t.Errorf("a function that changed: %+v", sa)
	}
	c.State = ConnectionRevoked
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonRevoked {
		t.Errorf("taken back: %+v", sa)
	}
}
