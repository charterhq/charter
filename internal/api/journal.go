package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/journal"
)

// GET /v1/journal/runs: a page of the runs of the window with the filters; since – what changed.
func (s *Server) journalRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := journal.ParseFilter(q, time.Now())
	if err != nil {
		s.journalErr(w, err)
		return
	}
	req := journal.FeedRequest{Filter: f, Limit: 50, Cursor: q.Get("cursor")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "bad_limit", journal.ErrBadLimit.Error())
			return
		}
		req.Limit = n
	}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "bad_request", "since is a time in RFC 3339")
			return
		}
		req.Since = &t
	}
	feed, err := s.Journal.For(s.scope(r.Context())).Feed(r.Context(), req)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, feed)
}

// GET /v1/journal/facets: the values of the filter fields with their counts.
func (s *Server) journalFacets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := journal.ParseFilter(q, time.Now())
	if err != nil {
		s.journalErr(w, err)
		return
	}
	req := journal.FacetsRequest{Filter: f, Q: q.Get("q")}
	if v := q.Get("fields"); v != "" {
		req.Fields = strings.Split(v, ",")
	}
	out, err := s.Journal.For(s.scope(r.Context())).Facets(r.Context(), req)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/journal/stats: the numbers of the window and of the window before it.
func (s *Server) journalStats(w http.ResponseWriter, r *http.Request) {
	f, err := journal.ParseFilter(r.URL.Query(), time.Now())
	if err != nil {
		s.journalErr(w, err)
		return
	}
	st, err := s.Journal.For(s.scope(r.Context())).Stats(r.Context(), f)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// GET /v1/journal/histogram: the runs of the window by time and group.
func (s *Server) journalHistogram(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := journal.ParseFilter(q, time.Now())
	if err != nil {
		s.journalErr(w, err)
		return
	}
	req, err := journal.ParseHistogram(f, q.Get("group"), q.Get("bucket"))
	if err != nil {
		s.journalErr(w, err)
		return
	}
	h, err := s.Journal.For(s.scope(r.Context())).Histogram(r.Context(), req)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// GET /v1/journal/runs/{id}: a run with its steps; since – only what changed after it.
func (s *Server) journalRun(w http.ResponseWriter, r *http.Request) {
	var since *time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "bad_request", "since is a time in RFC 3339")
			return
		}
		since = &t
	}
	d, err := s.Journal.For(s.scope(r.Context())).Detail(r.Context(), chi.URLParam(r, "id"), since)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// GET /v1/journal/runs/{id}/steps/{seq}/body: the body of a step; the read goes to the audit.
func (s *Server) journalBody(w http.ResponseWriter, r *http.Request) {
	seq, err := strconv.ParseInt(chi.URLParam(r, "seq"), 10, 64)
	if err != nil {
		writeNotFound(w)
		return
	}
	b, err := s.Journal.For(s.scope(r.Context())).Body(r.Context(), actor(r.Context()), chi.URLParam(r, "id"), seq)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	// a body is what a model or a tool wrote: never let a browser guess it is a page
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusOK, b)
}

// GET /v1/journal/runs/{id}/steps/{seq}/context: what a model call saw; the read goes to the audit.
func (s *Server) journalContext(w http.ResponseWriter, r *http.Request) {
	seq, err := strconv.ParseInt(chi.URLParam(r, "seq"), 10, 64)
	if err != nil {
		writeNotFound(w)
		return
	}
	c, err := s.Journal.For(s.scope(r.Context())).Context(r.Context(), actor(r.Context()), chi.URLParam(r, "id"), seq)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusOK, c)
}

// GET /v1/journal/runs/{id}/neighbors: the runs before and after it of the same object or conversation.
func (s *Server) journalNeighbors(w http.ResponseWriter, r *http.Request) {
	n, err := s.Journal.For(s.scope(r.Context())).Neighbors(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) journalErr(w http.ResponseWriter, err error) {
	var br *journal.BadRequest
	switch {
	case errors.As(err, &br):
		writeErrCode(w, http.StatusBadRequest, br.Code, br.Msg)
	case errors.Is(err, journal.ErrBadLimit):
		writeErrCode(w, http.StatusBadRequest, "bad_limit", err.Error())
	case errors.Is(err, journal.ErrNotFound), errors.Is(err, journal.ErrStepNotFound):
		writeNotFound(w)
	case errors.Is(err, journal.ErrContentClosed):
		writeErrCode(w, http.StatusForbidden, "content_closed", err.Error())
	case errors.Is(err, journal.ErrNotModelCall):
		writeErrCode(w, http.StatusConflict, "not_model_call", err.Error())
	case errors.Is(err, journal.ErrUnavailable):
		writeErrCode(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	default:
		if s.Log != nil {
			s.Log.Error("journal read failed", "err", err)
		}
		writeErrCode(w, http.StatusInternalServerError, "internal", "the journal could not be read")
	}
}
