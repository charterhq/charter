package db_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// keysBase is a base with the system tracker of the catalog and the agents of two members.
type keysBase struct {
	t          *testing.T
	pool       *pgxpool.Pool
	ctx        context.Context
	alice, bob uuid.UUID
}

func newKeysBase(t *testing.T, pool *pgxpool.Pool) keysBase {
	t.Helper()
	b := keysBase{t: t, pool: pool, ctx: tenant.Background(), alice: testdb.Account(t, pool, "https://idp.example", "alice", "alice"), bob: testdb.Account(t, pool, "https://idp.example", "bob", "bob")}
	b.exec(`INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member'), ($1, $3, 'member') ON CONFLICT DO NOTHING`, tenant.DefaultOrg, b.alice, b.bob)
	b.exec(`INSERT INTO integration_systems (name, owner, spec, updated_by) VALUES ('tracker', 'file', '{"title": "Tracker"}', 'test')`)
	for _, a := range []string{"one", "two"} {
		testdb.Agent(t, pool, a, b.alice)
	}
	return b
}

func (b keysBase) exec(sql string, args ...any) {
	b.t.Helper()
	if _, err := b.pool.Exec(b.ctx, sql, args...); err != nil {
		b.t.Fatalf("%s: %v", sql, err)
	}
}

