package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// isolationPending are the routes of the classes own and agent the matrix does not cover yet, with
// the slice of spec 016 that brings them. The list only shrinks.
var isolationPending = map[string]string{
	"POST /v1/packages":               "slice 4: the publisher checks the name and the owner",
	"POST /v1/eval":                   "slice 6: a token with an owner",
	"POST /v1/agents/{agent}/objects": "slice 3: objects on accounts",
	"GET /v1/agents/{agent}/objects":  "slice 3: objects on accounts",
}

// isolationCase is how the matrix calls a route: a path with john's agent b-demo or its run, and what
// the owner gets. A list answers everyone 200; has says the answer shows john's data.
type isolationCase struct {
	method, path string
	body         any
	owner        int
	has          func(body string) bool
}

// TestIsolationMatrix calls every route of the classes own and agent as the owner of the agent
// (john), someone else (jane), the platform and a service token. Someone else gets the canonical 404
// by id and an empty answer by filter; a service token gets 403.
func TestIsolationMatrix(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	e.s.Journal = journal.New(e.pool, journal.Options{})
	ctx := context.Background()
	jane, john := login(t, e, p, "jane.doe", "/"), login(t, e, p, "john.roe", "/")
	var johnID uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'john.roe'`).Scan(&johnID); err != nil {
		t.Fatal(err)
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "b-demo", Team: "t", OwnerID: johnID}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	var runID string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, started_at, finished_at, steps)
		SELECT gen_random_uuid(), v.id, 'b-demo', 's', 'c', '{}', 'done', 'ok', now() - interval '1 minute', now() - interval '1 minute', now(), 1
		FROM agent_versions v WHERE v.agent = 'b-demo' RETURNING id`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO run_steps (run_id, state, attempt, outcome, started_at) VALUES ($1, 'model', 1, 'recording', now())`, runID); err != nil {
		t.Fatal(err)
	}
	named := func(body string) bool { return strings.Contains(body, "b-demo") || strings.Contains(body, runID) }
	reason := map[string]string{"reason": "matrix"}
	cases := map[string]isolationCase{
		"GET /v1/agents":                                {"GET", "/v1/agents", nil, 200, named},
		"GET /v1/agents/{name}":                         {"GET", "/v1/agents/b-demo", nil, 200, nil},
		"POST /v1/agents/{name}/suspend":                {"POST", "/v1/agents/b-demo/suspend", reason, 200, nil},
		"POST /v1/agents/{name}/resume":                 {"POST", "/v1/agents/b-demo/resume", reason, 200, nil},
		"GET /v1/runs":                                  {"GET", "/v1/runs", nil, 200, named},
		"GET /v1/runs/{id}":                             {"GET", "/v1/runs/" + runID, nil, 200, nil},
		"POST /v1/runs/{id}/cancel":                     {"POST", "/v1/runs/" + runID + "/cancel", reason, 409, nil},
		"GET /v1/journal/runs":                          {"GET", "/v1/journal/runs?period=24h", nil, 200, named},
		"GET /v1/journal/runs/{id}":                     {"GET", "/v1/journal/runs/" + runID, nil, 200, nil},
		"GET /v1/journal/runs/{id}/steps/{seq}/body":    {"GET", "/v1/journal/runs/" + runID + "/steps/1/body", nil, 200, nil},
		"GET /v1/journal/runs/{id}/steps/{seq}/context": {"GET", "/v1/journal/runs/" + runID + "/steps/1/context", nil, 409, nil},
		"GET /v1/journal/runs/{id}/neighbors":           {"GET", "/v1/journal/runs/" + runID + "/neighbors", nil, 200, nil},
		"GET /v1/journal/stats":                         {"GET", "/v1/journal/stats?period=24h", nil, 200, func(b string) bool { return strings.Contains(b, `"window":{"runs":1`) }},
		"GET /v1/journal/histogram":                     {"GET", "/v1/journal/histogram?period=24h&group=agent", nil, 200, named},
		"GET /v1/journal/facets":                        {"GET", "/v1/journal/facets?period=24h", nil, 200, named},
		"GET /v1/integrations/access":                   {"GET", "/v1/integrations/access?agent=b-demo", nil, 200, nil},
	}
	// every route of the classes own and agent has a row or a slice that brings it
	for route, class := range routeTable {
		if class != classOwn && class != classAgent || route == "GET /v1/me" {
			continue
		}
		_, has := cases[route]
		if _, pending := isolationPending[route]; !has && !pending {
			t.Errorf("%s (%s) has no row in the isolation matrix", route, class)
		}
	}

	do := func(b *browser, token, method, path string, body any) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			j, _ := json.Marshal(body)
			rd = bytes.NewReader(j)
		}
		req, _ := http.NewRequest(method, e.srv.URL+path, rd)
		c := http.DefaultClient
		if b != nil {
			c = b.c
			req.Header.Set("Origin", e.srv.URL)
			req.Header.Set("X-Charter-Request", "1")
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	const notFound = `{"code":"not_found","error":"not found"}` + "\n"
	for route, c := range cases {
		// someone else: by id the canonical 404, by filter an answer without john's data
		code, body := do(jane, "", c.method, c.path, c.body)
		if c.has == nil && (code != http.StatusNotFound || body != notFound) {
			t.Errorf("%s as someone else: %d %s", route, code, body)
		}
		if c.has != nil && (code != http.StatusOK || c.has(body)) {
			t.Errorf("%s as someone else: %d, shows john's data: %s", route, code, body)
		}
		// the owner and the platform: the answer of the route
		for who, call := range map[string]func() (int, string){
			"the owner":    func() (int, string) { return do(john, "", c.method, c.path, c.body) },
			"the platform": func() (int, string) { return do(nil, "platform-token", c.method, c.path, c.body) },
		} {
			// each caller starts from no switch: the platform's off_platform would refuse the owner's resume
			if _, err := e.pool.Exec(ctx, `DELETE FROM switches`); err != nil {
				t.Fatal(err)
			}
			code, body := call()
			if code != c.owner || c.has != nil && !c.has(body) {
				t.Errorf("%s as %s: %d %s", route, who, code, body)
			}
		}
		// a service token reads nothing
		if code, body := do(nil, "alice-token", c.method, c.path, c.body); code != http.StatusForbidden {
			t.Errorf("%s as a service token: %d %s", route, code, body)
		}
	}
}
