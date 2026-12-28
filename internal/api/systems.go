package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
)

// systemView is a system as the person who connects an agent to it sees it.
type systemView struct {
	run.CatalogSystem
	// Category and About are for the list people choose from: a model does not see them.
	Category string `json:"category,omitempty"`
	About    string `json:"about,omitempty"`
	// Addresses are where the system itself is; the address of its server stays in the core.
	Addresses  []string                  `json:"addresses"`
	OwnAddress bool                      `json:"own_address,omitempty"`
	Hint       string                    `json:"hint"`
	Fields     []integration.SystemField `json:"fields"`
	// Taken: the system takes the key of one person here, and it is not the caller.
	Taken bool `json:"taken,omitempty"`
	// Keyless: nobody enters a key, and everybody acts there as one account.
	Keyless bool `json:"keyless,omitempty"`
	// Source is organization for a system an administrator added, else file. Of the first a person sees where a key goes
	// and who added it, whose keys it takes and what proved them; the server of the other stays in the core.
	Source  string `json:"source"`
	Server  string `json:"server,omitempty"`
	AddedBy string `json:"added_by,omitempty"`
	Keys    string `json:"keys,omitempty"`
	Proof   string `json:"proof,omitempty"`
	// KeysAsked: an administrator said whose keys it takes; until then it is one person.
	KeysAsked bool `json:"keys_asked,omitempty"`
	// SignIn: a person may sign in on the page of the service instead of pasting a key.
	SignIn *accesses.SignInWay `json:"sign_in,omitempty"`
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
		v := systemView{CatalogSystem: c, Category: systems[i].Category, About: systems[i].About, Addresses: systems[i].Addresses, OwnAddress: systems[i].OwnAddress, Hint: systems[i].Auth.Hint, Fields: systems[i].Auth.Fields}
		v.Source, v.Keyless = integration.OwnerFile, systems[i].Keyless()
		if a := systems[i].Added; a != nil {
			v.Source, v.Server, v.AddedBy, v.Keys, v.Proof, v.KeysAsked = integration.OwnerOrg, systems[i].Origin, a.AddedBy, a.Keys, a.Proof, a.Asked
			if s.Systems != nil {
				v.SignIn = s.Systems.SignInWay(systems[i])
			}
			if s.admin(r.Context()) {
				v.Server = systems[i].URL // the path may hold a secret of who added it
			}
			if v.Keyless {
				v.Keys, v.Proof = "", ""
			}
		}
		if me := who(r.Context()); s.Systems != nil && me.Kind == KindPerson && me.Account != uuid.Nil {
			if v.Taken, err = s.Systems.Taken(r.Context(), systems[i], me.Account); err != nil {
				s.accessErr(w, err)
				return
			}
		}
		out = append(out, v)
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
