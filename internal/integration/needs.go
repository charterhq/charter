package integration

import (
	"slices"

	"github.com/charterhq/charter/internal/access"
)

// Kinds of LiveNeed.
const (
	NeedFunction = "function"
	NeedApproval = "approval"
)

// LiveNeed is what the platform has not allowed yet of what a scenario does live: a function that is not a
// read and that the agent has no access to, or an action whose access asks for an approval the scenario
// does not ask.
type LiveNeed struct {
	Kind     string
	Function string
	Reason   string
	Ask      string
}

// LiveNeeds are the needs of the scenarios named. A function no server serves counts: nobody can say it
// is a read. A read that is not there is no need: the scenario works as it does in shadow. A pattern
// (ref.*) names what its server lists, and of that the model sees only what the agent has access to: it
// needs the server alone.
func (s *Snapshot) LiveNeeds(key access.AgentKey, scenarios []PublishedScenario) []LiveNeed {
	var out []LiveNeed
	add := func(n LiveNeed) {
		if !slices.ContainsFunc(out, func(o LiveNeed) bool { return o.Kind == n.Kind && o.Function == n.Function }) {
			out = append(out, n)
		}
	}
	for _, sc := range scenarios {
		sa := scenarioAccess(s, key, sc)
		for _, m := range sa.Missing {
			if !slices.Contains(sa.Read, m.Function) {
				ask := m.Hint
				if m.System {
					ask = systemAsk(m.Reason)
				}
				add(LiveNeed{Kind: NeedFunction, Function: m.Function, Reason: m.Reason, Ask: ask})
			}
		}
		for _, a := range sa.ActsWithoutApproval {
			if a.DeniedByApprovalRequired {
				add(LiveNeed{Kind: NeedApproval, Function: a.Function, Reason: ReasonApproval,
					Ask: "the scenario " + a.Scenario + " asks a person before " + a.Function + ", or its access gets approval: any"})
			}
		}
		for _, t := range sa.Declared {
			ref, fn := SplitTool(t)
			if fn != "*" || s.BySystem(key, "", ref, fn) {
				continue
			}
			if v := s.Visible(key, ref, fn, PathLoop); v.Reason == ReasonNotConnected || v.Reason == ReasonNotInAgents {
				add(LiveNeed{Kind: NeedFunction, Function: t, Reason: v.Reason, Ask: hint(key.Name, ref, fn, "", v, false)})
			}
		}
	}
	return out
}

// systemAsk is what lets a change of a system go: it is the business of the owner or not there yet.
func systemAsk(reason string) string {
	switch reason {
	case ReasonForbidden:
		return "the installation does not allow this function of the system"
	case ReasonLoopChange:
		return "a change of the system is the action of a scenario, not one of its tools"
	case ReasonNotAChange:
		return "the function only reads: it is a tool of the scenario, not its action"
	case ReasonClosedByAdmin:
		return "an administrator closed the function for the organization: they open it in the settings, on the page of the system"
	case ReasonSwitchedOff:
		return "the owner switched the function off for all their agents: they switch it on in the settings, on the page of the system"
	case ReasonStopped:
		return "the system is stopped: whoever stopped it starts it again"
	}
	return "the owner of the agent connects the system with their key and agrees to the function"
}
