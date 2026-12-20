package account_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const idp = "https://idp.example"

func TestUpsert(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, idp, "sub-alice", "alice")
	if again := testdb.Account(t, pool, idp, "sub-alice", "alice"); again != alice {
		t.Fatal("a second login made a second account")
	}
	// a new username at the provider: the same account under the new name
	if renamed := testdb.Account(t, pool, idp, "sub-alice", "alice.w"); renamed != alice {
		t.Fatal("a renamed person got a new account")
	}
	var name string
	_ = pool.QueryRow(ctx, `SELECT username FROM accounts WHERE id = $1`, alice).Scan(&name)
	if name != "alice.w" {
		t.Fatalf("username %q", name)
	}
	// the same subject at another issuer is another person
	if other := testdb.Account(t, pool, "https://other.example", "sub-alice", "alice.w"); other == alice {
		t.Fatal("another issuer shares the account")
	}
	// a newcomer with the name of someone gone: the name leaves the old account of the issuer
	newcomer := testdb.Account(t, pool, idp, "sub-new", "alice.w")
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE issuer = $1 AND username = 'alice.w'`, idp).Scan(&n)
	_ = pool.QueryRow(ctx, `SELECT username FROM accounts WHERE id = $1`, alice).Scan(&name)
	if n != 1 || name != "" || newcomer == alice {
		t.Fatalf("accounts named alice.w: %d, the old one is %q", n, name)
	}
	// the core's own issuer is not a login
	tx, _ := pool.Begin(ctx)
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := account.Upsert(ctx, tx, account.ServiceIssuer, "x", "x", "", ""); err == nil {
		t.Fatal("a login took the service issuer")
	}
}

func TestPlatformRole(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	st := &account.Store{Pool: pool}
	svc := testdb.Service(t, pool)
	ops := testdb.Account(t, pool, idp, "sub-ops", "ops")
	bob := testdb.Account(t, pool, idp, "sub-bob", "bob")
	token := audit.Actor{Name: "admin", Account: svc}

	// the first role comes from a platform token
	if err := st.Grant(ctx, ops, token); err != nil {
		t.Fatal(err)
	}
	byOps := audit.Actor{Name: "ops", Account: ops}
	if err := st.Grant(ctx, ops, byOps); !errors.Is(err, account.ErrSelfGrant) {
		t.Fatalf("self grant: %v", err)
	}
	if err := st.Revoke(ctx, ops, byOps, ""); !errors.Is(err, account.ErrSelfRevoke) {
		t.Fatalf("self revoke: %v", err)
	}
	if err := st.Grant(ctx, svc, byOps); !errors.Is(err, account.ErrServiceAccount) {
		t.Fatalf("grant to the service account: %v", err)
	}
	if err := st.Grant(ctx, uuid.New(), byOps); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("grant to nobody: %v", err)
	}
	if err := st.Grant(ctx, bob, byOps); err != nil {
		t.Fatal(err)
	}
	var grantedBy uuid.UUID
	_ = pool.QueryRow(ctx, `SELECT granted_by FROM platform_roles WHERE account_id = $1`, ops).Scan(&grantedBy)
	if grantedBy != svc {
		t.Fatalf("the first role was granted by %s", grantedBy)
	}
	var audits int
	// the platform role is of the installation: its rows are read over every organization
	_ = pool.QueryRow(tenant.System(ctx, tenant.Installation), `SELECT count(*) FROM audit_log WHERE action = 'account.platform' AND actor_account = $1 AND org_id IS NULL`, ops).Scan(&audits)
	if audits != 1 {
		t.Fatalf("audit rows of ops: %d", audits)
	}

	// the list counts the agents each account owns
	testdb.Agent(t, pool, "svc-agent", uuid.Nil)
	testdb.Agent(t, pool, "bob-agent", bob)
	rows, err := st.List(ctx, "charter-platform")
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Agents != 1 || rows[1].Agents != 1 || rows[2].Agents != 0 {
		t.Fatalf("agents of accounts: %d %d %d", rows[0].Agents, rows[1].Agents, rows[2].Agents)
	}
	if len(rows) != 3 || !rows[0].Service || rows[0].IdleDays != nil || rows[1].Username != "bob" || rows[1].PlatformSource != "core" ||
		rows[1].IdleDays == nil || *rows[1].IdleDays != 0 {
		t.Fatalf("list: %+v", rows)
	}

	if err := st.Revoke(ctx, bob, byOps, "charter-platform"); err != nil {
		t.Fatal(err)
	}
	// a role from the group is taken away in the provider
	cookie := testdb.Session(t, pool, bob)
	_ = cookie
	if _, err := pool.Exec(ctx, `UPDATE sessions SET groups = '{charter-platform}' WHERE account_id = $1`, bob); err != nil {
		t.Fatal(err)
	}
	if err := st.Revoke(ctx, bob, byOps, "charter-platform"); !errors.Is(err, account.ErrGroupRole) {
		t.Fatalf("revoke a group role: %v", err)
	}
	rows, _ = st.List(ctx, "charter-platform")
	if rows[1].PlatformSource != "group" {
		t.Fatalf("bob: %+v", rows[1])
	}
}

// Roles named by username before accounts take the account at its first login, only when one
// account has the name; a renamed person does not take them over later.
func TestLazyMembers(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	testdb.Agent(t, pool, "a-demo", uuid.Nil)
	if _, err := pool.Exec(ctx, `
		INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES ('00000000-0000-0000-0000-0000000000a1', 'a-demo', '1', 's', 'd', '{}', now());
		INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		VALUES ('00000000-0000-0000-0000-0000000000b1', 'a-demo', 'c', 'k', '00000000-0000-0000-0000-0000000000a1', 'carol');
		INSERT INTO object_members (object_id, person, role, added_by) VALUES
		('00000000-0000-0000-0000-0000000000b1', 'carol', 'owner', 'carol'),
		('00000000-0000-0000-0000-0000000000b1', 'dave', 'member', 'carol')`); err != nil {
		t.Fatal(err)
	}
	carol := testdb.Account(t, pool, idp, "sub-carol", "carol")
	var bound *uuid.UUID
	_ = pool.QueryRow(ctx, `SELECT account_id FROM object_members WHERE person = 'carol'`).Scan(&bound)
	if bound == nil || *bound != carol {
		t.Fatalf("carol's role is bound to %v", bound)
	}
	// someone renamed to dave later does not take dave's row: only a new account binds
	testdb.Account(t, pool, idp, "sub-x", "x")
	testdb.Account(t, pool, idp, "sub-x", "dave")
	_ = pool.QueryRow(ctx, `SELECT account_id FROM object_members WHERE person = 'dave'`).Scan(&bound)
	if bound != nil {
		t.Fatalf("a renamed account took dave's role: %v", bound)
	}
}
