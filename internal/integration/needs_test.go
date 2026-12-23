package integration

import (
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
	act := PublishedScenario{Name: "act", Tools: []string{"tracker.get_issue"}, Action: "tracker.assign_issue", Approval: true}

	sa := scenarioAccess(snap, key, read)
	if len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonNotConnectedSystem || !sa.Missing[0].System || len(sa.Read) != 1 {
		t.Fatalf("nobody connected it yet: %+v", sa)
	}
	if n := snap.LiveNeeds(key, []PublishedScenario{read}); len(n) != 0 {
		t.Errorf("a read is no need of the platform: %+v", n)
	}

	c := &SystemConnection{Agent: "helper", Org: org, System: "tracker", State: ConnectionOK, Functions: map[string]Agreed{
		"get_issue": {Digest: "a", Effect: EffectRead}, "assign_issue": {Digest: "b", Effect: EffectChange, Mode: ModeApproval},
	}}
	snap.SystemConnections[accessKeyOf(key.Norm(), "tracker")] = c
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 0 || len(sa.Visible[PathLoop]) != 1 {
		t.Errorf("connected and agreed: %+v", sa)
	}
	n := snap.LiveNeeds(key, []PublishedScenario{read, act})
	if len(n) != 1 || n[0].Function != "tracker.assign_issue" || n[0].Reason != ReasonLoopChange {
		t.Errorf("a change of a system is not carried out yet: %+v", n)
	}

	c.Seen = map[string]string{"get_issue": "other"}
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonFunctionChanged {
		t.Errorf("a function that changed: %+v", sa)
	}
	c.State = ConnectionRevoked
	if sa = scenarioAccess(snap, key, read); len(sa.Missing) != 1 || sa.Missing[0].Reason != ReasonRevoked {
		t.Errorf("taken back: %+v", sa)
	}
}
