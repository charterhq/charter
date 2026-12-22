package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/webhook"
)

// DraftOwner is the creator of an object that makes a package: whose webhooks and accesses its draft has.
// ErrNoPublish – the object makes none.
func (e *Engine) DraftOwner(ctx context.Context, object uuid.UUID) (uuid.UUID, error) {
	o, err := e.loadObject(ctx, e.pool, object.String(), false)
	if err != nil {
		return uuid.Nil, err
	}
	if !slices.ContainsFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.Action == ActionPublish }) {
		return uuid.Nil, ErrNoPublish
	}
	return o.CreatedAccount, nil
}

// handWebhooks gives the webhooks and the proved channels of a draft to the agent it was published as: the same rows, so the
// addresses, the keys and the events stay. One whose source the package names no more goes to the only event
// source nobody sends to, if there is one: a model renames things; with several its owner chooses. A webhook
// the agent has with a key for the same source stays the agent's.
func (e *Engine) handWebhooks(ctx context.Context, tx pgx.Tx, object uuid.UUID, result json.RawMessage) error {
	var res struct {
		Agent   string    `json:"agent"`
		Version uuid.UUID `json:"version_id"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		return err
	}
	// a channel the agent has proved already stays as it is
	if _, err := tx.Exec(ctx, `UPDATE connection_places p SET agent = $2, object_id = NULL WHERE p.object_id = $1 AND p.org_id = charter_org()
		AND NOT EXISTS (SELECT 1 FROM connection_places x WHERE x.agent = $2 AND x.org_id = p.org_id AND x.system = p.system AND x.channel = p.channel)`,
		object, res.Agent); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id, connection, source FROM webhooks WHERE object_id = $1 AND org_id = charter_org() ORDER BY connection, source FOR UPDATE`, object)
	if err != nil {
		return err
	}
	type hook struct {
		id                 uuid.UUID
		connection, source string
	}
	hooks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hook, error) {
		var h hook
		return h, r.Scan(&h.id, &h.connection, &h.source)
	})
	if err != nil || len(hooks) == 0 {
		return err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT package FROM agent_versions WHERE id = $1`, res.Version).Scan(&raw); err != nil {
		return err
	}
	var p Package
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	// the event sources of the package nobody sends to: neither a webhook of the agent nor one handed over now
	free := []hook{}
	for _, conn := range sortedNames(p.Connections) {
		for _, src := range sortedNames(p.Connections[conn].Triggers) {
			if scenarios, _ := eventRoute(p, conn, src); len(scenarios) == 0 {
				continue
			}
			var keyed bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM webhooks WHERE agent = $1 AND connection = $2 AND source = $3
				AND org_id = charter_org() AND key_mode IS NOT NULL)`, res.Agent, conn, src).Scan(&keyed); err != nil {
				return err
			}
			if !keyed && !slices.ContainsFunc(hooks, func(h hook) bool { return h.connection == conn && h.source == src }) {
				free = append(free, hook{connection: conn, source: src})
			}
		}
	}
	lost := slices.DeleteFunc(slices.Clone(hooks), func(h hook) bool {
		scenarios, _ := eventRoute(p, h.connection, h.source)
		return len(scenarios) > 0
	})
	for _, h := range hooks {
		if len(lost) == 1 && len(free) == 1 && lost[0].id == h.id {
			h.connection, h.source = free[0].connection, free[0].source
		}
		var id uuid.UUID
		var keyed bool
		err := tx.QueryRow(ctx, `SELECT id, key_mode IS NOT NULL FROM webhooks WHERE agent = $1 AND connection = $2 AND source = $3 AND org_id = charter_org() FOR UPDATE`,
			res.Agent, h.connection, h.source).Scan(&id, &keyed)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		default:
			gone := id
			if keyed {
				gone = h.id
			}
			if _, err := tx.Exec(ctx, `DELETE FROM webhooks WHERE id = $1`, gone); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name = $1`, webhook.SecretPrefix+gone.String()); err != nil {
				return err
			}
			if keyed {
				continue
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE webhooks SET agent = $2, object_id = NULL, connection = $3, source = $4 WHERE id = $1`,
			h.id, res.Agent, h.connection, h.source); err != nil {
			return err
		}
	}
	return nil
}
