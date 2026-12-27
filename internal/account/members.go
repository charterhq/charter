package account

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
)

// Roles of a member of an organization (spec 022).
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

var (
	// ErrLastAdmin means the change would leave the organization without an administrator.
	ErrLastAdmin = errors.New("the organization keeps at least one administrator")
	// ErrNotMember means the account is not a member of the organization.
	ErrNotMember = errors.New("not a member of the organization")
	// ErrBadRole means a role other than admin and member.
	ErrBadRole = errors.New("role is admin or member")
	// ErrSlugTaken means another organization has the address.
	ErrSlugTaken = errors.New("another organization has this address")
	// ErrNoPerson means a person without the issuer, the subject or the username.
	ErrNoPerson = errors.New("a person is named by issuer, subject and username")
	// ErrBadSlug means an address that is not 3–40 of a-z, 0-9 and -, without - at an end.
	ErrBadSlug = errors.New("the address is 3 to 40 of a-z, 0-9 and -, not starting or ending with -")
)

// Member is a member of an organization as its administrators see it.
type Member struct {
	Account  uuid.UUID `json:"account"`
	Username string    `json:"username"`
	Name     string    `json:"name"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

// Members are the members of org, administrators first.
func (s *Store) Members(ctx context.Context, org uuid.UUID) ([]Member, error) {
	rows, err := s.Pool.Query(ctx, `SELECT a.id, a.username, a.name, m.role, m.joined_at
		FROM organization_members m JOIN accounts a ON a.id = m.account_id
		WHERE m.org_id = $1 ORDER BY m.role = 'admin' DESC, a.username`, org)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
}

// Person names a person at the provider of logins: the account is found or made by issuer and subject.
type Person struct {
	Issuer   string `json:"issuer"`
	Subject  string `json:"subject"`
	Username string `json:"username"`
}

// Administrators are the names of who administers org, and how many people are in it; the service account is nobody.
func (s *Store) Administrators(ctx context.Context, org uuid.UUID) (names []string, people int, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(coalesce(nullif(a.name, ''), a.username) ORDER BY a.username) FILTER (WHERE m.role = 'admin'), '{}'), count(*)
		FROM organization_members m JOIN accounts a ON a.id = m.account_id WHERE m.org_id = $1 AND a.issuer <> $2`, org, ServiceIssuer).Scan(&names, &people)
	return names, people, err
}

// AddMember makes person a member of org with role, or gives a member the role. The account is
// found or made over every organization; whether it existed is not told (the API answers 204 either way).
func (s *Store) AddMember(ctx context.Context, org uuid.UUID, p Person, role string, by audit.Actor) error {
	if role != RoleAdmin && role != RoleMember {
		return ErrBadRole
	}
	tx, err := s.Pool.Begin(tenant.System(ctx, tenant.Login))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := ensure(ctx, tx, p)
	if err != nil {
		return err
	}
	// adding a member who is the last administrator as a member takes the role away: as SetRole, refused
	if _, err := tx.Exec(ctx, `SELECT 1 FROM organization_members WHERE org_id = $1 AND role = 'admin' FOR UPDATE`, org); err != nil {
		return err
	}
	var cur string
	if err := tx.QueryRow(ctx, `SELECT role FROM organization_members WHERE org_id = $1 AND account_id = $2`, org, id).Scan(&cur); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if cur == RoleAdmin && role != RoleAdmin {
		if err := lastAdmin(ctx, tx, org); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (org_id, account_id) DO UPDATE SET role = excluded.role`, org, id, role); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.OrganizationMember, id.String(), map[string]any{"org": org, "role": role}).In(org)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ensure finds or makes the account of person: a made one fills its name and mail at its first
// login, an existing one keeps them.
func ensure(ctx context.Context, tx pgx.Tx, p Person) (uuid.UUID, error) {
	if p.Issuer == "" || p.Subject == "" || p.Username == "" || p.Issuer == ServiceIssuer {
		return uuid.Nil, ErrNoPerson
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO accounts (issuer, subject, username) VALUES ($1, $2, $3)
		ON CONFLICT (issuer, subject) DO UPDATE SET issuer = excluded.issuer RETURNING id`, p.Issuer, p.Subject, p.Username).Scan(&id)
	return id, err
}

