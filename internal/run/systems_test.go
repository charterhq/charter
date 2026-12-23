package run_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// A publication hands the connections of a draft over: the key and the agreement go on, a live connection the
// agent has stays, one taken back gives way, and what was agreed for the draft of an agent comes into force.
func TestHandSystems(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ctx := tenant.Background()
	owner := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	object, other := uuid.New(), uuid.New()
	add := func(agent, system, state string, obj *uuid.UUID, functions, draft string) string {
		t.Helper()
		var id string
		var d any
		if draft != "" {
			d = draft
		}
		if err := pool.QueryRow(ctx, `INSERT INTO system_connections (agent, object_id, system, owner_account, state, functions, draft, set_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $4) RETURNING id::text`, agent, obj, system, owner, state, functions, d).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if state != "revoked" {
			if _, err := pool.Exec(ctx, `INSERT INTO secret_values (name, key_id, nonce, ciphertext, set_by) VALUES ($1, 'k', '\x00', '\x00', 't')`, "sys-"+id+"-key"); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	fresh := add("draft-name", "tracker", "ok", &object, `{"get_issue":{"digest":"a"}}`, "")
	twice := add("draft-name", "wiki", "ok", &object, `{}`, "")
	own := add("sorter", "wiki", "ok", nil, `{"get_page":{"digest":"w"}}`, `{"object":"`+object.String()+`","functions":{"find":{"digest":"f"}},"schemas":{"find":{}}}`)
	again := add("draft-name", "chat", "ok", &object, `{}`, "")
	add("sorter", "chat", "revoked", nil, `{}`, "")
	foreign := add("sorter", "repo", "ok", nil, `{}`, `{"object":"`+other.String()+`","functions":{"push":{}},"schemas":{}}`)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return run.HandSystems(ctx, eng, tx, object, json.RawMessage(`{"agent":"sorter"}`))
	}); err != nil {
		t.Fatal(err)
	}
	row := func(id string) (agent, functions string, draft *string, object *uuid.UUID, ok bool) {
		err := pool.QueryRow(ctx, `SELECT agent, functions::text, draft::text, object_id FROM system_connections WHERE id = $1`, id).Scan(&agent, &functions, &draft, &object)
		return agent, functions, draft, object, err == nil
	}
	if a, f, _, o, ok := row(fresh); !ok || a != "sorter" || o != nil || f != `{"get_issue": {"digest": "a"}}` {
		t.Errorf("a connection of the draft: %s %s %v %v", a, f, o, ok)
	}
	if _, _, _, _, ok := row(twice); ok {
		t.Error("the agent has two connections to one system")
	}
	if a, f, d, _, ok := row(own); !ok || a != "sorter" || d != nil || f != `{"find": {"digest": "f"}, "get_page": {"digest": "w"}}` {
		t.Errorf("the agreement for the draft: %s %s %v", a, f, d)
	}
	if a, _, _, _, ok := row(again); !ok || a != "sorter" {
		t.Error("a connection taken back stands in the way of a new one")
	}
	if _, f, d, _, _ := row(foreign); d == nil || f != "{}" {
		t.Errorf("the agreement for another draft came into force: %s", f)
	}
	var keys int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM secret_values WHERE name LIKE 'sys-%'`).Scan(&keys); err != nil || keys != 4 {
		t.Errorf("%d keys, want 4: that of the dropped row goes with it (%v)", keys, err)
	}
}
