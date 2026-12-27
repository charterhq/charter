package run

import (
	"slices"
	"sort"
)

// SurfaceVersion is the version of the schema of a surface: a grant of an older one is computed
// again by a migration when it grows.
const SurfaceVersion = 1

// Surface is what a connection of a version may do outside the model: the actions of its scenarios
// and transitions, where it answers, the chat accounts it speaks as, the sources that launch it with
// their places and who may talk to it, and its schedules. A grant of the platform holds the surface it
// was given on; a later version runs live only within it. Parameters of actions and prompts are not
// part of it: live trusts the owner with the whole function.
type Surface struct {
	V             int               `json:"v"`
	Actions       []SurfaceAction   `json:"actions"`
	Reply         string            `json:"reply"`
	ShadowChannel string            `json:"shadow_channel"`
	Identities    []string          `json:"identities"`
	Sources       []SurfaceSource   `json:"sources"`
	Schedules     []SurfaceSchedule `json:"schedules"`
	// Talkers are who may talk through the web sources (people of the UI).
	Talkers Talkers `json:"talkers"`
}

// SurfaceAction is an action a scenario or a transition calls and how people confirm it.
type SurfaceAction struct {
	Scenario         string   `json:"scenario"`
	Function         string   `json:"function"`
	Approval         bool     `json:"approval"`
	Approvers        []string `json:"approvers"`
	DistinctApprover bool     `json:"distinct_approver"`
}

// SurfaceSource is a source the connection binds: its kind (the receiver: raw, a webhook format, web,
// or chat for the channel drivers), the places of a chat source and who may talk through it.
type SurfaceSource struct {
	Source  string   `json:"source"`
	Kind    string   `json:"kind"`
	Places  []string `json:"places"`
	Talkers Talkers  `json:"talkers"`
}

// SurfaceSchedule is a schedule a connection runs.
type SurfaceSchedule struct {
	Scenario string `json:"scenario"`
	Cron     string `json:"cron"`
}

// Talkers are who may talk: anyone the channel lets in (open), or the users and the groups named.
type Talkers struct {
	Open   bool     `json:"open"`
	Users  []string `json:"users"`
	Groups []string `json:"groups"`
}

// SurfaceOf is the surface of a connection of a package.
func SurfaceOf(p Package, connection string) Surface {
	s := Surface{V: SurfaceVersion, Actions: []SurfaceAction{}, Identities: []string{}, Sources: []SurfaceSource{},
		Schedules: []SurfaceSchedule{}, Talkers: Talkers{Users: []string{}, Groups: []string{}}}
	c, ok := p.Connections[connection]
	if !ok {
		return s
	}
	s.Reply, s.ShadowChannel = c.Channels["reply"], c.Channels["shadow"]
	for _, id := range p.Agent.Spec.Identities {
		s.Identities = append(s.Identities, id.System+":"+id.Account)
	}
	for _, name := range sortedNames(p.Scenarios) {
		scn := p.Scenarios[name]
		// a transition or an action over the object runs in any connection with the object; a scenario
		// with a trigger only where the connection enables it
		if !c.enables(name) && scn.Transition == nil && !scn.ObjectAction() {
			continue
		}
		acts := func(function string, asks *Approval) {
			a := SurfaceAction{Scenario: name, Function: function, Approvers: []string{}}
			if asks != nil {
				a.Approval, a.DistinctApprover = true, asks.DistinctApprover
				a.Approvers = append(a.Approvers, asks.Approvers...)
				sort.Strings(a.Approvers)
			}
			s.Actions = append(s.Actions, a)
		}
		if len(scn.Actions) == 0 && scn.Action != "" {
			acts(scn.Action, scn.Approval)
		}
		for _, x := range scn.Actions {
			switch {
			case !x.Ask:
				acts(x.Function, nil)
			case scn.Question != nil:
				acts(x.Function, scn.Question)
			default:
				acts(x.Function, &Approval{})
			}
		}
		if !c.enables(name) {
			continue
		}
		for _, t := range scn.Triggers {
			if t.Type != "schedule" {
				continue
			}
			if _, bound := c.Triggers[t.Source]; !bound {
				continue
			}
			cron := t.Schedule
			if o := c.Triggers[t.Source].Schedule; o != "" {
				cron = o
			}
			s.Schedules = append(s.Schedules, SurfaceSchedule{Scenario: name, Cron: cron})
		}
	}
	for _, src := range sortedNames(c.Triggers) {
		ct := c.Triggers[src]
		kind := ct.Receiver
		if kind == "" {
			kind = "raw"
			if hasTrigger(p, c, "message", src) {
				kind = "chat"
			}
		}
		if !hasTrigger(p, c, "message", src) && !hasTrigger(p, c, "event", src) && !hasTrigger(p, c, "call", src) {
			continue // a schedule source: in schedules
		}
		ss := SurfaceSource{Source: src, Kind: kind, Places: sortedCopy(ct.Channels), Talkers: talkersOf(ct)}
		s.Sources = append(s.Sources, ss)
		if kind == ReceiverWeb {
			s.Talkers = unionTalkers(s.Talkers, ss.Talkers)
		}
	}
	return s
}

