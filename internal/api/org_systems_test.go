package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// ownTracker is another server that an organization adds under the name of the system of the file.
func (e systemEnv) ownTracker(t *testing.T, org uuid.UUID, keys string) (*testmcp.Server, uuid.UUID) {
	t.Helper()
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"list_projects", "get_issue", "whoami", "get_channel"}, Mutating: []string{"assign_issue", "wipe"}, Header: "X-Tracker-Token",
		Keys:    map[string]string{"anna": annaKey, "boris": borisKey},
		Answers: map[string]string{"list_projects": `[{"key":"OPS"}]`, "whoami": `{"login":"{key}"}`, "get_issue": `{"summary":"ours, seen by {key}"}`}})
	y := *e.live.Snapshot().Systems["tracker"]
	y.URL, y.Origin, y.Title, y.Addresses, y.AnyTool = srv.URL, srv.URL, "Our tracker", []string{}, true
	y.Auth.Headers = y.Auth.Headers[:1]
	return srv, e.addOwn(t, org, &y, keys)
}

func (e systemEnv) addOwn(t *testing.T, org uuid.UUID, y *integration.System, keys string) uuid.UUID {
	t.Helper()
	spec, _ := json.Marshal(y)
	var id uuid.UUID
	if err := e.pool.QueryRow(testdb.Ctx(t, org), `INSERT INTO org_systems (name, spec, keys, proof, added_by) VALUES ($1, $2, $3, 'list', $4) RETURNING id`, y.Name, spec, keys, e.alice).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	return id
}

func (e systemEnv) reread(t *testing.T) {
	t.Helper()
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE integrations_state SET generation = generation + 1`); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(tenant.Background()); err != nil {
		t.Fatal(err)
	}
}

// A system the organization added comes before one of the file with the name, takes no key entered for that one, and
// lives without a file. What is said of the other everywhere is not said of it.
func TestOrgSystem(t *testing.T) {
	e := newKeysEnv(t)
	srv, id := e.ownTracker(t, tenant.DefaultOrg, integration.KeysOne)

	// the key of alice was entered for the server of the file
	if who := e.goes("sorter"); who != "" || srv.Requests() != 0 {
		t.Fatalf("a key of another server went to the new one: %q, %d requests", who, srv.Requests())
	}
	if code, _ := e.call(t, "POST", "/v1/me/keys/"+e.key+"/check", "alice", nil); code == 200 || srv.Requests() != 0 {
		t.Fatalf("a check sent it: %d, %d requests", code, srv.Requests())
	}
	if code, v, raw := e.do(t, "PUT", "second/systems/tracker", "alice", map[string]any{"key": e.key}); code == 200 || srv.Requests() != 0 {
		t.Fatalf("a choice sent it: %d %+v %s", code, v, raw)
	}

	// a key of its own
	if code, v, raw := e.do(t, "PUT", "sorter/systems/tracker", "alice", map[string]any{"name": "Ours", "account": "other", "fields": map[string]string{"key": annaKey}}); code != 200 {
		t.Fatalf("enter: %d %+v %s", code, v, raw)
	}
	if got := e.one(t, `SELECT org_system || ' ' || server FROM system_keys WHERE name = 'Ours'`); got != id.String()+" "+srv.URL {
		t.Errorf("entered for %s", got)
	}
	e.agree(t, "sorter")
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "ours, seen by anna") {
		t.Fatalf("read: %s %v", out, err)
	}
	if code, raw := e.call(t, "GET", "/v1/me/keys", "alice", nil); code != 200 || !strings.Contains(raw, "Our tracker") {
		t.Errorf("the keys: %d %s", code, raw)
	}

	// it takes the key of one person until an administrator says otherwise
	bobs := map[string]any{"system": "tracker", "fields": map[string]string{"key": borisKey}}
	if code, raw := e.call(t, "POST", "/v1/me/keys", "bob", bobs); code != http.StatusConflict || !strings.Contains(raw, "one_owner") {
		t.Errorf("a second person: %d %s", code, raw)
	}
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET keys = 'each', rev = rev + 1`); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	if code, raw := e.call(t, "POST", "/v1/me/keys", "bob", bobs); code != http.StatusOK && code != http.StatusCreated {
		t.Errorf("each with their own: %d %s", code, raw)
	}

	// what the server showed first is known; what comes later is new, whatever the system of the file knows
	if _, err := e.pool.Exec(tenant.Background(), `INSERT INTO system_known (system, functions) VALUES ('tracker', '{later}')`); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	y := e.live.Snapshot().Named(tenant.DefaultOrg, "tracker")
	now, err := integration.SwitchesNow(tenant.Background(), e.pool, "tracker", e.alice)
	if err != nil {
		t.Fatal(err)
	}
	for where, w := range map[string]integration.Switches{"snapshot": e.live.Snapshot().SwitchesOf("tracker", tenant.DefaultOrg, e.alice.String()), "base": now} {
		if w.Off(y, "wipe", "change") != "" || w.Off(y, "later", "change") != integration.OffNew {
			t.Errorf("%s: wipe %q, later %q", where, w.Off(y, "wipe", "change"), w.Off(y, "later", "change"))
		}
	}

	// a stop everywhere is of the system of the file, one of the organization stops this one
	if code, raw := e.call(t, "POST", "/v1/systems/tracker/stop", "cli-token", map[string]any{"reason": "x", "everywhere": true}); code != http.StatusNoContent {
		t.Fatalf("stop everywhere: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("stopped with the system of the file: %s %v", out, err)
	}
	systems, err := integration.SystemsOf(tenant.Background(), e.pool)
	if err != nil || len(systems) != 1 || systems[0].Title != "Our tracker" || systems[0].Stopped != nil || systems[0].Added.AddedBy != "alice" {
		t.Fatalf("the systems: %+v %v", systems, err)
	}
	if code, raw := e.call(t, "POST", "/v1/systems/tracker/stop", "cli-token", map[string]any{"reason": "ours"}); code != http.StatusNoContent {
		t.Fatalf("stop: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err == nil {
		t.Errorf("a stopped system answered: %s", out)
	}
	if code, raw := e.call(t, "POST", "/v1/systems/tracker/resume", "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("resume: %d %s", code, raw)
	}

	// no system of the file is left
	if _, err := e.pool.Exec(tenant.Background(), `DELETE FROM integration_systems`); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "ours") {
		t.Errorf("without a file: %s %v", out, err)
	}

	// removed: the key goes with it, its value too
	if _, err := e.pool.Exec(tenant.Background(), `DELETE FROM org_systems`); err != nil {
		t.Fatal(err)
	}
	if n := e.one(t, `SELECT count(*)::text FROM system_keys WHERE org_system IS NOT NULL`) + e.one(t, `SELECT count(*)::text FROM secret_values`); n != "01" {
		t.Errorf("keys and values left: %s", n)
	}
}

