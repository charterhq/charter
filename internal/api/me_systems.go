package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
)

// linkPerson is the account of the person a request is of; false – answered. A key a person reads links with is
// theirs alone: no token gives or sees one, no administrator either.
func (s *Server) linkPerson(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	c := who(r.Context())
	if c.Kind != KindPerson || c.Account == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "person_only", "a person signed in to the UI has keys to read links with, not a token")
		return uuid.Nil, false
	}
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return uuid.Nil, false
	}
	return c.Account, true
}

func (s *Server) linkAnswer(w http.ResponseWriter, it accesses.LinkItem, err error) {
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// listMySystems lists the systems whose links an agent may read for the caller, with the state of their key.
//
//	GET /v1/me/systems
func (s *Server) listMySystems(w http.ResponseWriter, r *http.Request) {
	account, ok := s.linkPerson(w, r)
	if !ok {
		return
	}
	items, err := s.Systems.LinkItems(r.Context(), account)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// getMySystem is one of them.
//
//	GET /v1/me/systems/{system}
func (s *Server) getMySystem(w http.ResponseWriter, r *http.Request) {
	if account, ok := s.linkPerson(w, r); ok {
		it, err := s.Systems.LinkItem(r.Context(), account, chi.URLParam(r, "system"))
		s.linkAnswer(w, it, err)
	}
}

// putMySystem takes the key of the caller. Neither the body nor an error of reading it is logged or answered.
//
//	PUT /v1/me/systems/{system}   {"address": "...", "fields": {"key": "..."}}
func (s *Server) putMySystem(w http.ResponseWriter, r *http.Request) {
	account, ok := s.linkPerson(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	var body struct {
		Address string            `json:"address"`
		Fields  map[string]string `json:"fields"`
	}
	if err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &body) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	it, err := s.Systems.EnterLinkKey(r.Context(), actor(r.Context()), account, chi.URLParam(r, "system"), body.Address, body.Fields)
	s.linkAnswer(w, it, err)
}

// checkMySystem proves the kept key again.
//
//	POST /v1/me/systems/{system}/check
func (s *Server) checkMySystem(w http.ResponseWriter, r *http.Request) {
	if account, ok := s.linkPerson(w, r); ok {
		it, err := s.Systems.RecheckLinkKey(r.Context(), actor(r.Context()), account, chi.URLParam(r, "system"))
		s.linkAnswer(w, it, err)
	}
}

// deleteMySystem takes the key away; what was read by it stays in its conversations.
//
//	DELETE /v1/me/systems/{system}
func (s *Server) deleteMySystem(w http.ResponseWriter, r *http.Request) {
	account, ok := s.linkPerson(w, r)
	if !ok {
		return
	}
	if err := s.Systems.RevokeLinkKey(r.Context(), actor(r.Context()), account, chi.URLParam(r, "system")); err != nil {
		s.accessErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
