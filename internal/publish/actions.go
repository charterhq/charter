package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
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
	several := ""
	for _, name := range sortedKeys(st.Scenarios) {
		s := st.Scenarios[name]
		if most > 0 && len(s.Actions) > most {
			return &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("%s has %d actions, a run makes at most %d changes in this installation", name, len(s.Actions), most)}
		}
		if s.Action == run.ActionList {
			several = name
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
	if several == "" {
		return nil
	}
	old, err := replica.Older(ctx, conn, migrations.ChangeSteps)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		return &run.PublishError{Code: "core_too_old", Msg: several + " has several actions, and a core of an earlier release that cannot make them is still at work: publish once it is gone"}
	}
	return nil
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
