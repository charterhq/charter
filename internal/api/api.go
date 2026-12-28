// Package api is the HTTP API of the core.
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/releases"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/scripts"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/skills"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webui"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server serves /v1.
type Server struct {
	// Points are the action points of entitlements (spec 021); nil allows everything.
	Points *entitlement.Points
	// Scripts is the status of package scripts; nil – no runner listener on this installation.
	Scripts interface {
		Status(ctx context.Context) (scripts.Status, error)
	}
	// ScriptRules are what the installation allows of package scripts; nil refuses packages with them.
	ScriptRules *publish.ScriptRules
	Pool        *pgxpool.Pool
	Engine      *run.Engine
	// Tokens maps a bearer token to the caller name: drivers, CI, agentctl. People log in through OIDC.
	Tokens map[string]string
	// OIDC opens browser sessions (people through the provider, the platform with its tokens); nil
	// means bearer tokens only and no UI login.
	OIDC *OIDC
	// Formats are the webhook formats of event sources besides the built-in raw.
	Formats map[string]driver.Format
	// Callbacks are drivers that take requests from their tools (chat buttons), served under /v1/drivers/<name>/.
	Callbacks []driver.Callbacks
	// JudgeClass is the model class that judges evaluation criteria; empty means the scenario's class.
	JudgeClass string
	// Platform are the names of the platform tokens (CHARTER_PLATFORM): they see and change everything
	// and give people the platform role. People get the role in the core or from PlatformGroup.
	Platform map[string]bool
	// PlatformGroup is the OIDC group of the platform team: its members have the platform role too.
	PlatformGroup string
	// Builder is the agent that writes agents, for the chat (CHARTER_BUILDER); nil – the chat has none.
	Builder *Builder
	// Version of the core, Status of its drivers and RetentionDays of the journal, for GET /v1/status; the version is in GET /v1/me too.
	Version       string
	Status        func() driver.Status
	RetentionDays int
	Log           *slog.Logger
	// Journal reads the journal of runs for the platform, through a pool of its own.
	Journal *journal.Reader
	// Appliers are the tokens of the CI of the installation repository: they apply the integrations file.
	Appliers map[string]bool
	// Integrations is what an apply needs from the installation; Live is the registry of this replica.
	Integrations integration.Env
	Live         *integration.Live
	// Skills fetches skills of skill sources for publications; nil refuses packages that name them.
	Skills *skills.Resolver
	// ToolKeys says whether the registry of integrations knows a name already: a new agent of that
	// name is refused in publications and evaluations. nil knows no names.
	ToolKeys registry.ToolKeys
	// Values is the db backend of secrets; nil without CHARTER_SECRETS_KEY.
	Values *secret.Values
	// Settings changes the settings of agents that live in their packages (spec 026); nil answers 501.
	Settings *publish.Publisher
	// Accesses keeps the accesses owners enter for integrations (spec 019); nil answers 501.
	Accesses *accesses.Service
	// Systems keeps the connections of agents to systems; nil – off.
	Systems *accesses.Systems
	// PublicURL is the address of the core outside (CHARTER_PUBLIC_URL): the addresses of webhooks start
	// with it.
	PublicURL string
	// LearnMedia is where the films of the lessons are (CHARTER_LEARN_MEDIA); empty – they are off.
	LearnMedia string
	// Releases knows which releases are newer than this core; nil – nobody asks. Folder is where the installer put
	// Charter on its host (CHARTER_FOLDER); "" – it was installed another way.
	Releases *releases.Checker
	Folder   string
	// Heartbeat is how often a stream of an object pings and checks again that its caller sees the
	// object; zero – 15s.
	Heartbeat time.Duration

	hubOnce sync.Once
	events  *hub

	// Leaving says why the core takes no requests though it still answers them; nil or "" – it takes them.
	Leaving func() string
	// Probe is the pool GET /readyz asks, apart from the one the steps may hold whole; nil – Pool.
	Probe *pgxpool.Pool
	evals atomic.Int64

	serviceMu  sync.Mutex
	service    uuid.UUID
	serviceOrg uuid.UUID
}

// Evals is how many evaluations are going on: they ask the model in the request itself.
func (s *Server) Evals() int { return int(s.evals.Load()) }

// readyTimeout bounds the look at the database for GET /readyz.
const readyTimeout = 2 * time.Second

