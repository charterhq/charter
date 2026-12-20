package integration_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func endpointsFile(endpoints string) string {
	return `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: wiki-token, ref: "env:CHARTER_SECRET_WIKI", origin: "https://wiki.example.com"}
  - {name: per-agent, ref: "env:CHARTER_SECRET_{agent}", origin: "https://wiki.example.com"}
http_endpoints:
` + endpoints
}

// Endpoints of the file go to the registry: the origin, the key header, prefixes and agents; the names
// they let in are taken; the key is read as for a server; a bad endpoint is refused with its path.
func TestEndpoints(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	t.Setenv("CHARTER_SECRET_WIKI", "wiki-key-0123456789")
	good := `  - name: wiki
    url: https://WIKI.example.com/
    auth: {type: header, scheme: Bearer, secret: wiki-token}
    prefixes: [/rest/api/content/, /download/attachments/]
    agents: [req-review]
  - name: everything
    url: https://wiki.example.com
    auth: {type: header, header: X-Api-Key, secret: wiki-token}
    prefixes: [/]
`
	res, e := apply(t, pool, endpointsFile(good), platform, integration.Options{})
	if e != nil || !res.Applied || len(res.Endpoints) != 2 {
		t.Fatalf("apply: %+v %+v", res, e)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "everything: prefix /") }) {
		t.Fatalf("prefix / without a warning: %v", res.Warnings)
	}
	snap, err := integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	w := snap.Endpoints["wiki"]
	if w == nil || w.Origin != "https://wiki.example.com:443" || !slices.Equal(w.Prefixes, []string{"/rest/api/content/", "/download/attachments/"}) ||
		!w.Admits(access.DefaultAgent("req-review")) || w.Admits(access.DefaultAgent("someone-else")) {
		t.Fatalf("endpoint wiki: %+v", w)
	}
	if got := snap.EndpointsOf(access.DefaultAgent("req-review")); !slices.Equal(got, []string{"wiki"}) {
		t.Fatalf("endpoints of req-review: %v", got)
	}
	if has, err := snap.HasKeys(ctx, nil, "req-review"); err != nil || !has {
		t.Fatalf("a name an endpoint lets in is not taken: %v %v", has, err)
	}
	store, err := secret.NewStore(secret.StoreConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if k, err := snap.EndpointKey(ctx, store, w); err != nil || k.Name != "Authorization" || k.Value != "Bearer wiki-key-0123456789" {
		t.Fatalf("key of wiki: %+v %v", k, err)
	}
	if k, err := snap.EndpointKey(ctx, store, snap.Endpoints["everything"]); err != nil || k.Name != "X-Api-Key" || k.Value != "wiki-key-0123456789" {
		t.Fatalf("key of everything: %+v %v", k, err)
	}
	// the file drops them: they go
	if res, e = apply(t, pool, endpointsFile("  []\n"), platform, integration.Options{}); e != nil {
		t.Fatalf("drop: %+v", e)
	}
	if snap, _ = integration.LoadSnapshot(ctx, pool); len(snap.Endpoints) != 0 {
		t.Fatalf("endpoints left: %v", snap.Endpoints)
	}

	for _, tc := range []struct{ name, endpoint, path string }{
		{"path in url", "{name: w, url: https://wiki.example.com/rest, auth: {type: header, secret: wiki-token}, prefixes: [/a/]}", ".url"},
		{"plain http", "{name: w, url: http://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a/]}", ".url"},
		{"other origin", "{name: w, url: https://evil.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a/]}", ".auth.secret"},
		{"no auth", "{name: w, url: https://wiki.example.com, auth: {type: none}, prefixes: [/a/]}", ".auth.type"},
		{"key per agent", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: per-agent}, prefixes: [/a/]}", ".auth.secret"},
		{"no secret", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: nope}, prefixes: [/a/]}", ".auth.secret"},
		{"no prefixes", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: []}", ".prefixes"},
		{"relative prefix", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [a/]}", ".prefixes[0]"},
		{"dot segment", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a/../b/]}", ".prefixes[0]"},
		{"escape", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a%2fb/]}", ".prefixes[0]"},
		{"query", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: ['/a?x=1']}", ".prefixes[0]"},
		{"empty segment", "{name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a//b/]}", ".prefixes[0]"},
		{"bad header", "{name: w, url: https://wiki.example.com, auth: {type: header, header: Host, secret: wiki-token}, prefixes: [/a/]}", ".auth.header"},
	} {
		_, e := apply(t, pool, endpointsFile("  - "+tc.endpoint+"\n"), platform, integration.Options{DryRun: true})
		if e == nil || !slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return p.Path == "http_endpoints[0]"+tc.path }) {
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
	twice := "  - {name: w, url: https://wiki.example.com, auth: {type: header, secret: wiki-token}, prefixes: [/a/]}\n"
	if _, e := apply(t, pool, endpointsFile(twice+twice), platform, integration.Options{DryRun: true}); e == nil ||
		!slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return p.Path == "http_endpoints[1].name" }) {
		t.Errorf("a name twice: %+v", e)
	}
}
