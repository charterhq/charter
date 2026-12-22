package webhook

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/secret"
)

// Acting notes that the agent of run $1 is about to change something for the object of the run: an
// event about the object right after it may be one the agent caused. It is written before the call, as
// the event may come before the answer.
const Acting = `INSERT INTO agent_acts (agent, object_key)
	SELECT agent, object_key FROM runs WHERE id = $1 AND object_key <> ''
	ON CONFLICT (org_id, agent, object_key) DO UPDATE SET at = now()`

// Target names a webhook by what the package calls it: of an agent, or with Object of the draft of one that
// is not published yet (Agent is then only a name in the address of the API).
type Target struct {
	Agent, Connection, Source string
	Object                    uuid.UUID
}

func (t Target) String() string {
	of := t.Agent
	if t.Object != uuid.Nil {
		of = "draft:" + t.Object.String()
	}
	return "webhook:" + of + "/" + t.Connection + "/" + t.Source
}

// Row is the condition of the row of a target over webhooks AS w, with the arguments of Args as $1–$4.
const Row = `w.agent IS NOT DISTINCT FROM $1::text AND w.object_id IS NOT DISTINCT FROM $2::uuid AND w.connection = $3 AND w.source = $4 AND w.org_id = charter_org()`

// Of are the columns agent and object_id of the target: one of them is NULL.
func (t Target) Of() (agent *string, object *uuid.UUID) {
	if t.Object != uuid.Nil {
		return nil, &t.Object
	}
	return &t.Agent, nil
}

// Args are the arguments of Row, then more.
func (t Target) Args(more ...any) []any {
	agent, object := t.Of()
	return append([]any{agent, object, t.Connection, t.Source}, more...)
}

var (
	// ErrStale means the key is not the one the person saw: somebody has changed it since.
	ErrStale = errors.New("the key has changed since: look at the webhook again")
	// ErrNoKey means there is no key to revoke.
	ErrNoKey = errors.New("the webhook has no key")
)

// Store keeps the keys of webhooks.
type Store struct {
	Pool *pgxpool.Pool
	// Values keeps the secrets of signatures; nil – the mode is not offered.
	Values *secret.Values
}

// Signatures says whether the core can keep the secret of a signature.
func (s *Store) Signatures() bool { return s.Values != nil }

// SetKey gives the webhook a key in place of the one it has, which dies at once. replaces is when the
// key the person saw was set, nil – there was none; another one now is ErrStale. The id stays.
func (s *Store) SetKey(ctx context.Context, t Target, mode, key string, replaces *time.Time, by audit.Actor) (uuid.UUID, error) {
	if mode == ModeSignature && !s.Signatures() {
		return uuid.Nil, secret.ErrBackendOff
	}
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO webhooks (agent, object_id, connection, source, id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`, t.Args(uuid.New())...); err != nil {
			return err
		}
		var set *time.Time
		if err := tx.QueryRow(ctx, `SELECT w.id, w.key_set_at FROM webhooks w WHERE `+Row+` FOR UPDATE`, t.Args()...).Scan(&id, &set); err != nil {
			return err
		}
		if (set == nil) != (replaces == nil) || set != nil && !set.Equal(*replaces) {
			return ErrStale
		}
		var hash []byte
		if mode != ModeSignature {
			hash = Hash(key)
		}
		var account *uuid.UUID
		if by.Account != uuid.Nil {
			account = &by.Account
		}
		if _, err := tx.Exec(ctx, `UPDATE webhooks SET key_mode = $2, key_hash = $3, key_set_by = $4, key_set_at = clock_timestamp(), transferred_at = NULL,
			last_used_at = NULL, last_refused_at = NULL WHERE id = $1`, id, mode, hash, account); err != nil {
			return err
		}
		if err := s.keepSecret(ctx, tx, id, mode, key, by.Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.WebhookKeySet, t.String(), map[string]any{"mode": mode, "replaced": set != nil}))
	})
	return id, err
}

// RevokeKey takes the key away: nothing is taken until another one is set.
func (s *Store) RevokeKey(ctx context.Context, t Target, by audit.Actor) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE webhooks w SET key_mode = NULL, key_hash = NULL, key_set_by = NULL, key_set_at = NULL
			WHERE `+Row+` AND w.key_mode IS NOT NULL RETURNING w.id`, t.Args()...).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoKey
		}
		if err != nil {
			return err
		}
		if err := s.keepSecret(ctx, tx, id, "", "", by.Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.WebhookKeyRevoke, t.String(), nil))
	})
}

func (s *Store) keepSecret(ctx context.Context, tx pgx.Tx, id uuid.UUID, mode, key, by string) error {
	name := SecretPrefix + id.String()
	if mode == ModeSignature {
		if err := s.Values.Set(ctx, tx, name, key, by); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name = $1`, name); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE integrations_state SET values_generation = values_generation + 1`)
	return err
}

// RevokeDraft takes away the keys of the webhooks of a draft put into the archive: nobody looks at what
// comes there any more.
func RevokeDraft(ctx context.Context, tx pgx.Tx, object uuid.UUID, by audit.Actor) error {
	rows, err := tx.Query(ctx, `UPDATE webhooks SET key_mode = NULL, key_hash = NULL, key_set_by = NULL, key_set_at = NULL
		WHERE object_id = $1 AND org_id = charter_org() AND key_mode IS NOT NULL RETURNING id, connection, source`, object)
	if err != nil {
		return err
	}
	type gone struct {
		id uuid.UUID
		t  Target
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (gone, error) {
		g := gone{t: Target{Object: object}}
		return g, r.Scan(&g.id, &g.t.Connection, &g.t.Source)
	})
	if err != nil || len(all) == 0 {
		return err
	}
	for _, g := range all {
		if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name = $1`, SecretPrefix+g.id.String()); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(audit.WebhookKeyRevoke, g.t.String(), nil)); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE integrations_state SET values_generation = values_generation + 1`)
	return err
}

// Secret reads the secret of the signatures of a webhook.
func (s *Store) Secret(ctx context.Context, id uuid.UUID) (string, error) {
	if s.Values == nil {
		return "", secret.ErrBackendOff
	}
	return s.Values.Read(ctx, secret.Ref{Backend: "db", Path: SecretPrefix + id.String()})
}
