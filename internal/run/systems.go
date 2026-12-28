package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/webhook"
)

// SystemUse is a system a package uses: whose agent it is and the functions its scenarios declare.
type SystemUse struct {
	Agent string
	// Object is the draft; uuid.Nil – the published agent. Live says that the draft is of a published agent,
	// which works by its own agreement until its next version does.
	Object uuid.UUID
	Live   bool
	// Same: that draft is the version that works, with nothing changed. There is nothing to publish, so what the owner
	// agrees to in it is of the agent and holds at once.
	Same   bool
	Owner  uuid.UUID
	System string
	// Functions are those declared, by name; "*" is every function to read.
	Functions []string
	// Origins are, by the function a scenario acts with, where the key of its events comes from (KeyOrigin): what a
	// change without asking may be about.
	Origins map[string][]string
	// Own are the systems the package describes itself.
	Own integration.OwnSystems
	// Placement is where a system the draft does not name yet would be written; nil – it is of the package.
	Placement *Placement
	// Changes are the functions wished that change something: each needs a word when.
	Changes []string
}

// SystemState is a connection as a model sees it: states, never a key, an address of a server or an account.
type SystemState struct {
	State     string
	ActsAs    string
	Functions []SystemFunctionState
	// SignIn: the card asks for no key, the person signs in on the page of the service.
	SignIn bool
}

// SystemFunctionState is a function the package asks for and what became of it.
type SystemFunctionState struct {
	Name   string `json:"name"`
	Effect string `json:"effect"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Mode of a change: approval – a person says yes to each, auto – it goes by itself; AutoAllowed – the owner may
	// choose the second in the card now.
	Mode        string `json:"mode,omitempty"`
	AutoAllowed bool   `json:"auto_allowed,omitempty"`
}

// SystemConnections tells the states of connections to systems; internal/accesses implements it.
type SystemConnections interface {
	State(ctx context.Context, use SystemUse) (SystemState, error)
	// SavedKeys are the keys the person has for a system of the catalog and may choose in the card.
	SavedKeys(ctx context.Context, owner uuid.UUID, system string) ([]SavedKey, error)
}

// SavedKey is a key of the person a model talks with, for the model to name it: never its value, its id or its address.
type SavedKey struct {
	Name   string `json:"name"`
	ActsAs string `json:"acts_as,omitempty"`
	// State is ok or refused.
	State string `json:"state"`
	// Agents are the published ones that work with it.
	Agents []SavedKeyAgent `json:"agents,omitempty"`
}

// SavedKeyAgent is an agent with a key; Changes: it may change something there.
type SavedKeyAgent struct {
	Name    string `json:"name"`
	Changes bool   `json:"changes"`
}

// SetSystems turns the connections to systems on.
func (e *Engine) SetSystems(s SystemConnections) { e.systems = s }

// SystemUses are the systems of the installation the draft of an object, or the current version of an agent,
// uses, by name. A draft that makes no package yet is a *trialFailure.
func (e *Engine) SystemUses(ctx context.Context, t webhook.Target) ([]SystemUse, error) {
	use, stored := SystemUse{Agent: t.Agent, Object: t.Object}, json.RawMessage(nil)
	if t.Object != uuid.Nil {
		d, err := e.draftPackage(ctx, t.Object, false)
		if err != nil {
			return nil, err
		}
		use.Agent, use.Owner, use.Live, use.Same, stored = d.name, d.creator, d.published != "", d.same, d.stored
	} else {
		cur, err := CurrentOf(ctx, e.pool, t.Agent)
		if err != nil {
			return nil, err
		}
		stored = cur.Stored
		if err := e.pool.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = $1 AND org_id = charter_org()`, t.Agent).Scan(&use.Owner); err != nil {
			return nil, err
		}
	}
	return e.systemUses(ctx, use, stored)
}

