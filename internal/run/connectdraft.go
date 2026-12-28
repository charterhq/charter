package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/integration"
)

// A system of the catalog is connected to a draft before the package names it (spec 030): the card works on the
// package as it would be, held in memory, and the word of the owner writes it, in one transaction with what they
// agreed to. No model writes the declaration.

// Placement is where the core writes a connection in the package of a draft.
type Placement struct {
	Scenario string `json:"scenario"`
	// Files are those that change; empty – the package has it all.
	Files []string `json:"files"`
}

// ConnectError says why a system cannot be written into a draft.
type ConnectError struct {
	Code, Msg string
	// Scenarios are those to choose from (scenario_required).
	Scenarios []string
}

func (e *ConnectError) Error() string { return e.Msg }

func noConnect(code, format string, args ...any) *ConnectError {
	return &ConnectError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// SystemWish is what is asked for in the card: functions of a system and the scenario they go to, "" – the only one.
type SystemWish struct {
	System, Scenario string
	Functions        []string
}

// SystemPlaced is what the owner chose of the changes, by function: when the agent makes it, whether by itself, and
// its arguments as the system showed them.
type SystemPlaced struct {
	When    map[string]string
	Auto    map[string]bool
	Schemas map[string]json.RawMessage
}

// anyArguments stand for the arguments of a function until the key lets the system show them.
var anyArguments = json.RawMessage(`{"type":"object"}`)

// WishedSystem is the use of a system by the draft of an object as it would be with the wish in it. A draft that
// makes no package yet has no place for it: the key and the agreement are kept, the package comes later.
func (e *Engine) WishedSystem(ctx context.Context, object uuid.UUID, wish SystemWish) (SystemUse, error) {
	use := SystemUse{Object: object, System: wish.System}
	y, err := e.catalogSystem(ctx, wish.System)
	if err != nil {
		return use, err
	}
	o, err := e.loadObject(ctx, e.pool, object.String(), false)
	if err != nil {
		return use, err
	}
	w, err := e.workOf(ctx, e.pool, object)
	if err != nil {
		return use, err
	}
	if use.Owner = o.CreatedAccount; use.Owner == uuid.Nil {
		return use, noConnect("no_owner", "the draft has no account of its creator")
	}
	if w.link == nil {
		if _, _, err := split(y, wish.Functions); err != nil {
			return use, err
		}
		use.Functions = slices.Clone(wish.Functions)
		slices.Sort(use.Functions)
		return use, nil
	}
	use.Agent, use.Live = w.link.Agent, true
	files, place, err := e.place(ctx, o, w, y, wish, SystemPlaced{})
	if err != nil {
		return use, err
	}
	if use.Same, err = e.sameAsWorks(ctx, w, files); err != nil {
		return use, err
	}
	whole, err := w.whole(files)
	if err != nil {
		return use, err
	}
	stored, err := e.pkgs.Compiled(ctx, whole, Publication{ObjectAgent: o.Agent, ObjectID: o.ID, Owner: use.Owner, Base: w.link.Base, BaseAgent: w.link.Agent, BaseFiles: w.base}, false)
	if err != nil {
		return use, invalidDraft(err)
	}
	uses, err := e.systemUses(ctx, use, stored)
	if err != nil {
		return use, err
	}
	i := slices.IndexFunc(uses, func(u SystemUse) bool { return u.System == wish.System })
	if i < 0 {
		return use, noConnect("nothing_chosen", "choose what the agent does in %s", y.Title)
	}
	uses[i].Placement = place
	_, uses[i].Changes, _ = split(y, wish.Functions)
	return uses[i], nil
}

// PlaceSystem writes the wish of the owner into the files of the draft. It is called in the transaction of their
// agreement, before the registry is locked: agents, agent_drafts, objects come first.
func (e *Engine) PlaceSystem(ctx context.Context, tx pgx.Tx, object uuid.UUID, wish SystemWish, placed SystemPlaced, by string) error {
	y, err := e.catalogSystem(ctx, wish.System)
	if err != nil {
		return err
	}
	link, err := linkOf(ctx, tx, object)
	if err != nil {
		return err
	}
	if link == nil {
		return nil // no package yet: who writes it finds the agreement
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() FOR UPDATE`, link.Agent); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_drafts WHERE object_id = $1 FOR UPDATE`, object); err != nil {
		return err
	}
	o, err := e.loadObject(ctx, tx, object.String(), true)
	if err != nil {
		return err
	}
	w, err := e.workOf(ctx, tx, object)
	if err != nil {
		return err
	}
	if w.link == nil || o.ArchivedAt != nil {
		return noConnect("stale", "the draft is published or archived by now: open the agent")
	}
	files, place, err := e.place(ctx, o, w, y, wish, placed)
	if err != nil || len(place.Files) == 0 {
		return err
	}
	return e.writeFiles(ctx, tx, o, files, by)
}

// writeFiles puts files into the draft of an object, locked, in the name of a person. Those that are the same stay.
func (e *Engine) writeFiles(ctx context.Context, tx pgx.Tx, o objectRow, files []PublishFile, by string) (err error) {
	before := changesOf(o)
	if o.frozen() {
		// a change opens the draft again as a message does
		i := slices.IndexFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.From == o.Stage && t.On == "message" && t.Action == "" })
		if i < 0 {
			return noConnect("frozen", "the draft is closed at this stage")
		}
		if err := e.moveObject(ctx, tx, o.ID, o.Spec.Transitions[i], audit.Actor{Name: by, Kind: audit.KindSystem}); err != nil {
			return err
		}
		if o, err = e.loadObject(ctx, tx, o.ID.String(), true); err != nil {
			return err
		}
	}
	field := ""
	for _, f := range o.Fields {
		if f.Files {
			field = f.Name
			break
		}
	}
	state, changed := maps.Clone(o.State), []string{}
	list := []any{}
	for _, it := range items(state[field]) {
		list = append(list, maps.Clone(it))
	}
	for _, f := range files {
		if slices.ContainsFunc(before, func(b PublishFile) bool { return b.Path == f.Path && b.Content == f.Content && b.Deleted == f.Deleted }) {
			continue
		}
		i := slices.IndexFunc(list, func(it any) bool { return it.(map[string]any)["path"] == f.Path })
		if i < 0 {
			list = append(list, map[string]any{"id": f.Path, "path": f.Path})
			i = len(list) - 1
		}
		it := list[i].(map[string]any)
		it["content"] = f.Content
		changed = append(changed, field+"/"+fmt.Sprint(it["id"]))
	}
	state[field] = list
	if err := e.saveState(ctx, tx, o, state, changed, FieldSource{Source: "person", By: by}, nil); err != nil {
		return invalidDraft(err)
	}
	return nil
}

