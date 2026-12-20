package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
)

// auditFilter reads the filter of a read of the audit log: of the organization of the request, or of
// the installation – its own events and what its operator did – over every organization. ok is false
// once the answer is written.
func (s *Server) auditFilter(w http.ResponseWriter, r *http.Request, installation bool) (context.Context, audit.Filter, bool) {
	q, ctx := r.URL.Query(), r.Context()
	f := audit.Filter{Org: who(ctx).Org, Actor: q.Get("actor"), Action: q.Get("action"), Target: q.Get("target"), Outcome: q.Get("outcome")}
	for _, p := range []struct {
		name string
		to   *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if v := q.Get(p.name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeErrCode(w, http.StatusBadRequest, "bad_request", p.name+" must be a time in RFC 3339")
				return nil, f, false
			}
			*p.to = t
		}
	}
	switch {
	case installation:
		f.Org, ctx = uuid.Nil, tenant.System(ctx, tenant.Installation)
	case f.Org == uuid.Nil:
		writeNotFound(w)
		return nil, f, false
	}
	return ctx, f, true
}

// auditFeed: GET /v1/audit?from&to&actor&action&target&outcome&cursor&limit → {items, next} – the
// newest rows first; GET /v1/operator/audit the same of the installation.
func (s *Server) auditFeed(installation bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.feed(w, r, installation) }
}

func (s *Server) feed(w http.ResponseWriter, r *http.Request, installation bool) {
	ctx, f, ok := s.auditFilter(w, r, installation)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, next, err := audit.Feed(ctx, s.Pool, f, r.URL.Query().Get("cursor"), limit)
	switch {
	case errors.Is(err, audit.ErrCursor):
		writeErrCode(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	case err != nil:
		s.Log.Error("audit feed", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if rows == nil {
		rows = []audit.Row{}
	}
	out := map[string]any{"items": rows, "next": nil}
	if next != "" {
		out["next"] = next
	}
	writeJSON(w, http.StatusOK, out)
}

// exportBatch is how many rows an export reads at a time.
const exportBatch = 1000

// auditExport: GET /v1/audit/export?from&to&after=<xid:id> → NDJSON, a row a line in the order the rows
// committed in; each row carries the cursor to go on after it. A row that commits later never lands
// before a cursor already handed out. GET /v1/operator/audit/export the same of the installation.
func (s *Server) auditExport(installation bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.export(w, r, installation) }
}

func (s *Server) export(w http.ResponseWriter, r *http.Request, installation bool) {
	ctx, f, ok := s.auditFilter(w, r, installation)
	if !ok {
		return
	}
	after := r.URL.Query().Get("after")
	rows, err := audit.Export(ctx, s.Pool, f, after, exportBatch)
	switch {
	case errors.Is(err, audit.ErrCursor):
		writeErrCode(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	case err != nil:
		s.Log.Error("audit export", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="audit.ndjson"`)
	enc := json.NewEncoder(w)
	rc := http.NewResponseController(w)
	for len(rows) > 0 {
		for _, row := range rows {
			if err := enc.Encode(row); err != nil {
				return // the client went away
			}
		}
		_ = rc.Flush()
		if len(rows) < exportBatch {
			return
		}
		if rows, err = audit.Export(ctx, s.Pool, f, rows[len(rows)-1].Cursor, exportBatch); err != nil {
			s.Log.Error("audit export", "err", err)
			return // the lines so far stand; the client goes on after the last cursor
		}
	}
}
