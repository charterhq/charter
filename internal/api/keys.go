package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/run"
)

// keyPerson is the account of the person whose keys a request is about; false – answered. A key is entered, chosen and
// looked at by its person alone: no token does it for them, no administrator either.
func (s *Server) keyPerson(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	c := who(r.Context())
	if c.Kind != KindPerson || c.Account == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "person_only", "a person signed in to the UI has keys, not a token")
		return uuid.Nil, false
	}
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return uuid.Nil, false
	}
	return c.Account, true
}

// keyBody is a key in the body of a request. Neither the body nor an error of reading it is logged or answered.
type keyBody struct {
	System  string            `json:"system"`
	Key     string            `json:"key"`
	Name    string            `json:"name"`
	Address string            `json:"address"`
	Fields  map[string]string `json:"fields"`
	SignIn  string            `json:"sign_in"`
	Account string            `json:"account"`
}

func readKey(w http.ResponseWriter, r *http.Request) (keyBody, accesses.Given, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	var b keyBody
	bad := err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &b) != nil
	g := accesses.Given{Name: b.Name, Address: b.Address, Values: b.Fields, Account: b.Account}
	if !bad && b.Key != "" {
		g.Key, err = uuid.Parse(b.Key)
		bad = err != nil || len(b.Fields) > 0 || b.SignIn != ""
	}
	if !bad && b.SignIn != "" {
		g.SignIn, err = uuid.Parse(b.SignIn)
		bad = err != nil || len(b.Fields) > 0
	}
	if bad {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
	}
	return b, g, !bad
}

// keyID is the key a request names; false – answered.
func keyID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErrCode(w, http.StatusNotFound, "key_unknown", "you have no such key")
		return uuid.Nil, false
	}
	return id, true
}

func (s *Server) keyAnswer(w http.ResponseWriter, it accesses.KeyItem, err error) {
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// keyChanged closes the open questions about changes that would go by the connections: nobody is asked about what
// cannot go any more, and one approved meanwhile is refused when it leaves.
func (s *Server) keyChanged(r *http.Request, connections []string) {
	if len(connections) == 0 || s.Engine == nil {
		return
	}
	if _, err := s.Engine.CancelConnectionWaits(r.Context(), connections, caller(r.Context())); err != nil {
		s.Log.Warn("the waits of a changed key stay open", "err", err)
	}
}

// listKeys lists the keys of the caller with the agents that work with them.
//
//	GET /v1/me/keys?system=tracker
func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	items, err := s.Systems.Keys(r.Context(), account, r.URL.Query().Get("system"))
	if err != nil {
		s.accessErr(w, err)
		return
	}
	own, err := s.Systems.OwnKeys(r.Context(), account)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "own": own})
}

// addKey keeps a new key of the caller; no agent works with it yet.
//
//	POST /v1/me/keys   {"system": "tracker", "name": "...", "address": "...", "fields": {"key": "..."}}
func (s *Server) addKey(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	if b, g, ok := readKey(w, r); ok {
		it, err := s.Systems.AddKey(r.Context(), actor(r.Context()), account, b.System, g)
		s.keyAnswer(w, it, err)
	}
}

// renameKey gives a key of the caller another name.
//
//	PATCH /v1/me/keys/{id}   {"name": "..."}
func (s *Server) renameKey(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	id, ok := keyID(w, r)
	if !ok {
		return
	}
	if b, _, ok := readKey(w, r); ok {
		it, err := s.Systems.RenameKey(r.Context(), actor(r.Context()), account, id, b.Name)
		s.keyAnswer(w, it, err)
	}
}

// replaceKey puts another value into a key of the caller, for every agent with it at once.
//
//	PUT /v1/me/keys/{id}?object=<id>   object – the draft whose agent asked for it and goes on then
//	                       {"address": "...", "fields": {"key": "..."}, "account": "same" | "other"}
func (s *Server) replaceKey(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	id, ok := keyID(w, r)
	if !ok {
		return
	}
	if _, g, ok := readKey(w, r); ok {
		it, touched, err := s.Systems.ReplaceKey(r.Context(), actor(r.Context()), account, id, g)
		s.keyChanged(r, touched)
		s.connected(r, r.URL.Query().Get("object"), run.ConnectSystem, it.System, err == nil && it.State == "ok")
		s.keyAnswer(w, it, err)
	}
}

// checkKey proves a key of the caller again.
//
//	POST /v1/me/keys/{id}/check
func (s *Server) checkKey(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	if id, ok := keyID(w, r); ok {
		it, err := s.Systems.CheckKey(r.Context(), actor(r.Context()), account, id)
		s.keyAnswer(w, it, err)
	}
}

// deleteKey erases a key of the caller. Its agents stop, or go on with another key of the caller.
//
//	DELETE /v1/me/keys/{id}?move_to=<id>&account=same
//
// Of a sign-in it says whether the service forgot it too: {"service": "ended" | "kept" | "unknown", "host", "disconnect"}.
func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	id, ok := keyID(w, r)
	if !ok {
		return
	}
	var to uuid.UUID
	if v := r.URL.Query().Get("move_to"); v != "" {
		var err error
		if to, err = uuid.Parse(v); err != nil {
			writeErrCode(w, http.StatusNotFound, "key_unknown", "you have no such key")
			return
		}
	}
	touched, said, err := s.Systems.DeleteKey(r.Context(), actor(r.Context()), account, id, to, r.URL.Query().Get("account"))
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.keyChanged(r, touched)
	if said != nil {
		writeJSON(w, http.StatusOK, said) // a sign-in: the person hears whether the service forgot it too
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listOrgKeys lists the keys of everybody in the organization for its administrator, without their names.
//
//	GET /v1/organization/keys
func (s *Server) listOrgKeys(w http.ResponseWriter, r *http.Request) {
	if s.Systems == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := s.Systems.OrgKeys(r.Context())
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// revokeKey takes back the key of anybody in the organization: its value is erased and its agents stop.
//
//	DELETE /v1/organization/keys/{id}
func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request) {
	id, ok := keyID(w, r)
	if !ok {
		return
	}
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return
	}
	touched, err := s.Systems.RevokeKey(r.Context(), actor(r.Context()), id)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.keyChanged(r, touched)
	w.WriteHeader(http.StatusNoContent)
}
