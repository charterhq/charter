package run

import (
	"context"
	"errors"
	"slices"
	"sort"
)

// startFollowing accepts the scenarios of the connection that start after this one (trigger of type
// run): each gets the event this run got, on the same object, so the fields this run left are there.
// The run that ended names the delivery: a repeated step starts nothing twice. A connection paused or
// changed meanwhile starts nothing, as it would for an event.
func (e *Engine) startFollowing(ctx context.Context, r runRow) error {
	if r.Env.Conversation != nil || r.Env.Trigger.Type == TriggerObject || r.Scn.Transition != nil {
		return nil // no event to pass on
	}
	cv, err := ConnectionVersion(ctx, e.pool, r.Agent, r.Connection)
	if err != nil {
		return err
	}
	c := cv.Package.Connections[r.Connection]
	next := []string{}
	for _, name := range c.Scenarios {
		if slices.ContainsFunc(cv.Package.Scenarios[name].Triggers, func(t Trigger) bool { return t.Type == TriggerRun && t.Source == r.Scenario }) {
			next = append(next, name)
		}
	}
	sort.Strings(next)
	for _, name := range next {
		env := Envelope{DeliveryID: "run:" + r.ID.String() + ":" + name, Trigger: Trigger{Type: TriggerRun, Source: r.Scenario},
			Connection: r.Connection, Object: Object{Key: r.Env.Object.Key}, Initiator: r.Env.Initiator, Reply: r.Env.Reply, Payload: r.Env.Payload, Webhook: r.Env.Webhook}
		_, _, err := e.Accept(ctx, r.Agent, name, env)
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrNotEnabled) || errors.Is(err, ErrNoConnection) {
			e.log.Warn("the following scenario is not started", "run_id", r.ID.String(), "scenario", name, "err", err)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}
