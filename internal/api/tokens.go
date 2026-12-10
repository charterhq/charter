package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/registry"
)

// tokenAgents: GET /v1/tokens/{name}/agents – the agents a service token hands runs to besides the
// agents of the service account. The platform only.
func (s *Server) tokenAgents(w http.ResponseWriter, r *http.Request) {
	name, ok := s.serviceToken(w, r)
	if !ok {
		return
	}
	list, err := s.agents().TokenAgents(r.Context(), name)
	if err != nil {
		s.Log.Error("token agents", "token", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": name, "agents": list})
}

// setTokenAgent: PUT|DELETE /v1/tokens/{name}/agents/{agent} – a service token hands runs to the
// agent, or stops. The platform only; the audit says who.
func (s *Server) setTokenAgent(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := s.serviceToken(w, r)
		if !ok {
			return
		}
		agent := chi.URLParam(r, "agent")
		err := s.agents().SetTokenAgent(r.Context(), name, agent, on, actor(r.Context()))
		switch {
		case errors.Is(err, registry.ErrNotFound):
			writeNotFound(w)
		case err != nil:
			s.Log.Error("token agents", "token", name, "agent", agent, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
		default:
			writeJSON(w, http.StatusOK, map[string]any{"token": name, "agent": agent, "on": on})
		}
	}
}

// serviceToken is the token of the path: a name of CHARTER_API_TOKENS that is not a platform token
// (it sees every agent anyway).
func (s *Server) serviceToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := chi.URLParam(r, "name")
	if s.Platform[name] {
		writeErrCode(w, http.StatusUnprocessableEntity, "platform_token", name+" is a platform token: it hands runs to every agent")
		return "", false
	}
	for _, n := range s.Tokens {
		if n == name {
			return name, true
		}
	}
	writeNotFound(w)
	return "", false
}
