// Package account keeps the accounts of people: one per issuer and subject of the login provider,
// made at the first login, and the platform role the platform gives them.
package account

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
)

// The service account of the platform: no login; the agents nobody owns yet and the platform tokens
// act as it.
const (
	ServiceIssuer   = "charter"
	ServiceSubject  = "platform"
	ServiceUsername = "platform"
)

var (
	ErrNotFound       = errors.New("no such account")
	ErrSelfGrant      = errors.New("an account does not give the platform role to itself")
	ErrSelfRevoke     = errors.New("an account does not take the platform role from itself")
	ErrServiceAccount = errors.New("the service account has the platform role by itself")
	ErrGroupRole      = errors.New("the platform role comes from the provider's group: take it away there")
)

// Account is a person who logged in, or the service account.
type Account struct {
	ID          uuid.UUID  `json:"id"`
	Issuer      string     `json:"-"`
	Subject     string     `json:"-"`
	Username    string     `json:"username"`
	Name        string     `json:"name"`
	Email       string     `json:"email"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
}

// Upsert makes or renews the account of a login in tx: the key is the issuer and the subject; the
// username, name and email are what the provider says now. The username is taken from any other
// account of the same issuer: the provider keeps it unique now, and a person gone from the provider
// does not keep the name of a newcomer. created says the account is new; a new account takes the
// roles on objects named by its username before accounts existed.
func Upsert(ctx context.Context, tx pgx.Tx, issuer, subject, username, name, email string) (a Account, created bool, err error) {
	if issuer == "" || subject == "" || username == "" {
		return Account{}, false, errors.New("a login needs the issuer, the subject and the username")
	}
	if issuer == ServiceIssuer {
		return Account{}, false, fmt.Errorf("issuer %q is the core's own", issuer)
	}
	if _, err := tx.Exec(ctx, `UPDATE accounts SET username = '' WHERE issuer = $1 AND username = $2 AND subject <> $3`,
		issuer, username, subject); err != nil {
		return Account{}, false, err
	}
	a = Account{Issuer: issuer, Subject: subject, Username: username, Name: name, Email: email}
	err = tx.QueryRow(ctx, `INSERT INTO accounts (issuer, subject, username, name, email, last_login_at)
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (issuer, subject) DO UPDATE SET username = excluded.username, name = excluded.name,
			email = excluded.email, last_login_at = now()
		RETURNING id, created_at, last_login_at, xmax = 0`, issuer, subject, username, name, email).
		Scan(&a.ID, &a.CreatedAt, &a.LastLoginAt, &created)
	if err != nil || !created {
		return a, created, err
	}
	// a new account takes the roles named by its username before accounts existed, when no other
	// account has the name: a later rename at the provider does not take someone else's rows
	_, err = tx.Exec(ctx, `UPDATE object_members SET account_id = $1 WHERE person = $2 AND account_id IS NULL
		AND (SELECT count(*) FROM accounts WHERE username = $2 AND issuer <> $3) = 1`, a.ID, username, ServiceIssuer)
	return a, created, err
}

// First gives the first person of an installation its roles, in the transaction of their login: they administer the
// default organization and hold the platform role. Whoever installs Charter for themselves asks nobody. It gives them
// only to the one person there is, while nobody has either role: later an administrator gives roles.
func First(ctx context.Context, tx pgx.Tx, a Account, by audit.Actor) (bool, error) {
	ctx = tenant.System(ctx, tenant.Installation)
	// two first logins at once: the second sees the first
	if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE issuer = $1 AND subject = $2 FOR UPDATE`, ServiceIssuer, ServiceSubject); err != nil {
		return false, err
	}
	var first bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM accounts WHERE issuer <> $1 AND id <> $2)
		AND NOT EXISTS (SELECT 1 FROM platform_roles)
		AND NOT EXISTS (SELECT 1 FROM organization_members WHERE role = 'admin')
		AND EXISTS (SELECT 1 FROM organization_members WHERE org_id = $3 AND account_id = $2)`,
		ServiceIssuer, a.ID, tenant.DefaultOrg).Scan(&first); err != nil || !first {
		return false, err
	}
	service, err := Service(ctx, tx)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_roles (account_id, granted_by, granted_at) VALUES ($1, $2, now())`, a.ID, service); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE organization_members SET role = 'admin' WHERE org_id = $1 AND account_id = $2`, tenant.DefaultOrg, a.ID); err != nil {
		return false, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AccountPlatform, a.ID.String(), map[string]any{"granted": true, "first": true}).OfInstallation()); err != nil {
		return false, err
	}
	return true, audit.Write(ctx, tx, by.Entry(audit.OrganizationMember, a.ID.String(), map[string]any{"org": tenant.DefaultOrg, "role": RoleAdmin, "first": true}).In(tenant.DefaultOrg))
}

// Querier is a pool, a connection or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Service is the id of the service account.
func Service(ctx context.Context, q Querier) (uuid.UUID, error) {
	var id uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM accounts WHERE issuer = $1 AND subject = $2`, ServiceIssuer, ServiceSubject).Scan(&id)
	return id, err
}

// Store reads and changes accounts.
type Store struct {
	Pool *pgxpool.Pool
}

