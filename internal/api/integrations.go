package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/charterhq/charter/internal/integration"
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
	who := integration.Caller{Name: caller(r.Context()), Platform: s.platform(r.Context())}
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
