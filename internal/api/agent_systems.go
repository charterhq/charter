package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/webhook"
)

// systemOwner is whose connections a request is about, without a look into the package; false – answered.
func (s *Server) systemOwner(w http.ResponseWriter, r *http.Request) (run.SystemUse, bool) {
	t := webhook.Target{Agent: chi.URLParam(r, "name")}
	if object := r.URL.Query().Get("object"); object != "" {
		id, ok := s.ownDraft(w, r, object)
		if !ok {
			return run.SystemUse{}, false
		}
		t.Object = id
	} else if !s.ownAgent(w, r, t.Agent) {
		return run.SystemUse{}, false
	}
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return run.SystemUse{}, false
	}
	u, err := s.Engine.SystemOwner(r.Context(), t)
	if err != nil {
		s.Log.Error("the owner of connections", "agent", t.Agent, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return u, false
	}
	return u, true
}

// systemUses are the systems the agent of a request uses, or its draft (?object=): its owner or an
// administrator sees them; false – answered.
func (s *Server) systemUses(w http.ResponseWriter, r *http.Request) ([]run.SystemUse, bool) {
	t := webhook.Target{Agent: chi.URLParam(r, "name")}
	if object := r.URL.Query().Get("object"); object != "" {
		id, ok := s.ownDraft(w, r, object)
		if !ok {
			return nil, false
		}
		t.Object = id
	} else if !s.ownAgent(w, r, t.Agent) {
		return nil, false
	}
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return nil, false
	}
	uses, err := s.Engine.SystemUses(r.Context(), t)
	switch {
	case run.IsBadDraft(err):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_draft", "the draft does not load as a package yet")
		return nil, false
	case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrObjectNotFound):
		writeNotFound(w)
		return nil, false
	case err != nil:
		s.Log.Error("systems of an agent", "agent", t.Agent, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	return uses, true
}

// systemUse is the system of a request the agent uses; false – answered.
//
// For a draft ?functions=a,b&scenario=<name> asks for the system as it would be with these functions in the package:
// the package need not name it yet.
func (s *Server) systemUse(w http.ResponseWriter, r *http.Request) (run.SystemUse, bool) {
	if object, wish := wishOf(r); object != "" && len(wish.Functions) > 0 {
		id, ok := s.ownDraft(w, r, object)
		if !ok {
			return run.SystemUse{}, false
		}
		if s.Systems == nil {
			writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
			return run.SystemUse{}, false
		}
		u, err := s.Engine.WishedSystem(r.Context(), id, wish)
		if err != nil {
			s.connectErr(w, err)
			return u, false
		}
		return u, true
	}
	uses, ok := s.systemUses(w, r)
	if !ok {
		return run.SystemUse{}, false
	}
	name := chi.URLParam(r, "system")
	for _, u := range uses {
		if u.System == name {
			return u, true
		}
	}
	writeErrCode(w, http.StatusNotFound, "system_unknown", "the agent uses no system "+name+" of this installation")
	return run.SystemUse{}, false
}

// wishOf is the draft of a request and what is asked of the system for it.
func wishOf(r *http.Request) (string, run.SystemWish) {
	q := r.URL.Query()
	wish := run.SystemWish{System: chi.URLParam(r, "system"), Scenario: q.Get("scenario")}
	for _, f := range strings.Split(q.Get("functions"), ",") {
		if f = strings.TrimSpace(f); f != "" {
			wish.Functions = append(wish.Functions, f)
		}
	}
	return q.Get("object"), wish
}

// connectErr answers why a system cannot be written into a draft.
func (s *Server) connectErr(w http.ResponseWriter, err error) {
	var ce *run.ConnectError
	if !errors.As(err, &ce) {
		s.accessErr(w, err)
		return
	}
	status := http.StatusUnprocessableEntity
	switch ce.Code {
	case "system_unknown":
		status = http.StatusNotFound
	case "stale", "frozen":
		status = http.StatusConflict
	}
	out := map[string]any{"code": ce.Code, "error": ce.Msg}
	if ce.Scenarios != nil {
		out["scenarios"] = ce.Scenarios
	}
	writeJSON(w, status, out)
}

// ownerOnly says whether the caller owns the agent of the use: a key and an agreement are of the owner, and
// nobody gives them for another.
func (s *Server) ownerOnly(w http.ResponseWriter, r *http.Request, u run.SystemUse) bool {
	if a := who(r.Context()).Account; a == uuid.Nil || a != u.Owner {
		writeErrCode(w, http.StatusForbidden, "owner_only", "the owner of the agent connects it with a key of their own")
		return false
	}
	return true
}

