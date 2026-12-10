// Package api is the HTTP API of the core.
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/skills"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/webui"
)

// Server serves /v1.
type Server struct {
	Pool   *pgxpool.Pool
	Engine *run.Engine
	// Tokens maps a bearer token to the caller name: drivers, CI, agentctl. People log in through OIDC.
	Tokens map[string]string
	// OIDC opens browser sessions (people through the provider, the platform with its tokens); nil
	// means bearer tokens only and no UI login.
	OIDC *OIDC
	// Publishers are the callers allowed to publish packages (CI of the package repositories).
	Publishers map[string]bool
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
	// Version of the core, Status of its drivers and RetentionDays of the journal, for GET /v1/status.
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
	// Values is the db backend of secrets; nil without CHARTER_SECRETS_KEY.
	Values *secret.Values

	hubOnce sync.Once
	events  *hub

	serviceMu sync.Mutex
	service   uuid.UUID
}

// Handler returns the router.
func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Pool.Ping(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	// The web UI is static and public; what it shows comes from the API behind the same auth as everyone else.
	r.Get("/ui", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "ui/", http.StatusMovedPermanently) })
	r.Handle("/ui/*", webui.Handler("/ui"))
	// Driver callbacks (chat buttons) carry the driver's own signature instead of a bearer token.
	for _, cb := range s.Callbacks {
		prefix := "/v1/drivers/" + cb.Name()
		r.Handle(prefix+"/*", http.StripPrefix(prefix, cb.Handler(s.Engine)))
	}
	// the login page asks which logins there are, and what is missing when there are none
	r.Get("/v1/auth/config", s.authConfig)
	if s.OIDC != nil {
		r.Post("/v1/auth/token", s.tokenLogin)
		r.Post("/v1/auth/logout", s.logout)
		if s.OIDC.Issuer != "" {
			r.Get("/v1/auth/login", s.login)
			r.Get("/v1/auth/callback", s.callback)
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(s.auth)
		// systems only: these trust what the caller says (the author of a message, the event) or
		// run what a pipeline runs; a person in the UI has no business there
		r.Group(func(r chi.Router) {
			r.Use(systemOnly)
			r.Post("/v1/launches/{source}", s.launch)
			r.Post("/v1/hooks/{agent}/{connection}/{source}", s.hook)
			r.Post("/v1/conversations/{agent}/{connection}/{source}", s.converse)
			r.Post("/v1/agents/{name}/scenarios/{scenario}/call", s.call)
			r.Get("/v1/runs", s.listRuns)
			r.Get("/v1/runs/{id}", s.getRun)
			r.Post("/v1/packages", s.publish)
			r.Delete("/v1/skills/snapshots", s.forgetSkill)
			r.Post("/v1/eval", s.evalCase)
			r.Post("/v1/agents/{name}/suspend", s.setSwitch(true))
			r.Post("/v1/agents/{name}/resume", s.setSwitch(false))
		})
		r.With(s.appliers).Post("/v1/integrations/apply", s.applyIntegrations)
		r.Get("/v1/agents", s.listAgents)
		r.Post("/v1/waits/{id}/resolve", s.resolve)
		// the journal shows every run of the installation: the platform only
		r.Group(func(r chi.Router) {
			r.Use(s.platformOnly)
			r.Get("/v1/journal/runs", s.journalRuns)
			r.Get("/v1/journal/runs/{id}", s.journalRun)
			r.Get("/v1/journal/runs/{id}/steps/{seq}/body", s.journalBody)
			r.Get("/v1/journal/runs/{id}/steps/{seq}/context", s.journalContext)
			r.Get("/v1/journal/runs/{id}/neighbors", s.journalNeighbors)
			r.Post("/v1/runs/{id}/cancel", s.cancelRun)
			r.Get("/v1/journal/stats", s.journalStats)
			r.Get("/v1/journal/histogram", s.journalHistogram)
			r.Get("/v1/journal/facets", s.journalFacets)
			r.Get("/v1/integrations/servers", s.integrationServers)
			r.Get("/v1/integrations/access", s.integrationAccess)
			r.Get("/v1/integrations/events", s.integrationEvents)
			r.Get("/v1/secrets", s.listSecrets)
			r.Get("/v1/secrets/{name}", s.getSecret)
			r.Put("/v1/secrets/{name}/value", s.putSecretValue)
			r.Delete("/v1/secrets/{name}/value", s.deleteSecretValue)
			r.Post("/v1/secrets/rekey", s.rekeySecrets)
			r.Get("/v1/accounts", s.listAccounts)
			r.Put("/v1/accounts/{id}/platform", s.platformRole(true))
			r.Delete("/v1/accounts/{id}/platform", s.platformRole(false))
		})

		r.Get("/v1/me", s.me)
		r.Get("/v1/status", s.status)
		r.Post("/v1/agents/{agent}/objects", s.createObject)
		r.Get("/v1/agents/{agent}/objects", s.listObjects)
		r.Get("/v1/objects/{id}", s.getObject)
		r.Patch("/v1/objects/{id}", s.updateObject)
		r.Delete("/v1/objects/{id}", s.archiveObject)
		r.Patch("/v1/objects/{id}/state", s.editState)
		r.Put("/v1/objects/{id}/members", s.setMembers)
		r.Post("/v1/objects/{id}/transitions", s.startTransition)
		r.Post("/v1/objects/{id}/runs", s.startObjectRun)
		r.Get("/v1/objects/{id}/events", s.objectEvents)
		r.Post("/v1/objects/{id}/conversations", s.openConversation)
		r.Patch("/v1/objects/{id}/conversations/{cid}", s.updateConversation)
		r.Get("/v1/objects/{id}/conversations/{cid}/messages", s.listMessages)
		r.Post("/v1/objects/{id}/conversations/{cid}/messages", s.say)
		r.Put("/v1/objects/{id}/conversations/{cid}/messages/{seq}/rating", s.rateMessage)
		r.Post("/v1/objects/{id}/conversations/{cid}/files", s.uploadFile)
		r.Get("/v1/objects/{id}/files/{fid}", s.getFile)
		r.Delete("/v1/objects/{id}/files/{fid}", s.deleteFile)
	})
	return r
}

