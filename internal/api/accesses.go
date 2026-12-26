package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// accessTarget is the latest version of agent name as its owner or the platform sees it: the owner, the
// integrations and the connections. An agent the caller does not see is not found.
func (s *Server) accessTarget(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, []pkg.Integration, []string, bool) {
	raw, _, _, err := s.agents().Latest(r.Context(), s.scope(r.Context()), name)
	if errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
		return uuid.Nil, nil, nil, false
	}
	if err != nil {
		s.Log.Error("access: latest version", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return uuid.Nil, nil, nil, false
	}
	var st pkg.Stored
	if err := json.Unmarshal(raw, &st); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return uuid.Nil, nil, nil, false
	}
	row, err := s.agents().Get(r.Context(), s.scope(r.Context()), name)
	if err != nil {
		writeNotFound(w)
		return uuid.Nil, nil, nil, false
	}
	owner := row.Owner.ID
	if s.Accesses == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "accesses of owners are off in this core")
		return uuid.Nil, nil, nil, false
	}
	conns := make([]string, 0, len(st.Connections))
	for c := range st.Connections {
		conns = append(conns, c)
	}
	sort.Strings(conns)
	return owner, st.Agent.Spec.Integrations, conns, true
}

// accessOf is the target of one integration of the latest version.
func (s *Server) accessOf(w http.ResponseWriter, r *http.Request) (accesses.Target, bool) {
	name, integ := chi.URLParam(r, "name"), chi.URLParam(r, "integration")
	owner, ins, conns, ok := s.accessTarget(w, r, name)
	if !ok {
		return accesses.Target{}, false
	}
	for _, in := range ins {
		if in.Name == integ {
			return accesses.Target{Agent: name, Owner: owner, Integration: in, Connections: conns}, true
		}
	}
	writeErrCode(w, http.StatusNotFound, "integration_unknown", "the agent has no integration "+integ)
	return accesses.Target{}, false
}

// draftOf is the target of one integration of the draft package of a builder object: the files the
// @publish transition of the object would take now. Only the creator of the object or the platform sees
// it; the access goes to the creator, for a name that is free or the creator's.
func (s *Server) draftOf(w http.ResponseWriter, r *http.Request, objectID string) (accesses.Target, bool) {
	name, integ := chi.URLParam(r, "name"), chi.URLParam(r, "integration")
	if s.Accesses == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "accesses of owners are off in this core")
		return accesses.Target{}, false
	}
	ctx := r.Context()
	platform := s.scope(ctx).Admin()
	d, err := s.Engine.DraftPackage(ctx, objectID)
	var pe *run.PublishError
	switch {
	case errors.Is(err, run.ErrObjectNotFound), errors.Is(err, run.ErrNoPublish):
		writeNotFound(w)
		return accesses.Target{}, false
	case errors.As(err, &pe):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_draft", pe.Error())
		return accesses.Target{}, false
	case err != nil:
		s.Log.Error("access: draft", "object", objectID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return accesses.Target{}, false
	}
	if !platform && (d.Creator == uuid.Nil || d.Creator != who(ctx).Account) {
		writeNotFound(w) // an object of someone else is not shown
		return accesses.Target{}, false
	}
	if d.Creator == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "the draft has no account of its creator to own the access")
		return accesses.Target{}, false
	}
	fsys, err := publish.Files(d.Files)
	var l publish.Loaded
	var problems pkg.Problems
	if err == nil {
		l, problems, err = publish.FromFS(ctx, fsys, nil, nil, publish.FetchNone)
	}
	if err != nil || problems != nil {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_draft", "the draft does not load as a package yet")
		return accesses.Target{}, false
	}
	if l.Package.Agent.Metadata.Name != name {
		writeErrCode(w, http.StatusConflict, "stale", "the draft names agent "+l.Package.Agent.Metadata.Name)
		return accesses.Target{}, false
	}
	if _, err := s.agents().CheckName(ctx, s.scope(ctx), name, d.Creator, nil); err != nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "agent "+name+" is someone else's")
		return accesses.Target{}, false
	}
	var st pkg.Stored
	if err := json.Unmarshal(l.Stored, &st); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return accesses.Target{}, false
	}
	conns := make([]string, 0, len(st.Connections))
	for c := range st.Connections {
		conns = append(conns, c)
	}
	sort.Strings(conns)
	for _, in := range st.Agent.Spec.Integrations {
		if in.Name == integ {
			return accesses.Target{Agent: name, Owner: d.Creator, Integration: in, Connections: conns}, true
		}
	}
	writeErrCode(w, http.StatusNotFound, "integration_unknown", "the draft has no integration "+integ)
	return accesses.Target{}, false
}

// targetOf is the target of the draft of object, or of the latest version without one.
func (s *Server) targetOf(w http.ResponseWriter, r *http.Request, object string) (accesses.Target, bool) {
	if object != "" {
		return s.draftOf(w, r, object)
	}
	return s.accessOf(w, r)
}