func (s *Server) systemAnswer(w http.ResponseWriter, it accesses.SystemItem, err error) {
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// connected lets the agent that asked for a connection go on when a person has made the last of them (ok). What the
// person did stands whatever comes of it: a turn that did not begin is asked for by a button in the UI.
func (s *Server) connected(r *http.Request, object, kind, name string, ok bool) {
	if !ok || object == "" || object == uuid.Nil.String() || who(r.Context()).Kind != KindPerson {
		return
	}
	if s.entersObject(r, object) != nil {
		return
	}
	ctx := context.WithoutCancel(r.Context()) // the connection is written: a closed tab takes nothing back
	if _, err := s.Engine.Connected(ctx, object, kind, name, actor(ctx), who(ctx).Groups); err != nil {
		s.Log.Warn("the agent does not go on after a connection", "object", object, "kind", kind, "name", name, "err", err)
	}
}

// listAgentSystems lists the systems an agent uses with the state of each connection.
//
//	GET /v1/agents/{name}/systems           of the draft of an object: ?object=<id>, here and below
func (s *Server) listAgentSystems(w http.ResponseWriter, r *http.Request) {
	uses, ok := s.systemUses(w, r)
	if !ok {
		return
	}
	items := make([]accesses.SystemItem, 0, len(uses))
	for _, u := range uses {
		it, err := s.Systems.Item(r.Context(), u)
		if err != nil {
			s.accessErr(w, err)
			return
		}
		items = append(items, s.forCaller(r, u, it))
	}
	if t, ok := s.systemOwner(w, r); !ok {
		return
	} else {
		names := []string{}
		for _, u := range uses {
			names = append(names, u.System)
		}
		kept, err := s.Systems.Kept(r.Context(), t, names)
		if err != nil {
			s.accessErr(w, err)
			return
		}
		for _, it := range kept {
			items = append(items, s.forCaller(r, t, it))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// getAgentSystem is one connection: what the agent asks for and what is agreed.
//
//	GET /v1/agents/{name}/systems/{system}
func (s *Server) getAgentSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := s.systemUse(w, r)
	if !ok {
		return
	}
	it, err := s.Systems.Item(r.Context(), u)
	s.systemAnswer(w, s.forCaller(r, u, it), err)
}

// putAgentSystem lets the agent work with a key of its owner: one they have, or a new one, which is theirs from then on.
//
//	PUT /v1/agents/{name}/systems/{system}   {"key": "<id>"} or {"name": "...", "address": "...", "fields": {"key": "..."}};
//	                                         "account": "same" | "other" after 409 account_changed
func (s *Server) putAgentSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := s.systemUse(w, r)
	if !ok || !s.ownerOnly(w, r, u) {
		return
	}
	if _, ok := s.keyPerson(w, r); !ok {
		return
	}
	_, g, ok := readKey(w, r)
	if !ok {
		return
	}
	it, err := s.Systems.Connect(r.Context(), actor(r.Context()), who(r.Context()).Account, u, g)
	if err == nil && u.Object == uuid.Nil {
		if _, err := s.Engine.CancelSystemWaits(r.Context(), u.Agent, u.System, caller(r.Context())); err != nil {
			s.Log.Warn("the waits of a changed connection stay open", "agent", u.Agent, "system", u.System, "err", err)
		}
	}
	s.connected(r, u.Object.String(), run.ConnectSystem, u.System, err == nil && it.State == "ok")
	s.systemAnswer(w, s.forCaller(r, u, it), err)
}

// forCaller leaves the name of a key to its owner: an administrator sees that there is one.
func (s *Server) forCaller(r *http.Request, u run.SystemUse, it accesses.SystemItem) accesses.SystemItem {
	if it.Key != nil && who(r.Context()).Account != u.Owner {
		it.Key = nil
	}
	return it
}

// agreeAgentSystem is the word of the owner to what they were shown.
//
//	POST /v1/agents/{name}/systems/{system}/consent   {"digest": "sha256:...", "functions": {"get_issue": {}, "assign_issue": {"mode": "auto"}}}
func (s *Server) agreeAgentSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := s.systemUse(w, r)
	if !ok || !s.ownerOnly(w, r, u) {
		return
	}
	if who(r.Context()).Kind != KindPerson {
		writeErrCode(w, http.StatusForbidden, "person_only", "a person agrees to what an agent may do, not a token")
		return
	}
	var body struct {
		Digest    string                     `json:"digest"`
		Functions map[string]accesses.Choice `json:"functions"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	if _, wish := wishOf(r); u.Placement != nil {
		s.agreeAndPlace(w, r, u, wish, body.Digest, body.Functions)
		return
	}
	it, err := s.Systems.Agree(r.Context(), actor(r.Context()), u, body.Digest, body.Functions)
	s.connected(r, u.Object.String(), run.ConnectSystem, u.System, err == nil && it.State == "ok")
	s.systemAnswer(w, it, err)
}

// tryAgentSystem reads a system the draft describes by its canaries, with the key its owner has just given: does it
// answer as the package says. The answer has outcomes and names of fields, never a value; fix is the scenario that writes
// the description, to start with POST /v1/objects/{id}/runs.
//
//	POST /v1/agents/{name}/systems/{system}/try?object=<id>
//	→ 200 {"state": "ok", "calls": [{"function": "list_deals", "outcome": "ok", "statuses": [200], "records": 20, "missing": ["deals.amount"]}],
//	       "fix": {"scenario": "...", "label": "...", "rev": 7}}
func (s *Server) tryAgentSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := s.systemUse(w, r)
	if !ok || !s.ownerOnly(w, r, u) {
		return
	}
	if who(r.Context()).Kind != KindPerson {
		writeErrCode(w, http.StatusForbidden, "person_only", "a person tries a system with their key, not a token")
		return
	}
	if u.Object == uuid.Nil || u.Own[u.System] == nil {
		writeErrCode(w, http.StatusUnprocessableEntity, "not_a_draft", "only a system the draft of an agent describes itself is tried")
		return
	}
	res, err := s.Engine.TrySystem(r.Context(), actor(r.Context()), u.Object, u.Agent, u.System)
	var pe *run.PublishError
	switch {
	case errors.Is(err, run.ErrNoTrials):
		writeErrCode(w, http.StatusNotImplemented, "trials_off", err.Error())
		return
	case errors.As(err, &pe):
		writeErrCode(w, http.StatusUnprocessableEntity, pe.Code, pe.Msg)
		return
	case err != nil:
		s.accessErr(w, err)
		return
	}
	// the shapes are for the model that writes descriptions
	var tried struct {
		State string `json:"state"`
		Calls []struct {
			Function  string   `json:"function"`
			Outcome   string   `json:"outcome"`
			Statuses  []int    `json:"statuses"`
			Missing   []string `json:"missing,omitempty"`
			Ambiguous []string `json:"ambiguous,omitempty"`
			Records   *int     `json:"records,omitempty"`
			Of        string   `json:"of,omitempty"`
		} `json:"calls"`
		Fix *run.SystemFix `json:"fix,omitempty"`
	}
	if err := json.Unmarshal(res.Tried, &tried); err != nil {
		s.accessErr(w, err)
		return
	}
	tried.Fix = res.Fix
	writeJSON(w, http.StatusOK, tried)
}

// agreeAndPlace writes the system into the draft with the word of its owner: both or neither.
func (s *Server) agreeAndPlace(w http.ResponseWriter, r *http.Request, u run.SystemUse, wish run.SystemWish, digest string, choices map[string]accesses.Choice) {
	placed := run.SystemPlaced{When: map[string]string{}, Auto: map[string]bool{}}
	for _, n := range wish.Functions {
		c, ok := choices[n]
		if !ok {
			writeErrCode(w, http.StatusUnprocessableEntity, "invalid", n+" is asked for and not agreed to")
			return
		}
		if len(c.When) > 1000 {
			writeErrCode(w, http.StatusUnprocessableEntity, "invalid", n+": when is longer than 1000 bytes")
			return
		}
		if c.When = strings.TrimSpace(c.When); c.When == "" && slices.ContainsFunc(u.Changes, func(f string) bool { return f == n }) {
			writeErrCode(w, http.StatusUnprocessableEntity, "when_required", n+": say when the agent makes the change")
			return
		}
		placed.Auto[n], placed.When[n] = c.Mode == integration.ModeAuto, c.When
	}
	it, err := s.Systems.AgreeAnd(r.Context(), actor(r.Context()), u, digest, choices, func(ctx context.Context, tx pgx.Tx, schemas map[string]json.RawMessage) error {
		placed.Schemas = schemas
		return s.Engine.PlaceSystem(ctx, tx, u.Object, wish, placed, actor(ctx).Name)
	})
	if err != nil {
		s.connectErr(w, err)
		return
	}
	s.connected(r, u.Object.String(), run.ConnectSystem, u.System, it.State == "ok")
	writeJSON(w, http.StatusOK, it)
}

// checkAgentSystem proves the kept key again.
//
//	POST /v1/agents/{name}/systems/{system}/check
func (s *Server) checkAgentSystem(w http.ResponseWriter, r *http.Request) {
	s.onSystem(w, r, func(ctx context.Context, u run.SystemUse) (accesses.SystemItem, error) {
		return s.Systems.Recheck(ctx, actor(ctx), u)
	})
}

func (s *Server) onSystem(w http.ResponseWriter, r *http.Request, f func(context.Context, run.SystemUse) (accesses.SystemItem, error)) {
	u, ok := s.systemUse(w, r)
	if !ok {
		return
	}
	it, err := f(r.Context(), u)
	s.connected(r, u.Object.String(), run.ConnectSystem, u.System, err == nil && it.State == "ok")
	s.systemAnswer(w, s.forCaller(r, u, it), err)
}

// deleteAgentSystem takes the agent away from the system: the owner or an administrator, at once. A key the owner has
// stays theirs.
//
//	DELETE /v1/agents/{name}/systems/{system}
func (s *Server) deleteAgentSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := s.systemOwner(w, r)
	if !ok {
		return
	}
	u.System = chi.URLParam(r, "system")
	if err := s.Systems.Revoke(r.Context(), actor(r.Context()), u); err != nil {
		s.accessErr(w, err)
		return
	}
	if u.Object == uuid.Nil {
		// nobody is asked about a change that cannot go any more; one approved meanwhile is refused when it leaves
		if _, err := s.Engine.CancelSystemWaits(r.Context(), u.Agent, u.System, caller(r.Context())); err != nil {
			s.Log.Warn("the waits of a connection taken back stay open", "agent", u.Agent, "system", u.System, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
