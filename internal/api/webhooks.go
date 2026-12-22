package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/webhook"
)

// takeEvent takes an event of a system by a webhook of an agent (spec 026). There is no caller: the key
// of the webhook proves the sender and gives nothing else. Until it is proven every answer is the same
// 404, so an address tells nothing. After it the answer is 200 whatever becomes of the event: a
// system that gets errors stops sending, and it cannot mend what the owner of the agent has to.
//
//	POST /v1/webhooks/{id}         the key in a header, or a signature of the body
//	POST /v1/webhooks/{id}/{key}   a secret address
func (s *Server) takeEvent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	ctx, hook, err := s.Engine.FindWebhook(r.Context(), id)
	if errors.Is(err, run.ErrAgentNotFound) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.eventFailed(w, id, err)
		return
	}
	refuse := func() {
		if err := s.Engine.WebhookRefused(ctx, hook); err != nil {
			s.Log.Error("webhook: refusal not noted", "webhook", id, "err", err)
		}
		writeNotFound(w)
	}
	pathKey := chi.URLParam(r, "key")
	if (pathKey != "") != (hook.Mode == webhook.ModeURL) {
		refuse()
		return
	}
	key, proven := "", false
	switch hook.Mode {
	case webhook.ModeURL:
		key, proven = pathKey, webhook.Match(pathKey, hook.Hash)
	case webhook.ModeHeader:
		key, proven = webhook.FromHeaders(r.Header, hook.Hash)
	case webhook.ModeSignature:
		proven = webhook.Signed(r.Header) // the body is still to be checked
	}
	if !proven {
		refuse()
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, run.WebhookBodyMax+1))
	large := len(body) > run.WebhookBodyMax
	if hook.Mode == webhook.ModeSignature {
		secret, serr := s.webhooks().Secret(ctx, id)
		if serr != nil {
			s.eventFailed(w, id, serr)
			return
		}
		if err != nil || large || !webhook.Verify(r.Header, secret, body, time.Now()) {
			refuse()
			return
		}
	}
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "the body was not read whole")
		return
	}
	if large {
		writeErrCode(w, http.StatusRequestEntityTooLarge, "too_large", "an event is up to 1 MiB")
		return
	}
	headers, body := webhook.Clean(r.Header, body, key)
	res, err := s.Engine.TakeEvent(ctx, hook, headers, body)
	switch {
	case errors.Is(err, run.ErrWebhookBusy):
		w.Header().Set("Retry-After", "60")
		writeErrCode(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	case err != nil:
		s.eventFailed(w, id, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// eventFailed asks the sender to deliver again: the event is not kept.
func (s *Server) eventFailed(w http.ResponseWriter, id uuid.UUID, err error) {
	s.Log.Error("webhook: event not taken", "webhook", id, "err", err)
	w.Header().Set("Retry-After", "30")
	writeErrCode(w, http.StatusServiceUnavailable, "unavailable", "the event is not taken, deliver it again")
}

func (s *Server) webhooks() *webhook.Store { return &webhook.Store{Pool: s.Pool, Values: s.Values} }

// webhookOf is the webhook a request names, of an agent the caller may change; false – answered.
func (s *Server) webhookOf(w http.ResponseWriter, r *http.Request) (webhook.Target, bool) {
	t := webhook.Target{Agent: chi.URLParam(r, "name"), Connection: chi.URLParam(r, "connection"), Source: chi.URLParam(r, "source")}
	object := r.URL.Query().Get("object")
	if object == "" {
		return t, s.ownAgent(w, r, t.Agent)
	}
	var ok bool
	t.Object, ok = s.ownDraft(w, r, object)
	return t, ok
}

// ownDraft says whether an object is a draft of the caller: its creator or an administrator; false – answered.
// The name of the agent in the address says nothing then: the draft may change it.
func (s *Server) ownDraft(w http.ResponseWriter, r *http.Request, object string) (uuid.UUID, bool) {
	id, err := uuid.Parse(object)
	if err != nil {
		writeNotFound(w)
		return id, false
	}
	owner, err := s.Engine.DraftOwner(r.Context(), id)
	switch {
	case errors.Is(err, run.ErrObjectNotFound), errors.Is(err, run.ErrNoPublish):
		writeNotFound(w)
		return id, false
	case err != nil:
		s.webhookFailed(w, err)
		return id, false
	case !s.scope(r.Context()).Admin() && (owner == uuid.Nil || owner != who(r.Context()).Account):
		writeNotFound(w)
		return id, false
	}
	return id, true
}

// ownAgent says whether the agent is of the organization of the request and the caller sees it: its
// owner or an administrator; false – answered.
func (s *Server) ownAgent(w http.ResponseWriter, r *http.Request, name string) bool {
	err := s.agents().Visible(r.Context(), s.scope(r.Context()), name)
	if err == nil {
		return true
	}
	if errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
	} else {
		s.webhookFailed(w, err)
	}
	return false
}

func (s *Server) webhookFailed(w http.ResponseWriter, err error) {
	s.Log.Error("webhooks", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// webhookURL is the address of a webhook; without CHARTER_PUBLIC_URL, its path.
func (s *Server) webhookURL(id uuid.UUID) string {
	return strings.TrimSuffix(s.PublicURL, "/") + "/v1/webhooks/" + id.String()
}

// listWebhooks lists the webhooks of an agent with their states.
//
//	GET /v1/agents/{name}/webhooks          of the draft of an object: ?object=<id>, here and below
func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	list, err := s.Engine.Webhooks(r.Context(), t)
	if err != nil {
		s.webhookFailed(w, err)
		return
	}
	type item struct {
		run.WebhookInfo
		URL string `json:"url,omitempty"`
	}
	items := make([]item, 0, len(list))
	for _, h := range list {
		it := item{WebhookInfo: h}
		// a secret address is shown once, as any key
		if h.Key != nil && h.Key.Mode != webhook.ModeURL {
			it.URL = s.webhookURL(*h.ID)
		}
		items = append(items, it)
	}
	modes := []string{webhook.ModeHeader, webhook.ModeURL}
	if s.webhooks().Signatures() {
		modes = []string{webhook.ModeHeader, webhook.ModeSignature, webhook.ModeURL}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "modes": modes})
}

// putWebhookKey gives a webhook a new key, shown in this answer only. replaces is set_at of the key
// the person saw, null – there was none.
//
//	PUT /v1/agents/{name}/webhooks/{connection}/{source}/key   {"mode": "header", "replaces": null, "secret": "..."}
func (s *Server) putWebhookKey(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	var req struct {
		Mode     string     `json:"mode"`
		Replaces *time.Time `json:"replaces"`
		// Secret is one the system made; only for signatures.
		Secret string `json:"secret"`
	}
	// an error of reading is not answered: the body may hold the secret
	if json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	switch req.Mode {
	case webhook.ModeHeader, webhook.ModeURL, webhook.ModeSignature:
	default:
		writeErrCode(w, http.StatusBadRequest, "invalid", "mode is header, signature or url")
		return
	}
	if req.Mode == webhook.ModeSignature && !s.webhooks().Signatures() {
		writeErrCode(w, http.StatusUnprocessableEntity, "no_secrets_key", "signatures need CHARTER_SECRETS_KEY: the core keeps their secret encrypted")
		return
	}
	key := webhook.NewKey(req.Mode)
	if req.Secret != "" {
		if req.Mode != webhook.ModeSignature {
			writeErrCode(w, http.StatusBadRequest, "invalid", "secret goes with mode signature")
			return
		}
		if err := webhook.CheckSecret(req.Secret); err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		key = req.Secret
	}
	takes, err := s.Engine.TakesEvents(r.Context(), t)
	if err != nil {
		s.webhookFailed(w, err)
		return
	}
	if !takes {
		writeErrCode(w, http.StatusNotFound, "source_unknown", "the agent takes no events of "+t.Connection+"/"+t.Source+" by a webhook")
		return
	}
	id, err := s.webhooks().SetKey(r.Context(), t, req.Mode, key, req.Replaces, actor(r.Context()))
	if errors.Is(err, webhook.ErrStale) {
		writeErrCode(w, http.StatusConflict, "stale", err.Error())
		return
	}
	if err != nil {
		s.webhookFailed(w, err)
		return
	}
	res := map[string]any{"id": id, "mode": req.Mode, "url": s.webhookURL(id)}
	switch {
	case req.Mode == webhook.ModeURL:
		res["url"] = s.webhookURL(id) + "/" + key
	case req.Secret == "":
		res["key"] = key
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// deleteWebhookKey takes the key away: the webhook answers 404 until it gets another.
//
//	DELETE /v1/agents/{name}/webhooks/{connection}/{source}/key
func (s *Server) deleteWebhookKey(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	switch err := s.webhooks().RevokeKey(r.Context(), t, actor(r.Context())); {
	case errors.Is(err, webhook.ErrNoKey):
		writeErrCode(w, http.StatusNotFound, "no_key", err.Error())
	case err != nil:
		s.webhookFailed(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// listWebhookEvents lists what came by a webhook, without bodies.
//
//	GET /v1/agents/{name}/webhooks/{connection}/{source}/events?before=&limit=
func (s *Server) listWebhookEvents(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	q, limit, before := r.URL.Query(), 20, uuid.Nil
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeErrCode(w, http.StatusBadRequest, "invalid", "limit is 1 to 100")
			return
		}
		limit = n
	}
	if v := q.Get("before"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid", "before is the id of an event")
			return
		}
		before = id
	}
	list, err := s.Engine.WebhookEvents(r.Context(), t, before, limit)
	if err != nil {
		s.webhookFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// getWebhookEvent is one event with what was sent; who opens it is written to the audit log.
//
//	GET /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}
func (s *Server) getWebhookEvent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "event"))
	if err != nil {
		writeNotFound(w)
		return
	}
	ev, h, body, err := s.Engine.WebhookEventBody(r.Context(), t, id, actor(r.Context()))
	if errors.Is(err, run.ErrNoWebhookEvent) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.webhookFailed(w, err)
		return
	}
	res := struct {
		run.WebhookEvent
		Headers http.Header `json:"headers"`
		Body    *string     `json:"body"`
		// Results are the trials of the event, for the creator of the draft alone: they show what was read with
		// their accesses.
		Results []run.Trial `json:"results,omitempty"`
	}{WebhookEvent: ev, Headers: h}
	for _, id := range ev.Trials {
		tr, err := s.Engine.TrialOf(r.Context(), id, who(r.Context()).Account)
		if errors.Is(err, run.ErrNoTrial) {
			continue // deleted by its age, or not the caller's
		}
		if err != nil {
			s.webhookFailed(w, err)
			return
		}
		res.Results = append(res.Results, tr)
	}
	if body != nil {
		text := strings.ToValidUTF8(string(body), "\uFFFD")
		res.Body = &text
	}
	writeJSON(w, http.StatusOK, res)
}

// replayWebhookEvent runs an event again; the same request_id asked twice runs it once.
//
//	POST /v1/agents/{name}/webhooks/{connection}/{source}/events/{event}/replay   {"request_id": "..."}
func (s *Server) replayWebhookEvent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "event"))
	if err != nil {
		writeNotFound(w)
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req) != nil || req.RequestID == "" || len(req.RequestID) > 100 {
		writeErrCode(w, http.StatusBadRequest, "invalid", "request_id is required, up to 100 characters")
		return
	}
	res, err := s.Engine.ReplayEvent(r.Context(), t, id, req.RequestID, actor(r.Context()))
	switch {
	case errors.Is(err, run.ErrNoWebhookEvent):
		writeNotFound(w)
	case errors.Is(err, run.ErrBodyGone):
		writeErrCode(w, http.StatusGone, "body_gone", err.Error())
	case err != nil:
		s.webhookFailed(w, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// clearWebhookEvents deletes the bodies of the events of a webhook.
//
//	DELETE /v1/agents/{name}/webhooks/{connection}/{source}/events
func (s *Server) clearWebhookEvents(w http.ResponseWriter, r *http.Request) {
	t, ok := s.webhookOf(w, r)
	if !ok {
		return
	}
	if err := s.Engine.ClearWebhook(r.Context(), t, actor(r.Context())); err != nil {
		s.webhookFailed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
