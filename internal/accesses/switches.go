package accesses

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/replica"
)

// switchesSince is the migration that brought the switches: a core that does not know it lets a call pass.
const switchesSince = 83

// OffInstallation is a function the file keeps closed; the other reasons are of integration.Switches.
const OffInstallation = "installation"

// FunctionItem is a function of a system with its switch, as a person sees it for their agents, or an administrator for
// the organization.
type FunctionItem struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Words  string `json:"words,omitempty"`
	Effect string `json:"effect"`
	Listed bool   `json:"listed,omitempty"`
	On     bool   `json:"on"`
	// Off is why it is off: owner, new, organization, installation; Why are the words of the installation.
	Off string `json:"off,omitempty"`
	Why string `json:"why,omitempty"`
	// Gone: the server does not show it now, and somebody agreed to it or chose it before.
	Gone bool `json:"gone,omitempty"`
	// Links: people read links by it, so an administrator who closes it closes them too.
	Links bool `json:"links,omitempty"`
	// ByItself says of a change of a system an administrator added whether agents may make it without a question.
	ByItself *ByItself      `json:"by_itself,omitempty"`
	Agents   []FunctionUser `json:"agents"`
	Waits    int            `json:"waits"`
}

// ByItself is the word of an administrator about a change: Target is the argument that names what is changed, "" – every
// change is asked about; Args are those that may name it. Stale: the word was given, and the server shows other arguments
// since.
type ByItself struct {
	Target string   `json:"target,omitempty"`
	Args   []string `json:"args"`
	Stale  bool     `json:"stale,omitempty"`
}

// FunctionUser is an agent somebody agreed to the function for, or a draft: Object, and its title for its owner alone.
type FunctionUser struct {
	Agent  string `json:"agent,omitempty"`
	Object string `json:"object,omitempty"`
	Title  string `json:"title,omitempty"`
	Owner  string `json:"owner,omitempty"`
}

