package access_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// TestObjectSeenIsObjectVisible: a list of objects filtered by ObjectSeen holds exactly the objects
// ObjectVisible lets in, for every kind of scope, and those are the ones the rules name.
func TestObjectSeenIsObjectVisible(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, "idp", "sub-alice", "alice")
	bob := testdb.Account(t, pool, "idp", "sub-bob", "bob")
	carol := testdb.Account(t, pool, "idp", "sub-carol", "carol")
	dave := testdb.Account(t, pool, "idp", "sub-dave", "dave")
	testdb.Agent(t, pool, "a-alice", alice)
	testdb.Agent(t, pool, "a-bob", bob)
	objs := map[string]uuid.UUID{}
	for _, o := range []struct{ name, agent string }{{"own", "a-alice"}, {"member", "a-bob"}, {"person-only", "a-bob"}, {"none", "a-bob"}} {
		objs[o.name] = uuid.New()
		if _, err := pool.Exec(ctx, `
			INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
			VALUES (gen_random_uuid(), $1, '1.0.0', 'x', 'd-' || $1, '{}', now()) ON CONFLICT DO NOTHING;`, o.agent); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
			SELECT $1, $2, 'c', $3, id, 'test' FROM agent_versions WHERE agent = $2`, objs[o.name], o.agent, o.name); err != nil {
			t.Fatal(err)
		}
	}
	// carol is a member of "member" by account; dave of "person-only" by name only, which gives nothing
	if _, err := pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES
		($1, 'carol', 'member', 'test', $2), ($3, 'dave', 'member', 'test', NULL)`,
		objs["member"], carol, objs["person-only"]); err != nil {
		t.Fatal(err)
	}
	scopes := []struct {
		name  string
		scope access.Scope
		want  []string
	}{
		{"platform", access.ForPlatform(uuid.Nil), []string{"member", "none", "own", "person-only"}},
		{"alice", access.ForAccount(alice), []string{"own"}},
		{"bob", access.ForAccount(bob), []string{"member", "none", "person-only"}},
		{"carol", access.ForAccount(carol), []string{"member"}},
		{"dave", access.ForAccount(dave), nil},
		{"service", access.ForService("svc"), nil},
		{"zero", access.Scope{}, nil},
	}
	for _, sc := range scopes {
		var visible []string
		for name, id := range objs {
			err := access.ObjectVisible(ctx, pool, sc.scope, id.String())
			switch {
			case err == nil:
				visible = append(visible, name)
			case !errors.Is(err, access.ErrNotFound):
				t.Fatalf("%s %s: %v", sc.name, name, err)
			}
		}
		var args []any
		arg := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}
		rows, err := pool.Query(ctx, `SELECT o.key FROM objects o WHERE `+access.ObjectSeen("o", arg, sc.scope)+` ORDER BY o.key`, args...)
		if err != nil {
			t.Fatal(err)
		}
		var listed []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			listed = append(listed, k)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(visible)
		if !slices.Equal(visible, sc.want) || !slices.Equal(listed, sc.want) {
			t.Errorf("%s: ObjectVisible %v, ObjectSeen %v, want %v", sc.name, visible, listed, sc.want)
		}
	}
	if err := access.ObjectVisible(ctx, pool, access.ForPlatform(uuid.Nil), "not-a-uuid"); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("not a uuid: %v", err)
	}
}
