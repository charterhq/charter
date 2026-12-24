package run

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// Intake is who hands a run in through the API: the scope of the caller and the name of its bearer
// token. Drivers of the core hand runs in without one.
type Intake struct {
	Scope access.Scope
	Token string
}

var (
	// ErrAgentNotFound means the caller may not hand runs to the agent: the same answer as for an
	// agent that does not exist.
	ErrAgentNotFound = errors.New("not found")
	// ErrDuplicateUnseen means a delivery repeats one the caller does not see: its run is not told.
	ErrDuplicateUnseen = errors.New("not found")
)

// inAgentOrg is ctx in the organization of agent: a message from a channel comes without a caller, so
// it works in the organization of the agent it is for, found over every organization by the row of the
// agent. Agents of one name in several organizations are told apart by the connection the message came
// by, granted in one of them; if it tells none or several apart, the message is refused rather than
// handed to any of them. A context that has its organization (a request of the API) keeps it; an agent
// that is not there leaves ctx as it is, and the work finds nothing.
func (e *Engine) inAgentOrg(ctx context.Context, agent, connection string) (context.Context, error) {
	if _, ok := tenant.From(ctx); ok {
		return ctx, nil
	}
	rows, err := e.pool.Query(tenant.System(ctx, tenant.IntakeLookup), `
		SELECT a.org_id, EXISTS (SELECT 1 FROM connection_live c WHERE c.agent = a.name AND c.org_id = a.org_id AND c.connection = $2)
		FROM agents a WHERE a.name = $1`, agent, connection)
	if err != nil {
		return ctx, err
	}
	type found struct {
		org     uuid.UUID
		granted bool
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (found, error) {
		var f found
		return f, r.Scan(&f.org, &f.granted)
	})
	if err != nil {
		return ctx, err
	}
	switch len(all) {
	case 0:
		return ctx, nil
	case 1:
		return tenant.With(ctx, all[0].org), nil
	}
	var orgs []uuid.UUID
	for _, f := range all {
		if f.granted {
			orgs = append(orgs, f.org)
		}
	}
	if len(orgs) != 1 {
		return ctx, ErrAgentNotFound
	}
	return tenant.With(ctx, orgs[0]), nil
}

// inWaitOrg is ctx in the organization of the run of wait id: a press of a button in a chat comes
// without a caller, as a message does.
func (e *Engine) inWaitOrg(ctx context.Context, id string) (context.Context, error) {
	if _, ok := tenant.From(ctx); ok {
		return ctx, nil
	}
	if _, err := uuid.Parse(id); err != nil {
		return ctx, nil
	}
	var org uuid.UUID
	err := e.pool.QueryRow(tenant.System(ctx, tenant.IntakeLookup),
		`SELECT r.org_id FROM waits w JOIN runs r ON r.id = w.run_id WHERE w.id = $1::uuid`, id).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, nil
	}
	if err != nil {
		return ctx, err
	}
	return tenant.With(ctx, org), nil
}

// FindWebhook is the webhook of an address and ctx in its organization: an event comes without a
// caller. A webhook that is not there or has no key is ErrAgentNotFound, one answer for both.
func (e *Engine) FindWebhook(ctx context.Context, id uuid.UUID) (context.Context, Webhook, error) {
	w := Webhook{ID: id}
	var org uuid.UUID
	err := e.pool.QueryRow(tenant.System(ctx, tenant.IntakeLookup), `
		SELECT org_id, coalesce(agent, ''), coalesce(object_id, '00000000-0000-0000-0000-000000000000'), connection, source, key_mode, key_hash FROM webhooks WHERE id = $1 AND key_mode IS NOT NULL`, id).
		Scan(&org, &w.Agent, &w.Object, &w.Connection, &w.Source, &w.Mode, &w.Hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, Webhook{}, ErrAgentNotFound
	}
	if err != nil {
		return ctx, Webhook{}, err
	}
	return tenant.With(ctx, org), w, nil
}

// CheckIntake says whether in may hand runs to agent: the platform to any agent, an account to its
// own, a service token to agents of the service account and to agents the platform listed for it.
// Otherwise ErrAgentNotFound, before anything of the agent is read.
func (e *Engine) CheckIntake(ctx context.Context, in *Intake, agent string) error {
	return checkIntake(ctx, e.pool, in, agent)
}

func checkIntake(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, in *Intake, agent string) error {
	if in == nil {
		return nil
	}
	var org, owner uuid.UUID
	var service, listed, shared bool
	// the agent of the organization of the caller, or one the default organization shares with every
	// organization (spec 022): a shared agent takes runs as an agent of the service account there
	err := q.QueryRow(ctx, `
		SELECT a.org_id, a.owner_id, o.issuer = 'charter' AND o.subject = 'platform',
		       EXISTS (SELECT 1 FROM api_token_agents t WHERE t.token = $2 AND t.agent = a.name AND t.org_id = $3),
		       a.visible_to = 'installation'
		FROM agents a JOIN accounts o ON o.id = a.owner_id
		WHERE a.name = $1 AND (a.org_id = $3 OR a.visible_to = 'installation')`, agent, in.Token, in.Scope.Org()).
		Scan(&org, &owner, &service, &listed, &shared)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentNotFound
	}
	if err != nil {
		return err
	}
	if shared {
		org = in.Scope.Org()
	}
	switch {
	case org != in.Scope.Org():
		return ErrAgentNotFound
	case in.Scope.SeesAgent(org, owner):
		return nil
	case in.Scope.Account() == uuid.Nil && in.Token != "" && (service || listed):
		return nil
	}
	return ErrAgentNotFound
}

// duplicateSeen says whether in sees the run of a repeated delivery: whoever may hand runs to the
// agent as its owner or the platform sees every run of it, a service token only the runs it handed in.
func duplicateSeen(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, in *Intake, runID uuid.UUID) (bool, error) {
	if in == nil {
		return true, nil
	}
	a := access.Args{runID, in.Token}
	var seen bool
	err := q.QueryRow(ctx, `
		SELECT `+access.RowSeen("r", a.Arg, in.Scope)+` OR ($2 <> '' AND r.accepted_token = $2)
		FROM runs r WHERE r.id = $1`, a...).Scan(&seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return seen, err
}

// ConverseAs is Converse for a caller of the API: in is checked before the agent is read.
func (e *Engine) ConverseAs(ctx context.Context, in *Intake, m driver.Incoming) (string, bool, error) {
	if err := e.CheckIntake(ctx, in, m.Agent); err != nil {
		return "", false, err
	}
	return e.converse(ctx, in, m, Object{}, shown{})
}

// RunResult is the state, status and output of a run the caller handed in or sees: call?wait reads
// it after Accept said the run is the caller's.
func (e *Engine) RunResult(ctx context.Context, id string) (State, string, json.RawMessage, error) {
	var state, status string
	var output []byte
	err := e.pool.QueryRow(ctx, `SELECT state, status, output FROM runs WHERE id = $1`, id).Scan(&state, &status, &output)
	return State(state), status, output, err
}

// acceptedToken and acceptedAccount are who handed a run in, for runs.accepted_token and
// runs.accepted_account: a service token reads back only the runs it handed in.
func acceptedToken(in *Intake) string {
	if in == nil {
		return ""
	}
	return in.Token
}

func acceptedAccount(in *Intake) *uuid.UUID {
	if in == nil || in.Scope.Account() == uuid.Nil {
		return nil
	}
	a := in.Scope.Account()
	return &a
}
