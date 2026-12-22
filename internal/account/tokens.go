package account

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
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

// TokenOrgs are the organizations of the agents a service token is listed for (api_token_agents),
// over every organization: where a request of the token works.
func (s *Store) TokenOrgs(ctx context.Context, name string) ([]uuid.UUID, error) {
	rows, err := s.Pool.Query(tenant.System(ctx, tenant.Login), `SELECT DISTINCT org_id FROM api_token_agents WHERE token = $1 ORDER BY 1`, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// Membership is the organization a caller works in and its role there; Orgs is how many the account is
// a member of. A zero Org: not a member of the one asked for, or of none.
type Membership struct {
	Org   uuid.UUID
	Role  string
	Orgs  int
	Found bool
}

// CallerOf is the membership of account the request works in (charter_caller, spec 022): want, if the
// account is its member, else the organization it joined first.
func CallerOf(ctx context.Context, q Querier, account uuid.UUID, want *uuid.UUID) (Membership, error) {
	var m Membership
	err := q.QueryRow(ctx, `SELECT org, role, orgs FROM charter_caller($1, $2)`, account, want).Scan(&m.Org, &m.Role, &m.Orgs)
	if errors.Is(err, pgx.ErrNoRows) {
		return Membership{}, nil
	}
	m.Found = err == nil
	return m, err
}

// Org is an organization a person is a member of, with the role there.
type Org struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Slug string    `json:"slug"`
	Role string    `json:"role"`
}

// Orgs are the organizations account is a member of, the first joined first: over every
// organization, for /v1/me (a member sees no organization but its own otherwise).
func (s *Store) Orgs(ctx context.Context, account uuid.UUID) ([]Org, error) {
	rows, err := s.Pool.Query(tenant.System(ctx, tenant.Login), `SELECT o.id, o.name, o.slug, m.role FROM organization_members m
		JOIN organizations o ON o.id = m.org_id WHERE m.account_id = $1 ORDER BY m.joined_at, m.org_id`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Org])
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

// SetLiveBy says who turns the agents of an organization live: their owners or its administrators.
func (s *Store) SetLiveBy(ctx context.Context, org uuid.UUID, who string, by audit.Actor) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE organizations SET live_by = $2 WHERE id = $1`, org, who)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.OrganizationSettings, org.String(), map[string]any{"live_by": who})); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
	if err := audit.Write(ctx, tx, by.Entry(audit.TokenOwner, name, map[string]any{"account": account})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