// ready: GET /readyz – 200 when requests may come to this core, else 503 with the reason in one word.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if s.Leaving != nil {
		if why := s.Leaving(); why != "" {
			http.Error(w, why, http.StatusServiceUnavailable)
			return
		}
	}
	ctx, cancel := context.WithTimeout(tenant.Infra(r.Context()), readyTimeout)
	defer cancel()
	probe := s.Probe
	if probe == nil {
		probe = s.Pool
	}
	if err := outage.Writable(ctx, probe); err != nil { // a standby answers a ping
		http.Error(w, replica.DatabaseUnavailable, http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// Handler returns the router.
func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok")) // the process lives; whether it takes requests is /readyz
	})
	r.Get("/readyz", s.ready)
	// The web UI is static and public; what it shows comes from the API behind the same auth as everyone else.
	r.Get("/ui", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "ui/", http.StatusMovedPermanently) })
	r.Handle("/ui/*", webui.Handler("/ui"))
	// Driver callbacks (chat buttons) carry the driver's own signature instead of a bearer token.
	for _, cb := range s.Callbacks {
		prefix := "/v1/drivers/" + cb.Name()
		r.Handle(prefix+"/*", http.StripPrefix(prefix, cb.Handler(s.Engine)))
	}
	// events of systems by the webhooks of agents: the key of a webhook stands for a caller
	r.Post("/v1/webhooks/{id}", s.takeEvent)
	r.Post("/v1/webhooks/{id}/{key}", s.takeEvent)
	// the login page asks which logins there are, and what is missing when there are none
	r.Get("/v1/auth/config", s.authConfig)
	if s.OIDC != nil {
		r.Post("/v1/auth/token", s.tokenLogin)
		r.Post("/v1/auth/logout", s.logout)
		r.Get("/v1/oauth/callback/{as}", s.signInCallback)
		r.Get("/v1/oauth/callback/{as}/{id}", s.signInCallback)
		if s.OIDC.Issuer != "" {
			r.Get("/v1/auth/login", s.login)
			r.Get("/v1/auth/callback", s.callback)
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(s.auth, s.auditDenied)
		// systems only: these trust what the caller says (the author of a message, the event) or
		// run what a pipeline runs; a person in the UI has no business there
		r.Group(func(r chi.Router) {
			r.Use(systemOnly)
			r.Post("/v1/launches/{source}", s.launch)
			r.Post("/v1/hooks/{agent}/{connection}/{source}", s.hook)
			r.Post("/v1/conversations/{agent}/{connection}/{source}", s.converse)
			r.Post("/v1/agents/{name}/scenarios/{scenario}/call", s.call)
			r.With(s.orgActive).Post("/v1/packages", s.publish)
			r.Delete("/v1/skills/snapshots", s.forgetSkill)
			r.Post("/v1/eval", s.evalCase)
		})
		// a run by id: a service token reads the runs it handed in, everyone else by scope
		r.Get("/v1/runs/{id}", s.getRun)
		// what is cut to the scope of the caller, or acts on an agent of the caller: people, the
		// platform and tokens with an owner; a service token only hands runs in
		r.Group(func(r chi.Router) {
			r.Use(s.notService)
			r.Get("/v1/agents", s.listAgents)
			r.Get("/v1/agents/{name}", s.getAgent)
			r.Get("/v1/agents/{name}/topology", s.getTopology)
			r.Get("/v1/agents/{name}/flow", s.getFlow)
			r.Get("/v1/agents/{name}/versions", s.getVersions)
			r.Get("/v1/agents/{name}/versions/{version}/files", s.getVersionFiles)
			r.Get("/v1/agents/{name}/examples", s.listExamples)
			r.With(s.orgActive).Post("/v1/agents/{name}/trials", s.tryExample)
			r.Get("/v1/trials/{id}", s.getTrial)
			r.Get("/v1/waits", s.listWaits)
			r.Post("/v1/agents/{name}/pause", s.setSwitch(registry.HoldPaused))
			r.Post("/v1/agents/{name}/stop", s.setSwitch(registry.HoldOff))
			r.Patch("/v1/agents/{name}", s.patchAgent)
			r.With(s.orgActive).Post("/v1/agents/{name}/resume", s.setSwitch(registry.HoldOn))
			r.Get("/v1/runs", s.listRuns)
			r.Post("/v1/runs/{id}/cancel", s.cancelRun)
			// the journal: every run for the platform, the runs of their agents for an owner
			r.Get("/v1/journal/runs", s.journalRuns)
			r.Get("/v1/journal/runs/{id}", s.journalRun)
			r.Get("/v1/journal/runs/{id}/steps/{seq}/body", s.journalBody)
			r.Get("/v1/journal/runs/{id}/steps/{seq}/context", s.journalContext)
			r.Get("/v1/journal/runs/{id}/neighbors", s.journalNeighbors)
			r.Get("/v1/journal/stats", s.journalStats)
			r.Get("/v1/journal/histogram", s.journalHistogram)
			r.Get("/v1/journal/facets", s.journalFacets)
			r.Get("/v1/search", s.search)
			r.Get("/v1/chat", s.chat)
			r.With(s.orgActive).Post("/v1/agents/{name}/draft", s.openDraft)
			// talks: the conversations of a person with agents in the UI (spec 025). An administrator reads
			// those of others, and each such read goes to the audit; only the person writes there
			r.With(s.orgActive).Post("/v1/agents/{name}/conversations", s.startTalk)
			r.Group(func(r chi.Router) {
				r.Use(s.talkSeen)
				r.Get("/v1/conversations/{id}", s.getTalk)
				r.Patch("/v1/conversations/{id}", s.updateTalk)
				r.Get("/v1/conversations/{id}/messages", s.talkMessages)
				r.Get("/v1/conversations/{id}/memory", s.talkMemory)
				r.With(s.orgActive).Post("/v1/conversations/{id}/messages", s.sayTalk)
				r.Get("/v1/conversations/{id}/events", s.talkEvents)
				r.Post("/v1/conversations/{id}/stop", s.stopTalk)
				r.Put("/v1/conversations/{id}/messages/{seq}/rating", s.rateTalk)
			})
			r.Get("/v1/integrations/access", s.integrationAccess)
			r.Get("/v1/systems", s.listSystems)
			// the keys the caller reads links with (spec 028)
			r.Get("/v1/me/systems", s.listMySystems)
			r.Get("/v1/me/systems/{system}", s.getMySystem)
			r.With(s.orgActive).Put("/v1/me/systems/{system}", s.putMySystem)
			// the keys the caller has for systems, whichever of their agents work with them (spec 037)
			r.Get("/v1/me/systems/{system}/functions", s.listMyFunctions)
			// a switch takes rights away too: it works in an organization that is stopped
			r.Patch("/v1/me/systems/{system}/functions", s.switchMyFunctions)
			r.With(s.orgActive).Post("/v1/me/sign-ins", s.beginSignIn)
			r.Get("/v1/me/sign-ins/{id}", s.getSignIn)
			r.With(s.orgActive).Post("/v1/me/sign-ins/{id}/return", s.pasteSignIn)
			r.Get("/v1/me/keys", s.listKeys)
			r.With(s.orgActive).Post("/v1/me/keys", s.addKey)
			r.With(s.orgActive).Patch("/v1/me/keys/{id}", s.renameKey)
			r.With(s.orgActive).Put("/v1/me/keys/{id}", s.replaceKey)
			r.With(s.orgActive).Post("/v1/me/keys/{id}/check", s.checkKey)
			r.Delete("/v1/me/keys/{id}", s.deleteKey)
			r.Post("/v1/systems/{name}/stop", s.stopSystem(true))
			r.Post("/v1/systems/{name}/resume", s.stopSystem(false))
			// accesses of owners to integrations of their agents (spec 019)
			r.Get("/v1/agents/{name}/integrations", s.listIntegrations)
			r.Put("/v1/accesses/{name}/{integration}", s.putAccess)
			r.Delete("/v1/accesses/{name}/{integration}", s.deleteAccess)
			r.Post("/v1/accesses/{name}/{integration}/check", s.checkAccess)
			r.Post("/v1/accesses/{name}/{integration}/consent", s.consentAccess)
			r.Get("/v1/accesses/{name}/{integration}/preview", s.previewAccess)
			r.Get("/v1/waits/{id}", s.getWait)
			// the settings of agents (spec 026); a connection is turned off in any state of the organization,
			// so saving asks the state itself
			r.Get("/v1/agents/{name}/settings", s.getSettings)
			r.Post("/v1/agents/{name}/settings/preview", s.previewSettings)
			r.Post("/v1/agents/{name}/settings", s.saveSettings)
			r.With(s.orgActive).Post("/v1/agents/{name}/channels", s.sendPlaceCode)
			r.With(s.orgActive).Post("/v1/agents/{name}/channels/confirm", s.confirmPlace)
			// connections of agents to systems (spec 027)
			r.Get("/v1/agents/{name}/systems", s.listAgentSystems)
			r.Get("/v1/agents/{name}/systems/{system}", s.getAgentSystem)
			r.With(s.orgActive).Put("/v1/agents/{name}/systems/{system}", s.putAgentSystem)
			r.With(s.orgActive).Post("/v1/agents/{name}/systems/{system}/consent", s.agreeAgentSystem)
			r.With(s.orgActive).Post("/v1/agents/{name}/systems/{system}/try", s.tryAgentSystem)
			r.With(s.orgActive).Post("/v1/agents/{name}/systems/{system}/check", s.checkAgentSystem)
			r.Delete("/v1/agents/{name}/systems/{system}", s.deleteAgentSystem)
			// webhooks of agents (spec 026)
			r.Get("/v1/agents/{name}/webhooks", s.listWebhooks)
			r.Route("/v1/agents/{name}/webhooks/{connection}/{source}", func(r chi.Router) {
				r.With(s.orgActive).Put("/key", s.putWebhookKey)
				r.Delete("/key", s.deleteWebhookKey)
				r.Get("/events", s.listWebhookEvents)
				r.Delete("/events", s.clearWebhookEvents)
				r.Get("/events/{event}", s.getWebhookEvent)
				r.With(s.orgActive).Post("/events/{event}/replay", s.replayWebhookEvent)
			})
			r.Post("/v1/waits/{id}/resolve", s.resolve)
			r.Post("/v1/waits/{id}/preview", s.previewWait)
			r.With(s.orgActive).Post("/v1/agents/{agent}/objects", s.createObject)
			r.Get("/v1/agents/{agent}/objects", s.listObjects)
			// everything about one object asks one function: access.ObjectVisible
			r.Group(func(r chi.Router) {
				r.Use(s.objectSeen)
				r.Get("/v1/objects/{id}", s.getObject)
				r.Patch("/v1/objects/{id}", s.updateObject)
				r.Delete("/v1/objects/{id}", s.archiveObject)
				r.Patch("/v1/objects/{id}/state", s.editState)
				r.Put("/v1/objects/{id}/members", s.setMembers)
				r.Get("/v1/objects/{id}/draft", s.getDraft)
				r.Get("/v1/objects/{id}/draft/files", s.getDraftFile)
				r.Get("/v1/objects/{id}/draft/steps", s.getDraftSteps)
				r.Patch("/v1/objects/{id}/draft/steps", s.setDraftStep)
				r.Post("/v1/objects/{id}/draft/rebase", s.rebaseDraft)
				r.Post("/v1/objects/{id}/draft/resolve", s.resolveDraft)
				r.Post("/v1/objects/{id}/draft/reset", s.resetDraft)
				r.Get("/v1/objects/{id}/draft/examples", s.listExamples)
				r.Get("/v1/objects/{id}/draft/trials", s.listTrials)
				r.With(s.orgActive).Post("/v1/objects/{id}/draft/trials", s.tryExample)
				r.Post("/v1/objects/{id}/transitions", s.startTransition)
				r.Post("/v1/objects/{id}/runs", s.startObjectRun)
				r.Post("/v1/objects/{id}/prepare", s.startPrepare)
				r.Delete("/v1/objects/{id}/prepare", s.stopPrepare)
				r.Post("/v1/objects/{id}/answers", s.answerQuestions)
				r.Get("/v1/objects/{id}/events", s.objectEvents)
				r.Post("/v1/objects/{id}/conversations", s.openConversation)
				r.Patch("/v1/objects/{id}/conversations/{cid}", s.updateConversation)
				r.Get("/v1/objects/{id}/conversations/{cid}/messages", s.listMessages)
				r.Get("/v1/objects/{id}/conversations/{cid}/memory", s.conversationMemory)
				r.Post("/v1/objects/{id}/conversations/{cid}/messages", s.say)
				r.Put("/v1/objects/{id}/conversations/{cid}/messages/{seq}/rating", s.rateMessage)
				r.Post("/v1/objects/{id}/conversations/{cid}/files", s.uploadFile)
				r.Get("/v1/objects/{id}/files/{fid}", s.getFile)
				r.Delete("/v1/objects/{id}/files/{fid}", s.deleteFile)
			})
		})
		r.With(s.appliers).Post("/v1/integrations/apply", s.applyIntegrations)
		// the routes of the installation: the operator (platform tokens, CHARTER_PLATFORM, platform_roles)
		r.Group(func(r chi.Router) {
			r.Use(s.platformOnly)
			r.With(installation).Get("/v1/operator/organizations", s.listOrganizations)
			r.With(installation).Post("/v1/operator/organizations", s.createOrganization)
			r.With(installation).Put("/v1/operator/organizations/{id}/state", s.putOrganizationState)
			// the audit log of the installation: logins, accounts and what the operator did anywhere
			r.Get("/v1/operator/audit", s.auditFeed(true))
			r.Get("/v1/operator/audit/export", s.auditExport(true))
			r.Get("/v1/integrations/servers", s.integrationServers)
			r.Get("/v1/integrations/events", s.integrationEvents)
			// the secrets and the accounts of the installation: over every organization
			r.With(installation).Get("/v1/secrets", s.listSecrets)
			r.With(installation).Get("/v1/secrets/{name}", s.getSecret)
			r.With(installation).Put("/v1/secrets/{name}/value", s.putSecretValue)
			r.With(installation).Delete("/v1/secrets/{name}/value", s.deleteSecretValue)
			r.With(installation).Post("/v1/secrets/rekey", s.rekeySecrets)
			r.With(installation).Get("/v1/operator/update", s.getUpdate)
			r.With(installation).Post("/v1/operator/update/check", s.checkUpdate)
			r.With(installation).Get("/v1/accounts", s.listAccounts)
			r.With(installation).Put("/v1/accounts/{id}/platform", s.platformRole(true))
			r.With(installation).Delete("/v1/accounts/{id}/platform", s.platformRole(false))
			r.Put("/v1/tokens/{name}/owner", s.tokenOwner(true))
			r.Delete("/v1/tokens/{name}/owner", s.tokenOwner(false))
		})
		// the routes of an organization: its administrators
		r.Group(func(r chi.Router) {
			r.Use(s.adminOnly)
			r.With(s.orgActive).Put("/v1/agents/{name}/connections/{c}/live", s.setLive(true))
			r.Delete("/v1/agents/{name}/connections/{c}/live", s.setLive(false))
			r.Get("/v1/organization/members", s.listMembers)
			r.Post("/v1/organization/members", s.addMember)
			r.Put("/v1/organization/members/{account}", s.setMemberRole)
			r.Delete("/v1/organization/members/{account}", s.removeMember)
			r.Get("/v1/organization/catalog", s.listCatalog)
			r.With(s.orgActive).Post("/v1/organization/systems/check", s.checkNewSystem)
			r.With(s.orgActive).Post("/v1/organization/systems/sign-in", s.signInNewSystem)
			r.With(s.orgActive).Post("/v1/organization/systems/sign-in-app", s.newSignInApp)
			r.Get("/v1/organization/systems/{system}/sign-in-app", s.getSignInApp)
			r.With(s.orgActive).Post("/v1/organization/systems/{system}/sign-in", s.signInByApp)
			r.With(s.orgActive).Post("/v1/organization/systems", s.addSystem)
			r.Get("/v1/organization/systems/{system}", s.getAddedSystem)
			r.With(s.orgActive).Patch("/v1/organization/systems/{system}", s.editSystem)
			r.Delete("/v1/organization/systems/{system}", s.removeSystem)
			r.Get("/v1/organization/systems/{system}/functions", s.listOrgFunctions)
			r.Patch("/v1/organization/systems/{system}/functions", s.closeOrgFunctions)
			r.Get("/v1/organization/keys", s.listOrgKeys)
			r.Delete("/v1/organization/keys/{id}", s.revokeKey)
			r.Get("/v1/entitlements/overrides", s.listOverrides)
			r.Put("/v1/entitlements/overrides/{name}", s.putOverride)
			r.Delete("/v1/entitlements/overrides/{name}", s.deleteOverride)
			r.Put("/v1/organization/state", s.putOrgState)
			r.Put("/v1/organization/settings", s.putOrgSettings)
			// the agents of the organization: handed to another member, listed for a token
			r.With(s.orgActive).Post("/v1/agents/{name}/transfer", s.transferAgent)
			r.Get("/v1/tokens/{name}/agents", s.tokenAgents)
			r.Put("/v1/tokens/{name}/agents/{agent}", s.setTokenAgent(true))
			r.Delete("/v1/tokens/{name}/agents/{agent}", s.setTokenAgent(false))
			// the audit log of the organization
			r.Get("/v1/audit", s.auditFeed(false))
			r.Get("/v1/audit/export", s.auditExport(false))
		})

		r.Get("/v1/me", s.me)
		r.With(s.notService).Get("/v1/entitlements", s.entitlements)
		r.With(s.notService).Get("/v1/organization", s.organization)
		r.Get("/v1/status", s.status)
	})
	return r
}

