package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/render"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/migrations"
)

// CheckActions refuses a list of changes the installation cannot carry out: longer than most (0 – not checked), a question
// nobody could answer, or a list of several while a core of an earlier release is at work – its runs would fail there.
func CheckActions(ctx context.Context, conn *pgx.Conn, stored json.RawMessage, agent access.AgentKey, reg *integration.Snapshot, most int) error {
	var st struct {
		Scenarios map[string]run.Scenario `json:"scenarios"`
		Systems   integration.OwnSystems  `json:"systems"`
	}
	if err := json.Unmarshal(stored, &st); err != nil {
		return err
	}
	several, takes, gathers, midway := "", "", "", ""
	for _, name := range sortedKeys(st.Scenarios) {
		s := st.Scenarios[name]
		if len(s.Gather) > 0 {
			gathers = name
			if reg != nil {
				if why := gatherReads(reg.With(st.Systems), agent, s); why != "" {
					return &run.PublishError{Code: "invalid", Msg: name + ": " + why}
				}
			}
		}
		if len(s.Loop) > 0 {
			midway = name
			all := len(s.Actions)
			for _, c := range s.Loop {
				all += c.Max
				if ref, fn := integration.SplitTool(c.Function); reg != nil && !reg.With(st.Systems).BySystem(agent, "", ref, fn) {
					return &run.PublishError{Code: "invalid", Msg: name + ": changes: " + c.Function + " does not go with a key of the owner: only such a function may change something while the model works"}
				}
			}
			if most > 0 && all > most {
				return &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("%s may make %d changes, its actions and the max of changes together, a run makes at most %d in this installation", name, all, most)}
			}
		}
		if most > 0 && len(s.Actions) > most {
			return &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("%s has %d actions, a run makes at most %d changes in this installation", name, len(s.Actions), most)}
		}
		if s.Action == run.ActionList {
			several = name
		}
		if slices.ContainsFunc(s.Actions, func(a run.ActionStep) bool { return len(a.From)+len(a.Reads) > 0 }) {
			takes = name
			if reg != nil {
				if why := stepValues(reg.With(st.Systems), agent, s); why != "" {
					return &run.PublishError{Code: "invalid", Msg: name + ": " + why}
				}
			}
		}
		if s.Question == nil || !s.Question.DistinctApprover || reg == nil {
			continue
		}
		for _, a := range s.Actions {
			ref, fn, _ := strings.Cut(a.Function, ".")
			if reg.With(st.Systems).BySystem(agent, "", ref, fn) {
				return &run.PublishError{Code: "invalid", Msg: name + ": " + a.Function + " goes with the key of the owner, who alone agrees to it: approval.distinct_approver could leave nobody to answer"}
			}
		}
	}
	if several == "" && takes == "" && gathers == "" && midway == "" {
		return nil
	}
	knows, what := int64(migrations.ChangeSteps), " has several actions, and a core of an earlier release that cannot make them"
	if takes != "" {
		several, knows, what = takes, migrations.StepValues, " has an action that takes a value of the one before it, and a core of an earlier release that cannot give it"
	}
	if gathers != "" {
		several, knows, what = gathers, migrations.Gather, " has data gathered before the model, and a core of an earlier release that would ask the model without them"
	}
	if midway != "" {
		several, knows, what = midway, migrations.ChangesMidway, " lets the model make changes while it works, and a core of an earlier release that cannot"
	}
	old, err := replica.Older(ctx, conn, knows)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		return &run.PublishError{Code: "core_too_old", Msg: several + what + " is still at work: publish once it is gone"}
	}
	return nil
}

// stepValues says what is wrong with the values the steps take from the answers of steps before them, "" – nothing.
func stepValues(reg *integration.Snapshot, agent access.AgentKey, s run.Scenario) string {
	function := map[string]string{}
	system := func(tool string) (*integration.System, string) {
		ref, fn, _ := strings.Cut(tool, ".")
		if !reg.BySystem(agent, "", ref, fn) {
			return nil, fn
		}
		return reg.SystemOf(agent, ref), fn
	}
	for _, a := range s.Actions {
		check := func(ref, arg string, whole bool) string {
			step, field, _ := strings.Cut(ref, ".")
			to, fn := system(a.Function)
			from, source := system(function[step])
			if to == nil || from == nil {
				return "action " + a.ID + " takes " + ref + ": values go only between functions of systems the owner connects with a key"
			}
			if why := integration.CheckLater(to, fn, arg, whole, from, source, field); why != "" {
				return "action " + a.ID + " takes " + ref + ": " + why
			}
			return ""
		}
		for _, arg := range slices.Sorted(maps.Keys(a.From)) {
			if why := check(a.From[arg], arg, true); why != "" {
				return why
			}
		}
		for _, arg := range slices.Sorted(maps.Keys(a.Render)) {
			values, _ := render.StepValues(a.Render[arg]) // it was read when the package was loaded
			for _, v := range values {
				if why := check(v.Step+"."+v.Field, arg, false); why != "" {
					return why
				}
			}
		}
		function[a.ID] = a.Function
	}
	return ""
}

// CheckActionsIn is CheckActions on a connection of the pool.
func CheckActionsIn(ctx context.Context, pool *pgxpool.Pool, stored json.RawMessage, agent access.AgentKey, reg *integration.Snapshot, most int) error {
	return pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error { return CheckActions(ctx, c.Conn(), stored, agent, reg, most) })
}

// CheckActions is CheckActionsIn for the installation of the publisher; nil checks nothing.
func (p *Publisher) CheckActions(ctx context.Context, stored json.RawMessage, agent string) error {
	if p == nil {
		return nil
	}
	return CheckActionsIn(ctx, p.Pool, stored, access.AgentOf(ctx, agent), p.installation(ctx).Registry, p.MaxChanges)
}

// gatherReads says why the core may not gather for a scenario; "" – it may, or the installation does not know the function
// yet: then the call decides.
func gatherReads(snap *integration.Snapshot, agent access.AgentKey, s run.Scenario) string {
	for _, g := range s.Gather {
		ref, fn := integration.SplitTool(g.Function)
		changes := false
		if snap.BySystem(agent, "", ref, fn) {
			if y := snap.SystemOf(agent, ref); y != nil {
				f, ok := y.Functions[fn]
				changes = ok && f.Effect != integration.EffectRead
			}
		} else if srv, ok := snap.Resolve(ref); ok {
			changes = !srv.IsRead(ref, fn)
		}
		if changes {
			return "gather." + g.ID + ": " + g.Function + " changes the system: only functions that read are gathered"
		}
	}
	return ""
}
