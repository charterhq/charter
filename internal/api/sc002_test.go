package api_test

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// SC-002: a new account from its first login to its own published agent gets no agent and no run of
// someone else in any answer. carol logs in, starts a draft of the builder, publishes ticket-triage
// from it and confirms it herself; john's agent b-demo and its run stay out of everything she reads.
func TestFirstLoginToOwnAgent(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	e.s.Journal = journal.New(e.pool, journal.Options{})
	ctx := tenant.Background()

	// the builder publishes: a transition with @publish over the files in the attributes
	params := `{"files": {{json .attrs.files}}}`
	builder := run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: "message", Source: "requests"}}},
			run.TransitionPrefix + "published": {Name: run.TransitionPrefix + "published", Level: 2, Autonomy: "act", Action: run.ActionPublish,
				Memory: "object", Approval: &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel", Approvers: []string{"owner"}},
				Transition: &run.Transition{From: "request", To: "published", ResultArtifacts: ".artifacts", Params: params}}},
		Object: &run.ObjectSpec{Schema: briefSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}, {ID: "published", Title: "Published"}},
			Transitions: []run.TransitionView{{From: "request", To: "published", Approvers: []string{"owner"}, Action: run.ActionPublish, Params: params}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb}}}},
	}
	b, _ := json.Marshal(builder)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "builder", Team: "platform"}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}

	// someone else's agent with a run
	john := login(t, e, p, "john.roe", "/")
	var johnID uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'john.roe'`).Scan(&johnID); err != nil {
		t.Fatal(err)
	}
	_ = john
	small, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "b-demo", Team: "t", OwnerID: johnID}, "1.0.0", "sha", small); err != nil {
		t.Fatal(err)
	}
	var runID string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, started_at, finished_at, steps)
		SELECT gen_random_uuid(), v.id, 'b-demo', 's', 'c', '{}', 'done', 'ok', now(), now(), now(), 1
		FROM agent_versions v WHERE v.agent = 'b-demo' RETURNING id`).Scan(&runID); err != nil {
		t.Fatal(err)
	}

	// carol: the first login, a draft, the files of her agent, the transition, her confirmation
	carol := login(t, e, p, "carol", "/")
	code, obj := carol.do(t, "POST", "/v1/agents/builder/objects", map[string]any{"connection": "platform", "title": "my triage"}, true)
	id, _ := obj["id"].(string)
	if code != http.StatusCreated || id == "" {
		t.Fatalf("a draft: %d %v", code, obj)
	}
	var files []map[string]string
	_ = fs.WalkDir(os.DirFS("../../examples/ticket-triage"), ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			c, _ := os.ReadFile("../../examples/ticket-triage/" + path)
			files = append(files, map[string]string{"path": path, "content": string(c)})
		}
		return err
	})
	if code, out := carol.do(t, "PATCH", "/v1/objects/"+id, map[string]any{"attrs": map[string]any{"files": files}}, true); code != http.StatusOK {
		t.Fatalf("files: %d %v", code, out)
	}
	_, got := carol.do(t, "GET", "/v1/objects/"+id, nil, true)
	if code, out := carol.do(t, "POST", "/v1/objects/"+id+"/transitions", map[string]any{"to": "published", "rev": got["rev"]}, true); code != http.StatusAccepted {
		t.Fatalf("transition: %d %v", code, out)
	}
	var wait map[string]any
	waitUntil(t, "the wait of the publication", func() bool {
		_, got = carol.do(t, "GET", "/v1/objects/"+id, nil, true)
		ws, _ := got["waits"].([]any)
		if len(ws) > 0 {
			wait = ws[0].(map[string]any)
		}
		return wait != nil
	})
	if code, out := carol.do(t, "POST", "/v1/waits/"+wait["id"].(string)+"/resolve",
		map[string]any{"decision": "approve", "fingerprint": wait["fingerprint"]}, true); code != http.StatusOK {
		t.Fatalf("carol confirms: %d %v", code, out)
	}
	waitUntil(t, "ticket-triage", func() bool {
		var owner string
		_ = e.pool.QueryRow(ctx, `SELECT o.username FROM agents a JOIN accounts o ON o.id = a.owner_id WHERE a.name = 'ticket-triage'`).Scan(&owner)
		return owner == "carol"
	})

	// the audit names carol's account for what she changed and confirmed; what the builder did once
	// she confirmed it is the agent's, on her behalf
	for _, action := range []string{"object.create", "object.update", "object.transition", "object.stage", "package.publish"} {
		var n int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log a JOIN accounts o ON o.id = a.actor_account OR o.id = a.on_behalf_account
			WHERE a.action = $1 AND o.username = 'carol'`, action).Scan(&n)
		if n == 0 {
			t.Errorf("%s: the audit has no account of carol", action)
		}
	}
	var kind, agent string
	var run *uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT a.actor_kind, a.agent, a.run_id FROM audit_log a JOIN accounts o ON o.id = a.on_behalf_account
		WHERE a.action = 'package.publish' AND o.username = 'carol' AND a.actor_account IS NULL`).Scan(&kind, &agent, &run); err != nil ||
		kind != "agent" || agent == "" || run == nil {
		t.Errorf("the publication is not the agent's on behalf of carol: %s %s %v %v", kind, agent, run, err)
	}

	// everything carol reads: her agent is there, john's is not
	raw := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
		req.Header.Set("Origin", e.srv.URL)
		req.Header.Set("X-Charter-Request", "1")
		resp, err := carol.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	for _, path := range []string{"/v1/me", "/v1/agents", "/v1/agents/ticket-triage", "/v1/runs", "/v1/journal/runs?period=24h",
		"/v1/journal/stats?period=24h", "/v1/journal/histogram?period=24h&group=agent", "/v1/journal/facets?period=24h",
		"/v1/agents/builder/objects?connection=platform", "/v1/objects/" + id, "/v1/agents/b-demo", "/v1/runs/" + runID,
		"/v1/journal/runs/" + runID, "/v1/integrations/access?agent=b-demo"} {
		body := raw(path)
		if strings.Contains(body, "b-demo") || strings.Contains(body, runID) || strings.Contains(body, "john") {
			t.Errorf("%s shows someone else's: %s", path, body)
		}
	}
	if body := raw("/v1/agents"); !strings.Contains(body, "ticket-triage") {
		t.Fatalf("carol does not see her agent: %s", body)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout waiting for %s", what)
}
