package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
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
	if err := e.pool.QueryRow(testdb.Ctx(t, org), `INSERT INTO org_systems (name, spec, keys, proof, added_by, private_at) VALUES ($1, $2, $3, 'list', $4, now()) RETURNING id`, y.Name, spec, keys, e.alice).Scan(&id); err != nil {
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
			INSERT INTO org_systems (name, spec, proof, private_at) SELECT name || '-2', spec, proof, now() FROM gone`, id); err != nil {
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

// adding is a stand with an administrator, alice, and no file.
func newAddingEnv(t *testing.T) systemEnv {
	t.Helper()
	e := newKeysEnv(t).systemEnv
	for _, sql := range []string{`DELETE FROM system_connections`, `DELETE FROM system_keys`, `DELETE FROM integration_systems`,
		`UPDATE organization_members SET role = 'admin' WHERE account_id = '` + e.alice.String() + `'`} {
		if _, err := e.pool.Exec(tenant.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	e.reread(t)
	return e
}

func form(url string, more map[string]any) map[string]any {
	f := map[string]any{"title": "Holidays", "url": url, "auth": map[string]any{"type": "header"}, "values": map[string]string{"key": annaKey}, "allow_private": true}
	for k, v := range more {
		f[k] = v
	}
	return f
}

type checkedView struct {
	Reads, Changes      int
	Proof, Digest, Name string
	Code                string
	MayAllow            bool `json:"may_allow"`
	Origin, Why, Free   string
	Tools               []struct {
		Name, Effect string
		Checks       bool
	}
}

func (e systemEnv) ask(t *testing.T, method, path, who string, body any) (int, checkedView, string) {
	t.Helper()
	code, raw := rawCall(t, e.env, method, "/v1/organization/systems"+path, who, body)
	if strings.Contains(raw, "MARK") {
		t.Fatalf("%s %s shows the key: %s", method, path, raw)
	}
	var v checkedView
	_ = json.Unmarshal([]byte(raw), &v)
	return code, v, raw
}

// An administrator adds a server by its address: it is checked, kept with their key, used by an agent, opened to the
// others, and removed with everything of it.
func TestAddSystem(t *testing.T) {
	e := newAddingEnv(t)
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"assign_issue"}, Keys: map[string]string{"anna": annaKey, "boris": borisKey},
		Schemas: map[string]map[string]any{"get_issue": {"type": "object", "properties": map[string]any{"issue_key": map[string]any{"type": "string"}}, "required": []any{"issue_key"}}},
		Answers: map[string]string{"get_issue": `{"summary":"seen by {key}"}`}})

	// a private address waits for a word, and nothing goes there before it
	code, v, raw := e.ask(t, "POST", "/check", "alice", form(srv.URL, map[string]any{"allow_private": false}))
	if code != 403 || v.Code != "address_private" || !v.MayAllow || v.Origin != srv.URL || srv.Requests() != 0 {
		t.Fatalf("before a word: %d %s, %d requests", code, raw, srv.Requests())
	}
	code, v, raw = e.ask(t, "POST", "/check", "alice", form(srv.URL, map[string]any{"name": "tracker"}))
	if code != 200 || v.Reads != 1 || v.Changes != 1 || v.Proof != integration.ProofList || v.Name != "tracker" {
		t.Fatalf("check: %d %s", code, raw)
	}
	if n := e.one(t, `SELECT ((SELECT count(*) FROM org_systems) + (SELECT count(*) FROM system_keys) + (SELECT count(*) FROM secret_values))::text`); n != "0" {
		t.Errorf("a check kept something: %s", n)
	}
	if code, _, _ := e.ask(t, "POST", "/check", "bob", form(srv.URL, nil)); code != 403 {
		t.Errorf("a member checks: %d", code)
	}
	if code, v, _ := e.ask(t, "POST", "", "alice", form(srv.URL, map[string]any{"name": "tracker", "digest": "sha256:x"})); code != 409 || v.Code != "changed" {
		t.Errorf("another digest: %d %+v", code, v)
	}
	code, _, raw = e.ask(t, "POST", "", "alice", form(srv.URL, map[string]any{"name": "tracker", "digest": v.Digest}))
	if code != 201 || !strings.Contains(raw, `"keys_asked":false`) || !strings.Contains(raw, `"key_count":1`) || !strings.Contains(raw, `"private":true`) {
		t.Fatalf("add: %d %s", code, raw)
	}

	// the key of the administrator serves an agent of theirs
	key := e.one(t, `SELECT id::text FROM system_keys`)
	if code, v, raw := e.do(t, "PUT", "sorter/systems/tracker", "alice", map[string]any{"key": key}); code != 200 || !strings.Contains(raw, `"added_by":"alice"`) || !strings.Contains(raw, srv.URL) {
		t.Fatalf("connect: %d %+v %s", code, v, raw)
	}
	_, x, _ := e.do(t, "GET", "sorter/systems/tracker", "alice", nil)
	if code, x, raw := e.do(t, "POST", "sorter/systems/tracker/consent", "alice", map[string]any{"digest": x.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}}}); code != 200 || x.of("get_issue") != "ok:" {
		t.Fatalf("agree: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "seen by anna") {
		t.Fatalf("read: %s %v", out, err)
	}
	if code, _, raw := e.do(t, "POST", "sorter/systems/tracker/consent", "alice", map[string]any{"digest": x.Digest, "functions": map[string]any{"assign_issue": map[string]any{"mode": "auto"}}}); code == 200 {
		t.Errorf("a change by itself: %d %s", code, raw)
	}

	// the name is taken, and a free one is offered
	if code, v, raw := e.ask(t, "POST", "", "alice", form(srv.URL, map[string]any{"name": "tracker", "digest": v.Digest})); code != 409 || v.Code != "name_taken" || v.Free != "tracker-2" {
		t.Errorf("the name again: %d %s", code, raw)
	}

	// the others
	bobs := map[string]any{"system": "tracker", "fields": map[string]string{"key": borisKey}}
	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys", "bob", bobs); code != 409 || !strings.Contains(raw, "one_owner") {
		t.Errorf("bob before: %d %s", code, raw)
	}
	if code, _, raw := e.ask(t, "PATCH", "/tracker", "alice", map[string]any{"keys": "each", "title": "Our holidays"}); code != 200 || !strings.Contains(raw, `"keys_asked":true`) || !strings.Contains(raw, "Our holidays") {
		t.Fatalf("open: %d %s", code, raw)
	}
	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys", "bob", bobs); code >= 300 {
		t.Errorf("bob after: %d %s", code, raw)
	}
	if code, v, raw := e.ask(t, "PATCH", "/tracker", "alice", map[string]any{"keys": "one"}); code != 409 || v.Code != "several_owners" {
		t.Errorf("closed with two keys: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("other words stopped the agent: %s %v", out, err)
	}

	// removed with everything
	if code, _, raw := e.ask(t, "DELETE", "/tracker", "alice", nil); code != 204 {
		t.Fatalf("remove: %d %s", code, raw)
	}
	if n := e.one(t, `SELECT ((SELECT count(*) FROM org_systems) + (SELECT count(*) FROM system_keys) + (SELECT count(*) FROM secret_values) + (SELECT count(*) FROM system_connections WHERE state <> 'revoked'))::text`); n != "0" {
		t.Errorf("left: %s", n)
	}
	if out, err := e.read("sorter", e.alice); err == nil {
		t.Errorf("a removed system answered: %s", out)
	}
	if got := e.one(t, `SELECT string_agg(action || ' ' || coalesce(details ->> 'server', details ->> 'keys'), ', ' ORDER BY at, id) FROM audit_log WHERE action IN ('system.added', 'system.edited', 'system.removed')`); got != "system.added "+srv.URL+", system.edited each, system.removed "+srv.URL {
		t.Errorf("the audit: %s", got)
	}
	if code, v, raw := e.ask(t, "POST", "/check", "alice", form(srv.URL, map[string]any{"name": "tracker"})); code != 200 || v.Name != "tracker" {
		t.Errorf("the name is not free: %d %s", code, raw)
	}
}

// A key is of any length the core takes, and the path of the address is for administrators: some servers have a secret there.
func TestShortKeyAndPath(t *testing.T) {
	e := newAddingEnv(t)
	for _, k := range []string{"12345678", "12345678901234", "123456789012345", strings.Repeat("k", 300)} {
		srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": k}})
		if code, v, raw := e.ask(t, "POST", "/check", "alice", form(srv.URL, map[string]any{"values": map[string]string{"key": k}})); code != 200 || v.Proof != integration.ProofList {
			t.Errorf("a key of %d: %d %s", len(k), code, raw)
		}
	}
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": annaKey}})
	url := srv.URL + "/s/path-secret/mcp"
	_, v, _ := e.ask(t, "POST", "/check", "alice", form(url, nil))
	if code, _, raw := e.ask(t, "POST", "", "alice", form(url, map[string]any{"name": "tracker", "digest": v.Digest})); code != 201 {
		t.Fatalf("add: %d %s", code, raw)
	}
	for who, sees := range map[string]bool{"alice": true, "bob": false} {
		if _, raw := rawCall(t, e.env, "GET", "/v1/systems", who, nil); strings.Contains(raw, "path-secret") != sees || !strings.Contains(raw, srv.URL) {
			t.Errorf("%s sees: %s", who, raw)
		}
	}
	if _, _, raw := e.do(t, "GET", "sorter/systems/tracker", "alice", nil); strings.Contains(raw, "path-secret") || !strings.Contains(raw, srv.URL) {
		t.Errorf("the connection: %s", raw)
	}
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE details::text LIKE '%path-secret%'`); n != "0" {
		t.Errorf("%s records of audit have the path", n)
	}
}