// Functions are the functions of a system with their switches: of a person, or of the organization when person is
// uuid.Nil.
func (s *Systems) Functions(ctx context.Context, person uuid.UUID, system string) ([]FunctionItem, error) {
	s.synced(ctx)
	y, err := s.catalogue(ctx, system)
	if err != nil {
		return nil, err
	}
	org, owner := access.AgentOf(ctx, "").Norm().Org, ""
	if person != uuid.Nil {
		owner = person.String()
	}
	w := s.Live().SwitchesOf(system, org, owner)
	items := map[string]*FunctionItem{}
	for n, f := range y.Functions {
		items[n] = &FunctionItem{Name: n, Title: f.Title, Words: f.Words, Effect: f.Effect, Listed: f.Listed}
	}
	if y.OfOrg() {
		schemas, err := integration.OrgSchemas(ctx, s.Pool, y.Added.ID)
		if err != nil {
			return nil, err
		}
		for n, f := range y.Functions {
			if f.Effect != integration.EffectChange || !f.Listed {
				continue
			}
			b := &ByItself{Args: integration.TargetArgs(schemas[n])}
			if len(f.Target) > 0 {
				b.Target = f.Target[0]
			}
			_, given := y.Added.ByItself[n]
			b.Stale = given && b.Target == ""
			items[n].ByItself = b
		}
	}
	gone := func(name, effect string) *FunctionItem {
		it := items[name]
		if it == nil {
			it = &FunctionItem{Name: name, Title: name, Effect: effect, Listed: true, Gone: true}
			items[name] = it
		}
		return it
	}
	for n, c := range w.Choices {
		gone(n, c.Effect)
	}
	for n := range w.Closed {
		gone(n, integration.EffectChange)
	}
	rows, err := s.Pool.Query(ctx, `SELECT c.id::text, c.agent, coalesce(c.object_id::text, ''), coalesce((SELECT o.title FROM objects o WHERE o.id = c.object_id), ''),
			(SELECT username FROM accounts WHERE id = c.owner_account), c.functions, coalesce(c.waiting -> 'functions', '{}'), coalesce(c.draft -> 'functions', '{}')
		FROM system_connections c WHERE c.org_id = charter_org() AND c.system = $1 AND c.state <> 'revoked' AND ($2 = '00000000-0000-0000-0000-000000000000'::uuid OR c.owner_account = $2)
		ORDER BY c.agent, c.id`, system, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var u FunctionUser
		var now, waiting, draft map[string]integration.Agreed
		if err := rows.Scan(&id, &u.Agent, &u.Object, &u.Title, &u.Owner, &now, &waiting, &draft); err != nil {
			return nil, err
		}
		if person != uuid.Nil {
			u.Owner = ""
		} else {
			u.Title, u.Object = "", "" // a draft is of its owner alone
		}
		all := maps.Clone(draft)
		maps.Copy(all, waiting)
		maps.Copy(all, now)
		for n, a := range all {
			it := gone(n, a.Effect)
			it.Agents = append(it.Agents, u)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if rows, err = s.Pool.Query(ctx, `SELECT d.bound ->> 'function', count(*) FROM waits w JOIN drafts d ON d.id = w.draft_id JOIN system_connections c ON c.id = d.access_id
		WHERE w.state = 'open' AND c.org_id = charter_org() AND c.system = $1 AND ($2 = '00000000-0000-0000-0000-000000000000'::uuid OR c.owner_account = $2)
			AND d.bound ? 'function' GROUP BY 1`, system, person); err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var waits int
		if err := rows.Scan(&n, &waits); err != nil {
			return nil, err
		}
		if it := items[n]; it != nil {
			it.Waits = waits
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]FunctionItem, 0, len(items))
	for _, n := range slices.Sorted(maps.Keys(items)) {
		it := items[n]
		if it.Agents == nil {
			it.Agents = []FunctionUser{}
		}
		it.Links = slices.ContainsFunc(y.Links, func(l integration.SystemLink) bool { return l.Function == n })
		it.Off = offOf(y, w, n, it.Effect, person == uuid.Nil)
		if ok, why := y.Allowed(n); !it.Gone && !ok {
			it.Off, it.Why = OffInstallation, why
		}
		it.On = it.Off == ""
		out = append(out, *it)
	}
	return out, nil
}

// offOf is why a function is off for a person; for the organization it is off when it is closed, and nobody chose.
func offOf(y *integration.System, w integration.Switches, name, effect string, org bool) string {
	off := w.Off(y, name, effect)
	if org && off != integration.OffOrganization {
		return ""
	}
	return off
}

// Switch turns functions of a system on and off for every agent of the person. What is not named stays. The functions
// that are off now are returned: the open questions about them are to be closed.
func (s *Systems) Switch(ctx context.Context, by audit.Actor, person uuid.UUID, system string, set map[string]integration.Choice) ([]string, error) {
	off, on, touched, err := s.checkSwitch(ctx, person, system, set)
	if err != nil {
		return nil, err
	}
	err = s.changeSwitches(ctx, by, system, func(tx pgx.Tx) error { return stillMember(ctx, tx, person) }, func(tx pgx.Tx) (audit.Action, error) {
		add, _ := json.Marshal(set)
		_, err := tx.Exec(ctx, `INSERT INTO system_choices (account_id, system, functions) VALUES ($1, $2, $3)
			ON CONFLICT (org_id, account_id, system) DO UPDATE SET functions = system_choices.functions || $3, updated_at = now()`, person, system, add)
		return audit.SystemSwitched, err
	}, map[string]any{"off": off, "on": on, "agents": touched})
	return off, err
}

// Close closes functions of a system for every agent of the organization, or opens them again: then the choice of each
// person holds as before.
func (s *Systems) Close(ctx context.Context, by audit.Actor, system string, set map[string]bool) ([]string, error) {
	choices := map[string]integration.Choice{}
	for n, closed := range set {
		choices[n] = integration.Choice{On: !closed}
	}
	closed, open, touched, err := s.checkSwitch(ctx, uuid.Nil, system, choices)
	if err != nil {
		return nil, err
	}
	err = s.changeSwitches(ctx, by, system, nil, func(tx pgx.Tx) (audit.Action, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM system_closed WHERE org_id = charter_org() AND system = $1 AND function = ANY($2)`, system, open); err != nil {
			return "", err
		}
		_, err := tx.Exec(ctx, `INSERT INTO system_closed (system, function, closed_by) SELECT $1, f, $3 FROM unnest($2::text[]) f ON CONFLICT DO NOTHING`, system, closed, by.Name)
		return audit.SystemClosed, err
	}, map[string]any{"closed": closed, "opened": open, "agents": touched})
	return closed, err
}

// checkSwitch sorts what is switched and counts the agents that lose something by it.
func (s *Systems) checkSwitch(ctx context.Context, person uuid.UUID, system string, set map[string]integration.Choice) (off, on []string, touched int, err error) {
	items, err := s.Functions(ctx, person, system)
	if err != nil {
		return nil, nil, 0, err
	}
	known := map[string]FunctionItem{}
	for _, it := range items {
		known[it.Name] = it
	}
	if len(set) == 0 {
		return nil, nil, 0, refuse(http.StatusUnprocessableEntity, "invalid", "name the functions")
	}
	off, on = []string{}, []string{}
	agents := map[string]bool{}
	for n, c := range set {
		it, ok := known[n]
		if !ok {
			return nil, nil, 0, refuse(http.StatusUnprocessableEntity, "function_unknown", "the system has no function %s", n)
		}
		if person != uuid.Nil && c.Effect != integration.EffectRead && c.Effect != integration.EffectChange {
			return nil, nil, 0, refuse(http.StatusUnprocessableEntity, "invalid", "%s: effect is what you were shown, read or change", n)
		}
		if c.On {
			on = append(on, n)
			continue
		}
		off = append(off, n)
		for _, a := range it.Agents {
			agents[a.Agent+"\x1f"+a.Object+"\x1f"+a.Owner] = true
		}
	}
	sort.Strings(off)
	sort.Strings(on)
	if len(off) == 0 {
		return off, on, 0, nil
	}
	// a core of the release before does not know a switch: until it is gone "off" would not be true
	if err := s.coresKnow(ctx, switchesSince); err != nil {
		return nil, nil, 0, err
	}
	return off, on, len(agents), nil
}

// coresKnow refuses while a core of an earlier release is at work that does not know the migration.
func (s *Systems) coresKnow(ctx context.Context, migration int64) error {
	cores, err := replica.List(ctx, s.Pool)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(cores, func(c replica.View) bool { return !c.Lost && c.Schema < migration }) {
		return refuse(http.StatusConflict, "core_updating", "an earlier core is still at work here and does not know this: try again in a few minutes")
	}
	return nil
}

// changeSwitches writes a change of switches. The row of the system is locked as a stop of it does: a change of the
// system that is leaving holds it, so after the answer nothing goes by what is off.
func (s *Systems) changeSwitches(ctx context.Context, by audit.Actor, system string, first func(pgx.Tx) error, write func(pgx.Tx) (audit.Action, error), details map[string]any) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if first != nil {
			if err := first(tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		if y, err := integration.SystemNow(ctx, tx, system, true); err != nil {
			return err
		} else if y == nil {
			return refuse(http.StatusNotFound, "system_unknown", "the installation has no system %s", system)
		}
		action, err := write(tx)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(action, "system:"+system, details)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`)
		return err
	})
	if err == nil {
		s.synced(ctx)
	}
	return err
}