type ctxKey struct{}

// who is the caller of a request; caller is its name; actor is who acts, for the audit.
func who(ctx context.Context) Caller { v, _ := ctx.Value(ctxKey{}).(Caller); return v }

func caller(ctx context.Context) string { return who(ctx).Name }

func actor(ctx context.Context) audit.Actor {
	c := who(ctx)
	a := audit.Actor{Name: c.Name, Account: c.Account, Token: c.Token, Kind: audit.KindPerson, Source: c.source}
	switch {
	case ctx.Value(operatorKey{}) != nil:
		a.Kind = audit.KindOperator
	case c.Token != "":
		a.Kind = audit.KindToken
	}
	return a
}

// operatorKey marks a request on a route of the installation: who acts there is its operator.
type operatorKey struct{}

// platform says whether the caller is the platform team: a platform token (bearer or the session it
// opened), or a person with the platform role in the core or in PlatformGroup. A person's name in
// CHARTER_PLATFORM gives nothing: names change and can be someone else's.
func (s *Server) platform(ctx context.Context) bool {
	c := who(ctx)
	if c.Token != "" {
		return s.Platform[c.Token]
	}
	return c.Kind == KindPerson && (c.role || s.PlatformGroup != "" && slices.Contains(c.Groups, s.PlatformGroup))
}