// previewAccess is what the form shows before the key: rights, hint, who sees the data, the state.
//
//	GET /v1/accesses/{name}/{integration}/preview?object=…&url=…
func (s *Server) previewAccess(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	t, ok := s.targetOf(w, r, q.Get("object"))
	if !ok {
		return
	}
	it, err := s.Accesses.Preview(r.Context(), t, q.Get("url"))
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (s *Server) accessErr(w http.ResponseWriter, err error) {
	var e *accesses.Error
	if errors.As(err, &e) {
		if e.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(e.RetryAfter.Seconds())))
		}
		if e.Data != nil {
			out := map[string]any{"code": e.Code, "error": e.Msg}
			for k, v := range e.Data {
				out[k] = v
			}
			writeJSON(w, e.Status, out)
			return
		}
		if e.Detail != "" {
			writeJSON(w, e.Status, map[string]string{"code": e.Code, "error": e.Msg, "detail": e.Detail})
			return
		}
		writeErrCode(w, e.Status, e.Code, e.Msg)
		return
	}
	s.Log.Error("access", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// listIntegrations is every integration of the latest version of an agent with its access.
//
//	GET /v1/agents/{name}/integrations
func (s *Server) listIntegrations(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	owner, ins, conns, ok := s.accessTarget(w, r, name)
	if !ok {
		return
	}
	items, err := s.Accesses.List(r.Context(), name, owner, ins, conns)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// putAccess enters the access of the owner to an integration. Neither the body nor an error of reading
// it is logged or answered: it holds the key.
//
//	PUT /v1/accesses/{name}/{integration}   {"url": "...", "fields": {"key": "..."}, "ops_digest": "sha256:...", "object": "..."}
func (s *Server) putAccess(w http.ResponseWriter, r *http.Request) {
	c := who(r.Context())
	if c.Account == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "an access is entered by a person or a platform token")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	var body struct {
		URL       string            `json:"url"`
		Fields    map[string]string `json:"fields"`
		OpsDigest string            `json:"ops_digest"`
		Object    string            `json:"object"`
	}
	if json.Unmarshal(raw, &body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	t, ok := s.targetOf(w, r, body.Object)
	if !ok {
		return
	}
	res, err := s.Accesses.Set(r.Context(), actor(r.Context()), c.Account, t, body.URL, body.Fields, body.OpsDigest)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.connected(r, body.Object, run.ConnectAccess, t.Integration.Name, true)
	writeJSON(w, http.StatusOK, res)
}

// deleteAccess takes the access to an integration away.
//
//	DELETE /v1/accesses/{name}/{integration}
func (s *Server) deleteAccess(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if object := r.URL.Query().Get("object"); object != "" {
		if _, ok := s.heldByDraft(w, r, object); !ok {
			return
		}
	} else if _, _, _, ok := s.accessTarget(w, r, name); !ok {
		return
	}
	if err := s.Accesses.Delete(r.Context(), actor(r.Context()), name, chi.URLParam(r, "integration")); err != nil {
		s.accessErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// heldByDraft is the target of an access its draft has entered; false – answered. A draft may be named as the
// agent of someone else, whose access is not its to check or to take away.
func (s *Server) heldByDraft(w http.ResponseWriter, r *http.Request, object string) (accesses.Target, bool) {
	t, ok := s.draftOf(w, r, object)
	if !ok {
		return t, false
	}
	a := s.Live.Snapshot().IntegrationAccessOf(access.AgentOf(r.Context(), t.Agent), t.Integration.Name)
	if a == nil || a.Owner != t.Owner.String() {
		writeNotFound(w)
		return t, false
	}
	return t, true
}

// checkAccess checks the key of an access again.
//
//	POST /v1/accesses/{name}/{integration}/check   of a draft: ?object=<id>, as of DELETE
func (s *Server) checkAccess(w http.ResponseWriter, r *http.Request) {
	t, ok := accesses.Target{}, false
	if object := r.URL.Query().Get("object"); object != "" {
		t, ok = s.heldByDraft(w, r, object)
	} else {
		t, ok = s.accessOf(w, r)
	}
	if !ok {
		return
	}
	res, err := s.Accesses.Recheck(r.Context(), actor(r.Context()), t)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.connected(r, r.URL.Query().Get("object"), run.ConnectAccess, t.Integration.Name, true)
	writeJSON(w, http.StatusOK, res)
}

// consentAccess agrees the access to the operations of the latest version or of the draft of object.
//
//	POST /v1/accesses/{name}/{integration}/consent   {"ops_digest": "sha256:...", "object": "..."}
func (s *Server) consentAccess(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OpsDigest string `json:"ops_digest"`
		Object    string `json:"object"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	t, ok := s.targetOf(w, r, body.Object)
	if !ok {
		return
	}
	if err := s.Accesses.Consent(r.Context(), actor(r.Context()), t, body.OpsDigest); err != nil {
		s.accessErr(w, err)
		return
	}
	s.connected(r, body.Object, run.ConnectAccess, t.Integration.Name, true)
	w.WriteHeader(http.StatusNoContent)
}
