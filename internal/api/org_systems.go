package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/integration"
)

// newSystemBody is a system in the body of a request, with a key: neither the body nor an error of reading it is logged
// or answered.
type newSystemBody struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	About    string `json:"about"`
	Category string `json:"category"`
	URL      string `json:"url"`
	Auth     struct {
		Type   string `json:"type"`
		Header string `json:"header"`
		Prefix string `json:"prefix"`
		// Fixed are headers besides the key, the same for everybody.
		Fixed map[string]string `json:"fixed"`
	} `json:"auth"`
	Values        map[string]string `json:"values"`
	SignIn        uuid.UUID         `json:"sign_in"`
	CheckFunction string            `json:"check_function"`
	AllowPrivate  bool              `json:"allow_private"`
	Keys          string            `json:"keys"`
	KeyName       string            `json:"key_name"`
	Digest        string            `json:"digest"`
	// Entry is the server of the catalogue the form was opened from.
	Entry string `json:"entry"`
}

func readNewSystem(w http.ResponseWriter, r *http.Request) (accesses.NewSystem, bool) {
	var b newSystemBody
	if json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&b) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return accesses.NewSystem{}, false
	}
	if b.Auth.Type != integration.AuthHeader && b.Auth.Type != integration.AuthNone {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid", "auth.type is header or none")
		return accesses.NewSystem{}, false
	}
	return accesses.NewSystem{OrgDraft: integration.OrgDraft{Name: b.Name, Title: b.Title, About: b.About, Category: b.Category, URL: b.URL, Header: b.Auth.Header, Prefix: b.Auth.Prefix, NoKey: b.Auth.Type == integration.AuthNone,
		CheckFunction: b.CheckFunction, Fixed: b.Auth.Fixed}, Values: b.Values, SignIn: b.SignIn, AllowPrivate: b.AllowPrivate, Keys: b.Keys, KeyName: b.KeyName, Digest: b.Digest, Entry: b.Entry}, true
}

// listCatalog lists the servers that are added without looking up their address.
//
//	GET /v1/organization/catalog
func (s *Server) listCatalog(w http.ResponseWriter, _ *http.Request) {
	list, err := catalog.Entries()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// checkNewSystem asks a server what it can do before it is added; nothing is kept.
//
//	POST /v1/organization/systems/check   {"title", "url", "auth": {"type": "header" | "none", "fixed": {"<header>": "<value>"}}, "values": {"key": "..."}, "allow_private"}
func (s *Server) checkNewSystem(w http.ResponseWriter, r *http.Request) {
	person, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	if n, ok := readNewSystem(w, r); ok {
		c, err := s.Systems.CheckSystem(r.Context(), actor(r.Context()), person, n, s.platform(r.Context()))
		if err != nil {
			s.accessErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, c)
	}
}

// signInNewSystem begins a sign-in of the administrator to a server they are adding; the rest is as with beginSignIn.
//
//	POST /v1/organization/systems/sign-in   the body of the check, without a value
func (s *Server) signInNewSystem(w http.ResponseWriter, r *http.Request) {
	person, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	if n, ok := readNewSystem(w, r); ok {
		in, err := s.Systems.BeginNewSignIn(r.Context(), actor(r.Context()), person, n, s.platform(r.Context()), safeReturn(r.URL.Query().Get("return_to"), s.OIDC.home()))
		s.signInBegun(w, in, err)
	}
}

// addSystem adds a system for the organization with the key of the administrator who adds it, or without one.
//
//	POST /v1/organization/systems   the body of the check, with "name", "digest" and "keys": "one" | "each"
func (s *Server) addSystem(w http.ResponseWriter, r *http.Request) {
	person, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	if n, ok := readNewSystem(w, r); ok {
		y, err := s.Systems.AddSystem(r.Context(), actor(r.Context()), person, n, s.platform(r.Context()))
		if err != nil {
			s.accessErr(w, err)
			return
		}
		s.addedSystem(w, r, y.Name, http.StatusCreated)
	}
}

func (s *Server) addedSystem(w http.ResponseWriter, r *http.Request, name string, status int) {
	it, err := s.Systems.AddedSystem(r.Context(), name)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, status, it)
}

// getAddedSystem shows a system of the organization and whom its removal touches.
//
//	GET /v1/organization/systems/{system}
func (s *Server) getAddedSystem(w http.ResponseWriter, r *http.Request) {
	if s.systemsOn(w) {
		s.addedSystem(w, r, chi.URLParam(r, "system"), http.StatusOK)
	}
}

// editSystem changes the words of a system of the organization and whose keys it takes.
//
//	PATCH /v1/organization/systems/{system}   {"title", "about", "category", "keys": "one" | "each"}
func (s *Server) editSystem(w http.ResponseWriter, r *http.Request) {
	person, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	var ed accesses.SystemEdit
	if json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&ed) != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	it, err := s.Systems.EditSystem(r.Context(), actor(r.Context()), person, chi.URLParam(r, "system"), ed)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// removeSystem takes a system of the organization away with the keys to it.
//
//	DELETE /v1/organization/systems/{system}
func (s *Server) removeSystem(w http.ResponseWriter, r *http.Request) {
	if !s.systemsOn(w) {
		return
	}
	gone, err := s.Systems.RemoveSystem(r.Context(), actor(r.Context()), chi.URLParam(r, "system"))
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.keyChanged(r, gone)
	w.WriteHeader(http.StatusNoContent)
}