// What a server says of keys: nothing, or only by a function; and a server that is slow or full has said nothing.
func TestCheckTellsKeys(t *testing.T) {
	e := newAddingEnv(t)
	open := testmcp.Start(t, testmcp.Config{Read: []string{"whoami", "get_issue"}, Schemas: map[string]map[string]any{"get_issue": {"type": "object", "required": []any{"id"}, "properties": map[string]any{"id": map[string]any{"type": "string"}}}}})
	code, v, raw := e.ask(t, "POST", "/check", "alice", form(open.URL, nil))
	if code != 200 || v.Proof != integration.ProofNone {
		t.Fatalf("a server that looks at no key: %d %s", code, raw)
	}
	add := form(open.URL, map[string]any{"name": "open", "digest": v.Digest, "keys": "each"})
	if code, v, _ := e.ask(t, "POST", "", "alice", add); code != 422 || v.Code != "not_proved" {
		t.Errorf("opened to everybody: %d %+v", code, v)
	}
	add["keys"] = "one"
	if code, _, raw := e.ask(t, "POST", "", "alice", add); code != 201 {
		t.Fatalf("add: %d %s", code, raw)
	}
	if code, v, _ := e.ask(t, "PATCH", "/open", "alice", map[string]any{"keys": "each"}); code != 422 || v.Code != "not_proved" {
		t.Errorf("opened later: %d %+v", code, v)
	}
	if _, raw := rawCall(t, e.env, "GET", "/v1/me/keys", "alice", nil); !strings.Contains(raw, `"unproved":true`) {
		t.Errorf("the key is not marked: %s", raw)
	}
	for fn, want := range map[string]string{"get_issue": "invalid", "nothing": "invalid"} {
		if code, v, _ := e.ask(t, "POST", "/check", "alice", form(open.URL, map[string]any{"check_function": fn})); code != 422 || v.Code != want {
			t.Errorf("check by %s: %d %+v", fn, code, v)
		}
	}
	if code, v, raw := e.ask(t, "POST", "/check", "alice", form(open.URL, map[string]any{"check_function": "whoami"})); code != 200 || v.Proof != integration.ProofNone {
		t.Errorf("a function that tells nothing: %d %s", code, raw)
	}

	// the list is for anybody, a function looks at the key; a wrong key gets one of these answers there
	for name, tc := range map[string]struct {
		wrong http.HandlerFunc
		code  int
		proof string
	}{
		"refuses":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, 200, integration.ProofFunction},
		"no right": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }, 200, integration.ProofFunction},
		"busy":     {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }, 502, ""},
		"broken":   {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, 502, ""},
	} {
		inner := testmcp.New(testmcp.Config{Read: []string{"whoami"}})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			if bytes.Contains(b, []byte(`"tools/call"`)) && r.Header.Get("Authorization") != "Bearer "+annaKey {
				tc.wrong(w, r)
				return
			}
			inner.ServeHTTP(w, r)
		}))
		code, v, raw := e.ask(t, "POST", "/check", "alice", form(ts.URL, map[string]any{"check_function": "whoami"}))
		if code != tc.code || v.Proof != tc.proof {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		ts.Close()
	}
}

