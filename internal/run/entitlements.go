package run

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/entitlement"
)

// agentSubject is the subject an action of agent acts as: the organization and the owner of the
// agent, whether the owner administers the organization (spec 022: the role of a member).
func agentSubject(ctx context.Context, q Querier, agent string) (entitlement.Subject, error) {
	s := entitlement.Subject{Agent: agent}
	err := q.QueryRow(ctx, `SELECT a.org_id, a.owner_id,
		       EXISTS (SELECT 1 FROM organization_members m WHERE m.account_id = a.owner_id AND m.org_id = a.org_id AND m.role = 'admin')
		FROM agents a WHERE a.name = $1 AND a.org_id = charter_org()`, agent).Scan(&s.Org, &s.Account, &s.Admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrAgentNotFound
	}
	return s, err
}

// startAllowed asks runs.start and models.tokens for a new run of agent in tx, the transaction that
// writes the run: runs.start counts the run in its windows, models.tokens refuses a window spent
// already. nil when it may start; a refusal leaves nothing counted. The open build asks nothing.
func (e *Engine) startAllowed(ctx context.Context, tx pgx.Tx, agent string) (*entitlement.Denied, error) {
	if !e.points.Checks() && !e.points.Holds() {
		return nil, nil
	}
	s, err := agentSubject(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	return e.startAllowedAs(ctx, tx, s)
}

// startAllowedAs is startAllowed for a subject known: a trial of a draft has no agent yet.
func (e *Engine) startAllowedAs(ctx context.Context, tx pgx.Tx, s entitlement.Subject) (*entitlement.Denied, error) {
	if !e.points.Checks() && !e.points.Holds() {
		return nil, nil
	}
	// an organization read only or stopped starts nothing new; the state is the first reason
	if st := e.points.OrgState(ctx, s.Org); st.State != entitlement.Active {
		return &entitlement.Denied{Entitlement: entitlement.RunsStart.String(), Reason: "org_state", Source: st.Source, State: st.State}, nil
	}
	var d *entitlement.Denied
	// switches before limits: runs.start turned off is the reason, not a spent window of tokens
	if err := e.points.Allowed(ctx, entitlement.RunsStart, s); errors.As(err, &d) {
		return d, nil
	} else if err != nil {
		return nil, err
	}
	if err := e.points.Within(ctx, tx, entitlement.ModelsTokens, s); errors.As(err, &d) {
		return d, nil
	} else if err != nil {
		return nil, err
	}
	if err := e.points.Do(ctx, tx, entitlement.RunsStart, s); errors.As(err, &d) {
		return d, nil
	} else if err != nil {
		return nil, err
	}
	return nil, nil
}

// waitAllowed asks waits.create for a wait of agent: nil when the run may ask people.
func (e *Engine) waitAllowed(ctx context.Context, agent string) (*entitlement.Denied, error) {
	if !e.points.Checks() {
		return nil, nil
	}
	s, err := agentSubject(ctx, e.pool, agent)
	if err != nil {
		return nil, err
	}
	var d *entitlement.Denied
	if err := e.points.Allowed(ctx, entitlement.WaitsCreate, s); errors.As(err, &d) {
		return d, nil
	} else if err != nil {
		return nil, err
	}
	return nil, nil
}
