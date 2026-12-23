package api_test

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The one who makes a draft gives it an input and reads what it would do; others who see the draft see neither
// the inputs nor the answers. An input that does not fit is told before the model is asked.
func TestTrialsOnInputs(t *testing.T) {
	e, _ := setupObjects(t, `{"category":"billing","queue":"billing","reason":"charged twice"}`)
	ctx := tenant.Background()
	b, _ := json.Marshal(run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object"}`), Template: `x`, Triggers: []run.Trigger{{Type: "message", Source: "requests"}}}},
		Object: &run.ObjectSpec{Schema: briefSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}, {ID: "published", Title: "Published"}},
			Transitions: []run.TransitionView{{From: "request", To: "published", Action: run.ActionPublish, Params: `{"files": {{json .attrs.files}}}`}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb}}}},
	})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "builder", Team: "platform"}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}
	code, obj := call(t, e, "POST", "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform", "title": "Triage"})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("%d %v", code, obj)
	}
	id := obj["id"].(string)
	var files []run.PublishFile
	fsys := os.DirFS("../../examples/ticket-triage")
	if err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		c, err := fs.ReadFile(fsys, p)
		files = append(files, run.PublishFile{Path: p, Content: string(c)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"files": files})
	if _, err := e.pool.Exec(ctx, `UPDATE objects SET attrs = $2 WHERE id = $1`, id, raw); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, e, "PUT", "/v1/objects/"+id+"/members", "alice-token", []map[string]any{{"person": "alice", "role": "owner"}, {"person": "bob", "role": "member"}}); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	base := "/v1/objects/" + id + "/draft/trials"

	_, out := call(t, e, "GET", base, "alice-token", nil)
	if takes, _ := out["takes"].([]any); out["can_try"] != true || len(takes) != 1 || takes[0].(map[string]any)["text"] != false || len(out["items"].([]any)) != 0 {
		t.Fatalf("%v", out)
	}
	input := map[string]any{"ticket": map[string]any{"id": "T-1", "subject": "Refund", "body": "charged twice"}}
	for name, c := range map[string]struct {
		who  string
		body map[string]any
		want int
		code string
	}{
		"another member":           {"bob-token", map[string]any{"scenario": "classify", "input": input}, http.StatusForbidden, "not_owner"},
		"it does not fit":          {"alice-token", map[string]any{"scenario": "classify", "input": map[string]any{"other": 1}}, http.StatusUnprocessableEntity, "unfit"},
		"a text is not enough":     {"alice-token", map[string]any{"scenario": "classify", "text": "Refund"}, http.StatusUnprocessableEntity, "not_a_text"},
		"no such scenario":         {"alice-token", map[string]any{"scenario": "nope", "input": input}, http.StatusNotFound, ""},
		"another member, real":     {"bob-token", map[string]any{"real": true}, http.StatusForbidden, "not_owner"},
		"nothing came to be tried": {"alice-token", map[string]any{"real": true}, http.StatusAccepted, ""},
	} {
		if code, out := call(t, e, "POST", base, c.who, c.body); code != c.want || c.code != "" && out["code"] != c.code {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := call(t, e, "POST", base, "alice-token", map[string]any{"scenario": "classify", "input": input}); code != http.StatusAccepted || len(out["ids"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	var item map[string]any
	waitUntil(t, "the answer", func() bool {
		_, out := call(t, e, "GET", base, "alice-token", nil)
		items := out["items"].([]any)
		if len(items) != 1 {
			return false
		}
		item = items[0].(map[string]any)
		return item["state"] == run.TrialDone
	})
	if item["origin"] != run.OriginAsked || !strings.Contains(item["title"].(string), "charged twice") || !strings.Contains(item["answer"].(string), "charged twice") || item["stale"] != nil {
		t.Fatalf("%v", item)
	}
	if code, out := call(t, e, "GET", base, "bob-token", nil); code != http.StatusOK || out["can_try"] != false || len(out["items"].([]any)) != 0 || len(out["takes"].([]any)) != 0 {
		t.Fatalf("another member reads: %d %v", code, out)
	}
}
