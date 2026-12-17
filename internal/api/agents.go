package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// agents is the store of agents.
func (s *Server) agents() *registry.Store { return &registry.Store{Pool: s.Pool} }

// listAgents: GET /v1/agents?owner= – the agents the caller sees; owner (an account id) narrows them,
// for the platform only.
func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	sc := s.scope(r.Context())
	var owner *uuid.UUID
	if v := r.URL.Query().Get("owner"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil || !sc.Platform() {
			writeErrCode(w, http.StatusBadRequest, "bad_filter", "unknown filter: owner")
			return
		}
		owner = &id
	}
	doc, err := s.agents().List(r.Context(), sc, owner)
	if err != nil {
		s.Log.Error("list agents", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"agents":` + string(doc) + `}`))
}

// getAgent: GET /v1/agents/{name} – one agent as in the list; someone else's is not found.
func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	doc, err := s.agents().Get(r.Context(), s.scope(r.Context()), chi.URLParam(r, "name"))
	if errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.Log.Error("get agent", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(doc)
}

// setSwitch: POST /v1/agents/{name}/suspend|resume {connection, reason} – the owner switches as
// off_owner, the platform as off_platform; what the platform switched off only the platform switches on.
func (s *Server) setSwitch(off bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Connection string `json:"connection"`
			Reason     string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
		if strings.TrimSpace(req.Reason) == "" {
			writeErr(w, http.StatusBadRequest, "reason is required")
			return
		}
		name := chi.URLParam(r, "name")
		err := s.agents().Switch(r.Context(), s.scope(r.Context()), name, req.Connection, off, actor(r.Context()), req.Reason)
		switch {
		case errors.Is(err, registry.ErrNotFound):
			writeNotFound(w)
			return
		case errors.Is(err, registry.ErrOffPlatform):
			writeErrCode(w, http.StatusConflict, "off_platform", err.Error())
			return
		case err != nil:
			s.Log.Error("switch", "agent", name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		resp := map[string]any{"agent": name, "connection": req.Connection, "off": off}
		if off {
			// the switch also stops what already waits for approval
			n, err := s.Engine.CancelWaits(r.Context(), name, req.Connection, caller(r.Context()))
			if err != nil {
				s.Log.Error("cancel waits", "agent", name, "err", err)
				writeErr(w, http.StatusInternalServerError, "switched off, but open approvals were not cancelled: "+err.Error())
				return
			}
			resp["cancelled_waits"] = n
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// transferAgent: POST /v1/agents/{name}/transfer {account} – hands an agent to another account. The platform only.
func (s *Server) transferAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	to, err := uuid.Parse(req.Account)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", "account must be an account id")
		return
	}
	name := chi.URLParam(r, "name")
	err = s.agents().Transfer(r.Context(), name, to, actor(r.Context()))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"agent": name, "owner": to})
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case errors.Is(err, registry.ErrNoAccount):
		writeErrCode(w, http.StatusUnprocessableEntity, "unknown_account", err.Error())
	default:
		s.Log.Error("transfer agent", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// listRuns: GET /v1/runs?agent=&status=&limit= – the latest runs the caller sees.
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	out, err := s.Engine.Runs(r.Context(), s.scope(r.Context()), q.Get("agent"), q.Get("status"), limit)
	if err != nil {
		s.Log.Error("list runs", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// getRun: GET /v1/runs/{id} – a run with its usage, stages and waits; someone else's is not found.
func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	doc, err := s.Engine.RunDoc(r.Context(), s.scope(r.Context()), id)
	if errors.Is(err, run.ErrRunNotFound) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.Log.Error("get run", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(doc)
}

// setLive: PUT /v1/agents/{name}/connections/{c}/live {version, mode, reply_redirect} – the platform
// grants a connection on the version that waits; DELETE takes the grant away and closes the open
// waits of the connection.
func (s *Server) setLive(grant bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, conn := chi.URLParam(r, "name"), chi.URLParam(r, "c")
		if !grant {
			n, err := s.Engine.RevokeConnection(r.Context(), name, conn, actor(r.Context()))
			switch {
			case errors.Is(err, run.ErrNoGrant):
				writeNotFound(w)
			case err != nil:
				s.Log.Error("revoke", "agent", name, "connection", conn, "err", err)
				writeErr(w, http.StatusInternalServerError, "internal error")
			default:
				writeJSON(w, http.StatusOK, map[string]any{"agent": name, "connection": conn, "cancelled_waits": n})
			}
			return
		}
		var req run.GrantRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || req.Version == "" {
			writeErr(w, http.StatusBadRequest, "body is {version, mode, reply_redirect}")
			return
		}
		cv, err := s.Engine.GrantConnection(r.Context(), name, conn, req, actor(r.Context()))
		switch {
		case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrNoConnection):
			writeNotFound(w)
		case errors.Is(err, run.ErrVersionMismatch):
			writeErrCode(w, http.StatusConflict, "version_mismatch", err.Error())
		case errors.Is(err, run.ErrBadGrant):
			writeErr(w, http.StatusBadRequest, err.Error())
		case err != nil:
			s.Log.Error("grant", "agent", name, "connection", conn, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
		default:
			pending := cv.Pending
			if pending == nil {
				pending = []string{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"agent": name, "connection": conn, "effective": cv.Mode, "pending": pending,
				"mode": req.Mode, "reply_redirect": req.ReplyRedirect})
		}
	}
}

// installation is what a summary of package scripts reads here: the registry of integrations and the
// runners connected now (unknown without a runner listener on this replica).
func (s *Server) installation(ctx context.Context) publish.Installation {
	var in publish.Installation
	if s.Live != nil {
		in.Registry = s.Live.Snapshot()
	}
	if s.Scripts != nil {
		if st, err := s.Scripts.Status(ctx); err == nil {
			in.Runners = st.RuntimesByPool()
		}
	}
	return in
}
