// Package audit writes the audit log: who did what to which target.
package audit

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Actor is who acts: the name at that moment and the account, uuid.Nil for a service token or a
// path that knows no account yet.
type Actor struct {
	Name    string
	Account uuid.UUID
}

// Execer is a pool, a connection or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Write adds a row to the audit log.
func Write(ctx context.Context, db Execer, by Actor, action, target string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var account *uuid.UUID
	if by.Account != uuid.Nil {
		account = &by.Account
	}
	_, err = db.Exec(ctx, `INSERT INTO audit (actor, actor_account, action, target, details) VALUES ($1, $2, $3, $4, $5)`,
		by.Name, account, action, target, b)
	return err
}
