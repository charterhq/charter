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

// listMySystems lists the systems whose links an agent may read for the caller, with the key that reads them.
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

// putMySystem chooses which of the keys of the caller reads the links to its address. A new key is given through
// /v1/me/keys.
//
//	PUT /v1/me/systems/{system}   {"key": "<id>"}
func (s *Server) putMySystem(w http.ResponseWriter, r *http.Request) {
	account, ok := s.linkPerson(w, r)
	if !ok {
		return
	}
	var body struct {
		Key uuid.UUID `json:"key"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body) != nil || body.Key == uuid.Nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "key is the id of one of your keys")
		return
	}
	it, err := s.Systems.ChooseLinkKey(r.Context(), actor(r.Context()), account, chi.URLParam(r, "system"), body.Key)
	s.linkAnswer(w, it, err)
}
