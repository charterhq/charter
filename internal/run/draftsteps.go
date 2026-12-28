package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/render"
)

// The changes a draft makes, as people see and set them (spec 034): the files of the package say what they are, and a
// person changes two things of each by hand – whether it asks and whether the rest stands on it. What they chose is
// kept: a model that writes the scenario anew does not undo it.

// DraftSteps are the changes of a draft by scenario.
type DraftSteps struct {
	Scenarios []DraftScenario `json:"scenarios"`
	// Closed: the draft does not change at this stage.
	Closed bool `json:"closed"`
}

// DraftScenario is a scenario with the changes it makes.
type DraftScenario struct {
	Name  string      `json:"name"`
	Steps []DraftStep `json:"steps"`
	// Midway are the changes the model makes itself while it works, without a place in the list.
	Midway []DraftMidway `json:"midway,omitempty"`
}

// DraftMidway is such a change. Held is why it is not made: nobody is asked in the middle of the work.
type DraftMidway struct {
	Function string `json:"function"`
	Title    string `json:"title"`
	Max      int    `json:"max"`
	Held     string `json:"held,omitempty"`
}

// DraftStep is a change of a draft.
type DraftStep struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Function  string `json:"function"`
	Asks      bool   `json:"asks"`
	Important bool   `json:"important"`
	// Needs are the steps it stands on.
	Needs []string `json:"needs"`
	// ByHand: a person chose it, a model that writes the scenario anew leaves it.
	ByHand bool `json:"by_hand"`
	// Held is why the step asks whatever is chosen here: HeldSystem, HeldCreated, HeldAgreement; "" – nothing holds it.
	Held string `json:"held,omitempty"`
}

const (
	// HeldSystem: the installation lets nobody make this change without a person.
	HeldSystem = "system"
	// HeldCreated: it changes what a step before it creates.
	HeldCreated = "created"
	// HeldAgreement: the owner agreed to it with a question each time, in the card of the system.
	HeldAgreement = "agreement"
)

// ErrNoStep: the draft has no such step.
var ErrNoStep = errors.New("the draft has no such step")

type stepChoice struct {
	Scenario, Step, Function string
	draft.StepChoice
}

func stepChoices(ctx context.Context, q Querier, object uuid.UUID) ([]stepChoice, error) {
	rows, err := q.Query(ctx, `SELECT scenario, step, function, confirm = 'person', important FROM draft_step_choices WHERE object_id = $1 ORDER BY scenario, step`, object)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (c stepChoice, err error) {
		err = row.Scan(&c.Scenario, &c.Step, &c.Function, &c.Ask, &c.Important)
		return c, err
	})
}

// find is the step a choice is about: by its id, else the only one with the function.
func (c stepChoice) find(steps []draft.Step) *draft.Step {
	var same []int
	for i, s := range steps {
		if s.Function == c.Function {
			if s.ID == c.Step {
				return &steps[i]
			}
			same = append(same, i)
		}
	}
	if len(same) != 1 {
		return nil
	}
	return &steps[same[0]]
}

func (c stepChoice) holds(s draft.Step) bool {
	return (c.Ask == nil || *c.Ask == s.Ask) && (c.Important == nil || *c.Important == s.Important)
}

// draftText is a file of a draft as it is now: as it is changed, else as the base has it.
func draftText(o objectRow, w draftWork, name string) (string, bool) {
	for _, f := range changesOf(o) {
		if f.Path == name {
			return f.Content, !f.Deleted
		}
	}
	return w.text(name)
}

