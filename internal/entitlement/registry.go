package entitlement

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/charterhq/charter/internal/access"
)

// Name is a registered name: only Register makes one, so a check of a name nobody registered does not
// compile.
type Name struct{ d *Def }

// String is the name.
func (n Name) String() string {
	if n.d == nil {
		return ""
	}
	return n.d.Name
}

// Def is the definition behind the name.
func (n Name) Def() Def { return *n.d }

var (
	regMu    sync.Mutex
	registry = map[string]*Def{}
)

// Register adds a name to the registry. The core registers its names here; a commercial build
// registers its own from its packages. A second name of the same spelling panics.
func Register(d Def) Name {
	regMu.Lock()
	defer regMu.Unlock()
	if d.Name == "" || d.Kind == 0 || d.OnFailure == 0 {
		panic(fmt.Sprintf("entitlement %q: a name needs a kind and a failure rule", d.Name))
	}
	if _, ok := registry[d.Name]; ok {
		panic(fmt.Sprintf("entitlement %q is registered twice", d.Name))
	}
	if d.Kind == Gauge && d.Count == nil {
		panic(fmt.Sprintf("entitlement %q: a gauge needs Count", d.Name))
	}
	c := d
	registry[d.Name] = &c
	return Name{d: &c}
}

// Lookup is the name of this spelling, if it is registered.
func Lookup(name string) (Name, bool) {
	regMu.Lock()
	defer regMu.Unlock()
	d, ok := registry[name]
	return Name{d: d}, ok
}

// Names are all registered names, sorted.
func Names() []Name {
	regMu.Lock()
	defer regMu.Unlock()
	out := make([]Name, 0, len(registry))
	for _, d := range registry {
		out = append(out, Name{d: d})
	}
	slices.SortFunc(out, func(a, b Name) int { return strings.Compare(a.d.Name, b.d.Name) })
	return out
}

// The names of the core. Agents of the service account (the builder, shared agents) and the service
// account itself are not counted by the gauges: they are the installation's, not a member's.
var (
	AgentsCreate = Register(Def{
		Name: "agents.create", Kind: Gauge, Pers: []Per{PerOrg}, OnFailure: Allow,
		Title: "Create agents", Description: "A new agent appears in the organization.",
		Count: func(ctx context.Context, q access.Querier, s Subject, _ Per) (int64, error) {
			var n int64
			err := q.QueryRow(ctx, `SELECT count(*) FROM agents WHERE org_id = $1
				AND owner_id IS DISTINCT FROM (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')`,
				s.Org).Scan(&n)
			return n, err
		},
	})
	AgentsPublish = Register(Def{
		Name: "agents.publish", Kind: Switch, OnFailure: Allow,
		Title: "Publish agents", Description: "A new version of an agent goes live.",
	})
	RunsStart = Register(Def{
		Name: "runs.start", Kind: Meter, Periods: []Period{Day, Month}, Pers: []Per{PerOrg, PerAgent}, OnFailure: Allow,
		Title: "Start runs", Description: "An agent starts a run: by a call, a schedule, a message or a transition.",
	})
	ModelsTokens = Register(Def{
		Name: "models.tokens", Kind: Meter, Periods: []Period{Day, Month}, Pers: []Per{PerOrg, PerAgent}, OnFailure: Allow,
		Title: "Model tokens", Description: "Tokens the models of runs spend; checked when a run starts.",
	})
	ToolsCall = Register(Def{
		Name: "tools.call", Kind: Switch, OnFailure: Allow,
		Title: "Call tools", Description: "An agent calls a function, a script or an integration.",
	})
	WaitsCreate = Register(Def{
		Name: "waits.create", Kind: Switch, OnFailure: Allow,
		Title: "Ask people", Description: "An agent waits for a person to approve or answer.",
	})
	MembersAdd = Register(Def{
		Name: "members.add", Kind: Gauge, Pers: []Per{PerOrg}, OnFailure: Allow,
		Title: "Members", Description: "A person who logs in for the first time joins the organization.",
		Count: func(ctx context.Context, q access.Querier, s Subject, _ Per) (int64, error) {
			var n int64
			err := q.QueryRow(ctx, `SELECT count(*) FROM organization_members m JOIN accounts a ON a.id = m.account_id
				WHERE m.org_id = $1 AND a.issuer <> 'charter'`, s.Org).Scan(&n)
			return n, err
		},
	})
)

// The events of actions; the names of checked actions are their names in the registry.
const (
	EventAgentsCreate    = "agents.create"
	EventAgentsPublish   = "agents.publish"
	EventRunsStart       = "runs.start"
	EventRunsFinish      = "runs.finish"
	EventModelsCall      = "models.call"
	EventUsageReconciled = "usage.reconciled"
	EventToolsCall       = "tools.call"
	EventWaitsCreate     = "waits.create"
	EventMembersAdd      = "members.add"
)

// Events are the event names of the core, sorted.
func Events() []string {
	e := []string{EventAgentsCreate, EventAgentsPublish, EventRunsStart, EventRunsFinish, EventModelsCall,
		EventUsageReconciled, EventToolsCall, EventWaitsCreate, EventMembersAdd}
	slices.Sort(e)
	return e
}
