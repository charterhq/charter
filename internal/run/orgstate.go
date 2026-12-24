package run

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
)

// OrgStopInterval is how often the leader cuts what still runs in a stopped organization.
const OrgStopInterval = 30 * time.Second

// orgActor is who cuts the runs of a stopped organization: the core itself.
var orgActor = audit.System("charter")

// held is switchedOff with the state of the organization of the work over it – of the run, also when
// another organization shares the agent: read_only holds a run not begun like a pause, stopped holds
// every run like an off (spec 021). The open build with every organization active asks nothing more.
func (e *Engine) held(ctx context.Context, q Querier, agent, connection string, begun bool) (string, error) {
	if e.points.Holds() {
		org, err := workOrg(ctx, q)
		if err != nil {
			return "", err
		}
		st := e.points.OrgState(ctx, org)
		switch {
		case st.State == entitlement.Stopped:
			return "off_organization" + because(st.Reason), nil
		case st.State == entitlement.ReadOnly && !begun:
			return "paused_organization" + because(st.Reason), nil
		}
	}
	return switchedOff(ctx, q, agent, connection, begun)
}

func because(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

// workOrg is the organization the work of ctx is in, as the database sees it.
func workOrg(ctx context.Context, q Querier) (uuid.UUID, error) {
	if org := tenant.Org(ctx); org != uuid.Nil {
		return org, nil
	}
	var org uuid.UUID
	err := q.QueryRow(ctx, `SELECT charter_org()`).Scan(&org)
	return org, err
}

// StopOrg cuts the runs of org that ask the model now and closes its open waits, with the reason in the
// journal: also those of an agent another organization shares. It returns how many runs and waits it ended.
func (e *Engine) StopOrg(ctx context.Context, org uuid.UUID, reason string) (int, error) {
	ctx = tenant.With(ctx, org)
	why := "organization stopped" + because(reason)
	n, err := e.cancelRunning(ctx, nil, "", orgActor, why, false)
	if err != nil {
		return n, err
	}
	w, err := e.cancelWaits(ctx, nil, "", orgActor.Name, why)
	return n + w, err
}

type orgStopArgs struct{}

func (orgStopArgs) Kind() string { return "charter_org_stop" }

// orgStopWorker cuts, on the leader every OrgStopInterval and at start, what still runs in every
// organization that is stopped: a stop set on another replica, or by the resolver, lands here.
type orgStopWorker struct {
	river.WorkerDefaults[orgStopArgs]
	e *Engine
}

func (w *orgStopWorker) Work(ctx context.Context, _ *river.Job[orgStopArgs]) error {
	return w.e.cutStoppedOrgs(ctx)
}

func (e *Engine) cutStoppedOrgs(ctx context.Context) error {
	if !e.points.Holds() {
		return nil
	}
	rows, err := e.pool.Query(tenant.System(ctx, tenant.Work), `SELECT id FROM organizations`)
	if err != nil {
		return err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, org := range orgs {
		st := e.points.OrgState(ctx, org)
		if st.State != entitlement.Stopped {
			continue
		}
		if n, err := e.StopOrg(ctx, org, st.Reason); err != nil {
			e.log.Warn("stopped organization: runs not cut", "org", org, "err", err)
		} else if n > 0 {
			e.log.Info("stopped organization: runs and waits ended", "org", org, "n", n)
		}
	}
	return nil
}
