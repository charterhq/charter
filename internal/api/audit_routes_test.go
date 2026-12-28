package api_test

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/audit"
)

// routeAudit says, for every route that changes something, the action of the audit log it writes
// (FR-030), or why it writes none. A new route that changes something fails TestRoutesOfTheAuditLog
// until whoever adds it says which. A refusal (403) of any route is written by the middleware.
var routeAudit = map[string]any{
	"POST /v1/auth/token":  audit.AuthLogin,
	"POST /v1/auth/logout": audit.AuthLogout,

	"PUT /v1/accounts/{id}/platform":          audit.AccountPlatform,
	"DELETE /v1/accounts/{id}/platform":       audit.AccountPlatform,
	"PUT /v1/tokens/{name}/owner":             audit.TokenOwner,
	"DELETE /v1/tokens/{name}/owner":          audit.TokenOwner,
	"PUT /v1/tokens/{name}/agents/{agent}":    audit.TokenAgents,
	"DELETE /v1/tokens/{name}/agents/{agent}": audit.TokenAgents,

	"POST /v1/operator/update/check":            "changes nothing: asks which releases are out",
	"POST /v1/operator/organizations":           audit.OrganizationCreate,
	"PUT /v1/operator/organizations/{id}/state": audit.OrganizationState,
	"PUT /v1/organization/state":                audit.OrganizationState,
	"POST /v1/organization/members":             audit.OrganizationMember,
	"PUT /v1/organization/members/{account}":    audit.OrganizationMember,
	"DELETE /v1/organization/members/{account}": audit.OrganizationMember,
	"PUT /v1/entitlements/overrides/{name}":     audit.EntitlementOverride,
	"DELETE /v1/entitlements/overrides/{name}":  audit.EntitlementOverride,

	"PUT /v1/secrets/{name}/value":    audit.SecretSet,
	"DELETE /v1/secrets/{name}/value": audit.SecretDelete,
	"POST /v1/secrets/rekey":          audit.SecretRekey,

	"PUT /v1/accesses/{name}/{integration}":          audit.AccessSet,
	"DELETE /v1/accesses/{name}/{integration}":       audit.AccessRevoked,
	"POST /v1/accesses/{name}/{integration}/check":   audit.AccessChecked,
	"POST /v1/accesses/{name}/{integration}/consent": audit.AccessConsented,
	"POST /v1/integrations/apply":                    audit.IntegrationsApply,

	"POST /v1/webhooks/{id}":                                                      "an event of a system: the journal of the webhook keeps it",
	"POST /v1/webhooks/{id}/{key}":                                                "an event of a system: the journal of the webhook keeps it",
	"PUT /v1/agents/{name}/webhooks/{connection}/{source}/key":                    audit.WebhookKeySet,
	"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/key":                 audit.WebhookKeyRevoke,
	"DELETE /v1/agents/{name}/webhooks/{connection}/{source}/events":              audit.WebhookClear,
	"POST /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}/replay": audit.WebhookReplay,

	"POST /v1/agents/{name}/settings/preview": "changes nothing: says what saving would do",
	"POST /v1/agents/{name}/settings":         audit.PackagePublish,
	"POST /v1/agents/{name}/channels":         "a code on its way gives nothing: audit.ChannelConfirm is when it comes back",
	"POST /v1/agents/{name}/channels/confirm": audit.ChannelConfirm,
	"PUT /v1/organization/settings":           audit.OrganizationSettings,

	"POST /v1/packages":                             audit.PackagePublish,
	"DELETE /v1/skills/snapshots":                   audit.SkillsForget,
	"POST /v1/eval":                                 audit.EvalRun,
	"PATCH /v1/agents/{name}":                       audit.AgentSettings,
	"POST /v1/agents/{name}/transfer":               audit.AgentTransfer,
	"POST /v1/agents/{name}/pause":                  audit.Switch,
	"POST /v1/agents/{name}/stop":                   audit.Switch,
	"POST /v1/agents/{name}/resume":                 audit.Switch,
	"PUT /v1/agents/{name}/connections/{c}/live":    audit.ConnectionLive,
	"DELETE /v1/agents/{name}/connections/{c}/live": audit.ConnectionRevoke,
	"POST /v1/runs/{id}/cancel":                     audit.RunCancel,

	"POST /v1/agents/{agent}/objects":   audit.ObjectCreate,
	"PATCH /v1/objects/{id}":            audit.ObjectUpdate,
	"DELETE /v1/objects/{id}":           audit.ObjectUpdate,
	"PUT /v1/objects/{id}/members":      audit.ObjectMembers,
	"POST /v1/objects/{id}/transitions": audit.ObjectTransition,
	"POST /v1/objects/{id}/runs":        audit.ObjectRun,
	"POST /v1/objects/{id}/prepare":     audit.ObjectPrepare,
	"DELETE /v1/objects/{id}/prepare":   audit.ObjectPrepareStop,
	"POST /v1/objects/{id}/answers":     audit.ObjectAnswer,
	"POST /v1/agents/{name}/draft":      audit.DraftOpen,

	"POST /v1/systems/{name}/stop":                      audit.SystemStop,
	"POST /v1/systems/{name}/resume":                    audit.SystemResume,
	"PUT /v1/me/systems/{system}":                       audit.LinkKeySet,
	"PATCH /v1/me/systems/{system}/functions":           audit.SystemSwitched,
	"PATCH /v1/organization/systems/{system}/functions": audit.SystemClosed,
	"POST /v1/organization/systems/check":               "keeps nothing: audit.KeyRejected is a key the server does not take",
	"POST /v1/organization/systems/sign-in":             audit.SignInClient,
	"POST /v1/organization/systems/sign-in-app":         "changes nothing: it says how to make an application",
	"POST /v1/organization/systems/{system}/sign-in":    audit.SignInClient,
	"POST /v1/organization/systems":                     audit.SystemAdded,
	"PATCH /v1/organization/systems/{system}":           audit.SystemEdited,
	"DELETE /v1/organization/systems/{system}":          audit.SystemRemoved,
	"POST /v1/me/sign-ins":                              audit.SignInClient,
	"POST /v1/me/sign-ins/{id}/return":                  "keeps no key yet: audit.KeySet and audit.KeyReplaced tell of the one that is made of it",
	"POST /v1/me/keys":                                  audit.KeySet,
	"PATCH /v1/me/keys/{id}":                            audit.KeyRenamed,
	"PUT /v1/me/keys/{id}":                              audit.KeyReplaced,
	"POST /v1/me/keys/{id}/check":                       audit.KeyChecked,
	"DELETE /v1/me/keys/{id}":                           audit.KeyDeleted,
	"DELETE /v1/organization/keys/{id}":                 audit.KeyRevoked,

	"PUT /v1/agents/{name}/systems/{system}":          audit.AccessSet,
	"DELETE /v1/agents/{name}/systems/{system}":       audit.AccessRevoked,
	"POST /v1/agents/{name}/systems/{system}/consent": audit.AccessConsented,
	"POST /v1/agents/{name}/systems/{system}/try":     audit.AccessChecked,
	"POST /v1/agents/{name}/systems/{system}/check":   audit.AccessChecked,

	"POST /v1/agents/{name}/trials":      audit.EvalRun,
	"POST /v1/objects/{id}/draft/trials": audit.EvalRun,

	"POST /v1/agents/{name}/conversations":             "work, not administration: the run and its journal tell of it",
	"PATCH /v1/conversations/{id}":                     "a person's own talk; an administrator reading it is audit.ConversationRead",
	"POST /v1/conversations/{id}/messages":             "work, not administration: the run and its journal tell of it",
	"POST /v1/conversations/{id}/stop":                 audit.RunCancel,
	"PUT /v1/conversations/{id}/messages/{seq}/rating": "work, not administration: the journal of the run keeps the rating",

	"POST /v1/objects/{id}/draft/rebase":  audit.DraftRebase,
	"POST /v1/objects/{id}/draft/resolve": "work on an object: its stream of events keeps who decided what",
	"POST /v1/objects/{id}/draft/reset":   "work on an object: its stream of events keeps who changed what",

	"POST /v1/launches/{source}":                                     "work, not administration: the run and its journal tell of it",
	"POST /v1/hooks/{agent}/{connection}/{source}":                   "work, not administration: the run and its journal tell of it",
	"POST /v1/conversations/{agent}/{connection}/{source}":           "work, not administration: the run and its journal tell of it",
	"POST /v1/agents/{name}/scenarios/{scenario}/call":               "work, not administration: the run and its journal tell of it",
	"POST /v1/waits/{id}/resolve":                                    "the decision is in the journal of the run; what the agent does after it is written as the agent's on behalf of who decided",
	"POST /v1/waits/{id}/preview":                                    "a read: nothing is written",
	"PATCH /v1/objects/{id}/state":                                   "work on an object: its stream of events keeps who changed what",
	"PATCH /v1/objects/{id}/draft/steps":                             "work on an object: its stream of events keeps who changed what",
	"POST /v1/objects/{id}/conversations":                            "work on an object: its stream of events keeps it",
	"PATCH /v1/objects/{id}/conversations/{cid}":                     "work on an object: its stream of events keeps it",
	"POST /v1/objects/{id}/conversations/{cid}/messages":             "work on an object: its stream of events keeps it",
	"PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating": "work on an object: its stream of events keeps it",
	"POST /v1/objects/{id}/conversations/{cid}/files":                "work on an object: its stream of events keeps it",
	"DELETE /v1/objects/{id}/files/{fid}":                            "work on an object: its stream of events keeps it",
}

func TestRoutesOfTheAuditLog(t *testing.T) {
	for route := range routeTable {
		method, _, _ := strings.Cut(route, " ")
		if method == "GET" || method == "*" || route == "GET /v1/auth/callback" {
			continue
		}
		why, ok := routeAudit[route]
		switch v := why.(type) {
		case audit.Action:
		case string:
			if v == "" {
				t.Errorf("%s writes no row and says not why", route)
			}
		default:
			if !ok {
				t.Errorf("%s changes something: name its action of the audit log in routeAudit, or why it has none", route)
			}
		}
	}
	for route := range routeAudit {
		if _, ok := routeTable[route]; !ok {
			t.Errorf("routeAudit names %s, which is no route", route)
		}
	}
}
