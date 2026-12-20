package audit_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"time"
)

func write(t *testing.T, ctx context.Context, pool *pgxpool.Pool, e audit.Entry) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
}

// A row is never changed or removed, by the role of the core or by the owner; a change rolled back
// leaves no row; an action outside the list is refused (FR-032, FR-033).
func TestAppendOnly(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	ctx := tenant.Background()
	write(t, ctx, app, audit.System("charter").Entry(audit.Switch, "a", map[string]any{"state": "off"}))
	for _, pool := range []*pgxpool.Pool{app, owner} {
		for _, sql := range []string{`UPDATE audit_log SET target = 'b'`, `DELETE FROM audit_log`, `TRUNCATE audit_log`} {
			if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append only") && !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("%s: %v", sql, err)
			}
		}
	}

	// rolled back: no row
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Write(ctx, tx, audit.System("charter").Entry(audit.Switch, "rolled-back", nil)); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after a rollback: %d %v", n, err)
	}

	err = pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, audit.System("charter").Entry("made.up", "", nil))
	})
	if err == nil {
		t.Fatal("an action outside the list was written")
	}
}

// An organization reads and adds only its own rows; a row of the installation is written and read
// over every organization only.
func TestRowsOfAnOrganization(t *testing.T) {
	app, _ := testdb.NewOwned(t)
	ctx := tenant.Background()
	beta := uuid.New()
	if _, err := app.Exec(tenant.System(ctx, tenant.Installation), `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	inBeta := tenant.With(ctx, beta)
	inDefault := tenant.With(ctx, tenant.DefaultOrg)
	write(t, inBeta, app, audit.System("charter").Entry(audit.Switch, "beta-agent", nil))
	write(t, inDefault, app, audit.System("charter").Entry(audit.Switch, "default-agent", nil))
	// a row of another organization or of the installation is not written from an organization
	for _, e := range []audit.Entry{audit.System("charter").Entry(audit.Switch, "x", nil).In(beta),
		audit.System("charter").Entry(audit.AuthLogin, "", nil).OfInstallation()} {
		if err := pgx.BeginFunc(inDefault, app, func(tx pgx.Tx) error { return audit.Write(inDefault, tx, e) }); err == nil {
			t.Errorf("written from the default organization: %+v", e)
		}
	}
	sys := tenant.System(ctx, tenant.Installation)
	write(t, sys, app, audit.System("charter").Entry(audit.AuthLogin, "", nil).OfInstallation())

	var targets []string
	rows, _ := app.Query(inBeta, `SELECT target FROM audit_log`)
	targets, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if len(targets) != 1 || targets[0] != "beta-agent" {
		t.Fatalf("beta reads %v", targets)
	}
	var n int
	if err := app.QueryRow(sys, `SELECT count(*) FROM audit_log WHERE org_id IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows of the installation: %d %v", n, err)
	}
}

// An export hands out a row only once every transaction older than it ended: a row that commits after
// a cursor was handed out never lands before it (FR-035).
func TestExportHasNoGaps(t *testing.T) {
	app, _ := testdb.NewOwned(t)
	ctx := tenant.With(tenant.Background(), tenant.DefaultOrg)
	f := audit.Filter{Org: tenant.DefaultOrg}
	write(t, ctx, app, audit.System("charter").Entry(audit.Switch, "first", nil))

	// a transaction that began writing first commits last
	slow, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	if err := audit.Write(ctx, slow, audit.System("charter").Entry(audit.Switch, "slow", nil)); err != nil {
		t.Fatal(err)
	}
	write(t, ctx, app, audit.System("charter").Entry(audit.Switch, "fast", nil))

	// a transaction of another database of the server holds the horizon back as well: the export
	// waits for it, and never hands out a row past one still running
	until := func(after string, n int) []audit.Row {
		t.Helper()
		var got []audit.Row
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			var err error
			if got, err = audit.Export(ctx, app, f, after, 10); err != nil {
				t.Fatal(err)
			}
			if len(got) >= n {
				break
			}
		}
		return got
	}
	got := until("", 1)
	if len(got) != 1 || got[0].Target != "first" {
		t.Fatalf("while slow runs: %+v", got)
	}
	cursor := got[0].Cursor
	time.Sleep(100 * time.Millisecond)
	if again, err := audit.Export(ctx, app, f, cursor, 10); err != nil || len(again) != 0 {
		t.Fatalf("past slow while it runs: %+v %v", again, err)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got = until(cursor, 2)
	if len(got) != 2 || got[0].Target != "slow" || got[1].Target != "fast" {
		t.Fatalf("after slow: %+v", got)
	}
	if got, err := audit.Export(ctx, app, f, got[1].Cursor, 10); err != nil || len(got) != 0 {
		t.Fatalf("past the end: %+v %v", got, err)
	}
	if _, err := audit.Export(ctx, app, f, "x:1", 10); err != audit.ErrCursor {
		t.Fatalf("a bad cursor: %v", err)
	}
}

// The feed goes from the newest by pages; a name is read from the account, the operator stays
// unnamed in the log of an organization.
func TestFeed(t *testing.T) {
	app, _ := testdb.NewOwned(t)
	ctx := tenant.With(tenant.Background(), tenant.DefaultOrg)
	jane := testdb.Account(t, app, "https://idp.example", "sub-jane", "jane")
	ops := testdb.Account(t, app, "https://idp.example", "sub-ops", "ops")
	person := audit.Actor{Account: jane}
	for _, target := range []string{"a", "b", "c"} {
		write(t, ctx, app, person.Entry(audit.AgentSettings, target, nil))
	}
	write(t, ctx, app, audit.Actor{Account: ops, Kind: audit.KindOperator}.Entry(audit.OrganizationState, "default", nil))
	f := audit.Filter{Org: tenant.DefaultOrg}
	page, next, err := audit.Feed(ctx, app, f, "", 2)
	if err != nil || len(page) != 2 || next == "" || page[0].Action != string(audit.OrganizationState) || page[1].Target != "c" {
		t.Fatalf("first page: %+v %q %v", page, next, err)
	}
	if page[0].ActorAccount != nil || page[0].ActorName != "" || page[1].ActorName != "jane" {
		t.Fatalf("names: %+v", page)
	}
	page, next, err = audit.Feed(ctx, app, f, next, 2)
	if err != nil || len(page) != 2 || next != "" || page[0].Target != "b" || page[1].Target != "a" {
		t.Fatalf("second page: %+v %q %v", page, next, err)
	}
	f.Action, f.Actor = "agent.", jane.String()
	if page, _, err := audit.Feed(ctx, app, f, "", 10); err != nil || len(page) != 3 {
		t.Fatalf("by actor and a prefix of actions: %d %v", len(page), err)
	}
	// the operator reads itself by name in the log of the installation
	sys := tenant.System(tenant.Background(), tenant.Installation)
	if page, _, err := audit.Feed(sys, app, audit.Filter{}, "", 10); err != nil || len(page) != 1 || page[0].ActorName != "ops" {
		t.Fatalf("the log of the installation: %+v %v", page, err)
	}
}
