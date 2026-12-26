package accesses

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
)

// maxTries is how many keys a person may type in an hour, whatever the system: enough for one who copies them badly, too
// few for one who looks for a key that works.
const maxTries = 30

// triesCore names the counts of typed keys beside those of the requests (budget): every replica adds to one row.
const triesCore = "keys"

// typed proves a key a person has just typed. Each is counted before the system is asked, and one the system does not
// take is in the audit log.
func (s *Systems) typed(ctx context.Context, by audit.Actor, person uuid.UUID, y *integration.System, address string, values map[string]string) (proof, error) {
	if err := s.countTry(ctx, person); err != nil {
		return proof{}, err
	}
	p, err := s.prove(ctx, y, address, values)
	var e *Error
	if errors.As(err, &e) && e.Code == "not_accepted" {
		s.rejected(ctx, by, y, address, e.Code, "")
	}
	return p, err
}

// countTry counts one more typed key, or refuses it: then it is not counted, and the hour ends by itself.
func (s *Systems) countTry(ctx context.Context, person uuid.UUID) error {
	var full bool
	var wait time.Duration
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT md5('typed keys ' || charter_org() || ' ' || $1::uuid)::uuid`, person).Scan(&id); err != nil {
			return err
		}
		// the tries of one person go one after another, on every replica
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, id.String()); err != nil {
			return err
		}
		var seconds int
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(count), 0) >= $3, coalesce(ceil(extract(epoch FROM min(minute) + interval '61 minutes' - now())), 0)::int
			FROM integration_access_requests WHERE access_id = $1 AND core = $2 AND minute > now() - interval '61 minutes'`, id, triesCore, maxTries).Scan(&full, &seconds); err != nil || full {
			wait = time.Duration(seconds) * time.Second
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO integration_access_requests (access_id, minute, core, count) VALUES ($1, date_trunc('minute', now()), $2, 1)
			ON CONFLICT (access_id, minute, core) DO UPDATE SET count = integration_access_requests.count + 1`, id, triesCore)
		return err
	})
	if err != nil || !full {
		return err
	}
	e := refuse(http.StatusTooManyRequests, "too_many_tries", "%d keys were typed in the last hour: try later", maxTries)
	e.RetryAfter = max(wait, time.Second)
	return e
}

// kept leaves a trace of a key the system took and that is not kept: it was of another account, the name was taken, the
// person left. Without it one could learn whose a key is and leave nothing behind.
func (s *Systems) kept(ctx context.Context, by audit.Actor, y *integration.System, address string, p proof, saved *bool, err *error) {
	if *err == nil || *saved {
		return
	}
	outcome := "failed"
	var e *Error
	if errors.As(*err, &e) {
		outcome = e.Code
	}
	s.rejected(ctx, by, y, address, outcome, p.actsAs)
}

// rejected is apart from the change that did not happen, and the person who went away does not stop it.
func (s *Systems) rejected(ctx context.Context, by audit.Actor, y *integration.System, address, outcome, actsAs string) {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	details := map[string]any{"address": address, "outcome": outcome}
	if actsAs != "" {
		details["acts_as"] = actsAs
	}
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, by.Entry(audit.KeyRejected, "system:"+y.Name, details))
	}); err != nil {
		slog.ErrorContext(ctx, "a rejected key is not in the audit log", "system", y.Name, "outcome", outcome, "err", err)
	}
}
