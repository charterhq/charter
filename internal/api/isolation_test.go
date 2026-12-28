package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// isolationPending are the routes of the classes own, agent and object the matrix does not call, with
// the slice of spec 016 that brings them or the test that covers them. The list only shrinks.
var isolationPending = map[string]string{
	// bearer only, no session: a token with an owner and the platform's are TestOwnerToken and TestPublish
	"POST /v1/packages": "TestOwnerToken",
	"POST /v1/eval":     "TestOwnerToken",
	// a stream answers with its headers and stays open: TestObjectStreamEnds covers it
	"GET /v1/objects/{id}/events": "TestObjectStreamEnds",
	// a file of a message not sent yet is its uploader's alone: TestFilesOverHTTP covers who sees it
	"GET /v1/objects/{id}/files/{fid}":    "TestFilesOverHTTP",
	"DELETE /v1/objects/{id}/files/{fid}": "TestFilesOverHTTP",
}

// personal are the lists of the caller alone: the platform too sees only what it has a role on.
var personal = map[string]bool{"GET /v1/chat": true}

// isolationCase is how the matrix calls a route: a path with john's agent b-demo or its run, and what
// the owner gets. A list answers everyone 200; has says the answer shows john's data.
type isolationCase struct {
	method, path string
	body         any
	owner        int
	has          func(body string) bool
	// member: carol, with a role on john's object, sees it (by id: not the canonical 404; by filter: has)
	member bool
}

// TestIsolationMatrix calls every route of the classes own and agent as the owner of the agent
// (john), someone else (jane), the platform and a service token. Someone else gets the canonical 404
// by id and an empty answer by filter; a service token gets 403. It runs under the role of the core,
// held by the policies, and under the owner of the schema, which they do not hold: there only the
// conditions of the queries keep the organizations apart (spec 022).
func TestIsolationMatrix(t *testing.T) { isolationMatrix(t) }

func TestIsolationMatrixAsOwner(t *testing.T) {
	testdb.AsOwner(t)
	isolationMatrix(t)
}