type ctxKey struct{}

// who is the caller of a request; caller is its name; actor is who acts, for the audit.
func who(ctx context.Context) Caller { v, _ := ctx.Value(ctxKey{}).(Caller); return v }

func caller(ctx context.Context) string { return who(ctx).Name }

func actor(ctx context.Context) audit.Actor {
	c := who(ctx)
	return audit.Actor{Name: c.Name, Account: c.Account}
}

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

// serviceAccount is the id of the service account of the platform, read once.
func (s *Server) serviceAccount(ctx context.Context) (uuid.UUID, error) {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if s.service != uuid.Nil {
		return s.service, nil
	}
	id, err := account.Service(ctx, s.Pool)
	if err != nil {
		return uuid.Nil, err
	}
	s.service = id
	return id, nil
}

// auth lets in a bearer token (a system) or a session cookie (a person). A cookie request that
// changes something must come from the UI's own origin.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		with := func(c Caller) { next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c))) }
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			for t, name := range s.Tokens {
				if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
					c := Caller{Name: name, Kind: KindSystem, Groups: []string{}, Token: name}
					if s.Platform[name] {
						// a platform token acts as the service account
						id, err := s.serviceAccount(r.Context())
						if err != nil {
							s.Log.Error("service account", "err", err)
							writeErrCode(w, http.StatusServiceUnavailable, "unavailable", "cannot check the caller now")
							return
						}
						c.Account = id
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
			with(c)
		}
	})
}

