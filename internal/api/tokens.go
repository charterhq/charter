package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/account"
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

// tokenOwner: PUT /v1/tokens/{name}/owner {account} – the token acts as the account from the next
// request; DELETE unbinds it. The platform only; a platform token and the service account take none.
func (s *Server) tokenOwner(bind bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := s.serviceToken(w, r)
		if !ok {
			return
		}
		id := uuid.Nil
		if bind {
			var req struct {
				Account string `json:"account"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "body is {account}")
				return
			}
			var err error
			if id, err = uuid.Parse(req.Account); err != nil {
				writeErrCode(w, http.StatusBadRequest, "bad_account", "account is an account id")
				return
			}
		}
		err := s.accounts().SetTokenOwner(r.Context(), name, id, actor(r.Context()))
		switch {
		case errors.Is(err, account.ErrNotFound):
			writeErrCode(w, http.StatusUnprocessableEntity, "unknown_account", err.Error())
		case errors.Is(err, account.ErrServiceAccount):
			writeErrCode(w, http.StatusUnprocessableEntity, "service_account", "the service account takes no token: name the token in CHARTER_PLATFORM")
		case err != nil:
			s.Log.Error("token owner", "token", name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
		default:
			out := map[string]any{"token": name, "account": nil}
			if bind {
				out["account"] = id
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
}