// place puts the wish into the files of a draft: its changes with the new ones among them.
func (e *Engine) place(ctx context.Context, o objectRow, w draftWork, y *integration.System, wish SystemWish, placed SystemPlaced) ([]PublishFile, *Placement, error) {
	reads, makes, err := split(y, wish.Functions)
	if err != nil {
		return nil, nil, err
	}
	changes := changesOf(o)
	// the files as they are written: the number of the next version is not among the changes
	files, err := draft.Merge(w.base, changes)
	if err != nil {
		return nil, nil, noConnect("invalid_draft", "%s", err)
	}
	if e.pkgs == nil {
		return nil, nil, ErrPublishOff
	}
	pub := Publication{ObjectAgent: o.Agent, ObjectID: o.ID, Owner: o.CreatedAccount, Base: w.link.Base, BaseAgent: w.link.Agent, BaseFiles: w.base}
	stored, err := e.pkgs.Compiled(ctx, files, pub, false)
	if err != nil {
		// agent.yml may have lost what a scenario still uses: with the wish in it the draft may load again
		mended, derr := draft.Declare(files, y.Name, wish.Functions)
		if derr != nil || len(wish.Functions) == 0 {
			return nil, nil, invalidDraft(err)
		}
		again, merr := e.pkgs.Compiled(ctx, mended, pub, false)
		if merr != nil {
			return nil, nil, invalidDraft(err)
		}
		stored = again
	}
	var p struct {
		Scenarios map[string]Scenario `json:"scenarios"`
	}
	if err := json.Unmarshal(stored, &p); err != nil {
		return nil, nil, err
	}
	name, err := scenarioFor(p.Scenarios, wish)
	if err != nil {
		return nil, nil, err
	}
	at := &Placement{Scenario: name, Files: []string{}}
	if len(wish.Functions) == 0 {
		return changes, at, nil // what the draft uses already
	}
	c := draft.Connection{System: y.Name, Scenario: name, Reads: reads}
	for _, fn := range makes {
		ch := draft.NewChange{Function: fn, Title: y.Functions[fn].Title, Arguments: placed.Schemas[fn], When: strings.TrimSpace(placed.When[fn]), Auto: placed.Auto[fn]}
		if len(ch.Arguments) == 0 {
			ch.Arguments = anyArguments
		}
		c.Changes = append(c.Changes, ch)
	}
	news, err := draft.Connect(files, c)
	if errors.Is(err, draft.ErrUnsupported) {
		return nil, nil, noConnect("write_unsupported", "%s", err)
	} else if err != nil {
		return nil, nil, noConnect("invalid_draft", "%s", err)
	}
	out := slices.Clone(changes)
	for _, f := range news {
		at.Files = append(at.Files, f.Path)
		if i := slices.IndexFunc(out, func(c PublishFile) bool { return c.Path == f.Path }); i >= 0 {
			out[i] = f
		} else {
			out = append(out, f)
		}
	}
	return out, at, nil
}

