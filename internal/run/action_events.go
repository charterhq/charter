package run

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
)

// emitRunStart writes the event of a run that starts, in its transaction.
func (e *Engine) emitRunStart(ctx context.Context, tx pgx.Tx, id uuid.UUID, agent string, object *uuid.UUID) error {
	if !e.points.Subscribed() {
		return nil
	}
	s, err := agentSubject(ctx, tx, agent)
	if err != nil {
		return err
	}
	ev := entitlement.Event{Key: "run:" + id.String() + ":start", Org: s.Org, Action: entitlement.EventRunsStart,
		Account: s.Account, Agent: agent, Run: id, Quantities: map[string]float64{"n": 1}}
	if object != nil {
		ev.Object = *object
	}
	return e.points.Emit(ctx, tx, ev)
}

// emitRunDone writes, in the transaction that ends a run, the events of its end: every call of a model
// it made (from its steps, also of a run cancelled or stopped in the middle), the calls of functions,
// and the end itself with its status.
func (e *Engine) emitRunDone(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if !e.points.Subscribed() {
		return nil
	}
	_, err := tx.Exec(ctx, `
		WITH r AS (SELECT r.id, r.agent, r.object_id, r.status, r.tokens_in, r.tokens_out, r.cost, r.tool_calls, r.org_id, a.owner_id
		           FROM runs r JOIN agents a ON a.name = r.agent AND (a.org_id = r.org_id OR a.visible_to = 'installation') WHERE r.id = $1)
		INSERT INTO action_events (key, org_id, action, actor_account, agent, object_id, run_id, quantities, attrs)
		SELECT 'step:' || s.run_id || ':' || s.seq, r.org_id, 'models.call', r.owner_id, r.agent, r.object_id, r.id,
		       jsonb_build_object('tokens_in', s.tokens_in, 'tokens_out', s.tokens_out, 'cost', s.cost, 'n', 1), jsonb_build_object('model', s.model)
		FROM r JOIN run_steps s ON s.run_id = r.id AND s.kind = 'model_call'
		UNION ALL
		SELECT 'run:' || r.id || ':tools', r.org_id, 'tools.call', r.owner_id, r.agent, r.object_id, r.id,
		       jsonb_build_object('n', r.tool_calls), '{}'::jsonb
		FROM r WHERE r.tool_calls > 0
		UNION ALL
		SELECT 'run:' || r.id || ':finish', r.org_id, 'runs.finish', r.owner_id, r.agent, r.object_id, r.id,
		       jsonb_build_object('tokens_in', r.tokens_in, 'tokens_out', r.tokens_out, 'cost', r.cost, 'n', 1),
		       jsonb_build_object('status', r.status)
		FROM r
		ON CONFLICT (key, org_id) DO NOTHING`, id)
	return err
}

// emitReconciled writes what the provider reported over the recorded calls of a stage.
func (e *Engine) emitReconciled(ctx context.Context, tx pgx.Tx, r runRow, stage int64, d usageDiff) error {
	if !e.points.Subscribed() {
		return nil
	}
	return e.points.Emit(ctx, tx, entitlement.Event{Key: "run:" + r.ID.String() + ":reconciled:" + strconv.FormatInt(stage, 10), Org: r.Org,
		Action: entitlement.EventUsageReconciled, Account: r.Owner, Agent: r.Agent, Run: r.ID,
		Quantities: map[string]float64{"tokens_in": float64(d.InputTokens), "tokens_out": float64(d.OutputTokens), "cost": d.Cost}})
}

// emitWait writes the event of a wait for people.
func (e *Engine) emitWait(ctx context.Context, tx pgx.Tx, r runRow, wait uuid.UUID) error {
	if !e.points.Subscribed() {
		return nil
	}
	return e.points.Emit(ctx, tx, entitlement.Event{Key: "wait:" + wait.String() + ":create", Org: r.Org,
		Action: entitlement.EventWaitsCreate, Account: r.Owner, Agent: r.Agent, Run: r.ID, Quantities: map[string]float64{"n": 1}})
}

// DispatchInterval is how often the events of actions go to their subscribers.
const DispatchInterval = 5 * time.Second

type dispatchArgs struct{}

func (dispatchArgs) Kind() string { return "charter_action_dispatch" }

// dispatchWorker gives the events of actions to the subscribers (spec 021); it is registered only when
// there are subscribers.
type dispatchWorker struct {
	river.WorkerDefaults[dispatchArgs]
	e *Engine
}

func (w *dispatchWorker) Work(ctx context.Context, _ *river.Job[dispatchArgs]) error {
	if err := entitlement.Dispatch(tenant.System(ctx, tenant.Work), w.e.pool, w.e.points.Subscribers()); err != nil {
		// a failing subscriber keeps its cursor and is tried on the next tick; the job does not retry
		w.e.log.Warn("action events not delivered", "err", err)
	}
	return nil
}

// DispatchNow gives the waiting events to the subscribers now (tests, a replica that stops).
func (e *Engine) DispatchNow(ctx context.Context) error {
	return entitlement.Dispatch(tenant.System(ctx, tenant.Work), e.pool, e.points.Subscribers())
}

// SubscriberLags are how far behind the subscribers of action events are.
func (e *Engine) SubscriberLags(ctx context.Context) ([]entitlement.Lag, error) {
	return entitlement.Lags(ctx, e.pool, e.points.Subscribers())
}