func talkersOf(ct ConnectionTrigger) Talkers {
	return Talkers{Open: len(ct.Users) == 0 && len(ct.Groups) == 0, Users: sortedCopy(ct.Users), Groups: sortedCopy(ct.Groups)}
}

func unionTalkers(a, b Talkers) Talkers {
	out := Talkers{Open: a.Open || b.Open, Users: sortedCopy(append(slices.Clone(a.Users), b.Users...)),
		Groups: sortedCopy(append(slices.Clone(a.Groups), b.Groups...))}
	out.Users, out.Groups = slices.Compact(out.Users), slices.Compact(out.Groups)
	return out
}

// Outside lists the fields of cur that go past the granted surface: empty is within it.
func Outside(cur, granted Surface) []string {
	var out []string
	if !actionsWithin(cur.Actions, granted.Actions) {
		out = append(out, "actions")
	}
	if cur.Reply != granted.Reply {
		out = append(out, "reply")
	}
	if cur.ShadowChannel != granted.ShadowChannel {
		out = append(out, "shadow_channel")
	}
	if !subset(cur.Identities, granted.Identities) {
		out = append(out, "identities")
	}
	if !sourcesWithin(cur.Sources, granted.Sources) {
		out = append(out, "sources")
	}
	if !subset(cur.Schedules, granted.Schedules) {
		out = append(out, "schedules")
	}
	if !talkersWithin(cur.Talkers, granted.Talkers) {
		out = append(out, "talkers")
	}
	return out
}

func actionsWithin(cur, granted []SurfaceAction) bool {
	for _, a := range cur {
		ok := slices.ContainsFunc(granted, func(g SurfaceAction) bool {
			return g.Scenario == a.Scenario && g.Function == a.Function &&
				(a.Approval || !g.Approval) && (a.DistinctApprover || !g.DistinctApprover) && slices.Equal(a.Approvers, g.Approvers)
		})
		if !ok {
			return false
		}
	}
	return true
}

func sourcesWithin(cur, granted []SurfaceSource) bool {
	for _, s := range cur {
		i := slices.IndexFunc(granted, func(g SurfaceSource) bool { return g.Source == s.Source && g.Kind == s.Kind })
		if i < 0 {
			return false
		}
		g := granted[i]
		// no places is every place: wider than any list
		if len(g.Places) > 0 && (len(s.Places) == 0 || !subset(s.Places, g.Places)) {
			return false
		}
		if !talkersWithin(s.Talkers, g.Talkers) {
			return false
		}
	}
	return true
}

func talkersWithin(cur, granted Talkers) bool {
	if granted.Open {
		return true
	}
	return !cur.Open && subset(cur.Users, granted.Users) && subset(cur.Groups, granted.Groups)
}

func subset[T comparable](a, b []T) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Modes of a grant and effective modes of a connection.
const (
	// GrantLive may be live: the connection is active when its version declares active.
	GrantLive = "live"
	// GrantShadow is shadow with its shadow channel and the talkers of its surface.
	GrantShadow = "shadow"

	// EffActive answers where the launch came from and acts.
	EffActive = "active"
	// EffShadow answers only in the shadow channel and never acts.
	EffShadow = "shadow"
	// EffUngranted is shadow without a grant: the journal only, no chat listens, only the owner talks.
	EffUngranted = "ungranted"
	// EffPaused takes no launches.
	EffPaused = "paused"
)

// Grant is what the platform gave a connection: the version and its surface, the mode and whether
// a launch may send the answer elsewhere.
type Grant struct {
	VersionID     string  `json:"version_id"`
	Mode          string  `json:"mode"`
	ReplyRedirect bool    `json:"reply_redirect"`
	Surface       Surface `json:"surface"`
	// OffByOwner: the owner of the agent turned the connection off; no publication turns it live again.
	OffByOwner bool `json:"off_by_owner,omitempty"`
}

// Effective is the mode a connection of a package works in under a grant (nil: none) and what of it
// waits for a grant: fields past the surface, and mode when it declares active under a shadow grant.
// A version past the surface is not taken by ConnectionVersion: this says why.
func Effective(p Package, connection string, g *Grant) (string, []string) {
	c := p.Connections[connection]
	if c.Status == ConnPaused {
		return EffPaused, nil
	}
	if g == nil {
		var pending []string
		if c.Status == ConnActive {
			pending = append(pending, "mode")
		}
		return EffUngranted, pending
	}
	pending := Outside(SurfaceOf(p, connection), g.Surface)
	switch {
	case c.Status == ConnActive && g.Mode == GrantLive:
		return EffActive, pending
	case c.Status == ConnActive:
		return EffShadow, append(pending, "mode")
	}
	return EffShadow, pending
}