func isolationMatrix(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	e.s.Journal = journal.New(e.pool, journal.Options{})
	ctx := tenant.Background()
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
	// john's token of CI: bound by the platform, it acts as john
	e.s.Tokens["john-ci-token"] = "john-ci"
	if code, out := bearer(t, e, "PUT", "/v1/tokens/john-ci/owner", "platform-token", map[string]string{"account": johnID.String()}); code != http.StatusOK {
		t.Fatalf("bind john's token: %d %v", code, out)
	}

	// john's agent with objects: carol has a role on his object by account, jane has none
	carol := login(t, e, p, "carol", "/")
	objPkg, _ := json.Marshal(run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: "message", Source: "requests"}}}},
		Object: &run.ObjectSpec{Schema: briefSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb, Users: []string{"john.roe", "carol"}}}}},
	})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "b-obj", Team: "t", OwnerID: johnID}, "1.0.0", "sha", objPkg); err != nil {
		t.Fatal(err)
	}
	testdb.OpenAgent(t, e.pool, "b-obj")
	code, obj := john.do(t, "POST", "/v1/agents/b-obj/objects", map[string]any{"connection": "platform", "title": "john's"}, true)
	objID, _ := obj["id"].(string)
	if code != http.StatusCreated || objID == "" {
		t.Fatalf("john creates an object: %d %v", code, obj)
	}
	if code, out := john.do(t, "PUT", "/v1/objects/"+objID+"/members",
		[]map[string]string{{"person": "john.roe", "role": "owner"}, {"person": "carol", "role": "member"}}, true); code != http.StatusOK {
		t.Fatalf("john adds carol: %d %v", code, out)
	}
	var convID string
	if code, out := john.do(t, "POST", "/v1/objects/"+objID+"/conversations", map[string]any{}, true); code == http.StatusCreated {
		convID = out["conversation"].(map[string]any)["id"].(string)
	} else {
		t.Fatalf("a conversation: %d %v", code, out)
	}
	// a second object to archive, and a file to read and delete
	code, obj2 := john.do(t, "POST", "/v1/agents/b-obj/objects", map[string]any{"connection": "platform", "title": "to archive"}, true)
	if code != http.StatusCreated {
		t.Fatalf("a second object: %d %v", code, obj2)
	}
	if code, out := john.do(t, "PUT", "/v1/objects/"+obj2["id"].(string)+"/members",
		[]map[string]string{{"person": "john.roe", "role": "owner"}, {"person": "carol", "role": "member"}}, true); code != http.StatusOK {
		t.Fatalf("carol on the second object: %d %v", code, out)
	}
	// an open approval on john's object (T003 of spec 012): carol is a member without the role of an
	// approver (owner by default), so the list of waits shows her nothing
	waitID := uuid.NewString()
	if _, err := e.pool.Exec(ctx, `
		WITH r AS (INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at, object_id)
		           SELECT gen_random_uuid(), v.id, 'b-obj', 'review', 'platform', '{}', 'approving', now(), $1::uuid
		           FROM agent_versions v WHERE v.agent = 'b-obj' RETURNING id),
		     d AS (INSERT INTO drafts (id, run_id, action, fingerprint) SELECT gen_random_uuid(), r.id, '{}', 'fp' FROM r RETURNING id, run_id)
		INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
		SELECT $2::uuid, d.run_id, 'approval', d.id, now() + interval '1 day', 'cancel', 'open' FROM d`, objID, waitID); err != nil {
		t.Fatal(err)
	}
	ob := "/v1/objects/" + objID
	conv := ob + "/conversations/" + convID
	e.s.Builder = &api.Builder{Agent: "b-obj", Connection: "platform"}
	// the draft of john's agent b-demo (spec 025): an object of its own, carol has a role on it
	code, obj3 := john.do(t, "POST", "/v1/agents/b-obj/objects", map[string]any{"connection": "platform", "title": "the draft"}, true)
	if code != http.StatusCreated {
		t.Fatalf("a third object: %d %v", code, obj3)
	}
	draftID := obj3["id"].(string)
	if code, out := john.do(t, "PUT", "/v1/objects/"+draftID+"/members",
		[]map[string]string{{"person": "john.roe", "role": "owner"}, {"person": "carol", "role": "member"}}, true); code != http.StatusOK {
		t.Fatalf("carol on the draft: %d %v", code, out)
	}
	for _, q := range []string{
		`INSERT INTO agent_version_files (version_id, path, content, size, sha256) SELECT id, 'persona.md', 'x', 1, 'x' FROM agent_versions WHERE agent = 'b-demo' AND $1 <> ''`,
		`INSERT INTO agent_drafts (agent, object_id, base_version_id) SELECT 'b-demo', $1::uuid, id FROM agent_versions WHERE agent = 'b-demo'`,
	} {
		if _, err := e.pool.Exec(ctx, q, draftID); err != nil {
			t.Fatal(err)
		}
	}
	dr := "/v1/objects/" + draftID + "/draft"
	hasObj := func(body string) bool { return strings.Contains(body, objID) }
	missing := uuid.NewString()
	reason := map[string]string{"reason": "matrix"}
	cases := map[string]isolationCase{
		"GET /v1/agents":                                 {"GET", "/v1/agents", nil, 200, named, false},
		"GET /v1/agents/{name}":                          {"GET", "/v1/agents/b-demo", nil, 200, nil, false},
		"GET /v1/agents/{name}/versions":                 {"GET", "/v1/agents/b-demo/versions", nil, 200, nil, false},
		"GET /v1/agents/{name}/versions/{version}/files": {"GET", "/v1/agents/b-demo/versions/1.0.0/files", nil, 200, nil, false},
		"GET /v1/agents/{name}/flow":                     {"GET", "/v1/agents/b-obj/flow", nil, 200, nil, false},
		"GET /v1/agents/{name}/topology":                 {"GET", "/v1/agents/b-demo/topology", nil, 200, nil, false},
		"GET /v1/waits":                                  {"GET", "/v1/waits", nil, 200, func(b string) bool { return strings.Contains(b, waitID) }, false},
		"PATCH /v1/agents/{name}":                        {"PATCH", "/v1/agents/b-demo", map[string]string{"color": "violet"}, 200, nil, false},
		"POST /v1/agents/{name}/pause":                   {"POST", "/v1/agents/b-obj/pause", reason, 200, nil, false},
		"POST /v1/agents/{name}/stop":                    {"POST", "/v1/agents/b-demo/stop", reason, 200, nil, false},
		"POST /v1/agents/{name}/resume":                  {"POST", "/v1/agents/b-demo/resume", reason, 200, nil, false},
		"GET /v1/runs":                                   {"GET", "/v1/runs", nil, 200, named, false},
		"GET /v1/runs/{id}":                              {"GET", "/v1/runs/" + runID, nil, 200, nil, false},
		"POST /v1/runs/{id}/cancel":                      {"POST", "/v1/runs/" + runID + "/cancel", reason, 409, nil, false},
		"GET /v1/journal/runs":                           {"GET", "/v1/journal/runs?period=24h", nil, 200, named, false},
		"GET /v1/journal/runs/{id}":                      {"GET", "/v1/journal/runs/" + runID, nil, 200, nil, false},
		"GET /v1/journal/runs/{id}/steps/{seq}/body":     {"GET", "/v1/journal/runs/" + runID + "/steps/1/body", nil, 200, nil, false},
		"GET /v1/journal/runs/{id}/steps/{seq}/context":  {"GET", "/v1/journal/runs/" + runID + "/steps/1/context", nil, 409, nil, false},
		"GET /v1/journal/runs/{id}/neighbors":            {"GET", "/v1/journal/runs/" + runID + "/neighbors", nil, 200, nil, false},
		"GET /v1/journal/stats":                          {"GET", "/v1/journal/stats?period=24h", nil, 200, func(b string) bool { return strings.Contains(b, `"window":{"runs":2`) }, false},
		"GET /v1/journal/histogram":                      {"GET", "/v1/journal/histogram?period=24h&group=agent", nil, 200, named, false},
		"GET /v1/journal/facets":                         {"GET", "/v1/journal/facets?period=24h", nil, 200, named, false},
		"GET /v1/integrations/access":                    {"GET", "/v1/integrations/access?agent=b-demo", nil, 200, nil, false},
		// connections to systems are off in this server too: TestAgentSystem covers the owner
		"GET /v1/agents/{name}/systems":                   {"GET", "/v1/agents/b-demo/systems", nil, 501, nil, false},
		"GET /v1/agents/{name}/systems/{system}":          {"GET", "/v1/agents/b-demo/systems/x", nil, 501, nil, false},
		"PUT /v1/agents/{name}/systems/{system}":          {"PUT", "/v1/agents/b-demo/systems/x", map[string]any{}, 501, nil, false},
		"DELETE /v1/agents/{name}/systems/{system}":       {"DELETE", "/v1/agents/b-demo/systems/x", nil, 501, nil, false},
		"POST /v1/agents/{name}/systems/{system}/consent": {"POST", "/v1/agents/b-demo/systems/x/consent", map[string]any{}, 501, nil, false},
		"POST /v1/agents/{name}/systems/{system}/try":     {"POST", "/v1/agents/b-demo/systems/x/try", nil, 501, nil, false},
		"POST /v1/agents/{name}/systems/{system}/check":   {"POST", "/v1/agents/b-demo/systems/x/check", nil, 501, nil, false},
		// accesses are off in this server (no accesses.Service): the owner gets 501, everyone else the canonical 404
		"GET /v1/agents/{name}/integrations":                                          {"GET", "/v1/agents/b-demo/integrations", nil, 501, nil, false},
		"PUT /v1/accesses/{name}/{integration}":                                       {"PUT", "/v1/accesses/b-demo/crm", map[string]any{"url": "https://crm.example.com"}, 501, nil, false},
		"DELETE /v1/accesses/{name}/{integration}":                                    {"DELETE", "/v1/accesses/b-demo/crm", nil, 501, nil, false},
		"POST /v1/accesses/{name}/{integration}/check":                                {"POST", "/v1/accesses/b-demo/crm/check", nil, 501, nil, false},
		"POST /v1/accesses/{name}/{integration}/consent":                              {"POST", "/v1/accesses/b-demo/crm/consent", map[string]any{"ops_digest": "x"}, 501, nil, false},
		"GET /v1/accesses/{name}/{integration}/preview":                               {"GET", "/v1/accesses/b-demo/crm/preview", nil, 501, nil, false},
		"GET /v1/agents/{agent}/objects":                                              {"GET", "/v1/agents/b-obj/objects?connection=platform", nil, 200, hasObj, true},
		"POST /v1/agents/{agent}/objects":                                             {"POST", "/v1/agents/b-obj/objects", map[string]any{"connection": "platform", "from": objID}, 201, nil, true},
		"GET /v1/objects/{id}":                                                        {"GET", ob, nil, 200, nil, true},
		"GET /v1/chat":                                                                {"GET", "/v1/chat", nil, 200, hasObj, true},
		"POST /v1/agents/{name}/draft":                                                {"POST", "/v1/agents/b-demo/draft", nil, 200, nil, false},
		"GET /v1/objects/{id}/draft":                                                  {"GET", dr, nil, 200, nil, true},
		"GET /v1/objects/{id}/draft/files":                                            {"GET", dr + "/files?path=persona.md", nil, 200, nil, true},
		"GET /v1/objects/{id}/draft/steps":                                            {"GET", dr + "/steps", nil, 200, nil, true},
		"PATCH /v1/objects/{id}/draft/steps":                                          {"PATCH", dr + "/steps", map[string]any{"scenario": "x", "step": "x", "asks": true}, 422, nil, true},
		"POST /v1/objects/{id}/draft/rebase":                                          {"POST", dr + "/rebase", nil, 200, nil, true},
		"POST /v1/objects/{id}/draft/resolve":                                         {"POST", dr + "/resolve", map[string]any{"path": "persona.md", "take": "x"}, 400, nil, true},
		"GET /v1/objects/{id}/draft/examples":                                         {"GET", dr + "/examples", nil, 0, nil, true},
		"GET /v1/objects/{id}/draft/trials":                                           {"GET", dr + "/trials", nil, 0, nil, true},
		"POST /v1/objects/{id}/draft/trials":                                          {"POST", dr + "/trials", map[string]any{"scenario": "x", "case": "x"}, 0, nil, true},
		"GET /v1/agents/{name}/examples":                                              {"GET", "/v1/agents/b-demo/examples", nil, 0, nil, false},
		"POST /v1/agents/{name}/trials":                                               {"POST", "/v1/agents/b-demo/trials", map[string]any{"scenario": "x", "case": "x"}, 0, nil, false},
		"GET /v1/trials/{id}":                                                         {"GET", "/v1/trials/" + missing, nil, 404, nil, false},
		"POST /v1/objects/{id}/draft/reset":                                           {"POST", dr + "/reset", nil, 200, nil, true},
		"GET /v1/search":                                                              {"GET", "/v1/search?kinds=objects&q=" + objID, nil, 200, hasObj, true},
		"PATCH /v1/objects/{id}":                                                      {"PATCH", ob, map[string]any{"title": "renamed"}, 200, nil, true},
		"PATCH /v1/objects/{id}/state":                                                {"PATCH", ob + "/state", map[string]any{"fields": map[string]any{"work": map[string]any{"value": "w", "rev": 99}}}, 0, nil, true},
		"PUT /v1/objects/{id}/members":                                                {"PUT", ob + "/members", []map[string]string{{"person": "john.roe", "role": "owner"}, {"person": "carol", "role": "member"}}, 200, nil, true},
		"POST /v1/objects/{id}/transitions":                                           {"POST", ob + "/transitions", map[string]any{"to": "nowhere", "rev": 0}, 409, nil, true},
		"POST /v1/objects/{id}/runs":                                                  {"POST", ob + "/runs", map[string]any{}, 400, nil, true},
		"POST /v1/objects/{id}/prepare":                                               {"POST", ob + "/prepare", map[string]any{}, 400, nil, true},
		"POST /v1/objects/{id}/answers":                                               {"POST", ob + "/answers", map[string]any{}, 400, nil, true},
		"DELETE /v1/objects/{id}/prepare":                                             {"DELETE", ob + "/prepare", nil, 404, nil, true},
		"POST /v1/objects/{id}/conversations":                                         {"POST", ob + "/conversations", map[string]any{}, 201, nil, true},
		"PATCH /v1/objects/{id}/conversations/{cid}":                                  {"PATCH", conv, map[string]any{"title": "t"}, 200, nil, true},
		"GET /v1/objects/{id}/conversations/{cid}/messages":                           {"GET", conv + "/messages", nil, 200, nil, true},
		"GET /v1/objects/{id}/conversations/{cid}/memory":                             {"GET", conv + "/memory", nil, 200, nil, true},
		"POST /v1/objects/{id}/conversations/{cid}/messages":                          {"POST", conv + "/messages", map[string]any{"message_id": "m-" + missing, "text": ""}, 400, nil, true},
		"PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating":              {"PUT", conv + "/messages/1/rating", map[string]any{"value": nil}, 0, nil, true},
		"POST /v1/objects/{id}/conversations/{cid}/files":                             {"POST", conv + "/files?name=a.txt", nil, 0, nil, true},
		"DELETE /v1/objects/{id}":                                                     {"DELETE", "/v1/objects/" + obj2["id"].(string), nil, 0, nil, true},
		"POST /v1/agents/{name}/conversations":                                        {"POST", "/v1/agents/b-demo/conversations", map[string]any{"message_id": "m", "text": "hi"}, 409, nil, false},
		"GET /v1/waits/{id}":                                                          {"GET", "/v1/waits/" + waitID, nil, 200, nil, false},
		"POST /v1/waits/{id}/preview":                                                 {"POST", "/v1/waits/" + missing + "/preview", map[string]any{"steps": []string{}}, 404, nil, false},
		"POST /v1/waits/{id}/resolve":                                                 {"POST", "/v1/waits/" + missing + "/resolve", map[string]any{"decision": "reject"}, 404, nil, false},
		"GET /v1/agents/{name}/settings":                                              {"GET", "/v1/agents/b-demo/settings", nil, 501, nil, false},
		"POST /v1/agents/{name}/settings/preview":                                     {"POST", "/v1/agents/b-demo/settings/preview", map[string]any{}, 501, nil, false},
		"POST /v1/agents/{name}/settings":                                             {"POST", "/v1/agents/b-demo/settings", map[string]any{}, 501, nil, false},
		"POST /v1/agents/{name}/channels":                                             {"POST", "/v1/agents/b-demo/channels", map[string]any{}, 422, nil, false},
		"POST /v1/agents/{name}/channels/confirm":                                     {"POST", "/v1/agents/b-demo/channels/confirm", map[string]any{"channel": "x", "code": "1"}, 410, nil, false},
		"GET /v1/agents/{name}/webhooks":                                              {"GET", "/v1/agents/b-demo/webhooks", nil, 200, nil, false},
		"PUT /v1/agents/{name}/webhooks/{connection}/{source}/key":                    {"PUT", "/v1/agents/b-demo/webhooks/c/s/key", map[string]any{"mode": "header"}, 0, nil, false},
		"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/key":                 {"DELETE", "/v1/agents/b-demo/webhooks/c/s/key", nil, 0, nil, false},
		"GET /v1/agents/{name}/webhooks/{connection}/{source}/events":                 {"GET", "/v1/agents/b-demo/webhooks/c/s/events", nil, 200, nil, false},
		"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/events":              {"DELETE", "/v1/agents/b-demo/webhooks/c/s/events", nil, 204, nil, false},
		"GET /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}":         {"GET", "/v1/agents/b-demo/webhooks/c/s/events/" + missing, nil, 404, nil, false},
		"POST /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}/replay": {"POST", "/v1/agents/b-demo/webhooks/c/s/events/" + missing + "/replay", map[string]any{"request_id": "r"}, 404, nil, false},
	}
	// every route of the classes own and agent has a row or a slice that brings it
	for route, class := range routeTable {
		if class != classOwn && class != classAgent && class != classObject || route == "GET /v1/me" || route == "GET /v1/entitlements" || route == "GET /v1/organization" ||
			strings.Contains(route, " /v1/me/systems") || // of the caller alone: TestLinkKeys
			strings.Contains(route, " /v1/me/sign-ins") || // TestSignIn, TestSignInPasted
			strings.Contains(route, " /v1/me/keys") || strings.Contains(route, "/v1/organization/keys") || strings.Contains(route, "/v1/organization/systems/") || // TestKeysOfOthers
			route == "GET /v1/systems" || strings.HasPrefix(route, "POST /v1/systems/") { // of the organization, the same for everyone in it: TestSystemsList, TestSystemStop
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
		// carol, a member of john's object: sees what is about the object, nothing of john's agent else
		code, body = do(carol, "", c.method, c.path, c.body)
		switch {
		case c.member && c.has == nil && body == notFound:
			t.Errorf("%s as a member: the canonical 404", route)
		case c.member && c.has != nil && (code != http.StatusOK || !c.has(body)):
			t.Errorf("%s as a member: %d %s", route, code, body)
		case !c.member && c.has == nil && (code != http.StatusNotFound || body != notFound):
			t.Errorf("%s as a member of another object: %d %s", route, code, body)
		case !c.member && c.has != nil && (code != http.StatusOK || c.has(body)):
			t.Errorf("%s as a member of another object: %d, shows john's data: %s", route, code, body)
		}
		// the owner and the platform: the answer of the route; 0 is any answer but the canonical 404
		for who, call := range map[string]func() (int, string){
			"the owner":         func() (int, string) { return do(john, "", c.method, c.path, c.body) },
			"the owner's token": func() (int, string) { return do(nil, "john-ci-token", c.method, c.path, c.body) },
			"the platform":      func() (int, string) { return do(nil, "platform-token", c.method, c.path, c.body) },
		} {
			// each caller starts from no switch: the platform's off_platform would refuse the owner's resume
			if _, err := e.pool.Exec(ctx, `DELETE FROM switches`); err != nil {
				t.Fatal(err)
			}
			code, body := call()
			if personal[route] && who == "the platform" {
				if code != http.StatusOK || c.has(body) {
					t.Errorf("%s as %s: %d, shows john's list: %s", route, who, code, body)
				}
				continue
			}
			if c.owner == 0 && body == notFound || c.owner != 0 && code != c.owner || c.has != nil && !c.has(body) {
				t.Errorf("%s as %s: %d %s", route, who, code, body)
			}
		}
		// a service token reads nothing; a run by id only if it handed it in (TestIntakeOfServiceTokens)
		code, body = do(nil, "hook-token", c.method, c.path, c.body)
		if route == "GET /v1/runs/{id}" && (code != http.StatusNotFound || body != notFound) || route != "GET /v1/runs/{id}" && code != http.StatusForbidden {
			t.Errorf("%s as a service token: %d %s", route, code, body)
		}
	}

	// spec 021: john, carol and john's agents move to another organization. The platform of the default
	// one is then someone else: the canonical 404 by id, an answer without john's data by filter.
	// The runs of the agents go with them (spec 022: a run is of an organization by its own column);
	// two organizations, so the move works over every organization.
	other := uuid.New()
	sys := tenant.System(ctx, tenant.Installation)
	if _, err := e.pool.Exec(sys, `DELETE FROM agent_drafts`); err != nil { // of two tables that move one after the other
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ($1, 'other', 'other')`,
		`UPDATE agents SET org_id = $1 WHERE name IN ('b-demo', 'b-obj')`,   // versions, switches and grants follow
		`UPDATE objects SET org_id = $1 WHERE agent IN ('b-demo', 'b-obj')`, // their conversations and runs follow
		`UPDATE runs SET org_id = $1 WHERE agent IN ('b-demo', 'b-obj')`,
		`UPDATE deliveries SET org_id = $1 WHERE agent IN ('b-demo', 'b-obj')`,
		`UPDATE organization_members SET org_id = $1 WHERE account_id IN (SELECT id FROM accounts WHERE username IN ('john.roe', 'carol'))`,
	} {
		if _, err := e.pool.Exec(sys, q, other); err != nil {
			t.Fatal(err)
		}
	}
	for route, c := range cases {
		code, body := do(nil, "platform-token", c.method, c.path, c.body)
		if c.has == nil && (code != http.StatusNotFound || body != notFound) {
			t.Errorf("%s as the platform of another organization: %d %s", route, code, body)
		}
		if c.has != nil && (code != http.StatusOK || c.has(body)) {
			t.Errorf("%s as the platform of another organization: %d, shows john's data: %s", route, code, body)
		}
	}
	// the owner still sees his agent in his organization
	if code, body := do(john, "", "GET", "/v1/agents/b-demo", nil); code != http.StatusOK {
		t.Errorf("the owner in the other organization: %d %s", code, body)
	}
}

func bearer(t *testing.T, e env, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	return call(t, e, method, path, token, body)
}
