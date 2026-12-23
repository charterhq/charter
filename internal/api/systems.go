package api

import (
	"net/http"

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