// platformOnly lets in the platform team only: its tokens, sessions and group. A system token
// outside CHARTER_PLATFORM is turned away too.
func (s *Server) platformOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.platform(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "for the platform team")
			return
		}
		next.ServeHTTP(w, r)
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
	envs, ok, err := s.split(source, r, body)
	if !ok {
		writeNotFound(w)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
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
	case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrNoConnection), strings.Contains(err.Error(), "has no scenario"):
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

// resolve answers an approval wait from the CLI or the API: bearer token and {"decision", "fingerprint"}.
// Chat buttons reach the core through their channel driver (driver.Callbacks).
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	waitID := chi.URLParam(r, "id")
	var req struct {
		Decision    string `json:"decision"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "body is not JSON")
		return
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		writeErr(w, http.StatusBadRequest, "decision must be approve or reject")
		return
	}
	// a token of the core answers as a system: an access with approval: required waits for a person
	by, resolve := caller(r.Context()), s.Engine.ResolveAsSystem
	if req.Decision == "approve" {
		// a publication of a package: only publishers confirm it, over an existing agent only its owners
		if err := s.Engine.CheckPublisher(r.Context(), waitID, by, s.Publishers[by], s.platform(r.Context())); err != nil {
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
	if who(r.Context()).Kind == KindPerson {
		resolve = s.Engine.ResolveAsOwner
	}
	err := resolve(r.Context(), waitID, by, req.Fingerprint, req.Decision == "approve")
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"wait_id": waitID, "decision": req.Decision, "by": by})
	case errors.Is(err, run.ErrWaitClosed):
		writeErrCode(w, http.StatusConflict, "wait_closed", err.Error())
	case errors.Is(err, run.ErrFingerprint):
		writeErrCode(w, http.StatusConflict, "fingerprint_mismatch", err.Error())
	case errors.Is(err, run.ErrSameApprover):
		writeErrCode(w, http.StatusConflict, "same_approver", err.Error())
	case errors.Is(err, run.ErrSuspended):
		writeErrCode(w, http.StatusConflict, "suspended", err.Error())
	case errors.Is(err, run.ErrNotApprover):
		writeErrCode(w, http.StatusForbidden, "forbidden", err.Error())
	default:
		s.Log.Error("resolve wait", "wait", waitID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *Server) setSwitch(off bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Connection string `json:"connection"`
			Reason     string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
		if strings.TrimSpace(req.Reason) == "" {
			writeErr(w, http.StatusBadRequest, "reason is required")
			return
		}
		name, by := chi.URLParam(r, "name"), caller(r.Context())
		var err error
		if off {
			err = registry.Suspend(r.Context(), s.Pool, name, req.Connection, actor(r.Context()), req.Reason, false)
		} else {
			err = registry.Resume(r.Context(), s.Pool, name, req.Connection, actor(r.Context()), req.Reason)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		resp := map[string]any{"agent": name, "connection": req.Connection, "off": off}
		if off {
			// the switch also stops what already waits for approval
			n, err := s.Engine.CancelWaits(r.Context(), name, req.Connection, by)
			if err != nil {
				s.Log.Error("cancel waits", "agent", name, "err", err)
				writeErr(w, http.StatusInternalServerError, "switched off, but open approvals were not cancelled: "+err.Error())
				return
			}
			resp["cancelled_waits"] = n
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.Pool.Query(r.Context(), `
		SELECT id, agent, scenario, connection, state, status, object_key, error, received_at, finished_at
		FROM runs WHERE ($1 = '' OR agent = $1) AND ($2 = '' OR status = $2)
		ORDER BY received_at DESC LIMIT $3`, q.Get("agent"), q.Get("status"), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type item struct {
		ID         string     `json:"id"`
		Agent      string     `json:"agent"`
		Scenario   string     `json:"scenario"`
		Connection string     `json:"connection"`
		State      string     `json:"state"`
		Status     string     `json:"status"`
		ObjectKey  string     `json:"object_key"`
		Error      string     `json:"error,omitempty"`
		ReceivedAt time.Time  `json:"received_at"`
		FinishedAt *time.Time `json:"finished_at,omitempty"`
	}
	out := []item{}
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.ID, &it.Agent, &it.Scenario, &it.Connection, &it.State, &it.Status, &it.ObjectKey,
			&it.Error, &it.ReceivedAt, &it.FinishedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// usage is what the columns of the run sum up, in the shape of driver.Usage
	var u driver.Usage
	err := s.Pool.QueryRow(r.Context(), `
		SELECT tokens_in, tokens_out, tokens_cached, tokens_reasoning, tool_calls, tool_errors, cost, cost_unknown,
		       model, provider, finish_reason
		FROM runs WHERE id::text = $1`, id).Scan(&u.InputTokens, &u.OutputTokens, &u.CachedTokens, &u.ReasoningTokens,
		&u.ToolCalls, &u.ToolErrors, &u.Cost, &u.CostUnknown, &u.Model, &u.Provider, &u.FinishReason)
	if errors.Is(err, pgx.ErrNoRows) {
		writeNotFound(w)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	usage, err := json.Marshal(u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var doc []byte
	err = s.Pool.QueryRow(r.Context(), `
		SELECT jsonb_build_object(
			'id', r.id, 'agent', r.agent, 'version', v.version, 'scenario', r.scenario, 'connection', r.connection,
			'state', r.state, 'status', r.status, 'envelope', r.envelope, 'output', r.output, 'usage', $2::jsonb,
			'error', r.error, 'received_at', r.received_at, 'started_at', r.started_at, 'finished_at', r.finished_at,
			'steps', coalesce((SELECT jsonb_agg(jsonb_build_object('state', s.state, 'attempt', s.attempt,
				'outcome', s.outcome, 'started_at', s.started_at, 'finished_at', s.finished_at) ORDER BY s.seq)
				FROM run_steps s WHERE s.run_id = r.id AND s.kind = 'stage' AND s.outcome IS NOT NULL), '[]'::jsonb),
			'waits', coalesce((SELECT jsonb_agg(jsonb_build_object('id', w.id, 'kind', w.kind, 'state', w.state,
				'deadline', w.deadline, 'resolved_by', w.resolved_by)) FROM waits w WHERE w.run_id = r.id), '[]'::jsonb))
		FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE r.id::text = $1`, id, usage).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		writeNotFound(w)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(doc)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	var doc []byte
	err := s.Pool.QueryRow(r.Context(), `
		SELECT coalesce(jsonb_agg(jsonb_build_object(
			'name', a.name, 'team', a.team, 'owner', a.owner,
			'version', (SELECT version FROM agent_versions v WHERE v.agent = a.name AND applied_at IS NOT NULL
			            ORDER BY applied_at DESC LIMIT 1),
			'source_object', (SELECT source_object FROM agent_versions v WHERE v.agent = a.name AND applied_at IS NOT NULL
			            ORDER BY applied_at DESC LIMIT 1),
			'switches', coalesce((SELECT jsonb_agg(jsonb_build_object('connection', s.connection, 'state', s.state,
				'reason', s.reason, 'changed_by', s.changed_by, 'changed_at', s.changed_at))
				FROM switches s WHERE s.agent = a.name), '[]'::jsonb)) ORDER BY a.name), '[]'::jsonb)
		FROM agents a`).Scan(&doc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"agents":` + string(doc) + `}`))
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
	writeJSON(w, http.StatusOK, map[string]any{"person": c.Name, "account": acct, "kind": c.Kind, "groups": c.Groups,
		"platform": s.platform(r.Context())})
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

// writeAcceptErr answers an error of Accept or Route: what names a missing agent, connection,
// scenario or source is the canonical 404.
func writeAcceptErr(w http.ResponseWriter, err error) {
	if st := acceptStatus(err); st == http.StatusNotFound {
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