// catalogSystem is a system of the installation: one the package describes itself is asked for by what it declares,
// else a text of somebody else could name an address as a system people know.
func (e *Engine) catalogSystem(ctx context.Context, name string) (*integration.System, error) {
	all, err := e.Systems(ctx)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, y := range all {
		if y.Name == name {
			return y, nil
		}
		names = append(names, y.Name)
	}
	return nil, noConnect("system_unknown", "the installation has no system %q; it has: %s", name, strings.Join(names, ", "))
}

// split sorts the functions of a wish into those that read and those that change, in the order of the wish.
func split(y *integration.System, functions []string) (reads, changes []string, err error) {
	for _, n := range functions {
		f, ok := y.Functions[n]
		switch {
		case !ok:
			return nil, nil, noConnect("function_unknown", "%s has no function %q; it has: %s", y.Name, n, strings.Join(nearNames(y, n), ", "))
		case f.Effect == integration.EffectRead:
			if !slices.Contains(reads, n) {
				reads = append(reads, n)
			}
		case !slices.Contains(changes, n):
			changes = append(changes, n)
		}
	}
	return reads, changes, nil
}

// maxNearNames bounds the functions a refusal names: a server may have hundreds.
const maxNearNames = 40

// nearNames are the functions of a system for one who named a function it does not have: all of a short list, of a long
// one those that share a word with the name, then those the installation describes.
func nearNames(y *integration.System, name string) []string {
	all := y.FunctionNames()
	if len(all) <= maxNearNames {
		return all
	}
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	near := slices.DeleteFunc(slices.Clone(all), func(n string) bool {
		return !slices.ContainsFunc(words, func(w string) bool { return len(w) > 3 && strings.Contains(strings.ToLower(n), w) })
	})
	for _, n := range all {
		if !y.Functions[n].Listed && !slices.Contains(near, n) {
			near = append(near, n)
		}
	}
	return near[:min(len(near), maxNearNames)]
}

