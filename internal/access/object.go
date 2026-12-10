package access

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrNotFound means the scope does not see it: the same answer as for what does not exist.
var ErrNotFound = errors.New("not found")

// Querier is a pool, a connection or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ObjectVisible says whether the scope sees object id: the platform; the owner of the agent of the
// object; a person with a role on the object by account (a role without an account gives nothing).
// Otherwise ErrNotFound. Every route of an object and its event stream ask this one function.
func ObjectVisible(ctx context.Context, q Querier, scope Scope, id string) error {
	oid, err := uuid.Parse(id)
	if err != nil {
		return ErrNotFound
	}
	owners := scope.Owners()
	if owners == nil {
		owners = []uuid.UUID{}
	}
	var member *uuid.UUID
	if a := scope.Account(); a != uuid.Nil {
		member = &a
	}
	var ok bool
	err = q.QueryRow(ctx, `SELECT true FROM objects o JOIN agents a ON a.name = o.agent WHERE o.id = $1 AND (
		$2 OR a.owner_id = ANY($3)
		OR EXISTS (SELECT 1 FROM object_members m WHERE m.object_id = o.id AND m.account_id = $4))`,
		oid, scope.Platform(), owners, member).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
