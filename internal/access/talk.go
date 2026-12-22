package access

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A talk is a conversation of a person with an agent in the UI (spec 025): it is of the account that
// holds it. The owner of the agent does not read it; an administrator may, and the API writes every
// such read to the audit log.

// TalkVisible says whether the scope may read talk id and whether the talk is its own: only who holds
// it writes there. Otherwise ErrNotFound.
func TalkVisible(ctx context.Context, q Querier, scope Scope, id string) (own bool, err error) {
	cid, err := uuid.Parse(id)
	if err != nil || scope.org == uuid.Nil || scope.Account() == uuid.Nil && !scope.Admin() {
		return false, ErrNotFound
	}
	err = q.QueryRow(ctx, `SELECT c.account_id = $3::uuid FROM conversations c
		WHERE c.id = $1 AND c.org_id = $2::uuid AND c.object_id IS NULL AND (c.account_id = $3::uuid OR $4)`,
		cid, scope.org, scope.Account(), scope.Admin()).Scan(&own)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return own, err
}

// RunOpen is the SQL condition that the scope may read what was said in the run aliased r, among the
// runs it sees: every run but those of the talks of others; an administrator reads those too. arg
// takes a value and returns its placeholder.
func RunOpen(r string, arg func(any) string, scope Scope) string {
	if scope.Admin() {
		return "true"
	}
	return RunOwn(r, arg, scope)
}

// RunOwn is RunOpen without the administrator: a run of a talk is open to who holds the talk only.
func RunOwn(r string, arg func(any) string, scope Scope) string {
	return "(" + r + ".conversation_id IS NULL OR EXISTS (SELECT 1 FROM conversations tc WHERE tc.id = " + r +
		".conversation_id AND tc.account_id = " + arg(scope.Account()) + "::uuid))"
}