// Two organizations have a system by one name: neither the keys nor the stops of one are seen in the other.
func TestOrgSystemsApart(t *testing.T) {
	e := newKeysEnv(t)
	other := uuid.New()
	sys := tenant.System(tenant.Background(), tenant.Installation)
	if _, err := e.pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Other', 'other')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(sys, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'admin')`, other, e.bob); err != nil {
		t.Fatal(err)
	}
	e.ownTracker(t, other, integration.KeysOne)
	snap := e.live.Snapshot()
	if snap.Named(tenant.DefaultOrg, "tracker").OfOrg() || !snap.Named(other, "tracker").OfOrg() {
		t.Fatal("the system of one organization is seen in the other")
	}
	e.both(t, "beside another organization", "anna", "anna")
	// the key of alice at the system of the file is nobody's at that of the other organization
	taken, err := e.systems.Taken(testdb.Ctx(t, other), snap.Named(other, "tracker"), e.bob)
	if err != nil || taken {
		t.Errorf("taken by a key of another organization: %v %v", taken, err)
	}
	here, err := integration.SystemsOf(testdb.Ctx(t, other), e.pool)
	if err != nil || len(here) != 1 || !here[0].OfOrg() {
		t.Errorf("there: %+v %v", here, err)
	}
	if err := pgx.BeginFunc(tenant.Background(), e.pool, func(tx pgx.Tx) error {
		y, err := integration.SystemNow(tenant.Background(), tx, "tracker", false)
		if err != nil || y == nil || y.OfOrg() {
			t.Errorf("here: %+v %v", y, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(testdb.Ctx(t, other), e.pool, func(tx pgx.Tx) error {
		y, err := integration.SystemNow(testdb.Ctx(t, other), tx, "tracker", false)
		if err != nil || y == nil || !y.OfOrg() {
			t.Errorf("there: %+v %v", y, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The system is removed and another added under its name while a key is proved: the key is kept for neither.
func TestOrgSystemReplacedMeanwhile(t *testing.T) {
	e := newKeysEnv(t)
	_, id := e.ownTracker(t, tenant.DefaultOrg, integration.KeysOne)
	dial := e.systems.Dial
	e.systems.Dial = func(y *integration.System, address string, h map[string]string) (tools.Backend, error) {
		if _, err := e.pool.Exec(tenant.Background(), `WITH gone AS (DELETE FROM org_systems WHERE id = $1 RETURNING name, spec, proof)
			INSERT INTO org_systems (name, spec, proof) SELECT name || '-2', spec, proof FROM gone`, id); err != nil {
			t.Error(err)
		}
		if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET name = 'tracker'`); err != nil {
			t.Error(err)
		}
		return dial(y, address, h)
	}
	code, raw := e.call(t, "POST", "/v1/me/keys", "alice", map[string]any{"system": "tracker", "name": "Late", "fields": map[string]string{"key": annaKey}})
	if code != http.StatusConflict || !strings.Contains(raw, "stale") || e.one(t, `SELECT count(*)::text FROM system_keys WHERE name = 'Late'`) != "0" {
		t.Errorf("%d %s", code, raw)
	}
}