// SetRole gives member account of org role; the last administrator keeps the role.
func (s *Store) SetRole(ctx context.Context, org, account uuid.UUID, role string, by audit.Actor) error {
	if role != RoleAdmin && role != RoleMember {
		return ErrBadRole
	}
	return s.changeMember(ctx, org, account, by, func(tx pgx.Tx, cur string) error {
		if cur == RoleAdmin && role != RoleAdmin {
			if err := lastAdmin(ctx, tx, org); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE organization_members SET role = $3 WHERE org_id = $1 AND account_id = $2`, org, account, role)
		if err == nil {
			err = audit.Write(ctx, tx, by.Entry(audit.OrganizationMember, account.String(), map[string]any{"org": org, "role": role}).In(org))
		}
		return err
	})
}

// RemoveMember takes account out of org; the last administrator stays. Every key they gave goes with them: their
// agents stop at the systems until a new owner enters a key of their own.
func (s *Store) RemoveMember(ctx context.Context, org, account uuid.UUID, by audit.Actor) error {
	return s.changeMember(ctx, org, account, by, func(tx pgx.Tx, cur string) error {
		if cur == RoleAdmin {
			if err := lastAdmin(ctx, tx, org); err != nil {
				return err
			}
		}
		stopped, err := takeKeys(ctx, tx, org, account)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM organization_members WHERE org_id = $1 AND account_id = $2`, org, account)
		if err == nil {
			details := map[string]any{"org": org, "removed": true}
			if len(stopped) > 0 {
				details["keys_erased"] = stopped
			}
			err = audit.Write(ctx, tx, by.Entry(audit.OrganizationMember, account.String(), details).In(org))
		}
		return err
	})
}

// takeKeys erases the keys account gave its agents and drafts in org and says where, as agent/system. The agents are
// locked first and the state of the registry before the connections, as a transfer and the owner's own changes do.
// A connection of an agent stays, revoked: without it the agent would go on by an access of the file.
func takeKeys(ctx context.Context, tx pgx.Tx, org, account uuid.UUID) ([]string, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE org_id = $1 AND owner_id = $2 ORDER BY name FOR SHARE`, org, account); err != nil {
		return nil, err
	}
	var out []string
	take := func(sql string) error {
		rows, err := tx.Query(ctx, sql, org, account)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		out = append(out, names...)
		return err
	}
	if err := take(`
		WITH gone AS (DELETE FROM integration_accesses WHERE org_id = $1 AND owner_account = $2 RETURNING id::text, agent, integration),
		     erased AS (DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'acc-' || id || '-%' FROM gone))
		SELECT agent || '/' || integration FROM gone ORDER BY 1`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return nil, err
	}
	if err := take(`
		WITH drafts AS (DELETE FROM system_connections WHERE org_id = $1 AND owner_account = $2 AND object_id IS NOT NULL
		         RETURNING id::text, 'draft ' || object_id AS agent, system),
		     agents AS (UPDATE system_connections SET state = 'revoked', check_reason = 'owner_left', functions = '{}', schemas = '{}',
		             draft = NULL, waiting = NULL, fields = '{}', acts_as = '', held_reason = '', key_id = NULL, key_rev = key_rev + 1
		         WHERE org_id = $1 AND owner_account = $2 AND object_id IS NULL AND state <> 'revoked' RETURNING id::text, agent, system),
		     gone AS (SELECT * FROM drafts UNION ALL SELECT * FROM agents),
		     erased AS (DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'sys-' || id || '-%' FROM gone))
		SELECT agent || '/' || system FROM gone ORDER BY 1`); err != nil || len(out) == 0 {
		return nil, err
	}
	_, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1`)
	return out, err
}

