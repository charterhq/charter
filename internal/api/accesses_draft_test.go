package api_test

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// draftFiles is the package of testdata/deal-digest as files of an object, edited by fix.
func draftFiles(t *testing.T, fix func(path, content string) string) []map[string]string {
	t.Helper()
	var files []map[string]string
	err := fs.WalkDir(os.DirFS("testdata/deal-digest"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		c, err := os.ReadFile("testdata/deal-digest/" + p)
		if err != nil {
			return err
		}
		content := string(c)
		if fix != nil {
			content = fix(p, content)
		}
		files = append(files, map[string]string{"path": p, "content": content})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// draftObject is an object of the builder created by token whose files are the given ones.
func draftObject(t *testing.T, e env, token string, files []map[string]string) string {
	t.Helper()
	code, out := rawCall(t, e, http.MethodPost, "/v1/agents/builder/objects", token, map[string]any{"connection": "platform", "title": "a draft"})
	var obj map[string]any
	_ = json.Unmarshal([]byte(out), &obj)
	id, _ := obj["id"].(string)
	if code != http.StatusCreated || id == "" {
		t.Fatalf("a draft: %d %s", code, out)
	}
	if code, out := rawCall(t, e, http.MethodPatch, "/v1/objects/"+id, token, map[string]any{"attrs": map[string]any{"files": files}}); code != http.StatusOK {
		t.Fatalf("files: %d %s", code, out)
	}
	return id
}

// An owner enters the access for an integration of a draft of the builder before the agent exists: the
// core builds the rights from the operations of the draft, the access holds the name for the creator of
// the object, someone else neither sees the draft nor takes the name; a draft with other operations
// needs a consent, given without the key.
func TestAccessOfDraft(t *testing.T) {
	e, s, sys := accessEnv(t, true)
	ctx := tenant.Background()
	drv, _, _, _ := stub.Set(&stub.Model{})
	eng, err := run.New(e.pool, drv, run.Config{ScheduleInterval: -1, Packages: &publish.Publisher{Pool: e.pool}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	s.Engine = eng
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
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "builder", Team: "platform"}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	testdb.OpenAgent(t, e.pool, "builder")

	obj := draftObject(t, e, "alice", draftFiles(t, nil))
	base := "/v1/accesses/deal-digest/crm"
	preview := func(token, query string) (int, map[string]any) {
		code, out := rawCall(t, e, http.MethodGet, base+"/preview?object="+obj+query, token, nil)
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		return code, m
	}
	code, pv := preview("alice", "")
	digest, _ := pv["ops_digest"].(string)
	rights, _ := json.Marshal(pv["rights"])
	if code != http.StatusOK || pv["state"] != "no_access" || digest == "" || !strings.Contains(string(rights), "/api/v2/deals") ||
		strings.Contains(pv["hint"].(string), "evil.example") || pv["visible_to"] == nil {
		t.Fatalf("preview of the draft: %d %v", code, pv)
	}
	if code, pv := preview("alice", "&url="+url.QueryEscape(sys+"/deals")); code != http.StatusOK || pv["domain_mismatch"] != true || pv["domain"] != "localhost" {
		t.Fatalf("preview with the address: %d %v", code, pv)
	}
	if code, _ := preview("bob", ""); code != http.StatusNotFound {
		t.Fatalf("bob sees the draft of alice: %d", code)
	}

	// so are the webhooks of the draft (spec 026): hers, and not there for bob
	hooks := "/v1/agents/deal-digest/webhooks"
	if code, out := rawCall(t, e, http.MethodGet, hooks+"?object="+obj, "alice", nil); code != http.StatusOK || !strings.Contains(out, `"items"`) {
		t.Fatalf("the webhooks of the draft: %d %s", code, out)
	}
	for _, c := range [][2]string{{http.MethodGet, hooks}, {http.MethodPut, hooks + "/c/s/key"}, {http.MethodDelete, hooks + "/c/s/key"}, {http.MethodGet, hooks + "/c/s/events"},
		{http.MethodDelete, hooks + "/c/s/events"}} {
		if code, out := rawCall(t, e, c[0], c[1]+"?object="+obj, "bob", map[string]any{"mode": "header"}); code != http.StatusNotFound || !strings.Contains(out, "not_found") {
			t.Errorf("bob, %s %s: %d %s", c[0], c[1], code, out)
		}
	}

	put := func(token, path, object, digest string) (int, string) {
		return rawCall(t, e, http.MethodPut, path, token, map[string]any{"url": sys + "/deals", "fields": map[string]string{"key": crmKey},
			"ops_digest": digest, "object": object})
	}
	if code, out := put("alice", base, obj, "sha256:old"); code != http.StatusConflict || !strings.Contains(out, "stale") {
		t.Fatalf("an old digest: %d %s", code, out)
	}
	if code, out := put("alice", "/v1/accesses/other-name/crm", obj, digest); code != http.StatusConflict {
		t.Fatalf("a name the draft does not have: %d %s", code, out)
	}
	if code, out := put("bob", base, obj, digest); code != http.StatusNotFound {
		t.Fatalf("bob over the draft of alice: %d %s", code, out)
	}
	if code, out := put("alice", base, obj, digest); code != http.StatusOK || !strings.Contains(out, `"state":"ok"`) {
		t.Fatalf("alice enters the access of her draft: %d %s", code, out)
	}
	var owner string
	if err := e.pool.QueryRow(ctx, `SELECT o.username FROM integration_accesses a JOIN accounts o ON o.id = a.owner_account
		WHERE a.agent = 'deal-digest' AND a.integration = 'crm'`).Scan(&owner); err != nil || owner != "alice" {
		t.Fatalf("the access: %q %v", owner, err)
	}
	if code, pv := preview("alice", ""); code != http.StatusOK || pv["state"] != "ok" {
		t.Fatalf("preview after the key: %d %v", code, pv)
	}

	// bob drafts an agent of the same name: the access of alice holds it
	bobObj := draftObject(t, e, "bob", draftFiles(t, nil))
	for method, path := range map[string]string{http.MethodDelete: base, http.MethodPost: base + "/check"} {
		if code, out := rawCall(t, e, method, path+"?object="+bobObj, "bob", nil); code != http.StatusNotFound {
			t.Fatalf("bob, %s of the access of alice: %d %s", method, code, out)
		}
	}
	if code, out := rawCall(t, e, http.MethodPost, base+"/check?object="+obj, "alice", nil); code != http.StatusOK {
		t.Fatalf("alice checks hers: %d %s", code, out)
	}
	if code, out := put("bob", base, bobObj, digest); code != http.StatusForbidden {
		t.Fatalf("bob takes the name alice holds: %d %s", code, out)
	}

	// the draft reads one more path: the access needs a consent, the key stays
	wider := draftFiles(t, func(p, c string) string {
		if p != "agent.yml" {
			return c
		}
		return strings.Replace(c, "        - {id: me,", "        - {id: users, kind: read, prefix: /api/v2/users, label: read users}\n        - {id: me,", 1)
	})
	if code, out := rawCall(t, e, http.MethodPatch, "/v1/objects/"+obj, "alice", map[string]any{"attrs": map[string]any{"files": wider}}); code != http.StatusOK {
		t.Fatalf("wider files: %d %s", code, out)
	}
	code, pv = preview("alice", "")
	next, _ := pv["ops_digest"].(string)
	rights, _ = json.Marshal(pv["rights"])
	if code != http.StatusOK || pv["state"] != "needs_consent" || next == digest || !strings.Contains(string(rights), `"change":"added"`) {
		t.Fatalf("preview of a wider draft: %d %v", code, pv)
	}
	consent := func(token, object, d string) int {
		code, _ := rawCall(t, e, http.MethodPost, base+"/consent", token, map[string]any{"ops_digest": d, "object": object})
		return code
	}
	if c := consent("alice", obj, digest); c != http.StatusConflict {
		t.Fatalf("consent to the old digest: %d", c)
	}
	if c := consent("bob", bobObj, digest); c != http.StatusNotFound {
		t.Fatalf("bob consents for the access of alice: %d", c)
	}
	if c := consent("alice", obj, next); c != http.StatusNoContent {
		t.Fatalf("consent: %d", c)
	}
	var consented int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'access.consented'`).
		Scan(&consented); err != nil || consented != 1 {
		t.Fatalf("the consent in the log: %d %v", consented, err)
	}
	if code, pv := preview("alice", ""); code != http.StatusOK || pv["state"] != "ok" {
		t.Fatalf("preview after the consent: %d %v", code, pv)
	}
}
