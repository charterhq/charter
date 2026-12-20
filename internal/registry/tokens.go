package registry

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// TokenAgents are the agents a service token hands runs to besides the agents of the service account.
func (s *Store) TokenAgents(ctx context.Context, token string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT agent FROM api_token_agents WHERE token = $1 ORDER BY agent`, token)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if out == nil {
		out = []string{}
	}
	return out, err
}

// SetTokenAgent lets a service token hand runs to agent (on) or stops it (off). An agent that does
// not exist is ErrNotFound. Only a change goes to the audit.
func (s *Store) SetTokenAgent(ctx context.Context, token, agent string, on bool, by audit.Actor) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ok bool
	// an agent of the organization of the work: one it only sees, shared by another, is not its to give
	err = tx.QueryRow(ctx, `SELECT true FROM agents WHERE name = $1 AND org_id = charter_org()`, agent).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	q := `DELETE FROM api_token_agents WHERE token = $1 AND agent = $2`
	args := []any{token, agent}
	if on {
		q = `INSERT INTO api_token_agents (token, agent, granted_by, granted_at) VALUES ($1, $2, $3, now()) ON CONFLICT DO NOTHING`
		args = append(args, by.Account)
	}
	tag, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.TokenAgents, token, map[string]any{"agent": agent, "on": on})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
