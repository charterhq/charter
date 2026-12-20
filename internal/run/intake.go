package run

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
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
	var service, listed bool
	err := q.QueryRow(ctx, `
		SELECT a.org_id, a.owner_id, o.issuer = 'charter' AND o.subject = 'platform',
		       EXISTS (SELECT 1 FROM api_token_agents t WHERE t.token = $2 AND t.agent = a.name)
		FROM agents a JOIN accounts o ON o.id = a.owner_id WHERE a.name = $1`, agent, in.Token).Scan(&org, &owner, &service, &listed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentNotFound
	}
	if err != nil {
		return err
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
	org, owners := scopeArgs(in.Scope)
	var seen bool
	err := q.QueryRow(ctx, `
		SELECT ($4::uuid IS NULL OR r.agent IN (SELECT name FROM agents WHERE org_id = $4::uuid AND ($2::uuid[] IS NULL OR owner_id = ANY($2::uuid[]))))
		       OR ($3 <> '' AND r.accepted_token = $3)
		FROM runs r WHERE r.id = $1`, runID, owners, in.Token, org).Scan(&seen)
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
	return e.converse(ctx, in, m, Object{})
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
