package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
)

// auditDenied writes a refusal of rights (403) of a known caller to the audit log, in a transaction
// of its own: the refused request changed nothing (FR-030). Data of another organization answers 404
// and is not written: the log tells nobody what is there.
func (s *Server) auditDenied(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status != http.StatusForbidden || s.Pool == nil {
			return
		}
		ctx := r.Context()
		route := r.URL.Path
		if rc := chi.RouteContext(ctx); rc != nil && rc.RoutePattern() != "" {
			route = rc.RoutePattern()
		}
		if route == "/v1/status" {
			return // the UI asks every load whether the caller is the platform: an answer, not an attempt
		}
		e := actor(ctx).Entry(audit.RequestDenied, r.Method+" "+route, nil)
		e.Outcome = "denied"
		if who(ctx).Org == uuid.Nil {
			// a caller of no organization: the refusal is of the installation
			ctx, e.Installation = tenant.System(ctx, tenant.Installation), true
		}
		if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, e) }); err != nil {
			s.Log.Error("audit of a refusal", "route", route, "err", err)
		}
	})
}

// statusWriter keeps the status of a response; Unwrap lets http.ResponseController reach the writer
// underneath (flush, deadlines of a stream).
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
