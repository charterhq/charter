package api_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// GET /v1/search finds the objects a caller sees by id or title (spec 018, US6, T038): a member finds
// their object among others of the same title, an owner does not see another's, an archived object
// only by its id; the order is id, the same title, the start, the start of a word, anywhere.
func TestSearchObjects(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	acc := map[string]uuid.UUID{}
	people := map[string]string{}
	for _, p := range []string{"john", "jane", "carol"} {
		acc[p] = testdb.Account(t, pool, "https://idp.example", "sub-"+p, p)
		people[p] = testdb.Session(t, pool, acc[p])
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	for agent, owner := range map[string]string{"s-john": "john", "s-jane": "jane"} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: agent, Team: "t", OwnerID: acc[owner]}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	object := func(name, agent, title string, age time.Duration, archived bool) {
		t.Helper()
		id := uuid.NewString()
		ids[name] = id
		var arch *time.Time
		if archived {
			now := time.Now()
			arch = &now
		}
		if _, err := pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, title, agent_version_id, created_by, stage, updated_at, archived_at)
			SELECT $1, $2, 'c', $3, $4, id, 'test', 'draft', now() - $5::interval, $6 FROM agent_versions WHERE agent = $2`,
			id, agent, name, title, age.String(), arch); err != nil {
			t.Fatal(err)
		}
	}
	object("anywhere", "s-john", "Квартальныйотчет", time.Minute, false)
	object("word", "s-john", "Квартальный отчет", 2*time.Minute, false)
	object("start-old", "s-john", "Отчетность", 4*time.Minute, false)
	object("start-new", "s-john", "Отчет по выдачам", 3*time.Minute, false)
	object("same", "s-john", "ОТЧЕТ", 5*time.Minute, false)
	object("archived", "s-john", "Отчет старый", time.Minute, true)
	object("jane-carol", "s-jane", "Отчет", time.Minute, false)
	object("jane-only", "s-jane", "Отчет", 2*time.Minute, false)
	if _, err := pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, 'carol', 'member', 'test', $2)`,
		ids["jane-carol"], acc["carol"]); err != nil {
		t.Fatal(err)
	}

	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	s := &api.Server{Pool: pool, Journal: journal.New(pool, journal.Options{}), Tokens: map[string]string{"platform-token": "ops", "svc-token": "svc"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default(), OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(s.StopStreams)
	e := env{srv: srv, pool: pool, s: s, people: people}

	found := func(who, q, kinds string) (int, []string, map[string]any) {
		t.Helper()
		v := url.Values{"q": {q}}
		if kinds != "" {
			v.Set("kinds", kinds)
		}
		code, out := call(t, e, "GET", "/v1/search?"+v.Encode(), who, nil)
		var names []string
		list, _ := out["objects"].([]any)
		for _, o := range list {
			id := o.(map[string]any)["id"].(string)
			for n, x := range ids {
				if x == id {
					names = append(names, n)
				}
			}
		}
		return code, names, out
	}
	for _, c := range []struct {
		who, q string
		want   []string
	}{
		// lower case finds upper case, Cyrillic too; the archived one is not found by title
		{"john", "отчет", []string{"same", "start-new", "start-old", "word", "anywhere"}},
		{"carol", "Отчет", []string{"jane-carol"}},
		{"jane", "отч", []string{"jane-carol", "jane-only"}},
		{"john", ids["archived"], []string{"archived"}},
		{"john", ids["jane-carol"], nil},
		{"carol", ids["jane-carol"], []string{"jane-carol"}},
		// not a uuid and nothing like it: 200 with an empty list
		{"john", "zz-9", nil},
	} {
		code, names, out := found(c.who, c.q, "objects")
		if code != http.StatusOK || !slices.Equal(names, c.want) {
			t.Errorf("%s %q: %d %v, want %v (%v)", c.who, c.q, code, names, c.want, out)
		}
		if _, ok := out["objects"].([]any); !ok {
			t.Errorf("%s %q: no list of objects: %v", c.who, c.q, out)
		}
	}
	if _, names, _ := found("john", ids["archived"], ""); !slices.Equal(names, []string{"archived"}) {
		t.Errorf("kinds by default: %v", names)
	}
	if code, names, out := found("platform-token", "Отчет", "objects"); code != http.StatusOK || len(names) != 7 {
		t.Errorf("the platform: %d %v %v", code, names, out)
	}
	for _, c := range []struct {
		who, q, kinds, code string
		status              int
	}{
		{"john", "a", "objects", "bad_query", 400},
		{"john", "   a  ", "objects", "bad_query", 400},
		{"john", strings.Repeat("я", 201), "objects", "bad_query", 400},
		{"john", "отчет", "people", "bad_kind", 400},
		{"john", "отчет", "objects,people", "bad_kind", 400},
		{"svc-token", "отчет", "objects", "", 403},
	} {
		code, _, out := found(c.who, c.q, c.kinds)
		if code != c.status || c.code != "" && out["code"] != c.code {
			t.Errorf("%s %q kinds %q: %d %v, want %d %s", c.who, c.q, c.kinds, code, out, c.status, c.code)
		}
	}

	// the journal busy past the time of the search, or not there: 503
	jp, err := pgxpool.New(ctx, pool.Config().ConnString()+"&pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	defer jp.Close()
	held, err := jp.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.Journal = journal.New(jp, journal.Options{SearchAcquireTimeout: 50 * time.Millisecond})
	if code, _, out := found("john", "отчет", "objects"); code != http.StatusServiceUnavailable || out["code"] != "unavailable" {
		t.Errorf("the journal busy: %d %v", code, out)
	}
	held.Release()
	s.Journal = nil
	if code, _, out := found("john", "отчет", "objects"); code != http.StatusServiceUnavailable || out["code"] != "unavailable" {
		t.Errorf("no journal: %d %v", code, out)
	}
}

// GET /v1/search?kinds=runs finds the runs of the agents a caller owns (spec 018, US7, T045): by id at
// any age, and of 30 days by the key of the object, the delivery, the trace and a part of the error;
// not by what the model answered; someone else's run is not found, a member of an object finds none.
func TestSearchRuns(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	acc := map[string]uuid.UUID{}
	people := map[string]string{}
	for _, p := range []string{"john", "jane"} {
		acc[p] = testdb.Account(t, pool, "https://idp.example", "sub-"+p, p)
		people[p] = testdb.Session(t, pool, acc[p])
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	for agent, owner := range map[string]string{"r-john": "john", "r-jane": "jane"} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: agent, Team: "t", OwnerID: acc[owner]}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	runOf := func(name, agent, key, trace, errText, output string, age time.Duration, delivery string) {
		t.Helper()
		id := uuid.NewString()
		ids[name] = id
		if _, err := pool.Exec(ctx, `
			INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, object_key, trace_id, error, output)
			SELECT $1, v.id, $2, 's', 'c', '{}', 'done', CASE WHEN $5 = '' THEN 'ok' ELSE 'failed' END, now() - $7::interval, $3, $4, $5, $6::jsonb
			FROM agent_versions v WHERE v.agent = $2`, id, agent, key, trace, errText, output, age.String()); err != nil {
			t.Fatal(err)
		}
		if delivery != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO deliveries (agent, source, delivery_id, run_id) VALUES ($1, 'src', $2, $3)`, agent, delivery, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	runOf("john-new", "r-john", "INC-42", "4bf92f3577b34da6a3ce929d0e0e4736", "tool jira.create_issue: 403 Forbidden", `{"reply": "уникальнослово"}`, time.Hour, "dlv-7")
	runOf("john-old", "r-john", "INC-42", "", "", `{}`, 40*24*time.Hour, "dlv-8")
	runOf("john-mid", "r-john", "INC-42", "", "", `{}`, 2*time.Hour, "")
	runOf("jane", "r-jane", "INC-42", "", "Лимит превышен", `{}`, 3*time.Hour, "")

	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	s := &api.Server{Pool: pool, Journal: journal.New(pool, journal.Options{}), Tokens: map[string]string{"platform-token": "ops"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default(), OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(s.StopStreams)
	e := env{srv: srv, pool: pool, s: s, people: people}

	for _, c := range []struct {
		who, q string
		want   []string
		match  string
	}{
		{"john", "INC-42", []string{"john-new", "john-mid"}, "object_key"},
		{"jane", "INC-42", []string{"jane"}, "object_key"},
		{"platform-token", "INC-42", []string{"john-new", "john-mid", "jane"}, "object_key"},
		{"john", ids["john-old"], []string{"john-old"}, "id"},
		{"john", strings.ToUpper(ids["john-new"]), []string{"john-new"}, "id"},
		{"john", ids["jane"], nil, ""},
		{"john", "dlv-7", []string{"john-new"}, "delivery_id"},
		{"john", "dlv-8", nil, ""},
		{"jane", "dlv-7", nil, ""},
		{"john", "4BF92F3577B34DA6A3CE929D0E0E4736", []string{"john-new"}, "trace_id"},
		{"john", "403 forbidden", []string{"john-new"}, "error"},
		{"platform-token", "лимит", []string{"jane"}, "error"},
		{"john", "лимит", nil, ""},
		{"platform-token", "уникальнослово", nil, ""},
		// % and _ are letters, not patterns
		{"platform-token", "%%", nil, ""},
		{"john", "4_3", nil, ""},
	} {
		v := url.Values{"q": {c.q}, "kinds": {"runs"}}
		code, out := call(t, e, "GET", "/v1/search?"+v.Encode(), c.who, nil)
		list, ok := out["runs"].([]any)
		var names []string
		for _, r := range list {
			row := r.(map[string]any)
			for n, id := range ids {
				if id == row["id"] {
					names = append(names, n)
				}
			}
			if c.match != "" && row["match"] != c.match {
				t.Errorf("%s %q: match %v, want %s", c.who, c.q, row["match"], c.match)
			}
		}
		if code != http.StatusOK || !ok || !slices.Equal(names, c.want) {
			t.Errorf("%s %q: %d %v, want %v (%v)", c.who, c.q, code, names, c.want, out)
		}
		if _, has := out["objects"]; has {
			t.Errorf("%s %q: objects not asked for: %v", c.who, c.q, out)
		}
	}
	// the error is cut to 200 characters
	long := strings.Repeat("x", 300) + " tail"
	if _, err := pool.Exec(ctx, `UPDATE runs SET error = $1 WHERE id = $2`, long, ids["john-mid"]); err != nil {
		t.Fatal(err)
	}
	if _, out := call(t, e, "GET", "/v1/search?kinds=runs&q=tail", "john", nil); len(out["runs"].([]any)) != 1 ||
		len(out["runs"].([]any)[0].(map[string]any)["error"].(string)) != 200 {
		t.Errorf("a long error: %v", out)
	}
}
