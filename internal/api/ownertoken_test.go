package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/testdb"
)

// A token with an owner publishes as its owner: a new name becomes the owner's, a name of someone
// else is 409 name_taken without the owner named, another owner in ?owner= is refused, a platform
// token and the service account take no owner, and an unbound token is a service token again.
func TestOwnerToken(t *testing.T) {
	pool := testdb.New(t)
	jane := testdb.Account(t, pool, "https://idp.example.com", "jane-sub", "jane.doe")
	john := testdb.Account(t, pool, "https://idp.example.com", "john-sub", "john.roe")
	s := &api.Server{Pool: pool, Tokens: map[string]string{"ops-token": "ops", "jane-ci-token": "jane-ci", "john-ci-token": "john-ci"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default()}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	send := func(token, method, path string, body []byte) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	bind := func(token string, id any) (int, map[string]any) {
		b, _ := json.Marshal(map[string]any{"account": id})
		return send("ops-token", "PUT", "/v1/tokens/"+token+"/owner", b)
	}
	if code, out := bind("ops", john.String()); code != http.StatusUnprocessableEntity || out["code"] != "platform_token" {
		t.Fatalf("a platform token: %d %v", code, out)
	}
	if code, out := bind("john-ci", testdb.Service(t, pool).String()); code != http.StatusUnprocessableEntity || out["code"] != "service_account" {
		t.Fatalf("the service account: %d %v", code, out)
	}
	if code, _ := send("john-ci-token", "PUT", "/v1/tokens/john-ci/owner", nil); code != http.StatusForbidden {
		t.Fatalf("a token binds itself: %d", code)
	}
	for tok, id := range map[string]string{"john-ci": john.String(), "jane-ci": jane.String()} {
		if code, out := bind(tok, id); code != http.StatusOK {
			t.Fatalf("bind %s: %d %v", tok, code, out)
		}
	}

	archive, err := pkg.Pack(copyExample(t))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := send("john-ci-token", "POST", "/v1/packages?owner="+jane.String(), archive); code != http.StatusForbidden {
		t.Fatalf("john's token names jane as the owner: %d %v", code, out)
	}
	code, out := send("john-ci-token", "POST", "/v1/packages", archive)
	if code != http.StatusOK || out["owner"] != john.String() || out["new"] != true {
		t.Fatalf("john's token publishes a new name: %d %v", code, out)
	}
	// a publication of an owner grants nothing: the connection runs in shadow on the journal only
	if cs, _ := out["connections"].([]any); len(cs) != 1 || cs[0].(map[string]any)["effective"] != "ungranted" {
		t.Fatalf("connections of an owner's publication: %v", out["connections"])
	}
	code, out = send("jane-ci-token", "POST", "/v1/packages?dry_run=true", archive)
	if code != http.StatusConflict || out["code"] != "name_taken" || bytes.Contains([]byte(out["error"].(string)), []byte("john")) {
		t.Fatalf("jane's token over john's agent: %d %v", code, out)
	}
	if code, out := send("jane-ci-token", "POST", "/v1/eval?scenario=classify&case=refund", archive); code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("jane's token evaluates john's agent: %d %v", code, out)
	}
	if code, out := send("jane-ci-token", "GET", "/v1/agents/ticket-triage", nil); code != http.StatusNotFound {
		t.Fatalf("jane's token reads john's agent: %d %v", code, out)
	}
	if code, out := send("john-ci-token", "GET", "/v1/agents/ticket-triage", nil); code != http.StatusOK {
		t.Fatalf("john's token reads his agent: %d %v", code, out)
	}
	// unbound: a service token again
	if code, _ := send("ops-token", "DELETE", "/v1/tokens/jane-ci/owner", nil); code != http.StatusOK {
		t.Fatalf("unbind: %d", code)
	}
	if code, _ := send("jane-ci-token", "POST", "/v1/packages?dry_run=true", archive); code != http.StatusForbidden {
		t.Fatalf("an unbound token publishes: %d", code)
	}
}