// SystemOwner is the target of the connections of an agent or of the draft of an object without a look into its
// package: what is connected is taken back even when the package names it no more or does not load.
func (e *Engine) SystemOwner(ctx context.Context, t webhook.Target) (SystemUse, error) {
	use := SystemUse{Agent: t.Agent, Object: t.Object}
	if t.Object != uuid.Nil {
		owner, err := e.DraftOwner(ctx, t.Object)
		if err != nil {
			return use, err
		}
		link, err := linkOf(ctx, e.pool, t.Object)
		if err != nil {
			return use, err
		}
		if use.Owner = owner; link != nil {
			use.Agent, use.Live = link.Agent, true
		}
		return use, nil
	}
	err := e.pool.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = $1 AND org_id = charter_org()`, t.Agent).Scan(&use.Owner)
	return use, err
}

func (e *Engine) systemUses(ctx context.Context, use SystemUse, stored json.RawMessage) ([]SystemUse, error) {
	var p struct {
		Scenarios   map[string]Scenario    `json:"scenarios"`
		Connections map[string]Connection  `json:"connections"`
		Systems     integration.OwnSystems `json:"systems"`
	}
	if err := json.Unmarshal(stored, &p); err != nil {
		return nil, err
	}
	open, err := e.Systems(ctx)
	if err != nil {
		return nil, err
	}
	declared := map[string][]string{}
	for _, s := range p.Scenarios {
		names := append(s.Reading(), s.Action)
		for _, a := range s.Actions {
			names = append(names, a.Function)
		}
		for _, t := range names {
			ref, fn, ok := strings.Cut(t, ".")
			if ok && fn != "" && !strings.HasPrefix(t, "@") && !slices.Contains(declared[ref], fn) {
				declared[ref] = append(declared[ref], fn)
			}
		}
	}
	out := []SystemUse{}
	use.Own = p.Systems
	for _, n := range sortedNames(p.Systems) {
		if !slices.ContainsFunc(open, func(y *integration.System) bool { return y.Name == n }) {
			open = append(open, p.Systems[n])
		}
	}
	for _, y := range open {
		if fns := declared[y.Name]; len(fns) > 0 {
			if p.Systems[y.Name] == y {
				for _, c := range y.Canaries { // the core reads by them, so the owner agrees to them as well
					if !slices.Contains(fns, c.Function) {
						fns = append(fns, c.Function)
					}
				}
			}
			sort.Strings(fns)
			u := use
			u.System, u.Functions, u.Origins = y.Name, fns, origins(p.Scenarios, p.Connections, y.Name)
			out = append(out, u)
		}
	}
	return out, nil
}

// origins are where the keys of the events come from that start the scenarios acting with functions of a system.
func origins(scenarios map[string]Scenario, connections map[string]Connection, system string) map[string][]string {
	out := map[string][]string{}
	for _, name := range sortedNames(connections) {
		c := connections[name]
		for _, s := range c.Scenarios {
			var fns []string
			for _, a := range scenarios[s].Changes() {
				if ref, fn, _ := strings.Cut(a.Function, "."); ref == system && fn != "" {
					fns = append(fns, fn)
				}
			}
			for _, tool := range scenarios[s].loopFunctions() {
				if ref, fn, _ := strings.Cut(tool, "."); ref == system && fn != "" {
					fns = append(fns, fn)
				}
			}
			if len(fns) == 0 {
				continue
			}
			for _, t := range scenarios[s].Triggers {
				ct, bound := c.Triggers[t.Source]
				if t.Type != "event" || !bound || !takesBody(ct) || ct.Event == nil {
					continue
				}
				o := KeyOrigin(name, t.Source, ct.Event.KeySource())
				for _, fn := range fns {
					if o != "" && !slices.Contains(out[fn], o) {
						out[fn] = append(out[fn], o)
					}
				}
			}
		}
	}
	for _, l := range out {
		sort.Strings(l)
	}
	return out
}

// IsBadDraft says whether an error is a draft that makes no package yet.
func IsBadDraft(err error) bool {
	var bad *trialFailure
	return errors.As(err, &bad)
}

// handSystems gives the connections of a draft to the agent it was published as, with the key: nothing is entered
// twice. A connection the agent has of its own stays. What the owner agreed for the draft waits until every
// connection of the agent runs the version it is for (PromoteSystems).
func (e *Engine) handSystems(ctx context.Context, tx pgx.Tx, object uuid.UUID, result json.RawMessage) error {
	var res struct {
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		return err
	}
	if res.Agent == "" {
		return errors.New("a publication without the name of its agent")
	}
	// whoever enters a key for the draft right now takes the registry first: they come before this or see it done
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	gone, err := tx.Exec(ctx, `
		WITH twice AS (DELETE FROM system_connections c WHERE c.object_id = $1 AND c.org_id = charter_org() AND EXISTS (
		    SELECT 1 FROM system_connections o WHERE o.agent = $2 AND o.system = c.system AND o.org_id = c.org_id AND o.state <> 'revoked')
		    RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'sys-' || id || '-%' FROM twice)`, object, res.Agent)
	if err != nil {
		return err
	}
	// a connection taken back at the agent gives way to the one of its draft
	if _, err := tx.Exec(ctx, `DELETE FROM system_connections o USING system_connections c WHERE c.object_id = $1 AND c.org_id = charter_org()
		AND o.agent = $2 AND o.system = c.system AND o.org_id = c.org_id AND o.state = 'revoked'`, object, res.Agent); err != nil {
		return err
	}
	moved, err := tx.Exec(ctx, `UPDATE system_connections SET agent = $2, object_id = NULL, functions = '{}', schemas = '{}',
		waiting = jsonb_build_object('functions', functions, 'schemas', schemas) WHERE object_id = $1 AND org_id = charter_org()`, object, res.Agent)
	if err != nil {
		return err
	}
	agreed, err := tx.Exec(ctx, `UPDATE system_connections SET waiting = draft - 'object', draft = NULL
		WHERE agent = $2 AND org_id = charter_org() AND draft ->> 'object' = $1::text`, object, res.Agent)
	if err != nil {
		return err
	}
	if err := PromoteSystems(ctx, tx, res.Agent); err != nil {
		return err
	}
	if gone.RowsAffected()+moved.RowsAffected()+agreed.RowsAffected() == 0 {
		return nil
	}
	return systemsChanged(ctx, tx)
}

// PromoteSystems puts in force what the owner agreed for the latest version of an agent, once every connection
// that has a grant runs it: until then the version that works keeps the agreement it works by. It is called
// where a version is published or a grant changes; the agent is locked.
func PromoteSystems(ctx context.Context, tx pgx.Tx, agent string) error {
	var waits bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_connections WHERE agent = $1 AND org_id = charter_org() AND waiting IS NOT NULL)`, agent).
		Scan(&waits); err != nil || !waits {
		return err
	}
	grants, err := Grants(ctx, tx, agent)
	if err != nil {
		return err
	}
	for name := range grants {
		cv, err := ConnectionVersion(ctx, tx, agent, name)
		if err != nil {
			return err
		}
		if !cv.Latest {
			return nil
		}
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE system_connections SET functions = waiting -> 'functions', schemas = waiting -> 'schemas', waiting = NULL
		WHERE agent = $1 AND org_id = charter_org() AND waiting IS NOT NULL`, agent); err != nil {
		return err
	}
	return systemsChanged(ctx, tx)
}

// dropSystems takes away what was connected for the draft of an object that is archived: the keys too.
func dropSystems(ctx context.Context, tx pgx.Tx, object uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	gone, err := tx.Exec(ctx, `
		WITH gone AS (DELETE FROM system_connections WHERE object_id = $1 AND org_id = charter_org() RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'sys-' || id || '-%' FROM gone)`, object)
	if err != nil {
		return err
	}
	over, err := tx.Exec(ctx, `UPDATE system_connections SET draft = NULL WHERE org_id = charter_org() AND draft ->> 'object' = $1::text`, object)
	if err != nil || gone.RowsAffected()+over.RowsAffected() == 0 {
		return err
	}
	return systemsChanged(ctx, tx)
}

// systemsChanged lets every replica read the connections again.
func systemsChanged(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1`)
	return err
}

// publishedDraft says whether the object is the draft of a published agent, and whether it changes nothing in it.
func (e *Engine) publishedDraft(ctx context.Context, object uuid.UUID) (live, same bool, err error) {
	if object == uuid.Nil {
		return false, false, nil
	}
	o, err := e.loadObject(ctx, e.pool, object.String(), false)
	if err != nil {
		return false, false, err
	}
	w, err := e.workOf(ctx, e.pool, object)
	if err != nil || w.link == nil {
		return false, false, err
	}
	same, err = e.sameAsWorks(ctx, w, changesOf(o))
	return true, same, err
}

// sameAsWorks says whether the changes of a draft leave the version that works as it is.
func (e *Engine) sameAsWorks(ctx context.Context, w draftWork, changes []PublishFile) (bool, error) {
	if w.link == nil {
		return false, nil
	}
	if diff, err := draft.Diff(w.base, changes); err != nil || len(diff) > 0 {
		return false, nil // what is wrong with the files the check of the package says
	}
	cur, err := currentOf(ctx, e.pool, w.link.Agent)
	return err == nil && cur.ID == w.link.Base, err
}