// serviceAccount is the id of the service account of the platform and its organization, read once.
func (s *Server) serviceAccount(ctx context.Context) (uuid.UUID, uuid.UUID, error) {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if s.service != uuid.Nil {
		return s.service, s.serviceOrg, nil
	}
	id, err := account.Service(ctx, s.Pool)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	m, err := account.CallerOf(ctx, s.Pool, id, nil)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	org := m.Org
	s.service, s.serviceOrg = id, org
	return id, org, nil
}

// auth lets in a bearer token (a system) or a session cookie (a person). A cookie request that
// changes something must come from the UI's own origin. The request then works in the organization of
// its caller: every query of it reads that organization only (spec 022).
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(callerCtx(r.Context()))
		want, err := orgWanted(r)
		switch {
		case errors.Is(err, errNoOrg):
			writeNotFound(w) // as an organization the caller is no member of
			return
		case err != nil:
			writeErrCode(w, http.StatusBadRequest, "org_mismatch", err.Error())
			return
		}
		with := func(c Caller) {
			// a request that names an organization of which the caller is no member finds nothing
			// there; one that changes something names its organization when the caller has several
			switch {
			case c.notMember:
				writeNotFound(w)
				return
			case want == nil && (c.forceOrg || c.Orgs > 1 && unsafeMethod(r.Method)):
				writeErrCode(w, http.StatusBadRequest, "org_required", "the caller is a member of several organizations: name one in X-Charter-Org")
				return
			}
			next.ServeHTTP(w, r.WithContext(tenant.With(context.WithValue(r.Context(), ctxKey{}, c), c.Org)))
		}
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			for t, name := range s.Tokens {
				if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
					c := Caller{Name: name, Kind: KindSystem, Groups: []string{}, Token: name, source: audit.SourceAPI}
					if strings.HasPrefix(r.UserAgent(), "agentctl") {
						c.source = audit.SourceCLI
					}
					if s.Pool != nil {
						if err := s.tokenCaller(r.Context(), &c, want); err != nil {
							s.Log.Error("token caller", "token", name, "err", err)
							writeAway(w, "cannot check the caller now")
							return
						}
					}
					with(c)
					return
				}
			}
			if s.Log != nil {
				s.Log.Warn("unknown API token", "path", r.URL.Path, "remote", r.RemoteAddr, "forwarded_for", r.Header.Get("X-Forwarded-For"))
			}
			writeErr(w, http.StatusUnauthorized, "unknown token")
			return
		}
		ck, err := r.Cookie(sessionCookie)
		if s.OIDC == nil || err != nil || ck.Value == "" {
			writeErrCode(w, http.StatusUnauthorized, "login_required", "log in or send a bearer token")
			return
		}
		if unsafeMethod(r.Method) && !s.OIDC.sameSite(r) {
			writeErrCode(w, http.StatusForbidden, "cross_site", "a request with the session cookie must come from the UI")
			return
		}
		c, err := s.session(w, r, ck.Value)
		switch {
		case errors.Is(err, errNoSession):
			s.setCookie(w, "", -1)
			writeErrCode(w, http.StatusUnauthorized, "login_required", "the session has ended, log in again")
		case err != nil:
			s.Log.Error("session", "err", err)
			writeErrCode(w, http.StatusServiceUnavailable, "unavailable", "cannot check the session now")
		default:
			c.source = audit.SourceUI
			with(c)
		}
	})
}

