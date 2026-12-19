package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
)

// appliers lets in the platform team and the tokens of CHARTER_REGISTRY_APPLIERS: a token, never a
// person who happens to have its name.
func (s *Server) appliers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := who(r.Context())
		if !s.platform(r.Context()) && !(c.Kind == KindSystem && s.Appliers[c.Name]) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "applying the integrations file is for the platform team and the tokens of CHARTER_REGISTRY_APPLIERS")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// applyIntegrations applies an integrations file all or nothing.
//
//	POST /v1/integrations/apply?dry_run=&prune=&takeover=&unbind=&revision=&expect=   body: YAML, up to 1 MiB
func (s *Server) applyIntegrations(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, integration.MaxFileBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "cannot read the body")
		return
	}
	q := r.URL.Query()
	flag := func(name string) bool { v, _ := strconv.ParseBool(q.Get(name)); return v }
	opt := integration.Options{DryRun: flag("dry_run"), Prune: flag("prune"), Takeover: flag("takeover"), Unbind: flag("unbind"),
		Revision: q.Get("revision"), Expect: q.Get("expect")}
	who := integration.Caller{Name: caller(r.Context()), Platform: s.platform(r.Context()), Account: who(r.Context()).Account}
	res, err := integration.Apply(r.Context(), s.Pool, body, who, opt, s.Integrations)
	var ie *integration.Error
	if errors.As(err, &ie) {
		writeProblems(w, ie)
		return
	}
	if err != nil {
		if s.Log != nil {
			s.Log.Error("integrations apply failed", "by", who.Name, "err", err)
		}
		writeErr(w, http.StatusInternalServerError, "the integrations file was not applied")
		return
	}
	if res.Applied && s.Live != nil {
		_ = s.Live.Sync(r.Context()) // this replica sees the new registry at once; the others within 2 seconds
	}
	if s.Log != nil && res.Applied {
		s.Log.Info("integrations applied", "by", who.Name, "source", res.Source, "revision", res.Revision)
	}
	writeJSON(w, http.StatusOK, res)
}

// writeProblems answers a refusal of a file: the code, the message and every problem as {path, msg}.
func writeProblems(w http.ResponseWriter, e *integration.Error) {
	out := map[string]any{"error": e.Msg, "code": e.Code}
	if len(e.Problems) > 0 {
		out["problems"] = e.Problems
	}
	for k, v := range e.Extra {
		out[k] = v
	}
	writeJSON(w, e.Status, out)
}

// integrationServers lists the servers of the registry with the statuses of the replicas.
//
//	GET /v1/integrations/servers
func (s *Server) integrationServers(w http.ResponseWriter, r *http.Request) {
	v, err := integration.Servers(r.Context(), s.Pool, time.Now())
	if err != nil {
		s.Log.Error("integrations read", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// integrationAccess says what an agent declares, sees and misses, its accesses and the calls refused
// in the last 7 days.
//
//	GET /v1/integrations/access?agent=
func (s *Server) integrationAccess(w http.ResponseWriter, r *http.Request) {
	agent := r.URL.Query().Get("agent")
	if agent == "" {
		writeErrCode(w, http.StatusBadRequest, "invalid", "agent is required")
		return
	}
	sc := s.scope(r.Context())
	// someone else's agent is not found, before anything about it is read
	if err := s.agents().Visible(r.Context(), sc, agent); errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
		return
	} else if err != nil {
		s.Log.Error("integrations read", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	v, err := integration.AgentAccess(r.Context(), s.Pool, agent, time.Now())
	if errors.Is(err, integration.ErrNoAgent) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.Log.Error("integrations read", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !sc.Platform() {
		v = v.ForOwner()
	}
	writeJSON(w, http.StatusOK, v)
}

// integrationEvents lists the tool events, the newest first.
//
//	GET /v1/integrations/events?agent=&kind=&since=&cursor=&limit=
func (s *Server) integrationEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := integration.EventsQuery{Agent: q.Get("agent"), Cursor: q.Get("cursor"), Since: time.Now().AddDate(0, 0, -7)}
	if k := q.Get("kind"); k != "" {
		f.Kinds = strings.Split(k, ",")
	}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid", "since must be RFC 3339")
			return
		}
		f.Since = t
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > integration.MaxEvents {
			writeErrCode(w, http.StatusBadRequest, "invalid", "limit must be 1 to 200")
			return
		}
		f.Limit = n
	}
	page, err := integration.Events(r.Context(), s.Pool, f)
	if errors.Is(err, integration.ErrBadQuery) {
		writeErrCode(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	if err != nil {
		s.Log.Error("integrations read", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}