// DraftSteps says what the draft of an object changes in other systems.
func (e *Engine) DraftSteps(ctx context.Context, objectID string) (DraftSteps, error) {
	out := DraftSteps{Scenarios: []DraftScenario{}}
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return out, err
	}
	w, err := e.workOf(ctx, e.pool, o.ID)
	if err != nil {
		return out, err
	}
	out.Closed = o.frozen() || o.ArchivedAt != nil
	files, err := draft.Merge(w.base, changesOf(o))
	if err != nil {
		return out, nil // the check of the package says it
	}
	choices, err := stepChoices(ctx, e.pool, o.ID)
	if err != nil {
		return out, err
	}
	agent := ""
	if w.link != nil {
		agent = w.link.Agent
	}
	same, err := e.sameAsWorks(ctx, w, changesOf(o))
	if err != nil {
		return out, err
	}
	held := e.heldSteps(ctx, e.pool, o.ID, agent, same, files)
	texts := map[string]string{}
	for _, f := range files {
		texts[f.Path] = f.Content
	}
	for _, f := range files {
		name, ok := draft.ScenarioOf(f.Path)
		if !ok {
			continue
		}
		steps := draft.Steps(f.Content)
		midway := draft.MidwayChanges(f.Content)
		if len(steps)+len(midway) == 0 {
			continue
		}
		s := DraftScenario{Name: name, Steps: []DraftStep{}}
		if s.Midway, err = e.midwayOf(ctx, midway, held); err != nil {
			return out, err
		}
		for _, st := range steps {
			d := DraftStep{ID: st.ID, Title: st.Title, Function: st.Function, Asks: st.Ask, Important: st.Important, Needs: append([]string{}, st.After...)}
			if d.Title == "" {
				d.Title = st.Function
			}
			need := func(id string) {
				if !slices.Contains(d.Needs, id) {
					d.Needs = append(d.Needs, id)
				}
			}
			for _, arg := range slices.Sorted(maps.Keys(st.From)) {
				id, _, _ := strings.Cut(st.From[arg], ".")
				need(id)
			}
			for _, t := range st.Templates {
				values, _ := render.StepValues(texts[path.Join("scenarios", name, t)])
				for _, v := range values {
					need(v.Step)
				}
			}
			d.ByHand = slices.ContainsFunc(choices, func(c stepChoice) bool {
				at := c.find(steps)
				return c.Scenario == name && at != nil && at.ID == st.ID
			})
			if d.Held, err = held(st); err != nil {
				return out, err
			}
			s.Steps = append(s.Steps, d)
		}
		out.Scenarios = append(out.Scenarios, s)
	}
	return out, nil
}

// midwayOf are the changes a model makes while it works, with why each is not made.
func (e *Engine) midwayOf(ctx context.Context, changes []draft.Midway, held func(draft.Step) (string, error)) ([]DraftMidway, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	open, err := e.Systems(ctx)
	if err != nil {
		return nil, err
	}
	var out []DraftMidway
	for _, c := range changes {
		m := DraftMidway{Function: c.Function, Title: c.Function, Max: c.Max}
		if m.Held, err = held(draft.Step{Function: c.Function}); err != nil {
			return nil, err
		}
		ref, fn, _ := strings.Cut(c.Function, ".")
		if i := slices.IndexFunc(open, func(y *integration.System) bool { return y.Name == ref }); i >= 0 && open[i].Functions[fn].Title != "" {
			m.Title = open[i].Functions[fn].Title
		}
		out = append(out, m)
	}
	return out, nil
}

// midwayNote tells the builder why the agent would not make such a change, and what helps.
func midwayNote(m DraftMidway) string {
	if m.Held == HeldAgreement {
		return m.Function + " is not made: the owner allowed it with a question, and nobody is asked in the middle of the work. It is made once they choose \"By itself\" in the card of the system"
	}
	return m.Function + " is not made: here a person always agrees to it first, and nobody is asked in the middle of the work. It can only be a step after the answer, with a question"
}

// heldMidway are the changes of a new agent nobody will be asked about and that are not let go without: published so, it
// does its work without them.
func (e *Engine) heldMidway(ctx context.Context, q Querier, o objectRow) ([]DraftMidway, error) {
	files, err := draft.Merge(nil, changesOf(o))
	if err != nil {
		return nil, nil // the check of the package says it
	}
	var changes []draft.Midway
	for _, f := range files {
		if _, ok := draft.ScenarioOf(f.Path); !ok {
			continue
		}
		for _, c := range draft.MidwayChanges(f.Content) {
			if !slices.ContainsFunc(changes, func(x draft.Midway) bool { return x.Function == c.Function }) {
				changes = append(changes, c)
			}
		}
	}
	all, err := e.midwayOf(ctx, changes, e.heldSteps(ctx, q, o.ID, "", false, files))
	return slices.DeleteFunc(all, func(m DraftMidway) bool { return m.Held == "" }), err
}