// errNoOrg means a request named an organization by a value that is no id: no organization of anyone.
var errNoOrg = errors.New("no such organization")

// orgWanted is the organization a request names (spec 022): X-Charter-Org, or ?org= – for a read,
// which a link of a file in the UI makes without headers. Both and different is an error; a value that
// is no id is errNoOrg, answered as an organization the caller is no member of.
func orgWanted(r *http.Request) (*uuid.UUID, error) {
	h, q := r.Header.Get("X-Charter-Org"), ""
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		q = r.URL.Query().Get("org")
	}
	if h != "" && q != "" && h != q {
		return nil, errors.New("X-Charter-Org and ?org= name different organizations")
	}
	v := h
	if v == "" {
		v = q
	}
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, errNoOrg
	}
	return &id, nil
}

// tokenCaller is who a bearer token is and where the request works. A platform token is the service
// account; a token with an owner is the account of its owner, read on every request (a binding taken
// away holds from the next one); either works in a membership of its account (charter_caller). A
// service token works in the organization of the agents it is listed for (the one named, when they are
// of several), else in the one of the service account.
func (s *Server) tokenCaller(ctx context.Context, c *Caller, want *uuid.UUID) error {
	service, serviceOrg, err := s.serviceAccount(ctx)
	if err != nil {
		return err
	}
	if s.Platform[c.Token] {
		c.Account = service
	} else if c.Account, err = s.accounts().TokenOwner(ctx, c.Token); err != nil {
		return err
	}
	if c.Account != uuid.Nil {
		m, err := account.CallerOf(ctx, s.Pool, c.Account, want)
		if err != nil {
			return err
		}
		c.Org, c.OrgRole, c.Orgs, c.notMember = m.Org, m.Role, m.Orgs, want != nil && !m.Found
		return nil
	}
	orgs, err := s.accounts().TokenOrgs(ctx, c.Token)
	if err != nil {
		return err
	}
	switch {
	case want != nil:
		c.Org, c.notMember = *want, !slices.Contains(orgs, *want) && !(len(orgs) == 0 && *want == serviceOrg)
	case len(orgs) == 1:
		c.Org = orgs[0]
	case len(orgs) > 1:
		c.Orgs = len(orgs) // every request names its organization
		c.forceOrg = true
	default:
		c.Org = serviceOrg
	}
	c.Orgs = max(c.Orgs, len(orgs))
	return nil
}

