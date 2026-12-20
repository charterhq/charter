package account

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// TokenOwner is the account a bearer token acts as; uuid.Nil when it has none (a service token).
func (s *Store) TokenOwner(ctx context.Context, name string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT account_id FROM api_token_owners WHERE name = $1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// OrgOf is the organization of account: the one it joined first; uuid.Nil without one.
func OrgOf(ctx context.Context, q Querier, account uuid.UUID) (uuid.UUID, error) {
	var org uuid.UUID
	err := q.QueryRow(ctx, `SELECT org_id FROM organization_members WHERE account_id = $1 ORDER BY joined_at, org_id LIMIT 1`, account).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return org, err
}

// SoleOrg says the installation has one organization.
func (s *Store) SoleOrg(ctx context.Context) (bool, error) {
	var one bool
	err := s.Pool.QueryRow(ctx, `SELECT count(*) = 1 FROM organizations`).Scan(&one)
	return one, err
}

// OrgName is the name of organization id; "" when there is none.
func (s *Store) OrgName(ctx context.Context, id uuid.UUID) (string, error) {
	var name string
	err := s.Pool.QueryRow(ctx, `SELECT name FROM organizations WHERE id = $1`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// SetTokenOwner binds a token to account (uuid.Nil unbinds it): from the next request the token acts
// as the account. Not to the service account: a token of the platform is named in CHARTER_PLATFORM.
func (s *Store) SetTokenOwner(ctx context.Context, name string, account uuid.UUID, by audit.Actor) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if account == uuid.Nil {
		tag, err := tx.Exec(ctx, `DELETE FROM api_token_owners WHERE name = $1`, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
	} else {
		var service bool
		err := tx.QueryRow(ctx, `SELECT issuer = $2 AND subject = $3 FROM accounts WHERE id = $1`, account, ServiceIssuer, ServiceSubject).Scan(&service)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if service {
			return ErrServiceAccount
		}
		var byAccount *uuid.UUID
		if by.Account != uuid.Nil {
			byAccount = &by.Account
		}
		if _, err := tx.Exec(ctx, `INSERT INTO api_token_owners (name, account_id, bound_by, bound_at)
			VALUES ($1, $2, coalesce($3, (SELECT id FROM accounts WHERE issuer = $4 AND subject = $5)), now())
			ON CONFLICT (name) DO UPDATE SET account_id = excluded.account_id, bound_by = excluded.bound_by, bound_at = now()`,
			name, account, byAccount, ServiceIssuer, ServiceSubject); err != nil {
			return err
		}
	}
	if err := audit.Write(ctx, tx, by, "token.owner", name, map[string]any{"account": account}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