// Row is an account in the list of the platform.
type Row struct {
	Account
	// IdleDays is how many days ago the person last logged in; nil for the service account
	IdleDays *int `json:"idle_days"`
	// Agents is how many agents the account owns.
	Agents   int  `json:"agents"`
	Service  bool `json:"service"`
	Platform bool `json:"platform"`
	// PlatformSource is where the role comes from: core (given in the core) or group (the provider's
	// group of the last session); empty without the role.
	PlatformSource string `json:"platform_source,omitempty"`
}

// lastGroups are the groups of the latest session of account a.id.
const lastGroups = `(SELECT s.groups FROM sessions s WHERE s.account_id = a.id ORDER BY s.last_seen_at DESC LIMIT 1)`

// Known is what is known of a person without a session of theirs: the username, and the groups of the latest session.
// A token of the account is let in where the person is.
func (s *Store) Known(ctx context.Context, id uuid.UUID) (username string, groups []string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT a.username, coalesce(`+lastGroups+`, '{}') FROM accounts a WHERE a.id = $1`, id).Scan(&username, &groups)
	return username, groups, err
}

// List is every account, the service account first, then by username. group is the provider's group
// of the platform, empty without one.
func (s *Store) List(ctx context.Context, group string) ([]Row, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT a.id, a.issuer, a.subject, a.username, a.name, a.email, a.created_at, a.last_login_at,
		       floor(extract(epoch FROM now() - a.last_login_at) / 86400)::int,
		       (SELECT count(*) FROM agents g WHERE g.owner_id = a.id)::int,
		       a.issuer = $1 AND a.subject = $2,
		       EXISTS (SELECT 1 FROM platform_roles p WHERE p.account_id = a.id),
		       $3 <> '' AND $3 = ANY(coalesce(`+lastGroups+`, '{}'))
		FROM accounts a
		ORDER BY a.issuer = $1 AND a.subject = $2 DESC, a.username, a.id`, ServiceIssuer, ServiceSubject, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		var core, inGroup bool
		if err := rows.Scan(&r.ID, &r.Issuer, &r.Subject, &r.Username, &r.Name, &r.Email, &r.CreatedAt, &r.LastLoginAt,
			&r.IdleDays, &r.Agents, &r.Service, &core, &inGroup); err != nil {
			return nil, err
		}
		switch {
		case r.Service:
			r.Platform = true
		case core:
			r.Platform, r.PlatformSource = true, "core"
		case inGroup:
			r.Platform, r.PlatformSource = true, "group"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Grant gives the platform role to account. Nobody gives it to themselves: a member of the
// platform group would keep the role after leaving the group.
func (s *Store) Grant(ctx context.Context, account uuid.UUID, by audit.Actor) error {
	ctx = tenant.System(ctx, tenant.Installation) // the role and its row of the log are of the installation
	return s.change(ctx, account, func(tx pgx.Tx) (bool, error) {
		if account == by.Account {
			return false, ErrSelfGrant
		}
		tag, err := tx.Exec(ctx, `INSERT INTO platform_roles (account_id, granted_by, granted_at) VALUES ($1, $2, now())
			ON CONFLICT (account_id) DO NOTHING`, account, by.Account)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, audit.Write(ctx, tx, by.Entry(audit.AccountPlatform, account.String(), map[string]any{"granted": true}).OfInstallation())
	})
}

// Revoke takes the platform role given in the core from account. A role from the provider's group
// is taken away in the provider: ErrGroupRole. Nobody takes the role from themselves.
func (s *Store) Revoke(ctx context.Context, account uuid.UUID, by audit.Actor, group string) error {
	ctx = tenant.System(ctx, tenant.Installation)
	return s.change(ctx, account, func(tx pgx.Tx) (bool, error) {
		if account == by.Account {
			return false, ErrSelfRevoke
		}
		tag, err := tx.Exec(ctx, `DELETE FROM platform_roles WHERE account_id = $1`, account)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 0 && group != "" {
			var inGroup bool
			if err := tx.QueryRow(ctx, `SELECT $2 = ANY(coalesce(`+lastGroups+`, '{}')) FROM accounts a WHERE a.id = $1`,
				account, group).Scan(&inGroup); err != nil {
				return false, err
			}
			if inGroup {
				return false, ErrGroupRole
			}
		}
		return tag.RowsAffected() > 0, audit.Write(ctx, tx, by.Entry(audit.AccountPlatform, account.String(), map[string]any{"granted": false}).OfInstallation())
	})
}

// change runs f on a person's account in a transaction: not on the service account, which has the
// role by itself. The audit row is kept only when f changed something.
func (s *Store) change(ctx context.Context, account uuid.UUID, f func(tx pgx.Tx) (bool, error)) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var service bool
	err = tx.QueryRow(ctx, `SELECT issuer = $2 AND subject = $3 FROM accounts WHERE id = $1 FOR UPDATE`,
		account, ServiceIssuer, ServiceSubject).Scan(&service)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if service {
		return ErrServiceAccount
	}
	changed, err := f(tx)
	if err != nil || !changed {
		return err
	}
	return tx.Commit(ctx)
}

// Exists says whether there is an account with id.
func (s *Store) Exists(ctx context.Context, id uuid.UUID) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1)`, id).Scan(&ok)
	return ok, err
}
