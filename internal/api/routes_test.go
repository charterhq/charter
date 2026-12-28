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
	classTalk     routeClass = "talk"     // the person of the talk; an administrator reads it (TestTalk)
	classApplier  routeClass = "applier"  // the platform or CHARTER_REGISTRY_APPLIERS
	classOperator routeClass = "operator" // the operator of the installation only (spec 022)
	classAdmin    routeClass = "admin"    // the administrators of the organization of the request
)

// routeTable is every route of the API with its class. A route the router serves and the table does
// not name fails TestRouteTable, and so does a row with no route: a new route cannot slip past the
// isolation matrix, which is built from this table.
var routeTable = map[string]routeClass{
	"GET /healthz": classPublic,
	"GET /readyz":  classPublic,
	"GET /ui":      classPublic,
	"* /ui/*":      classPublic,

	"GET /v1/auth/config":                     classPublic,
	"GET /v1/auth/login":                      classPublic,
	"GET /v1/auth/callback":                   classPublic,
	"POST /v1/auth/token":                     classPublic,
	"GET /v1/oauth/callback/{as}":             classPublic, // the browser may come by another name of this computer, the handler looks at the session
	"GET /v1/oauth/callback/{as}/{id}":        classPublic, // the same, a sign-in with an address of its own
	"POST /v1/auth/logout":                    classPublic,
	"GET /v1/me":                              classOwn,
	"GET /v1/entitlements":                    classOwn,
	"GET /v1/organization":                    classOwn,
	"GET /v1/status":                          classOperator,
	"GET /v1/operator/update":                 classOperator,
	"POST /v1/operator/update/check":          classOperator,
	"GET /v1/accounts":                        classOperator,
	"PUT /v1/accounts/{id}/platform":          classOperator,
	"DELETE /v1/accounts/{id}/platform":       classOperator,
	"PUT /v1/tokens/{name}/owner":             classOperator,
	"DELETE /v1/tokens/{name}/owner":          classOperator,
	"GET /v1/tokens/{name}/agents":            classAdmin,
	"PUT /v1/tokens/{name}/agents/{agent}":    classAdmin,
	"DELETE /v1/tokens/{name}/agents/{agent}": classAdmin,

	"POST /v1/launches/{source}":                           classAccept,
	"POST /v1/hooks/{agent}/{connection}/{source}":         classAccept,
	"POST /v1/conversations/{agent}/{connection}/{source}": classAccept,
	"POST /v1/agents/{name}/scenarios/{scenario}/call":     classAccept,

	"GET /v1/agents/{name}/settings":          classAgent,
	"POST /v1/agents/{name}/settings/preview": classAgent,
	"POST /v1/agents/{name}/settings":         classAgent,
	"POST /v1/agents/{name}/channels":         classAgent,
	"POST /v1/agents/{name}/channels/confirm": classAgent,
	"PUT /v1/organization/settings":           classAdmin,

	"GET /v1/chat":                                     classOwn,
	"POST /v1/agents/{name}/draft":                     classAgent,
	"POST /v1/agents/{name}/conversations":             classOwn,
	"GET /v1/conversations/{id}":                       classTalk,
	"PATCH /v1/conversations/{id}":                     classTalk,
	"GET /v1/conversations/{id}/messages":              classTalk,
	"GET /v1/conversations/{id}/memory":                classTalk,
	"POST /v1/conversations/{id}/messages":             classTalk,
	"GET /v1/conversations/{id}/events":                classTalk,
	"POST /v1/conversations/{id}/stop":                 classTalk,
	"PUT /v1/conversations/{id}/messages/{seq}/rating": classTalk,
	"GET /v1/waits/{id}":                               classObject,
	"GET /v1/objects/{id}/draft":                       classObject,
	"GET /v1/objects/{id}/draft/files":                 classObject,
	"GET /v1/objects/{id}/draft/steps":                 classObject,
	"PATCH /v1/objects/{id}/draft/steps":               classObject,
	"POST /v1/objects/{id}/draft/rebase":               classObject,
	"POST /v1/objects/{id}/draft/resolve":              classObject,
	"POST /v1/objects/{id}/draft/reset":                classObject,
	"GET /v1/agents":                                   classOwn,
	"GET /v1/agents/{name}":                            classOwn,
	"GET /v1/waits":                                    classOwn,
	"GET /v1/search":                                   classOwn,
	"GET /v1/agents/{name}/topology":                   classOwn,
	"GET /v1/agents/{name}/flow":                       classOwn,
	"GET /v1/agents/{name}/versions":                   classOwn,
	"GET /v1/agents/{name}/versions/{version}/files":   classOwn,
	"GET /v1/agents/{name}/examples":                   classAgent,
	"POST /v1/agents/{name}/trials":                    classAgent,
	"GET /v1/trials/{id}":                              classOwn,
	"GET /v1/objects/{id}/draft/examples":              classObject,
	"POST /v1/objects/{id}/draft/trials":               classObject,
	"GET /v1/objects/{id}/draft/trials":                classObject,
	"POST /v1/agents/{name}/transfer":                  classAdmin,
	"PUT /v1/agents/{name}/connections/{c}/live":       classAdmin,
	"DELETE /v1/agents/{name}/connections/{c}/live":    classAdmin,
	"POST /v1/agents/{name}/pause":                     classAgent,
	"POST /v1/agents/{name}/stop":                      classAgent,
	"PATCH /v1/agents/{name}":                          classAgent,
	"POST /v1/agents/{name}/resume":                    classAgent,
	"GET /v1/runs":                                     classOwn,
	"GET /v1/runs/{id}":                                classOwn,
	"POST /v1/runs/{id}/cancel":                        classAgent,
	"POST /v1/packages":                                classOwn,
	"DELETE /v1/skills/snapshots":                      classOperator,
	"POST /v1/eval":                                    classOwn,
	"POST /v1/waits/{id}/resolve":                      classObject,
	"POST /v1/waits/{id}/preview":                      classObject,

	"GET /v1/journal/runs":                          classOwn,
	"GET /v1/journal/runs/{id}":                     classOwn,
	"GET /v1/journal/runs/{id}/steps/{seq}/body":    classOwn,
	"GET /v1/journal/runs/{id}/steps/{seq}/context": classOwn,
	"GET /v1/journal/runs/{id}/neighbors":           classOwn,
	"GET /v1/journal/stats":                         classOwn,
	"GET /v1/journal/histogram":                     classOwn,
	"GET /v1/journal/facets":                        classOwn,

	"GET /v1/integrations/access":             classAgent,
	"GET /v1/systems":                         classOwn,
	"GET /v1/me/systems":                      classOwn,
	"GET /v1/me/systems/{system}":             classOwn,
	"PUT /v1/me/systems/{system}":             classOwn,
	"GET /v1/me/systems/{system}/functions":   classOwn,
	"PATCH /v1/me/systems/{system}/functions": classOwn,
	"POST /v1/me/sign-ins":                    classOwn,
	"GET /v1/me/sign-ins/{id}":                classOwn,
	"POST /v1/me/sign-ins/{id}/return":        classOwn,
	"GET /v1/me/keys":                         classOwn,
	"POST /v1/me/keys":                        classOwn,
	"PATCH /v1/me/keys/{id}":                  classOwn,
	"PUT /v1/me/keys/{id}":                    classOwn,
	"POST /v1/me/keys/{id}/check":             classOwn,
	"DELETE /v1/me/keys/{id}":                 classOwn,
	"POST /v1/systems/{name}/stop":            classOwn,
	"POST /v1/systems/{name}/resume":          classOwn,

	"GET /v1/agents/{name}/systems":                   classAgent,
	"GET /v1/agents/{name}/systems/{system}":          classAgent,
	"PUT /v1/agents/{name}/systems/{system}":          classAgent,
	"DELETE /v1/agents/{name}/systems/{system}":       classAgent,
	"POST /v1/agents/{name}/systems/{system}/consent": classAgent,
	"POST /v1/agents/{name}/systems/{system}/try":     classAgent,
	"POST /v1/agents/{name}/systems/{system}/check":   classAgent,

	"GET /v1/agents/{name}/integrations": classAgent,

	"POST /v1/webhooks/{id}":                                                      classPublic,
	"POST /v1/webhooks/{id}/{key}":                                                classPublic,
	"GET /v1/agents/{name}/webhooks":                                              classAgent,
	"PUT /v1/agents/{name}/webhooks/{connection}/{source}/key":                    classAgent,
	"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/key":                 classAgent,
	"GET /v1/agents/{name}/webhooks/{connection}/{source}/events":                 classAgent,
	"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/events":              classAgent,
	"GET /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}":         classAgent,
	"POST /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}/replay": classAgent,

	"PUT /v1/accesses/{name}/{integration}":          classAgent,
	"DELETE /v1/accesses/{name}/{integration}":       classAgent,
	"POST /v1/accesses/{name}/{integration}/check":   classAgent,
	"POST /v1/accesses/{name}/{integration}/consent": classAgent,
	"GET /v1/accesses/{name}/{integration}/preview":  classAgent,
	"GET /v1/integrations/servers":                   classOperator,
	"GET /v1/integrations/events":                    classOperator,
	"POST /v1/integrations/apply":                    classApplier,

	"GET /v1/secrets":                          classOperator,
	"GET /v1/secrets/{name}":                   classOperator,
	"PUT /v1/secrets/{name}/value":             classOperator,
	"DELETE /v1/secrets/{name}/value":          classOperator,
	"GET /v1/entitlements/overrides":           classAdmin,
	"PUT /v1/entitlements/overrides/{name}":    classAdmin,
	"DELETE /v1/entitlements/overrides/{name}": classAdmin,
	"PUT /v1/organization/state":               classAdmin,
	"GET /v1/audit":                            classAdmin,
	"GET /v1/audit/export":                     classAdmin,
	"GET /v1/operator/audit":                   classOperator,
	"GET /v1/operator/audit/export":            classOperator,
	"POST /v1/secrets/rekey":                   classOperator,

	"GET /v1/operator/organizations":                    classOperator,
	"POST /v1/operator/organizations":                   classOperator,
	"PUT /v1/operator/organizations/{id}/state":         classOperator,
	"GET /v1/organization/members":                      classAdmin,
	"POST /v1/organization/members":                     classAdmin,
	"PUT /v1/organization/members/{account}":            classAdmin,
	"DELETE /v1/organization/members/{account}":         classAdmin,
	"GET /v1/organization/catalog":                      classAdmin,
	"POST /v1/organization/systems/check":               classAdmin,
	"POST /v1/organization/systems/sign-in":             classAdmin,
	"POST /v1/organization/systems/sign-in-app":         classAdmin,
	"GET /v1/organization/systems/{system}/sign-in-app": classAdmin,
	"POST /v1/organization/systems/{system}/sign-in":    classAdmin,
	"POST /v1/organization/systems":                     classAdmin,
	"GET /v1/organization/systems/{system}":             classAdmin,
	"PATCH /v1/organization/systems/{system}":           classAdmin,
	"DELETE /v1/organization/systems/{system}":          classAdmin,
	"GET /v1/organization/systems/{system}/functions":   classAdmin,
	"PATCH /v1/organization/systems/{system}/functions": classAdmin,
	"GET /v1/organization/keys":                         classAdmin,
	"DELETE /v1/organization/keys/{id}":                 classAdmin,

	"POST /v1/agents/{agent}/objects":                                classOwn,
	"GET /v1/agents/{agent}/objects":                                 classOwn,
	"GET /v1/objects/{id}":                                           classObject,
	"PATCH /v1/objects/{id}":                                         classObject,
	"DELETE /v1/objects/{id}":                                        classObject,
	"PATCH /v1/objects/{id}/state":                                   classObject,
	"PUT /v1/objects/{id}/members":                                   classObject,
	"POST /v1/objects/{id}/transitions":                              classObject,
	"POST /v1/objects/{id}/runs":                                     classObject,
	"POST /v1/objects/{id}/prepare":                                  classObject,
	"DELETE /v1/objects/{id}/prepare":                                classObject,
	"POST /v1/objects/{id}/answers":                                  classObject,
	"GET /v1/objects/{id}/events":                                    classObject,
	"POST /v1/objects/{id}/conversations":                            classObject,
	"PATCH /v1/objects/{id}/conversations/{cid}":                     classObject,
	"GET /v1/objects/{id}/conversations/{cid}/messages":              classObject,
	"GET /v1/objects/{id}/conversations/{cid}/memory":                classObject,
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
