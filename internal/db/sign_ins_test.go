package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The values of a sign-in leave with it, whatever takes it, and stay once a key has them (spec 045).
func TestSignInValues(t *testing.T) {
	b := newKeysBase(t, testdb.New(t))
	client := b.one(`SELECT gen_random_uuid()`)
	b.exec(`INSERT INTO oauth_clients (id, org_id, issuer, auth_url, token_url, client_id, auth_method, redirect_uri, values_name, source)
		VALUES ($1, $2, 'https://login.example.com', 'https://login.example.com/a', 'https://login.example.com/t', 'c', 'none', 'https://charter.example.com/cb', $3, 'self')`,
		client, tenant.DefaultOrg, "oac-"+client)
	b.value("oac-" + client + "-secret")
	begin := func(who uuid.UUID) (id, name string) {
		id, name = uuid.NewString(), "key-"+uuid.NewString()
		b.exec(`INSERT INTO sign_ins (id, org_id, account_id, state_hash, challenge, system, server, client, resource, return_to, state, values_name, expires_at)
			VALUES ($1, $2, $3, $6, 'c', 'tracker', 'https://mcp.example.com', $4, 'https://mcp.example.com', '/', 'ready', $5, now() + interval '10 minutes')`,
			id, tenant.DefaultOrg, who, client, name, id)
		b.value(name + "-access")
		b.value(name + "-refresh")
		return id, name
	}
	left := func(name string) string {
		return b.one(`SELECT count(*) FROM secret_values WHERE name LIKE $1`, name+"-%")
	}
	want := func(what, name, n string) {
		t.Helper()
		if got := left(name); got != n {
			t.Errorf("%s: %s values, want %s", what, got, n)
		}
	}

	id, name := begin(b.alice)
	b.exec(`UPDATE sign_ins SET state = 'failed' WHERE id = $1`, id)
	want("failed", name, "0")
	id, name = begin(b.alice)
	b.exec(`DELETE FROM sign_ins WHERE id = $1`, id)
	want("cleaned", name, "0")

	// a key takes the values, and the sign-in goes
	id, name = begin(b.alice)
	key := uuid.NewString()
	b.exec(`INSERT INTO system_keys (id, org_id, account_id, system, name, values_name, state) VALUES ($1, $2, $3, 'tracker', 'Mine', $4, 'ok')`,
		key, tenant.DefaultOrg, b.alice, name)
	b.exec(`INSERT INTO key_sign_ins (key_id, org_id, values_name, client, resource, renews) VALUES ($1, $2, $3, $4, 'https://mcp.example.com', true)`,
		key, tenant.DefaultOrg, name, client)
	b.exec(`UPDATE sign_ins SET state = 'used' WHERE id = $1`, id)
	b.exec(`DELETE FROM sign_ins WHERE id = $1`, id)
	want("taken by a key", name, "2")
	if _, err := b.pool.Exec(b.ctx, `DELETE FROM oauth_clients WHERE id = $1`, client); err == nil {
		t.Error("a registration left while a key is renewed by it")
	}
	b.exec(`DELETE FROM system_keys WHERE id = $1`, key)
	want("the key is deleted", name, "0")
	if n := b.one(`SELECT count(*) FROM key_sign_ins`); n != "0" {
		t.Errorf("%s rows beside a key that is gone", n)
	}

	// a person leaves the organization in the middle of it
	_, name = begin(b.bob)
	b.exec(`DELETE FROM organization_members WHERE account_id = $1`, b.bob)
	want("the person left", name, "0")

	b.exec(`DELETE FROM sign_ins`)
	b.exec(`DELETE FROM oauth_clients WHERE id = $1`, client)
	want("the registration", "oac-"+client, "0")
}
