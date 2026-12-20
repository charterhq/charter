package api_test

import (
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/api"
)

// routeClass says who may call a route (contracts/api.md, research R4).
type routeClass string

const (
	classPublic   routeClass = "public"   // anyone; the route checks what it needs itself
	classAccept   routeClass = "accept"   // bearer only: hands in runs
	classOwn      routeClass = "own"      // the answer is cut to the scope of the caller
	classAgent    routeClass = "agent"    // the owner of the agent or the platform
	classObject   routeClass = "object"   // the owner of the agent, a member of the object or the platform
	classApplier  routeClass = "applier"  // the platform or CHARTER_REGISTRY_APPLIERS
	classPlatform routeClass = "platform" // the platform only
)

// routeTable is every route of the API with its class. A route the router serves and the table does
// not name fails TestRouteTable, and so does a row with no route: a new route cannot slip past the
// isolation matrix, which is built from this table.
var routeTable = map[string]routeClass{
	"GET /healthz": classPublic,
	"GET /ui":      classPublic,
	"* /ui/*":      classPublic,

	"GET /v1/auth/config":                     classPublic,
	"GET /v1/auth/login":                      classPublic,
	"GET /v1/auth/callback":                   classPublic,
	"POST /v1/auth/token":                     classPublic,
	"POST /v1/auth/logout":                    classPublic,
	"GET /v1/me":                              classOwn,
	"GET /v1/entitlements":                    classOwn,
	"GET /v1/organization":                    classOwn,
	"GET /v1/status":                          classPlatform,
	"GET /v1/accounts":                        classPlatform,
	"PUT /v1/accounts/{id}/platform":          classPlatform,
	"DELETE /v1/accounts/{id}/platform":       classPlatform,
	"PUT /v1/tokens/{name}/owner":             classPlatform,
	"DELETE /v1/tokens/{name}/owner":          classPlatform,
	"GET /v1/tokens/{name}/agents":            classPlatform,
	"PUT /v1/tokens/{name}/agents/{agent}":    classPlatform,
	"DELETE /v1/tokens/{name}/agents/{agent}": classPlatform,

	"POST /v1/launches/{source}":                           classAccept,
	"POST /v1/hooks/{agent}/{connection}/{source}":         classAccept,
	"POST /v1/conversations/{agent}/{connection}/{source}": classAccept,
	"POST /v1/agents/{name}/scenarios/{scenario}/call":     classAccept,

	"GET /v1/agents":                                 classOwn,
	"GET /v1/agents/{name}":                          classOwn,
	"GET /v1/waits":                                  classOwn,
	"GET /v1/search":                                 classOwn,
	"GET /v1/agents/{name}/topology":                 classOwn,
	"GET /v1/agents/{name}/flow":                     classOwn,
	"GET /v1/agents/{name}/versions":                 classOwn,
	"GET /v1/agents/{name}/versions/{version}/files": classOwn,
	"POST /v1/agents/{name}/transfer":                classPlatform,
	"PUT /v1/agents/{name}/connections/{c}/live":     classPlatform,
	"DELETE /v1/agents/{name}/connections/{c}/live":  classPlatform,
	"POST /v1/agents/{name}/pause":                   classAgent,
	"POST /v1/agents/{name}/stop":                    classAgent,
	"PATCH /v1/agents/{name}":                        classAgent,
	"POST /v1/agents/{name}/resume":                  classAgent,
	"GET /v1/runs":                                   classOwn,
	"GET /v1/runs/{id}":                              classOwn,
	"POST /v1/runs/{id}/cancel":                      classAgent,
	"POST /v1/packages":                              classOwn,
	"DELETE /v1/skills/snapshots":                    classPlatform,
	"POST /v1/eval":                                  classOwn,
	"POST /v1/waits/{id}/resolve":                    classObject,

	"GET /v1/journal/runs":                          classOwn,
	"GET /v1/journal/runs/{id}":                     classOwn,
	"GET /v1/journal/runs/{id}/steps/{seq}/body":    classOwn,
	"GET /v1/journal/runs/{id}/steps/{seq}/context": classOwn,
	"GET /v1/journal/runs/{id}/neighbors":           classOwn,
	"GET /v1/journal/stats":                         classOwn,
	"GET /v1/journal/histogram":                     classOwn,
	"GET /v1/journal/facets":                        classOwn,

	"GET /v1/integrations/access": classAgent,

	"GET /v1/agents/{name}/integrations":             classAgent,
	"PUT /v1/accesses/{name}/{integration}":          classAgent,
	"DELETE /v1/accesses/{name}/{integration}":       classAgent,
	"POST /v1/accesses/{name}/{integration}/check":   classAgent,
	"POST /v1/accesses/{name}/{integration}/consent": classAgent,
	"GET /v1/accesses/{name}/{integration}/preview":  classAgent,
	"GET /v1/integrations/servers":                   classPlatform,
	"GET /v1/integrations/events":                    classPlatform,
	"POST /v1/integrations/apply":                    classApplier,

	"GET /v1/secrets":                          classPlatform,
	"GET /v1/secrets/{name}":                   classPlatform,
	"PUT /v1/secrets/{name}/value":             classPlatform,
	"DELETE /v1/secrets/{name}/value":          classPlatform,
	"GET /v1/entitlements/overrides":           classPlatform,
	"PUT /v1/entitlements/overrides/{name}":    classPlatform,
	"DELETE /v1/entitlements/overrides/{name}": classPlatform,
	"PUT /v1/organization/state":               classPlatform,
	"POST /v1/secrets/rekey":                   classPlatform,

	"POST /v1/agents/{agent}/objects":                                classOwn,
	"GET /v1/agents/{agent}/objects":                                 classOwn,
	"GET /v1/objects/{id}":                                           classObject,
	"PATCH /v1/objects/{id}":                                         classObject,
	"DELETE /v1/objects/{id}":                                        classObject,
	"PATCH /v1/objects/{id}/state":                                   classObject,
	"PUT /v1/objects/{id}/members":                                   classObject,
	"POST /v1/objects/{id}/transitions":                              classObject,
	"POST /v1/objects/{id}/runs":                                     classObject,
	"GET /v1/objects/{id}/events":                                    classObject,
	"POST /v1/objects/{id}/conversations":                            classObject,
	"PATCH /v1/objects/{id}/conversations/{cid}":                     classObject,
	"GET /v1/objects/{id}/conversations/{cid}/messages":              classObject,
	"POST /v1/objects/{id}/conversations/{cid}/messages":             classObject,
	"PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating": classObject,
	"POST /v1/objects/{id}/conversations/{cid}/files":                classObject,
	"GET /v1/objects/{id}/files/{fid}":                               classObject,
	"DELETE /v1/objects/{id}/files/{fid}":                            classObject,
}

// routes walks the router of a server with every optional route on: OIDC with an issuer.
func routes(t *testing.T) []string {
	t.Helper()
	s := &api.Server{OIDC: &api.OIDC{Issuer: "http://idp.invalid", ClientID: "charter", ClientSecret: "s",
		RedirectURL: "http://charter.invalid/v1/auth/callback"}}
	rt, ok := s.Handler().(chi.Routes)
	if !ok {
		t.Fatal("the handler is not a chi router")
	}
	seen := map[string]bool{}
	err := chi.Walk(rt, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		if strings.HasSuffix(route, "/*") && !strings.HasPrefix(route, "/v1/") {
			key = "* " + route // a mount answers every method
		}
		seen[key] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestRouteTable(t *testing.T) {
	served := map[string]bool{}
	for _, r := range routes(t) {
		served[r] = true
		if _, ok := routeTable[r]; !ok {
			t.Errorf("%s is not in routeTable: give it a class (contracts/api.md)", r)
		}
	}
	for r := range routeTable {
		if !served[r] {
			t.Errorf("routeTable names %s, the router does not serve it", r)
		}
	}
}
