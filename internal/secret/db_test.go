package secret_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

var (
	keyA = bytes.Repeat([]byte{1}, 32)
	keyB = bytes.Repeat([]byte{2}, 32)
)

func values(t *testing.T, pool *pgxpool.Pool, key, old []byte) (*secret.Values, *secret.Store) {
	t.Helper()
	v, err := secret.NewValues(pool, key, old)
	if err != nil {
		t.Fatal(err)
	}
	st, err := secret.NewStore(secret.StoreConfig{Values: v, Masker: secret.NewSet(nil)})
	if err != nil {
		t.Fatal(err)
	}
	return v, st
}

func set(t *testing.T, pool *pgxpool.Pool, v *secret.Values, name, value string) {
	t.Helper()
	ctx := tenant.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := v.Set(ctx, tx, name, value, "pat"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Story 3.5: values under key A, the core gets key B with A as the old one: it reads both, a rekey
// leaves nothing under A, and then B alone reads everything. A lost key is the status error, the core
// goes on; a ciphertext moved to another name does not decrypt.
func TestDBValues(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	ref := func(n string) secret.Ref { r, _ := secret.ParseRef("db:" + n); return r }

	a, storeA := values(t, pool, keyA, nil)
	for i, n := range []string{"jira-token", "grafana-token", "wiki-token"} {
		set(t, pool, a, n, n+"-value-012345"+strings.Repeat("x", i))
	}
	if v, err := storeA.Value(ctx, ref("jira-token")); err != nil || v != "jira-token-value-012345" {
		t.Fatalf("read %q %v", v, err)
	}
	if _, err := storeA.Value(ctx, ref("nobody")); !errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("no row: %v", err)
	}
	var stored []byte
	_ = pool.QueryRow(ctx, `SELECT ciphertext FROM secret_values WHERE name = 'jira-token'`).Scan(&stored)
	if bytes.Contains(stored, []byte("jira-token-value")) {
		t.Fatal("the value is stored in the clear")
	}

	// the key is lost: a core with another key starts, the secret is an error, not "no value"
	_, lost := values(t, pool, keyB, nil)
	if _, err := lost.Value(ctx, ref("jira-token")); err == nil || errors.Is(err, secret.ErrNoValue) || !strings.Contains(err.Error(), "key the core does not have") {
		t.Fatalf("lost key: %v", err)
	}
	if st, _ := lost.Status(ref("jira-token")); st != secret.StatusError {
		t.Fatalf("lost key status %s", st)
	}
	if _, _, err := mustValues(t, pool, keyB, nil).Rekey(ctx); !errors.Is(err, secret.ErrNoOldKey) {
		t.Fatalf("rekey without the old key: %v", err)
	}

	// a ciphertext moved to another name: the name is associated data
	if _, err := pool.Exec(ctx, `UPDATE secret_values SET ciphertext = (SELECT ciphertext FROM secret_values WHERE name = 'jira-token'),
		nonce = (SELECT nonce FROM secret_values WHERE name = 'jira-token') WHERE name = 'wiki-token'`); err != nil {
		t.Fatal(err)
	}
	if _, err := storeA.Fresh(ctx, ref("wiki-token")); err == nil || !strings.Contains(err.Error(), "cannot be decrypted") {
		t.Fatalf("moved ciphertext: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM secret_values WHERE name = 'wiki-token'`); err != nil {
		t.Fatal(err)
	}

	// key B with A as the old one: both read, a rekey moves everything to B
	b, storeB := values(t, pool, keyB, keyA)
	set(t, pool, b, "new-token", "new-token-value-0123")
	if v, err := storeB.Value(ctx, ref("grafana-token")); err != nil || v != "grafana-token-value-012345x" {
		t.Fatalf("old key reads: %q %v", v, err)
	}
	n, left, err := b.Rekey(ctx)
	if err != nil || n != 2 || left != 0 {
		t.Fatalf("rekey %d %d %v", n, left, err)
	}
	var ids []string
	rows, _ := pool.Query(ctx, `SELECT DISTINCT key_id FROM secret_values`)
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 1 || ids[0] != secret.KeyID(keyB) {
		t.Fatalf("key ids after rekey %v", ids)
	}
	_, onlyB := values(t, pool, keyB, nil)
	for _, n := range []string{"jira-token", "grafana-token", "new-token"} {
		if _, err := onlyB.Value(ctx, ref(n)); err != nil {
			t.Fatalf("%s after rekey: %v", n, err)
		}
	}

	// no master key: the backend is off, the core starts, a db secret is an error
	v, err := secret.NewValues(pool, nil, nil)
	if v != nil || err != nil {
		t.Fatalf("no key: %v %v", v, err)
	}
	off, _ := secret.NewStore(secret.StoreConfig{})
	if off.On(secret.BackendDB) {
		t.Fatal("db is on without a key")
	}
	if _, err := off.Value(ctx, ref("jira-token")); err == nil || errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("db without a key: %v", err)
	}
}

func mustValues(t *testing.T, pool *pgxpool.Pool, key, old []byte) *secret.Values {
	t.Helper()
	v, err := secret.NewValues(pool, key, old)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