// heldSteps says of a function why it asks whatever the package says. What is agreed is read as the card of the system
// reads it: what was agreed for the draft, unless it is the same as the version that works, else for the agent.
func (e *Engine) heldSteps(ctx context.Context, q Querier, object uuid.UUID, agent string, same bool, files []PublishFile) func(s draft.Step) (string, error) {
	var open []*integration.System
	var read bool
	return func(s draft.Step) (string, error) {
		ref, fn, _ := strings.Cut(s.Function, ".")
		if slices.ContainsFunc(files, func(f PublishFile) bool { return f.Path == "systems/"+ref+".yml" }) {
			return HeldSystem, nil // a system of a package never changes anything by itself
		}
		if !read {
			var err error
			if open, err = e.Systems(ctx); err != nil {
				return "", err
			}
			read = true
		}
		i := slices.IndexFunc(open, func(y *integration.System) bool { return y.Name == ref })
		if i < 0 {
			return "", nil
		}
		if !open[i].AutoAllowed(fn) {
			return HeldSystem, nil
		}
		if slices.ContainsFunc(open[i].Functions[fn].Target, func(arg string) bool { return s.From[arg] != "" }) {
			return HeldCreated, nil
		}
		var mode *string
		err := q.QueryRow(ctx, `SELECT CASE WHEN NOT $5 AND draft ->> 'object' = ($2::uuid)::text THEN draft -> 'functions' WHEN waiting IS NOT NULL THEN waiting -> 'functions' ELSE functions END -> $3 ->> 'mode' FROM system_connections WHERE system = $1 AND org_id = charter_org()
			AND (object_id = $2 OR object_id IS NULL AND agent = $4) ORDER BY object_id IS NULL LIMIT 1`, ref, object, fn, agent, same).Scan(&mode)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && mode == nil {
			return "", nil // nobody agreed to anything yet
		}
		if err == nil && *mode != integration.ModeAuto {
			return HeldAgreement, nil
		}
		return "", err
	}
}

// SetDraftStep writes the choice of a person for a step into the files of the draft and keeps it.
func (e *Engine) SetDraftStep(ctx context.Context, objectID, scenario, step string, c draft.StepChoice, by string) (DraftSteps, error) {
	oid, err := uuid.Parse(objectID)
	if err != nil {
		return DraftSteps{}, ErrObjectNotFound
	}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		link, err := linkOf(ctx, tx, oid)
		if err != nil {
			return err
		}
		if link != nil { // the order of the locks is that of a publication
			if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() FOR UPDATE`, link.Agent); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_drafts WHERE object_id = $1 FOR UPDATE`, oid); err != nil {
				return err
			}
		}
		o, err := e.loadObject(ctx, tx, objectID, true)
		if err != nil {
			return err
		}
		if o.ArchivedAt != nil {
			return ErrObjectNotFound
		}
		w, err := e.workOf(ctx, tx, oid)
		if err != nil {
			return err
		}
		name := draft.ScenarioFile(scenario)
		text, _ := draftText(o, w, name)
		steps := draft.Steps(text)
		i := slices.IndexFunc(steps, func(s draft.Step) bool { return s.ID == step })
		if i < 0 {
			return ErrNoStep
		}
		out, err := draft.SetStep(text, step, c)
		if errors.Is(err, draft.ErrUnsupported) {
			return noConnect("write_unsupported", "this step is written in a way Charter cannot change by itself: ask the builder")
		} else if err != nil {
			return err
		}
		if out != text {
			if err := e.writeFiles(ctx, tx, o, []PublishFile{{Path: name, Content: out}}, by); err != nil {
				return err
			}
		}
		var confirm *string
		if c.Ask != nil {
			v := map[bool]string{true: confirmPerson, false: confirmNone}[*c.Ask]
			confirm = &v
		}
		_, err = tx.Exec(ctx, `INSERT INTO draft_step_choices (object_id, scenario, step, function, confirm, important, chosen_by) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (object_id, scenario, step) DO UPDATE SET function = excluded.function, confirm = coalesce(excluded.confirm, draft_step_choices.confirm),
				important = coalesce(excluded.important, draft_step_choices.important), chosen_by = excluded.chosen_by, chosen_at = now()`,
			oid, scenario, step, steps[i].Function, confirm, c.Important, by)
		return err
	})
	if err != nil {
		return DraftSteps{}, err
	}
	return e.DraftSteps(ctx, objectID)
}