// What is wrong with an address or a server is said apart, and nothing of the key.
func TestCheckRefusals(t *testing.T) {
	e := newAddingEnv(t)
	status := func(code int, header, value, body string) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if header != "" {
				w.Header().Set(header, value)
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	many := make([]string, integration.MaxShown+1)
	for i := range many {
		many[i] = fmt.Sprint("f", i)
	}
	for name, tc := range map[string]struct {
		body map[string]any
		code int
		want string
	}{
		"a wrong key":    {form(status(401, "", "", ""), nil), 422, "not_accepted"},
		"sign in":        {form(status(401, "WWW-Authenticate", `Bearer resource_metadata="https://x.example.com/r"`, ""), nil), 422, "sign_in_needed"},
		"a redirect":     {form(status(302, "Location", "https://elsewhere.example.com", ""), nil), 422, "redirected"},
		"a page":         {form(status(200, "Content-Type", "text/html", "<html>"), nil), 422, "not_mcp"},
		"down":           {form("http://127.0.0.1:1", nil), 502, "server_unreachable"},
		"metadata":       {form("http://169.254.169.254/mcp", nil), 422, "address_closed"},
		"metadata first": {form("http://169.254.169.254/mcp", map[string]any{"allow_private": false}), 422, "address_closed"},
		"plain":          {form("http://mcp.example.com/mcp", map[string]any{"allow_private": false}), 403, "address_private"},
		"a key in it":    {form("https://mcp.example.com/mcp?key=1", nil), 422, "invalid"},
		"a user in it":   {form("https://u:p@mcp.example.com/mcp", nil), 422, "invalid"},
		"a cookie":       {form("https://mcp.example.com", map[string]any{"auth": map[string]any{"type": "header", "header": "Cookie"}}), 422, "invalid"},
		"no title":       {form("https://mcp.example.com", map[string]any{"title": " "}), 422, "invalid"},
		"no key":         {form("https://mcp.example.com", map[string]any{"values": map[string]string{}}), 422, "fields"},
		"nothing":        {form(testmcp.Start(t, testmcp.Config{}).URL, nil), 422, "no_tools"},
		"too many":       {form(testmcp.Start(t, testmcp.Config{Read: many}).URL, nil), 422, "too_many_tools"},
		"another way in": {form("https://mcp.example.com", map[string]any{"auth": map[string]any{"type": "oauth"}}), 422, "invalid"},
	} {
		if code, v, raw := e.ask(t, "POST", "/check", "alice", tc.body); code != tc.code || v.Code != tc.want {
			t.Errorf("%s: %d %s, want %d %s", name, code, raw, tc.code, tc.want)
		}
	}
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE action = 'key.rejected'`); n != "1" {
		t.Errorf("rejected keys in the audit: %s", n)
	}
}

// Who may let Charter into a private network: an administrator of the only organization, who runs the installation, or
// nobody, as the installation says; what was let before is closed with it.
func TestWhoAllowsPrivate(t *testing.T) {
	e := newAddingEnv(t)
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": annaKey}})
	try := func(when string, want int, may bool) {
		t.Helper()
		if code, _, raw := e.ask(t, "POST", "/check", "alice", form(srv.URL, nil)); code != want {
			t.Errorf("%s: %d %s", when, code, raw)
		}
		if _, raw := rawCall(t, e.env, "GET", "/v1/organization", "alice", nil); !strings.Contains(raw, fmt.Sprintf(`"may_allow_private":%v`, may)) || !strings.Contains(raw, `"alone":false`) || !strings.Contains(raw, `"administrators":["alice"]`) {
			t.Errorf("%s: %s", when, raw)
		}
	}
	try("the only organization", 200, true)
	e.systems.PrivateAddresses = accesses.PrivateByOperator
	try("operator", 403, false)
	e.systems.PrivateAddresses = accesses.PrivateOff
	try("off", 403, false)
	e.systems.PrivateAddresses = ""
	if _, err := e.pool.Exec(tenant.System(tenant.Background(), tenant.Installation), `INSERT INTO organizations (name, slug) VALUES ('Other', 'other')`); err != nil {
		t.Fatal(err)
	}
	try("several organizations", 403, false)
	y := &integration.System{Name: "x", Owner: integration.OwnerOrg, URL: srv.URL, Added: &integration.OrgSystem{Private: true}}
	if _, err := accesses.ServerClient(y, accesses.PrivateOff); err == nil {
		t.Error("let before, and still open")
	}
}

func noKeyForm(url string, more map[string]any) map[string]any {
	f := form(url, map[string]any{"auth": map[string]any{"type": "none"}})
	delete(f, "values")
	for k, v := range more {
		f[k] = v
	}
	return f
}

// A server without a key: everybody connects their agents, nobody enters anything, and no key is written.
func TestKeylessSystem(t *testing.T) {
	e := newAddingEnv(t)
	issue := map[string]any{"type": "object", "properties": map[string]any{"issue_key": map[string]any{"type": "string"}}}
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"assign_issue"}, Schemas: map[string]map[string]any{"get_issue": issue, "assign_issue": issue},
		Answers: map[string]string{"get_issue": `{"summary":"open to all"}`}})
	keyed := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": annaKey}})
	for name, tc := range map[string]struct {
		body map[string]any
		want string
	}{
		"a server that asks for a key": {noKeyForm(keyed.URL, nil), "key_needed"},
		"a key all the same":           {noKeyForm(srv.URL, map[string]any{"values": map[string]string{"key": annaKey}}), "fields"},
		"a function to check":          {noKeyForm(srv.URL, map[string]any{"check_function": "get_issue"}), "invalid"},
		"no functions":                 {noKeyForm(testmcp.Start(t, testmcp.Config{}).URL, nil), "no_tools"},
	} {
		if code, v, raw := e.ask(t, "POST", "/check", "alice", tc.body); code != 422 || v.Code != tc.want {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
	code, v, raw := e.ask(t, "POST", "/check", "alice", noKeyForm(srv.URL, map[string]any{"name": "tracker"}))
	if code != 200 || !strings.Contains(raw, `"keyless":true`) || v.Reads != 1 || v.Changes != 1 {
		t.Fatalf("check: %d %s", code, raw)
	}
	add := noKeyForm(srv.URL, map[string]any{"name": "tracker", "digest": v.Digest, "keys": "one"})
	if code, v, raw := e.ask(t, "POST", "", "alice", add); code != 422 || v.Code != "keyless" {
		t.Errorf("whose keys: %d %s", code, raw)
	}
	delete(add, "keys")
	if code, _, raw := e.ask(t, "POST", "", "alice", add); code != 201 || !strings.Contains(raw, `"key_count":0`) || strings.Contains(raw, `"proof"`) || strings.Contains(raw, `"keys":`) {
		t.Fatalf("add: %d %s", code, raw)
	}
	if code, v, _ := e.ask(t, "PATCH", "/tracker", "alice", map[string]any{"keys": "each"}); code != 422 || v.Code != "keyless" {
		t.Errorf("open to others what is open: %d %+v", code, v)
	}
	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys", "bob", map[string]any{"system": "tracker", "fields": map[string]string{}}); code != 422 || !strings.Contains(raw, "keyless") {
		t.Errorf("a key for it: %d %s", code, raw)
	}

	// two people, each with an agent of theirs
	for _, c := range []struct {
		agent, who string
		owner      uuid.UUID
	}{{"sorter", "alice", e.alice}, {"helper", "bob", e.bob}} {
		at := c.agent + "/systems/tracker"
		if code, raw := rawCall(t, e.env, "GET", "/v1/systems", c.who, nil); code != 200 || !strings.Contains(raw, `"keyless":true`) || strings.Contains(raw, `"taken"`) {
			t.Errorf("the list of %s: %d %s", c.who, code, raw)
		}
		if code, x, _ := e.do(t, "PUT", at, c.who, key(annaKey)); code != 422 || x.Code != "keyless" {
			t.Errorf("%s connects with a key: %d %+v", c.who, code, x)
		}
		if _, err := e.read(c.agent, c.owner); err == nil {
			t.Errorf("%s reads before a word", c.agent)
		}
		code, x, raw := e.do(t, "PUT", at, c.who, map[string]any{})
		if code != 200 || x.State != "ok" || x.of("get_issue") != "needs_consent:" || !strings.Contains(raw, `"keyless":true`) || strings.Contains(raw, `"unproved"`) {
			t.Fatalf("connect %s: %d %s", c.agent, code, raw)
		}
		if _, err := e.read(c.agent, c.owner); err == nil {
			t.Errorf("%s reads before the agreement", c.agent)
		}
		if code, x, raw := e.do(t, "POST", at+"/consent", c.who, map[string]any{"digest": x.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}}}); code != 200 || x.of("get_issue") != "ok:" {
			t.Fatalf("agree %s: %d %s", c.agent, code, raw)
		}
		if out, err := e.read(c.agent, c.owner); err != nil || !strings.Contains(out, "open to all") {
			t.Fatalf("%s reads: %s %v", c.agent, out, err)
		}
	}
	if n := e.one(t, `SELECT ((SELECT count(*) FROM system_keys) + (SELECT count(*) FROM secret_values))::text`); n != "0" {
		t.Errorf("%s keys are kept", n)
	}

	// the server begins to ask for a key: the agent stops, and goes on by the same word once it does not
	const at = "sorter/systems/tracker"
	srv.SetMode("401")
	if code, x, raw := e.do(t, "POST", at+"/check", "alice", nil); code != 200 || x.State != "refused" {
		t.Errorf("a server with a key now: %d %s", code, raw)
	}
	if _, err := e.read("sorter", e.alice); err == nil {
		t.Error("it reads though refused")
	}
	srv.SetMode("ok")
	if code, x, raw := e.do(t, "PUT", at, "alice", map[string]any{}); code != 200 || x.of("get_issue") != "ok:" {
		t.Errorf("again: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("goes on: %s %v", out, err)
	}
	if code, _, raw := e.ask(t, "DELETE", "/tracker", "alice", nil); code != 204 {
		t.Fatalf("remove: %d %s", code, raw)
	}
	for agent, owner := range map[string]uuid.UUID{"sorter": e.alice, "helper": e.bob} {
		if out, err := e.read(agent, owner); err == nil {
			t.Errorf("%s reads what is removed: %s", agent, out)
		}
	}
}

// The file takes the key away from a system, and gives it one: what was agreed for one account does not hold for another.
func TestFileTurnsKeyless(t *testing.T) {
	e := newKeysEnv(t)
	open := testmcp.Start(t, testmcp.Config{Read: []string{"list_projects", "get_issue", "whoami", "get_channel"}, Mutating: []string{"assign_issue", "delete_issue", "post_message"},
		Answers: map[string]string{"get_issue": `{"summary":"no key"}`, "assign_issue": `{"key":"OPS-1"}`}})
	i, j := strings.Index(e.file, "    auth:\n"), strings.Index(e.file, "    functions:\n")
	file := strings.Replace(e.file[:i]+"    auth: {type: none}\n"+e.file[j:], e.srv.URL, open.URL, 1)
	put := func(body string) {
		t.Helper()
		if _, err := integration.Apply(tenant.Background(), e.pool, []byte(body), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
			t.Fatal(err)
		}
		e.reread(t)
	}
	const at = "sorter/systems/tracker"
	put(file)
	if out, err := e.read("sorter", e.alice); err == nil {
		t.Errorf("by the word given for a key: %s", out)
	}
	if code, x, raw := e.do(t, "GET", at, "alice", nil); code != 200 || x.State != "no_access" {
		t.Errorf("shown as connected: %d %s", code, raw)
	}
	code, x, raw := e.do(t, "PUT", at, "alice", map[string]any{})
	if code != 200 || x.of("get_issue") != "needs_consent:" {
		t.Fatalf("connect: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": x.Digest, "functions": both}); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "no key") {
		t.Fatalf("read: %s %v", out, err)
	}
	put(e.file)
	before := e.srv.Requests()
	if out, err := e.read("sorter", e.alice); err == nil || e.srv.Requests() != before {
		t.Errorf("goes to a system with a key without one: %s", out)
	}
	if code, x, raw := e.do(t, "PUT", at, "alice", map[string]any{"key": e.key}); code != 200 || x.of("get_issue") != "needs_consent:" {
		t.Errorf("back to the key: %d %s", code, raw)
	}
}

// The whole way without a file: an administrator adds a server, connects an agent, an event starts it, the owner says yes
// and one change goes; with a key and without one. A server removed under an open question takes the question with it.
func TestChangeOnAddedServer(t *testing.T) {
	for _, keyed := range []bool{true, false} {
		t.Run(fmt.Sprintf("keyed %v", keyed), func(t *testing.T) {
			t.Parallel()
			e := newChangeEnv(t, run.ConnActive, "OPS-1")
			for _, sql := range []string{`DELETE FROM integration_systems`, `INSERT INTO organization_members (org_id, account_id, role) SELECT id, '` + e.alice.String() + `', 'admin' FROM organizations ON CONFLICT (org_id, account_id) DO UPDATE SET role = 'admin'`} {
				if _, err := e.pool.Exec(tenant.Background(), sql); err != nil {
					t.Fatal(err)
				}
			}
			e.reread(t)
			issue := map[string]any{"type": "object", "properties": map[string]any{"issue_key": map[string]any{"type": "string"}}}
			cfg := testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"assign_issue"}, Schemas: map[string]map[string]any{"get_issue": issue, "assign_issue": issue}, Answers: map[string]string{"assign_issue": `{"key":"OPS-1"}`}}
			body, given := noKeyForm, map[string]any{}
			if keyed {
				cfg.Keys, body, given = map[string]string{"anna": annaKey}, form, key(annaKey)
			}
			srv := testmcp.Start(t, cfg)
			_, v, _ := e.ask(t, "POST", "/check", "alice", body(srv.URL, nil))
			if code, _, raw := e.ask(t, "POST", "", "alice", body(srv.URL, map[string]any{"name": "tracker", "digest": v.Digest})); code != 201 {
				t.Fatalf("add: %d %s", code, raw)
			}
			code, x, raw := e.do(t, "PUT", at, "alice", given)
			if code != 200 {
				t.Fatalf("connect: %d %s", code, raw)
			}
			if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": x.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}}}); code != 200 {
				t.Fatalf("agree: %d %s", code, raw)
			}
			id := e.event(t, "OPS-1", origin)
			w, fp := e.wait(t, id)
			if srv.Count("assign_issue") != 0 {
				t.Fatal("a change went before the word of the owner")
			}
			if code, raw := e.answer(t, "alice", w, fp, "approve"); code != 200 {
				t.Fatalf("approve: %d %s", code, raw)
			}
			if st, text := e.done(t, id); st != "ok" || srv.Count("assign_issue") != 1 || e.outcome(t, id) != "done:approval::alice" {
				t.Fatalf("%s %s, %d requests, %s", st, text, srv.Count("assign_issue"), e.outcome(t, id))
			}
			id = e.event(t, "OPS-1", origin)
			w, _ = e.wait(t, id)
			if code, _, raw := e.ask(t, "DELETE", "/tracker", "alice", nil); code != 204 {
				t.Fatalf("remove: %d %s", code, raw)
			}
			if st, _ := e.done(t, id); st == "ok" || srv.Count("assign_issue") != 1 || e.one(t, `SELECT state FROM waits WHERE id = $1`, w) == "open" {
				t.Errorf("a question outlives the server: %s", st)
			}
		})
	}
}

// The catalogue is for administrators, and a header besides the key goes with every request.
func TestCatalogAndFixedHeader(t *testing.T) {
	e := newAddingEnv(t)
	code, raw := rawCall(t, e.env, "GET", "/v1/organization/catalog", "alice", nil)
	if code != 200 || !strings.Contains(raw, `"name":"github"`) || !strings.Contains(raw, `"header":"x-workspace-slug"`) {
		t.Errorf("the catalogue: %d %.200s", code, raw)
	}
	if code, _ := rawCall(t, e.env, "GET", "/v1/organization/catalog", "bob", nil); code != 403 {
		t.Errorf("the catalogue to a member: %d", code)
	}
	mcp := testmcp.New(testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": annaKey}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-Slug") != "acme" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mcp.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	with := func(fixed map[string]string) map[string]any {
		return form(srv.URL, map[string]any{"name": "plane", "auth": map[string]any{"type": "header", "header": "Authorization", "prefix": "Bearer", "fixed": fixed}})
	}
	for _, bad := range []map[string]string{{"Host": "x"}, {"authorization": "x"}, {"X-Workspace-Slug": ""}, {"X-Workspace-Slug": "{key}"}, {"X-Workspace-Slug": "a\nb"}} {
		if code, _, raw := e.ask(t, "POST", "/check", "alice", with(bad)); code != 422 || !strings.Contains(raw, `"field":"fixed"`) {
			t.Errorf("%v: %d %s", bad, code, raw)
		}
	}
	good := with(map[string]string{"x-workspace-slug": "acme"})
	code, v, raw := e.ask(t, "POST", "/check", "alice", good)
	if code != 200 || v.Proof != "list" {
		t.Fatalf("check: %d %s", code, raw)
	}
	good["digest"] = v.Digest
	if code, _, raw := e.ask(t, "POST", "", "alice", good); code != 201 {
		t.Fatalf("add: %d %s", code, raw)
	}
	if spec := e.one(t, `SELECT spec::text FROM org_systems`); !strings.Contains(spec, "acme") {
		t.Errorf("the header is not kept: %s", spec)
	}
}

// A service that takes a key or a sign-in in the browser answers to a wrong key with where to sign in: that tells the
// key too.
func TestWrongKeySentToSignIn(t *testing.T) {
	e := newAddingEnv(t)
	mcp := testmcp.New(testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"anna": annaKey}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+annaKey {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://x.example.com/r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcp.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	if code, v, raw := e.ask(t, "POST", "/check", "alice", form(srv.URL, nil)); code != 200 || v.Proof != "list" {
		t.Errorf("%d %s", code, raw)
	}
}
