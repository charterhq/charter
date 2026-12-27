package api_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/releases"
)

// TestUpdateIsForThePlatform: which releases are out is the business of the operator, not of an organization.
func TestUpdateIsForThePlatform(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	jane := login(t, e, p, "jane.doe", "/")
	p.groups["pat.lee"] = []string{"charter-platform"}
	pat := login(t, e, p, "pat.lee", "/")
	code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Alpha", "slug": "alpha", "admin": map[string]string{"issuer": p.srv.URL, "subject": "sub-jane.doe", "username": "jane.doe"}})
	alpha, _ := out["id"].(string)
	if code != http.StatusCreated {
		t.Fatalf("create alpha: %d %v", code, out)
	}
	e.s.Version, e.s.Folder = "v0.41.0", "/home/olya/charter"
	e.s.Releases = releases.New("v0.41.0", false, slog.Default())

	const get, check = "/v1/operator/update", "/v1/operator/update/check"
	if code, out := jane.in(t, alpha, "GET", get, nil); code != http.StatusForbidden {
		t.Errorf("an administrator of an organization: %d %v", code, out)
	}
	if code, out := jane.in(t, alpha, "POST", check, nil); code != http.StatusForbidden {
		t.Errorf("an administrator of an organization checks: %d %v", code, out)
	}
	if code, out := call(t, e, "GET", get, "hook-token", nil); code != http.StatusForbidden {
		t.Errorf("a service token: %d %v", code, out)
	}
	if code, out := pat.do(t, "GET", get, nil, false); code != http.StatusOK {
		t.Errorf("a person of the platform: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", check, "platform-token", nil); code != http.StatusConflict || out["code"] != "check_off" {
		t.Errorf("a check that is off: %d %v", code, out)
	}
	code, out = call(t, e, "GET", get, "platform-token", nil)
	got, _ := json.Marshal(out)
	want := `{"check":"off","check_failed":false,"checked_at":null,"folder":"/home/olya/charter","how":"installer","level":null,"more":false,"releases":[],"version":"v0.41.0"}`
	if code != http.StatusOK || string(got) != want {
		t.Errorf("%d %s", code, got)
	}
	e.s.Folder = ""
	if _, out := call(t, e, "GET", get, "platform-token", nil); out["how"] != "manual" || out["folder"] != nil {
		t.Errorf("without the installer: %v", out)
	}
}
