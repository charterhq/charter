package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
)

// systemView is a system as the person who connects an agent to it sees it.
type systemView struct {
	run.CatalogSystem
	// Addresses are where the system itself is; the address of its server stays in the core.
	Addresses []string                  `json:"addresses"`
	Hint      string                    `json:"hint"`
	Fields    []integration.SystemField `json:"fields"`
}

// listSystems lists the systems open to the organization of the caller: what agents may do there and what
// the owner enters to connect one. Connections of others are not here.
//
//	GET /v1/systems
func (s *Server) listSystems(w http.ResponseWriter, r *http.Request) {
	systems, err := s.Engine.Systems(r.Context())
	if err != nil {
		s.Log.Error("systems read", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]systemView, 0, len(systems))
	for i, c := range run.CatalogSystems(systems) {
		out = append(out, systemView{CatalogSystem: c, Addresses: systems[i].Addresses, Hint: systems[i].Auth.Hint, Fields: systems[i].Auth.Fields})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// stopSystem stops a system or starts it again: an administrator in the organization of the request, the operator
// of the installation everywhere with {"everywhere": true}.
//
//	POST /v1/systems/{name}/stop   {"reason": "...", "everywhere": false}
//	POST /v1/systems/{name}/resume
func (s *Server) stopSystem(stop bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reason     string `json:"reason"`
			Everywhere bool   `json:"everywhere"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) || len(body.Reason) > 500 {
			writeErrCode(w, http.StatusBadRequest, "invalid", "invalid body")
			return
		}
		sc := s.scope(r.Context())
		if !sc.Admin() || body.Everywhere && !s.platform(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "an administrator stops a system in their organization, the platform team everywhere")
			return
		}
		if s.Systems == nil {
			writeErrCode(w, http.StatusNotImplemented, "off", "connections to systems are off in this core")
			return
		}
		org := sc.Org()
		if body.Everywhere {
			org = uuid.Nil
		}
		if err := s.Systems.Stop(r.Context(), actor(r.Context()), chi.URLParam(r, "name"), org, body.Reason, stop); err != nil {
			s.accessErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