// byHandText is what a model hears of a step a person has set. It is looked for in the run: whoever sends the same again
// has read it.
func byHandText(c stepChoice, s draft.Step) string {
	set := []string{}
	if c.Ask != nil {
		set = append(set, "confirm: "+map[bool]string{true: confirmPerson, false: confirmNone}[*c.Ask])
	}
	if c.Important != nil {
		set = append(set, fmt.Sprintf("important: %v", *c.Important))
	}
	return fmt.Sprintf("state_ops: the person set %s of the step %s in %s by hand. Leave it as it is. Only when they asked in this conversation to change this very step, send the same answer again",
		strings.Join(set, " and "), s.ID, draft.ScenarioFile(c.Scenario))
}

// keepChoices puts what people chose by hand back into the scenarios the operations wrote. A scenario written whole gets it
// silently. An edit that says otherwise is asked about once, and one sent again is the word of the person: that choice is gone.
func (e *Engine) keepChoices(ctx context.Context, q Querier, r runRow, o objectRow, ops []object.Op, state map[string]any) (kept map[string]any, gone []stepChoice, problem string, err error) {
	if !touchesFiles(o.Fields, ops) {
		return state, nil, "", nil
	}
	choices, err := stepChoices(ctx, q, o.ID)
	if err != nil || len(choices) == 0 {
		return state, nil, "", err
	}
	var problems []string
	kept = state
	for _, op := range ops {
		if !touchesFiles(o.Fields, []object.Op{op}) {
			continue
		}
		list := items(kept[op.Field])
		at := slices.IndexFunc(list, func(it map[string]any) bool { return fmt.Sprint(it["id"]) == op.ID })
		if at < 0 {
			continue
		}
		f := fileOf(list[at])
		name, err := draft.Clean(f.Path)
		scenario, ok := draft.ScenarioOf(name)
		if err != nil || !ok || f.Deleted {
			continue
		}
		text := f.Content
		for _, c := range choices {
			steps := draft.Steps(text)
			s := c.find(steps)
			if c.Scenario != scenario || s == nil || c.holds(*s) {
				continue
			}
			if op.Op == "edit" {
				told := byHandText(c, *s)
				if strings.Contains(r.Error, told) {
					gone = append(gone, c)
					continue
				}
				if r.StageEntry < maxAnswers {
					problems = append(problems, told)
					continue
				}
			}
			if text, err = draft.SetStep(text, s.ID, c.StepChoice); err != nil {
				return nil, nil, byHandText(c, *s), nil
			}
		}
		if text == f.Content {
			continue
		}
		list[at] = maps.Clone(list[at])
		list[at]["content"] = text
		whole := make([]any, len(list))
		for i := range list {
			whole[i] = list[i]
		}
		kept = maps.Clone(kept)
		kept[op.Field] = whole
	}
	return kept, gone, strings.Join(problems, "; "), nil
}

// stepsPart names the part of an answer that changed what the agent does in other systems: a client shows the steps.
const stepsPart = "steps"

// tellSteps puts that part into the answer of a run when the steps of a scenario are others than before.
func tellSteps(ctx context.Context, tx pgx.Tx, r runRow, before objectRow, w draftWork, state map[string]any) error {
	if r.Env.Conversation == nil {
		return nil
	}
	after := before
	after.State = state
	names := []string{}
	for _, f := range changesOf(after) {
		name, ok := draft.ScenarioOf(f.Path)
		if !ok || f.Deleted {
			continue
		}
		was, _ := draftText(before, w, f.Path)
		a, _ := json.Marshal(draft.Steps(was))
		b, _ := json.Marshal(draft.Steps(f.Content))
		if string(a) != string(b) && string(b) != "null" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"scenarios": names})
	return putPartTx(ctx, tx, r, Part{Type: "data", ID: stepsPart, Name: stepsPart, Data: b})
}
