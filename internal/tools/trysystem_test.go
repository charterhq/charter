package tools_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

const crmDoc = `title: CRM
auth: {fields: [{name: key, secret: false}, {name: token, secret: true}], headers: [{name: X-Key, value: "{key}"}, {name: X-Token, value: "{token}"}]}
check: {function: deals, expect: "$.deals"}
functions:
  deals: {title: Deals, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /deals}, answer: {deals: {path: "$.items[*]", fields: {id: {path: "$.id"}, sum: {path: "$.sum"}}}}}
  close: {title: Close a deal, effect: change, target: id, input_schema: {type: object, required: [id], properties: {id: {type: string}}}, request: {method: POST, path: "/deals/{id}/close"}}
`

// A trial of a draft reads by the rules of a run: the word of the owner, the stop of an administrator, the limit. What
// changes the system never leaves, also when somebody agreed to it.
func TestTrySystem(t *testing.T) {
	var requests, others atomic.Int32
	status, body := http.StatusOK, `{"items":[{"id":1}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			others.Add(1)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	doc := strings.Replace(crmDoc, "{name: key, secret: false}, {name: token, secret: true}", "{name: key, secret: true}", 1)
	doc = strings.Replace(doc, `, {name: X-Token, value: "{token}"}`, "", 1)
	y, bad := integration.ParseOwnSystem("crm", []byte(doc))
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	y.Auth.Fields[0].Secret = false // how a key is stored is checked with the store
	alice, object := uuid.New(), uuid.NewString()
	agreed := func(fn string) integration.Agreed {
		d, _ := y.Shown(fn, nil)
		return integration.Agreed{Digest: d, Effect: y.Functions[fn].Effect, Mode: "approval"}
	}
	conn := &integration.SystemConnection{ID: uuid.NewString(), Object: object, System: "crm", Owner: alice.String(), KeyRev: 1, State: "ok", Address: "https://crm.example.com",
		Fields: map[string]string{"key": "k-0123456789"}, Functions: map[string]integration.Agreed{"deals": agreed("deals"), "close": agreed("close")}}
	snap := integration.NewSnapshot(integration.Snapshot{Systems: map[string]*integration.System{"other": {Name: "other"}}, Owners: integration.Owners{Enabled: true, Changes: true},
		SystemOrgs: map[uuid.UUID]string{access.DefaultOrg: "default"}, SystemConnections: map[string]*integration.SystemConnection{"\x1e" + object + "\x1fcrm": conn}})
	store, left := &connections{owner: uuid.New()}, &rate{left: 100}
	g := tools.New(tools.Config{Live: integration.StaticLive(snap), Masker: secret.NewSet(nil), Connections: store, Budget: left,
		Systems: func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
			return connector.New(y, srv.URL, h, srv.Client())
		}})
	try := func(who uuid.UUID, fn, args string) (connector.Reading, string) {
		t.Helper()
		r, out, err := g.TrySystem(tenant.Background(), tools.SystemTry{Agent: "seller", Object: object, Owner: who, Own: integration.OwnSystems{"crm": y}}, "crm", fn, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return r, out
	}
	if r, out := try(alice, "deals", `{}`); out != "ok" || r.Status != 200 || strings.Join(r.Notice.Absent, " ") != "deals.sum" || r.Doc == nil {
		t.Fatalf("%s %+v", out, r)
	}
	before := requests.Load()
	if _, out := try(alice, "close", `{"id":"1"}`); !strings.HasPrefix(out, "denied_") {
		t.Errorf("a change: %s", out)
	}
	if _, out := try(uuid.New(), "deals", `{}`); out != "denied_"+integration.ReasonOtherOwner {
		t.Errorf("somebody else: %s", out)
	}
	keep := conn.Functions["deals"]
	conn.Functions["deals"] = integration.Agreed{Digest: "another", Effect: "read"}
	if _, out := try(alice, "deals", `{}`); out != "denied_"+integration.ReasonFunctionChanged {
		t.Errorf("another request: %s", out)
	}
	conn.Functions["deals"] = keep
	conn.State = integration.ConnectionRevoked
	if _, out := try(alice, "deals", `{}`); out != "denied_"+integration.ReasonRevoked {
		t.Errorf("taken back: %s", out)
	}
	conn.State = "ok"
	left.left = 0
	if _, out := try(alice, "deals", `{}`); out != "denied_"+integration.ReasonRateLimited {
		t.Errorf("over the limit: %s", out)
	}
	left.left = 100
	if requests.Load() != before || others.Load() != 0 {
		t.Errorf("%d requests left that should not, %d of them change", requests.Load()-before, others.Load())
	}
	for _, tc := range []struct {
		status     int
		body, want string
	}{{500, "", "http_5xx"}, {404, `{}`, "http_4xx"}, {302, "", "http_3xx"}, {200, "<html>", "invalid_json"}, {200, `{"items":[[1]]}`, "answer_path"}, {401, "", "http_4xx"}} {
		status, body = tc.status, tc.body
		if r, out := try(alice, "deals", `{}`); out != tc.want || r.Answer != nil {
			t.Errorf("%d %s: %s, want %s", tc.status, tc.body, out, tc.want)
		}
	}
	if len(store.refused) != 1 {
		t.Errorf("a refused key is marked %d times", len(store.refused))
	}
}
