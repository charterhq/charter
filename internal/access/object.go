package access

import (
	"context"
	"errors"
	"strconv"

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
// Otherwise ErrNotFound. Every route of an object and its event stream ask this one function; a list
// of objects (the search) puts the same condition, ObjectSeen, into its own query.
func ObjectVisible(ctx context.Context, q Querier, scope Scope, id string) error {
	oid, err := uuid.Parse(id)
	if err != nil {
		return ErrNotFound
	}
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	where := "o.id = " + arg(oid) + " AND " + ObjectSeen("o", arg, scope)
	var ok bool
	err = q.QueryRow(ctx, `SELECT true FROM objects o JOIN agents a ON a.name = o.agent WHERE `+where, args...).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ObjectSeen is the SQL condition of ObjectVisible over the objects aliased o: only objects of the
// agents of the scope's organization; there the platform sees every object, an account the objects
// of the agents it owns and those it has a role on by account. arg takes a value and returns its
// placeholder, so the condition fits the numbering of the caller.
func ObjectSeen(o string, arg func(any) string, scope Scope) string {
	if scope.org == uuid.Nil {
		return "false"
	}
	inOrg := o + ".agent IN (SELECT so.name FROM agents so WHERE so.org_id = " + arg(scope.org) + "::uuid)"
	if scope.Platform() {
		return "(" + inOrg + ")"
	}
	cond := AgentNameSeen(o+".agent", arg, scope)
	if a := scope.Account(); a != uuid.Nil {
		cond += " OR EXISTS (SELECT 1 FROM object_members m WHERE m.object_id = " + o + ".id AND m.account_id = " + arg(a) + "::uuid)"
	}
	return "(" + inOrg + " AND (" + cond + "))"
}