// changeMember runs f on a member of org with its current role, the administrators of org locked.
func (s *Store) changeMember(ctx context.Context, org, account uuid.UUID, by audit.Actor, f func(tx pgx.Tx, cur string) error) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// the administrators first: two changes of the last two administrators wait for each other
	if _, err := tx.Exec(ctx, `SELECT 1 FROM organization_members WHERE org_id = $1 AND role = 'admin' FOR UPDATE`, org); err != nil {
		return err
	}
	var cur string
	err = tx.QueryRow(ctx, `SELECT role FROM organization_members WHERE org_id = $1 AND account_id = $2 FOR UPDATE`, org, account).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotMember
	}
	if err != nil {
		return err
	}
	if err := f(tx, cur); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lastAdmin(ctx context.Context, tx pgx.Tx, org uuid.UUID) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM organization_members WHERE org_id = $1 AND role = 'admin'`, org).Scan(&n); err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastAdmin
	}
	return nil
}

// OrgRow is an organization as the operator lists it.
type OrgRow struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Slug    string    `json:"slug"`
	State   string    `json:"state"`
	Members int       `json:"members"`
	Agents  int       `json:"agents"`
	Runs30d int       `json:"runs_30d"`
}

// Organizations are every organization of the installation with its counts, over every organization
// (the operator's list).
func (s *Store) Organizations(ctx context.Context) ([]OrgRow, error) {
	rows, err := s.Pool.Query(tenant.System(ctx, tenant.Installation), `
		SELECT o.id, o.name, o.slug, o.state,
		       (SELECT count(*) FROM organization_members m WHERE m.org_id = o.id)::int,
		       (SELECT count(*) FROM agents a WHERE a.org_id = o.id)::int,
		       (SELECT count(*) FROM runs r WHERE r.org_id = o.id AND r.received_at > now() - interval '30 days')::int
		FROM organizations o ORDER BY o.created_at, o.slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OrgRow])
}

// CreateOrganization makes an organization with its first administrator, over every organization.
func (s *Store) CreateOrganization(ctx context.Context, name, slug string, admin Person, by audit.Actor) (uuid.UUID, error) {
	ctx = tenant.System(ctx, tenant.Installation)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO organizations (name, slug) VALUES ($1, $2) RETURNING id`, name, slug).Scan(&id)
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg) && pg.ConstraintName == "organizations_slug_key":
		return uuid.Nil, ErrSlugTaken
	case errors.As(err, &pg) && pg.ConstraintName == "organizations_slug_check":
		return uuid.Nil, ErrBadSlug
	case err != nil:
		return uuid.Nil, err
	}
	adminID, err := ensure(ctx, tx, admin)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'admin')`, id, adminID); err != nil {
		return uuid.Nil, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.OrganizationCreate, id.String(), map[string]any{"slug": slug, "admin": adminID}).In(id)); err != nil {
		return uuid.Nil, err
	}
	return id, tx.Commit(ctx)
}

// PoolReady says why a second organization may not be made: the role of the core passes the policies
// by (a superuser, BYPASSRLS) or owns the tables (it could lift them); "" when it may.
func (s *Store) PoolReady(ctx context.Context) (string, error) {
	var super, bypass, owner bool
	err := s.Pool.QueryRow(tenant.Infra(ctx), `
		SELECT r.rolsuper, r.rolbypassrls, pg_has_role(current_user, c.relowner, 'USAGE')
		FROM pg_roles r, pg_class c WHERE r.rolname = current_user AND c.oid = 'runs'::regclass`).Scan(&super, &bypass, &owner)
	switch {
	case err != nil:
		return "", err
	case super:
		return "superuser", nil
	case bypass:
		return "bypassrls", nil
	case owner:
		return "owner", nil
	}
	return "", nil
}