func scenarioFor(all map[string]Scenario, wish SystemWish) (string, error) {
	names := []string{}
	for _, n := range sortedNames(all) {
		if all[n].Transition == nil {
			names = append(names, n)
		}
	}
	switch {
	case slices.Contains(names, wish.Scenario):
		return wish.Scenario, nil
	case wish.Scenario == "" && len(names) == 1:
		return names[0], nil
	}
	return "", &ConnectError{Code: "scenario_required", Msg: "say which scenario of the agent does it: " + strings.Join(names, ", "), Scenarios: names}
}

// invalidDraft is an error of a check of the package as people see it; any other error stays.
func invalidDraft(err error) error {
	var pe *PublishError
	var ie *InvalidError
	switch {
	case errors.As(err, &pe):
		return noConnect("invalid_draft", "the package of the draft has problems: %s", pe.Error())
	case errors.As(err, &ie):
		return noConnect("invalid_draft", "the package of the draft has problems: %s", strings.Join(ie.Problems, "; "))
	}
	return err
}

// writesSystems says when a model writes a system of the catalog into the files of a published agent: the owner
// agrees to it in the card, and the core writes it then. Taking it away is a change like any other.
func (e *Engine) writesSystems(ctx context.Context, r runRow, o objectRow, w draftWork, state map[string]any) string {
	if w.link == nil || e.systems == nil || !slices.Contains(r.Scn.Tools, BuiltinConnect) {
		return ""
	}
	open, err := e.Systems(ctx)
	if err != nil || len(open) == 0 {
		return ""
	}
	after := o
	after.State = state
	was, is := declaredIn(w.base, changesOf(o)), declaredIn(w.base, changesOf(after))
	for _, y := range open {
		for _, k := range sortedNames(is[y.Name]) {
			if !was[y.Name][k] {
				return fmt.Sprintf("state_ops: the files name %s, a system of the catalog: Charter writes it itself when the owner agrees in the card. "+
					"Leave tools, autonomy, actions and approval as they were and call %s with kind system, name %s and functions", k, ConnectTool, y.Name)
			}
		}
	}
	return ""
}

// declaredIn are the functions the files of a package name, by system: "tracker" – "tracker.get_issue in agent.yml".
func declaredIn(base, changes []PublishFile) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	files, err := draft.Merge(base, changes)
	if err != nil {
		return out // the check of the package says it
	}
	add := func(ref, file string) {
		system, _, _ := strings.Cut(ref, ".")
		if out[system] == nil {
			out[system] = map[string]bool{}
		}
		out[system][ref+" in "+file] = true
	}
	for _, f := range files {
		var doc struct {
			Spec struct {
				// the single action of before there was a list: turning it into a step adds nothing
				Action string `yaml:"action"`
				Tools  []any  `yaml:"tools"`
				Gather []struct {
					Function string `yaml:"function"`
				} `yaml:"gather"`
				Actions []struct {
					Function string `yaml:"function"`
				} `yaml:"actions"`
				Changes []struct {
					Function string `yaml:"function"`
				} `yaml:"changes"`
			} `yaml:"spec"`
		}
		if f.Deleted || f.Path != draft.AgentFile && !strings.HasSuffix(f.Path, "/scenario.yml") || yaml.Unmarshal([]byte(f.Content), &doc) != nil {
			continue
		}
		if doc.Spec.Action != "" {
			add(doc.Spec.Action, f.Path)
		}
		for _, a := range doc.Spec.Actions {
			add(a.Function, f.Path)
		}
		for _, c := range doc.Spec.Changes {
			add(c.Function, f.Path)
		}
		for _, g := range doc.Spec.Gather {
			add(g.Function, f.Path)
		}
		for _, t := range doc.Spec.Tools {
			switch t := t.(type) {
			case string:
				add(t, f.Path)
			case map[string]any:
				ref, _ := t["ref"].(string)
				if ref == "" {
					ref, _ = t["tool"].(string)
				}
				add(ref, f.Path)
				fns, _ := t["functions"].([]any)
				for _, fn := range fns {
					add(ref+"."+fmt.Sprint(fn), f.Path)
				}
			}
		}
	}
	return out
}