// platformOnly lets in the platform team only: its tokens, sessions and group. A system token
// outside CHARTER_PLATFORM is turned away too.
func (s *Server) platformOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.platform(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "for the platform team")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), operatorKey{}, true)))
	})
}

// installation makes a route of the platform work over every organization: the secrets and the
// accounts of the installation belong to none (spec 022).
func installation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(tenant.System(r.Context(), tenant.Installation)))
	})
}

// systemOnly lets in bearer callers only.
func systemOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if who(r.Context()).Kind != KindSystem {
			writeErrCode(w, http.StatusForbidden, "forbidden", "this endpoint takes a bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// scope is what the caller sees in the organization of the request: an administrator everything, a
// person or a token with an owner the agents of the account, a service token nothing. The operator of
// the installation administers the default organization, its own; elsewhere it is what its
// membership says (spec 022).
func (s *Server) scope(ctx context.Context) access.Scope {
	c := who(ctx)
	var sc access.Scope
	switch {
	case s.admin(ctx):
		sc = access.ForAdmin(c.Account)
	case c.Account != uuid.Nil:
		sc = access.ForAccount(c.Account)
	default:
		sc = access.ForService(c.Token)
	}
	if s.platform(ctx) {
		sc = sc.AsOperator()
	}
	return sc.In(c.Org)
}

// admin says whether the caller administers the organization of the request: its role there, or the
// operator in the default organization.
func (s *Server) admin(ctx context.Context) bool {
	c := who(ctx)
	if c.Org == uuid.Nil {
		return false
	}
	return c.OrgRole == "admin" || s.platform(ctx) && c.Org == access.DefaultOrg
}

// adminOnly lets in the administrators of the organization of the request.
func (s *Server) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.admin(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "for the administrators of the organization")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// intake is who hands runs in: the scope of the caller and its bearer token.
func (s *Server) intake(ctx context.Context) *run.Intake {
	return &run.Intake{Scope: s.scope(ctx), Token: who(ctx).Token}
}

// notService turns a service token away: it owns no agents and reads nothing.
func (s *Server) notService(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sc := s.scope(r.Context()); !sc.Admin() && sc.Account() == uuid.Nil {
			writeErrCode(w, http.StatusForbidden, "forbidden", "a service token hands runs in and reads nothing")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// launch accepts an event from a source, splits it into envelopes and creates runs.
//
//	POST /v1/launches/{source}?agent=&scenario=&connection=
func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agent, scenario, connection := q.Get("agent"), q.Get("scenario"), q.Get("connection")
	if agent == "" || scenario == "" || connection == "" {
		writeErr(w, http.StatusBadRequest, "agent, scenario and connection are required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	source := chi.URLParam(r, "source")
	in := s.intake(r.Context())
	if err := s.Engine.CheckIntake(r.Context(), in, agent); err != nil {
		writeAcceptErr(w, err)
		return
	}
	envs, ok, err := s.split(source, r, body)
	if !ok {
		writeNotFound(w)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Engine.CheckObjectKeys(r.Context(), agent, connection, []string{scenario}, envs); err != nil {
		writeAcceptErr(w, err)
		return
	}
	type accepted struct {
		RunID     string `json:"run_id"`
		Duplicate bool   `json:"duplicate"`
	}
	out := []accepted{}
	for _, env := range envs {
		env.Connection = connection
		env.Trace = telemetry.New(r.Header.Get("traceparent"))
		env.Intake = in
		if env.Initiator.Kind == "" {
			env.Initiator = run.Initiator{Kind: "system", ID: caller(r.Context())}
		}
		id, dup, err := s.Engine.Accept(r.Context(), agent, scenario, env)
		if err != nil {
			writeAcceptErr(w, err)
			return
		}
		out = append(out, accepted{RunID: id, Duplicate: dup})
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"runs": out})
}

// acceptStatus maps an Accept error to an HTTP status.
func acceptStatus(err error) int {
	switch {
	case errors.Is(err, run.ErrNoObjectKey):
		return http.StatusBadRequest
	case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrNoConnection), strings.Contains(err.Error(), "has no scenario"),
		errors.Is(err, run.ErrAgentNotFound), errors.Is(err, run.ErrDuplicateUnseen):
		return http.StatusNotFound
	case errors.Is(err, run.ErrNotEnabled), errors.Is(err, run.ErrPaused), errors.Is(err, run.ErrNotCallable):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// split turns a webhook into envelopes with the named format: the built-in raw or a format driver.
func (s *Server) split(format string, r *http.Request, body []byte) ([]run.Envelope, bool, error) {
	if format == "" || format == "raw" {
		envs, err := raw(r, body)
		return envs, true, err
	}
	f, ok := s.Formats[format]
	if !ok {
		return nil, false, nil
	}
	evs, err := f.Split(r, body)
	if err != nil {
		return nil, true, err
	}
	envs := make([]run.Envelope, 0, len(evs))
	for _, ev := range evs {
		env := run.Envelope{
			DeliveryID: ev.DeliveryID,
			Trigger:    run.Trigger{Type: "event", Source: ev.Source},
			Object:     run.Object{Key: ev.ObjectKey},
			Payload:    ev.Payload,
			Reply:      ev.Reply,
		}
		if ev.Initiator != "" {
			env.Initiator = run.Initiator{Kind: "system", ID: ev.Initiator, Ref: ev.InitiatorRef}
		}
		envs = append(envs, env)
	}
	return envs, true, nil
}

// raw takes the body as the run input. Headers carry what the source knows:
// X-Charter-Delivery-Id, X-Charter-Object-Key, X-Charter-Reply-Channel, X-Charter-Reply-Thread.
func raw(r *http.Request, body []byte) ([]run.Envelope, error) {
	if !json.Valid(body) {
		return nil, errors.New("body is not JSON")
	}
	delivery := r.Header.Get("X-Charter-Delivery-Id")
	if delivery == "" {
		sum := sha256.Sum256(body)
		delivery = hex.EncodeToString(sum[:16])
	}
	env := run.Envelope{
		DeliveryID: delivery,
		Trigger:    run.Trigger{Type: "event", Source: "raw:" + r.URL.Query().Get("source_name")},
		Object:     run.Object{Key: r.Header.Get("X-Charter-Object-Key")},
		Payload:    body,
	}
	if ch := r.Header.Get("X-Charter-Reply-Channel"); ch != "" {
		env.Reply = &driver.Target{Channel: ch, Thread: r.Header.Get("X-Charter-Reply-Thread")}
	}
	return []run.Envelope{env}, nil
}

// resolve answers an approval wait from the CLI or the API: bearer token and {"decision", "fingerprint", "steps"}.
// Chat buttons reach the core through their channel driver (driver.Callbacks).
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	waitID := chi.URLParam(r, "id")
	var req struct {
		Decision    string `json:"decision"`
		Fingerprint string `json:"fingerprint"`
		// Steps are the ticked steps of a question about several changes; without it all of them, an empty list is a no
		Steps *[]string `json:"steps"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "body is not JSON")
		return
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		writeErr(w, http.StatusBadRequest, "decision must be approve or reject")
		return
	}
	// rights before the state: a wait of someone else's agent or object is not found, not closed
	sc := s.scope(r.Context())
	_, anyWait, ok := s.waitSeen(w, r, waitID)
	if !ok {
		return
	}
	// a token of the core answers as a system: an access with approval: required waits for a person
	by := caller(r.Context())
	p := s.talker(r.Context())
	approver := run.Approver{Name: by, Account: sc.Account(), Platform: sc.Admin(), Groups: p.Groups, Token: p.Token, Login: p.Login}
	if req.Steps != nil {
		approver.Steps = append([]string{}, *req.Steps...)
	}
	if req.Decision == "approve" {
		// a publication of a package: the creator of the object or the platform confirms it, over an
		// existing agent only its owner or the platform
		if err := s.Engine.CheckPublish(r.Context(), waitID, sc.Account(), sc.Admin(), who(r.Context()).Kind == KindPerson); err != nil {
			var pe *run.PublishError
			if errors.As(err, &pe) {
				writeErrCode(w, http.StatusForbidden, pe.Code, pe.Error())
				return
			}
			if errors.Is(err, run.ErrPublishOff) {
				writeErrCode(w, http.StatusConflict, "not_enabled", err.Error())
				return
			}
			s.Log.Error("check publisher", "wait", waitID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	var err error
	if who(r.Context()).Kind == KindPerson {
		err = s.Engine.ResolveAsPerson(r.Context(), waitID, approver, req.Fingerprint, req.Decision == "approve", anyWait)
	} else {
		err = s.Engine.ResolveAsToken(r.Context(), waitID, approver, req.Fingerprint, req.Decision == "approve", anyWait)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"wait_id": waitID, "decision": req.Decision, "by": by})
	case errors.Is(err, run.ErrWaitClosed):
		writeErrCode(w, http.StatusConflict, "wait_closed", err.Error())
	case errors.Is(err, run.ErrStepsChanged):
		writeErrCode(w, http.StatusUnprocessableEntity, "steps_changed", err.Error())
	case errors.Is(err, run.ErrFingerprint):
		writeErrCode(w, http.StatusConflict, "fingerprint_mismatch", err.Error())
	case errors.Is(err, run.ErrSameApprover):
		writeErrCode(w, http.StatusConflict, "same_approver", err.Error())
	case errors.Is(err, run.ErrSuspended):
		writeErrCode(w, http.StatusConflict, "suspended", err.Error())
	case errors.Is(err, run.ErrAgentClosed):
		writeErrCode(w, http.StatusForbidden, "agent_closed", err.Error())
	case errors.Is(err, run.ErrNotApprover):
		writeErrCode(w, http.StatusForbidden, "forbidden", err.Error())
	default:
		s.Log.Error("resolve wait", "wait", waitID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// me says who the caller is.
//
//	GET /v1/me → {"person", "account": {"id", "username", "name", "email"}, "kind", "groups", "platform"}
//
// account is null for a service token; a platform token and its session are the service account.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	c := who(r.Context())
	var acct any
	switch {
	case c.Account == uuid.Nil:
	case c.Token != "":
		acct = map[string]any{"id": c.Account, "username": account.ServiceUsername, "name": "", "email": ""}
	default:
		acct = map[string]any{"id": c.Account, "username": c.Name, "name": c.FullName, "email": c.Email}
	}
	// the organizations of the account and the one the request works in (spec 022): none for a caller
	// that is no member of any (the UI says to ask for an invitation)
	orgs := []account.Org{}
	if c.Account != uuid.Nil {
		var err error
		if orgs, err = s.accounts().Orgs(r.Context(), c.Account); err != nil {
			s.Log.Error("me", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	var org any
	role := ""
	if s.admin(r.Context()) {
		role = account.RoleAdmin
	} else if c.Org != uuid.Nil {
		role = account.RoleMember
	}
	// the operator administers the default organization whatever the row of its account says (the
	// service account joined it as a member), so the list tells the same role as admin() does
	operator := s.platform(r.Context())
	for i, o := range orgs {
		if operator && o.ID == access.DefaultOrg {
			orgs[i].Role = account.RoleAdmin
		}
		if o.ID == c.Org {
			org = map[string]any{"id": o.ID, "name": o.Name, "slug": o.Slug, "role": role}
		}
	}
	if org == nil && c.Org != uuid.Nil && c.Account == uuid.Nil { // a service token: the organization of its agents
		name, err := s.accounts().OrgName(r.Context(), c.Org)
		if err != nil {
			s.Log.Error("me", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		org = map[string]any{"id": c.Org, "name": name, "role": role}
	}
	version := s.Version
	if version == "" {
		version = "dev"
	}
	writeJSON(w, http.StatusOK, map[string]any{"person": c.Name, "account": acct, "kind": c.Kind, "groups": c.Groups,
		"platform": operator, "operator": operator, "organizations": orgs,
		"organization": org, "role": nilIfEmpty(role), "learn_media": s.LearnMedia, "version": version})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr answers with an error and a code by status; writeErrCode names a more exact code.
// The code lets clients tell errors apart without reading the text.
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeErrCode(w, status, statusCode(status), msg)
}

func writeErrCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// writeNotFound is the one answer for what is not there and for what the caller may not see: the
// same body for every kind of resource, with no name in it, so that a 404 says nothing about
// someone else's agent, run or object.
func writeNotFound(w http.ResponseWriter) {
	writeErrCode(w, http.StatusNotFound, "not_found", "not found")
}

// writeAway answers while the database is away: nothing was kept, and the same asked again may do.
func writeAway(w http.ResponseWriter, what string) {
	w.Header().Set("Retry-After", "5")
	writeErrCode(w, http.StatusServiceUnavailable, "unavailable", what)
}

// writeAcceptErr answers an error of Accept or Route: what names a missing agent, connection,
// scenario or source is the canonical 404.
func writeAcceptErr(w http.ResponseWriter, err error) {
	if writeDenied(w, err) {
		return
	}
	if outage.Down(err) {
		writeAway(w, "the event is not taken, deliver it again")
	} else if st := acceptStatus(err); st == http.StatusNotFound {
		writeNotFound(w)
	} else {
		writeErr(w, st, err.Error())
	}
}

func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusUnprocessableEntity:
		return "invalid"
	}
	return "internal"
}
