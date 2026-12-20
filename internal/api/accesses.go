package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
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

func (s *Server) accessErr(w http.ResponseWriter, err error) {
	var e *accesses.Error
	if errors.As(err, &e) {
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
//	PUT /v1/accesses/{name}/{integration}   {"url": "...", "fields": {"key": "..."}, "ops_digest": "sha256:..."}
func (s *Server) putAccess(w http.ResponseWriter, r *http.Request) {
	c := who(r.Context())
	if c.Account == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "an access is entered by a person or a platform token")
		return
	}
	t, ok := s.accessOf(w, r)
	if !ok {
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
	if body.Object != "" {
		writeErrCode(w, http.StatusNotImplemented, "object_later", "an access for a draft of the builder comes with the next step")
		return
	}
	res, err := s.Accesses.Set(r.Context(), actor(r.Context()), c.Account, t, body.URL, body.Fields, body.OpsDigest)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// deleteAccess takes the access to an integration away.
//
//	DELETE /v1/accesses/{name}/{integration}
func (s *Server) deleteAccess(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if _, _, _, ok := s.accessTarget(w, r, name); !ok {
		return
	}
	if err := s.Accesses.Delete(r.Context(), actor(r.Context()), name, chi.URLParam(r, "integration")); err != nil {
		s.accessErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkAccess checks the key of an access again.
//
//	POST /v1/accesses/{name}/{integration}/check
func (s *Server) checkAccess(w http.ResponseWriter, r *http.Request) {
	t, ok := s.accessOf(w, r)
	if !ok {
		return
	}
	res, err := s.Accesses.Recheck(r.Context(), actor(r.Context()), t)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// consentAccess agrees the access to the operations of the latest version.
//
//	POST /v1/accesses/{name}/{integration}/consent   {"ops_digest": "sha256:..."}
func (s *Server) consentAccess(w http.ResponseWriter, r *http.Request) {
	t, ok := s.accessOf(w, r)
	if !ok {
		return
	}
	var body struct {
		OpsDigest string `json:"ops_digest"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	if err := s.Accesses.Consent(r.Context(), actor(r.Context()), t, body.OpsDigest); err != nil {
		s.accessErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
