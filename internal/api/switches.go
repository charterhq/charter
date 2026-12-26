package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
)

// maxSwitches bounds a request that switches a group of functions: a server may show hundreds.
const maxSwitches = 256 << 10

func (s *Server) functionsAnswer(w http.ResponseWriter, r *http.Request, person uuid.UUID) {
	items, err := s.Systems.Functions(r.Context(), person, chi.URLParam(r, "system"))
	if err != nil {
		s.accessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// switched closes the open questions about what is off now: nobody is asked about what cannot go any more, and one
// approved meanwhile is refused when it leaves.
func (s *Server) switched(r *http.Request, person uuid.UUID, off []string) {
	if len(off) == 0 || s.Engine == nil {
		return
	}
	if _, err := s.Engine.CancelFunctionWaits(r.Context(), person, chi.URLParam(r, "system"), off, caller(r.Context())); err != nil {
		s.Log.Warn("the waits of a function that is off stay open", "err", err)
	}
}

// listMyFunctions lists the functions of a system with the switches of the caller and the agents that use each.
//
//	GET /v1/me/systems/{system}/functions
func (s *Server) listMyFunctions(w http.ResponseWriter, r *http.Request) {
	if account, ok := s.keyPerson(w, r); ok {
		s.functionsAnswer(w, r, account)
	}
}

// switchMyFunctions turns functions on and off for every agent of the caller; what is not named stays.
//
//	PATCH /v1/me/systems/{system}/functions   {"functions": {"delete_issue": {"on": false, "effect": "change"}}}
func (s *Server) switchMyFunctions(w http.ResponseWriter, r *http.Request) {
	account, ok := s.keyPerson(w, r)
	if !ok {
		return
	}
	var body struct {
		Functions map[string]struct {
			On     *bool  `json:"on"`
			Effect string `json:"effect"`
		} `json:"functions"`
	}
	bad := json.NewDecoder(io.LimitReader(r.Body, maxSwitches)).Decode(&body) != nil
	set := map[string]integration.Choice{}
	for n, f := range body.Functions {
		if f.On == nil {
			bad = true
			break
		}
		set[n] = integration.Choice{On: *f.On, Effect: f.Effect}
	}
	if bad {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	off, err := s.Systems.Switch(r.Context(), actor(r.Context()), account, chi.URLParam(r, "system"), set)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.switched(r, account, off)
	s.functionsAnswer(w, r, account)
}

// listOrgFunctions lists the functions of a system for an administrator: what is closed for the organization and whose
// agents use each.
//
//	GET /v1/organization/systems/{system}/functions
func (s *Server) listOrgFunctions(w http.ResponseWriter, r *http.Request) {
	if s.systemsOn(w) {
		s.functionsAnswer(w, r, uuid.Nil)
	}
}

// closeOrgFunctions closes functions for every agent of the organization, or opens them again.
//
//	PATCH /v1/organization/systems/{system}/functions   {"functions": {"delete_issue": {"closed": true}}}
func (s *Server) closeOrgFunctions(w http.ResponseWriter, r *http.Request) {
	if !s.systemsOn(w) {
		return
	}
	var body struct {
		Functions map[string]struct {
			Closed *bool `json:"closed"`
		} `json:"functions"`
	}
	bad := json.NewDecoder(io.LimitReader(r.Body, maxSwitches)).Decode(&body) != nil
	set := map[string]bool{}
	for n, f := range body.Functions {
		if f.Closed == nil {
			bad = true
			break
		}
		set[n] = *f.Closed
	}
	if bad {
		writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
		return
	}
	closed, err := s.Systems.Close(r.Context(), actor(r.Context()), chi.URLParam(r, "system"), set)
	if err != nil {
		s.accessErr(w, err)
		return
	}
	s.switched(r, uuid.Nil, closed)
	s.functionsAnswer(w, r, uuid.Nil)
}

func (s *Server) systemsOn(w http.ResponseWriter) bool {
	if s.Systems == nil {
		writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
		return false
	}
	return true
}