func (b keysBase) one(sql string, args ...any) string {
	b.t.Helper()
	var s string
	if err := b.pool.QueryRow(b.ctx, `SELECT coalesce((`+sql+`)::text, '')`, args...).Scan(&s); err != nil {
		b.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (b keysBase) value(name string) {
	b.exec(`INSERT INTO secret_values (name, key_id, nonce, ciphertext, set_by, org_id) VALUES ($1, 'k', '\x00', '\x00', 'test', $2)`, name, tenant.DefaultOrg)
}

// enter, replace, revoke and transfer do what the core of the release before does.
func (b keysBase) enter(agent, system string, object *uuid.UUID) string {
	id := uuid.NewString()
	b.exec(`INSERT INTO system_connections (id, agent, object_id, system, owner_account, acts_as, state, functions, set_by, secrets)
		VALUES ($1, $2, $3, $4, $5, 'anna', 'ok', '{"get": {}}', $5, '{key}')`, id, agent, object, system, b.alice)
	b.value("sys-" + id + "-1-key")
	return id
}

func (b keysBase) replace(id string) {
	b.exec(`UPDATE system_connections SET acts_as = 'new', state = 'ok', check_reason = '', set_at = now(), key_rev = key_rev + 1, secrets = '{key}' WHERE id = $1`, id)
	name := "sys-" + id + "-" + b.one(`SELECT key_rev FROM system_connections WHERE id = $1`, id) + "-key"
	b.value(name)
	b.exec(`DELETE FROM secret_values WHERE name LIKE $1 AND name <> $2`, "sys-"+id+"-%", name)
}

func (b keysBase) revoke(id string) {
	b.exec(`DELETE FROM secret_values WHERE name LIKE $1`, "sys-"+id+"-%")
	b.exec(`UPDATE system_connections SET state = 'revoked', functions = '{}', fields = '{}', acts_as = '', key_rev = key_rev + 1 WHERE id = $1`, id)
}

func (b keysBase) transfer(id string) {
	b.exec(`WITH gone AS (UPDATE system_connections SET state = 'revoked', owner_account = $2, functions = '{}', key_rev = key_rev + 1 WHERE id = $1 RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'sys-' || id || '-%' FROM gone)`, id, b.bob)
}

// state is a connection in words: its state, whether it has a key, and whether the value of that key is there.
func (b keysBase) state(id string) string {
	b.t.Helper()
	return b.one(`SELECT c.state || ' ' || (k.id IS NOT NULL) || ' ' || EXISTS (SELECT 1 FROM secret_values v WHERE v.name LIKE k.values_name || '-%')
		FROM system_connections c LEFT JOIN system_keys k ON k.id = c.key_id WHERE c.id = $1`, id)
}

// Every key that works becomes one of its owner, with the value where it was; the others stay as they are.
func TestMigrateSystemKeys(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	p := provider(t, pool)
	b := newKeysBase(t, pool)
	if _, err := p.DownTo(b.ctx, 79); err != nil {
		t.Fatal(err)
	}
	draft := uuid.New()
	one, two, ofDraft, own := b.enter("one", "tracker", nil), b.enter("two", "tracker", nil), b.enter("", "tracker", &draft), b.enter("one", "described", nil)
	// a core of the release before removes a person and leaves the key
	b.exec(`INSERT INTO system_connections (agent, system, owner_account, state, functions, set_by, secrets) VALUES ('left', 'tracker', $1, 'ok', '{"get": {}}', $1, '{key}')`, b.bob)
	b.exec(`DELETE FROM organization_members WHERE account_id = $1`, b.bob)
	gen := b.one(`SELECT generation FROM integrations_state`)
	if _, err := p.Up(b.ctx); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ id, want string }{
		"one": {one, "ok true true"}, "two": {two, "ok true true"}, "a draft": {ofDraft, "ok true true"}, "a system of a package": {own, "ok false false"},
	} {
		if got := b.state(c.id); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := b.one(`SELECT string_agg(name, ', ' ORDER BY name) FROM system_keys`); got != "Tracker – draft, Tracker – one, Tracker – two" {
		t.Errorf("names: %s", got)
	}
	if b.one(`SELECT generation FROM integrations_state`) == gen {
		t.Error("the cores do not read the connections again")
	}
	if got := b.one(`SELECT state || ' ' || check_reason FROM system_connections WHERE agent = 'left'`); got != "revoked owner_left" {
		t.Errorf("the key of who left: %s", got)
	}
	b.exec(`DELETE FROM system_connections WHERE agent = 'left'`)
	// back: what a core of before can read goes on, what it cannot says so
	b.exec(`UPDATE system_connections SET key_id = (SELECT key_id FROM system_connections WHERE id = $1), key_rev = key_rev + 1 WHERE id = $2`, one, two)
	if _, err := p.DownTo(b.ctx, 79); err != nil {
		t.Fatal(err)
	}
	if got := b.one(`SELECT string_agg(state || ' ' || check_reason, ', ' ORDER BY agent, system) FROM system_connections WHERE agent <> ''`); got != "ok , ok , refused no_value" {
		t.Errorf("after down: %s", got)
	}
	if _, err := p.Up(b.ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A core of the release before works on the new schema: whatever it does to one agent, the other one that works with
// the same key goes on.
func TestKeysNextToOldCore(t *testing.T) {
	for name, act := range map[string]func(keysBase, string){"takes back": keysBase.revoke, "hands over": keysBase.transfer, "enters another": keysBase.replace} {
		t.Run(name, func(t *testing.T) {
			b := newKeysBase(t, testdb.New(t))
			one := b.enter("one", "tracker", nil)
			if got := b.state(one); got != "ok true true" {
				t.Fatalf("entered: %s", got)
			}
			two := uuid.NewString()
			b.exec(`INSERT INTO system_connections (id, agent, system, owner_account, state, functions, set_by, key_id)
				SELECT $1, 'two', 'tracker', $2, 'ok', '{"get": {}}', $2, key_id FROM system_connections WHERE id = $3`, two, b.alice, one)
			act(b, one)
			if got := b.state(two); got != "ok true true" {
				t.Errorf("the other agent: %s", got)
			}
			want := "revoked false false"
			if name == "enters another" {
				want = "ok true true"
			}
			if got := b.state(one); got != want {
				t.Errorf("the agent itself: %q, want %q", got, want)
			}
		})
	}
	t.Run("enters again alone", func(t *testing.T) {
		b := newKeysBase(t, testdb.New(t))
		one := b.enter("one", "tracker", nil)
		b.replace(one)
		if got := b.state(one) + " " + b.one(`SELECT count(*) FROM system_keys`) + " " + b.one(`SELECT count(*) FROM secret_values`); got != "ok true true 1 1" {
			t.Errorf("%s", got)
		}
	})
}

// A key that goes stops its agents and takes its value along; a key of somebody else fits no connection.
func TestKeyGone(t *testing.T) {
	for name, c := range map[string]struct{ sql, reason string }{
		"deleted": {`DELETE FROM system_keys`, "key_deleted"},
		"revoked": {`UPDATE system_keys SET state = 'revoked', revoked_at = now()`, "key_revoked"},
		"left":    {`DELETE FROM organization_members WHERE account_id = (SELECT id FROM accounts WHERE username = 'alice')`, "key_deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newKeysBase(t, testdb.New(t))
			id := b.enter("one", "tracker", nil)
			b.exec(c.sql)
			got := b.one(`SELECT state || ' ' || check_reason || ' ' || functions || ' ' || key_rev FROM system_connections WHERE id = $1`, id)
			if want := fmt.Sprintf("revoked %s {} 2", c.reason); got != want || b.one(`SELECT count(*) FROM secret_values`) != "0" {
				t.Errorf("%s, values %s", got, b.one(`SELECT count(*) FROM secret_values`))
			}
		})
	}
	b := newKeysBase(t, testdb.New(t))
	id := b.enter("one", "tracker", nil)
	if _, err := b.pool.Exec(b.ctx, `INSERT INTO system_connections (agent, system, owner_account, state, set_by, key_id)
		SELECT 'two', 'tracker', $1, 'ok', $1, key_id FROM system_connections WHERE id = $2`, b.bob, id); err == nil || !strings.Contains(err.Error(), "system_connections_key_fkey") {
		t.Errorf("bob works with the key of alice: %v", err)
	}
}

// Nothing that works is new after the migration: what was shown and what somebody agreed to, even when the last key saw
// less than the one before.
func TestMigrateKnownFunctions(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	p := provider(t, pool)
	b := newKeysBase(t, pool)
	if _, err := p.DownTo(b.ctx, 82); err != nil {
		t.Fatal(err)
	}
	b.exec(`INSERT INTO system_tools (system, url, tools) VALUES ('tracker', 'u', '[{"name": "shown"}, {"name": "look", "read": true}]')`)
	b.enter("one", "tracker", nil)
	b.exec(`UPDATE system_connections SET functions = '{"agreed": {"effect": "change"}, "seen": {"effect": "read"}}', draft = '{"object": "x", "functions": {"drafted": {"effect": "change"}}}',
		waiting = '{"functions": {"waiting": {"effect": "change"}, "shown": {"effect": "change"}}}'`)
	b.enter("two", "described", nil)
	if _, err := p.Up(b.ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.one(`SELECT string_agg(system || ' ' || functions::text, '; ') FROM system_known`); got != "tracker {agreed,drafted,shown,waiting}" {
		t.Errorf("known: %s", got)
	}
}
