package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/pkg"
)

var (
	// ErrNameTaken means an agent of that name belongs to someone else: names are global, the first
	// takes it. The error names no owner.
	ErrNameTaken = errors.New("the name of the agent is taken: pick another name")
	// ErrToolKey means the registry of integrations already gives that name access or a key: a new
	// agent of that name would get what is meant for another.
	ErrToolKey = errors.New("the name is taken in the registry of integrations: pick another name")
)

// ToolKeys says whether the registry of integrations knows a name already (access, agents of a
// server, an own key by template). nil knows no names.
type ToolKeys func(ctx context.Context, name string) (bool, error)

// Name is what CheckName says of a name that may be published or evaluated.
type Name struct {
	// Exists says the agent is there; Owner is its owner then.
	Exists bool
	Owner  uuid.UUID
}

// CheckName says whether owner may publish or evaluate agent name: a new name that the registry of
// integrations does not know, or an agent of owner; the platform any existing agent. Every way a
// package reaches the registry asks it before skills are fetched and before a model is called:
// @publish, POST /v1/packages and POST /v1/eval. owner uuid.Nil is no account: an existing agent is
// then the platform's to publish over only.
func CheckName(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name string, owner uuid.UUID, platform bool, keys ToolKeys) (Name, error) {
	var n Name
	var ours bool
	// a name is one per organization of the work, and the names of the agents the default organization
	// shares with the installation are taken in every organization (spec 022): a shared agent of
	// another organization is seen, and is not ours
	err := q.QueryRow(ctx, `SELECT a.owner_id, a.org_id = charter_org() FROM agents a
		WHERE a.name = $1 AND (a.org_id = charter_org() OR a.visible_to = 'installation')
		ORDER BY a.org_id = charter_org() DESC LIMIT 1`, name).Scan(&n.Owner, &ours)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return n, err
	default:
		n.Exists = true
		if !ours || !platform && (owner == uuid.Nil || n.Owner != owner) {
			return n, ErrNameTaken
		}
		return n, nil
	}
	if keys == nil {
		return n, nil
	}
	known, err := keys(ctx, name)
	if err != nil {
		// a name that cannot be checked now is not given out: it may be meant for another
		return n, fmt.Errorf("%w (cannot check it now: %v)", ErrToolKey, err)
	}
	if known {
		return n, ErrToolKey
	}
	return n, nil
}

// CheckName is CheckName for a caller: the platform publishes over any agent, an account its own.
// owner is the account a new agent would go to.
func (s *Store) CheckName(ctx context.Context, scope access.Scope, name string, owner uuid.UUID, keys ToolKeys) (Name, error) {
	return CheckName(ctx, s.Pool, name, owner, scope.Admin(), keys)
}

// Publish stores a version published through the API and checks, in the same transaction, that the
// agent it wrote is one the scope may publish: a name taken by someone else meanwhile is refused, not
// written over. The audit names who published it.
func (s *Store) Publish(ctx context.Context, scope access.Scope, a Agent, version, gitSHA, sourceDigest string, stored json.RawMessage, files []pkg.SourceFile, by audit.Actor) (string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var existed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE name = $1)`, a.Name).Scan(&existed); err != nil {
		return "", err
	}
	// a publication of the platform grants the connections as they declare; of an owner, nothing
	id, err := ApplySourceTx(ctx, tx, a, version, gitSHA, sourceDigest, stored, Origin{Grant: scope.Admin(), GrantBy: by, PublishedBy: by.Name, Files: files, Points: s.Points})
	if err != nil {
		return "", err
	}
	if _, err := CheckName(ctx, tx, a.Name, a.OwnerID, scope.Admin(), nil); err != nil {
		return "", err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.PackagePublish, a.Name,
		map[string]any{"version": version, "git_sha": gitSHA, "owner": a.OwnerID, "new": !existed})); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// nameFree holds the name of an agent for the transaction and says whether it may be an agent of the
// organization of the work (shared false) or an agent the default organization shares (shared true):
// the names of shared agents are taken in every organization, so neither side takes the name while
// the other holds it (EGM-2 N2). ErrNameTaken otherwise.
func nameFree(ctx context.Context, tx pgx.Tx, name string, shared bool) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('charter-agent-name:' || $1))`, name); err != nil {
		return err
	}
	var free bool
	if err := tx.QueryRow(ctx, `SELECT charter_agent_name_free($1, $2)
		OR EXISTS (SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() AND visible_to = 'installation')`, name, shared).Scan(&free); err != nil {
		return err
	}
	if !free {
		return ErrNameTaken
	}
	return nil
}

// ErrShareDefault means only an agent of the default organization is shared with the installation.
var ErrShareDefault = errors.New("only an agent of the default organization is shared with the installation")

// SetShared shares agent name of the organization of the work with every organization of the
// installation, or takes it back (visible_to): its versions are read everywhere, its runs are of the
// organization that runs it. Shared only from the default organization and under a name no other
// organization has.
func SetShared(ctx context.Context, pool *pgxpool.Pool, name string, shared bool, by audit.Actor) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if shared {
		if err := nameFree(ctx, tx, name, true); err != nil {
			return err
		}
	}
	to := map[bool]string{true: "installation", false: "org"}[shared]
	var org uuid.UUID
	err = tx.QueryRow(ctx, `UPDATE agents SET visible_to = $2 WHERE name = $1 AND org_id = charter_org() RETURNING org_id`, name, to).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.ConstraintName == "agents_visible_to_check" {
			return ErrShareDefault
		}
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AgentVisibleTo, name, map[string]any{"visible_to": to})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetShared is SetShared over the pool of the store; the platform asks it (the API checks the role).
func (s *Store) SetShared(ctx context.Context, name string, shared bool, by audit.Actor) error {
	return SetShared(ctx, s.Pool, name, shared, by)
}
