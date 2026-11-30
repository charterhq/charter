package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/journal"
)

// GET /v1/journal/runs: the latest runs.
func (s *Server) journalRuns(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "bad_limit", journal.ErrBadLimit.Error())
			return
		}
		limit = n
	}
	feed, err := s.Journal.Feed(r.Context(), limit)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, feed)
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
	d, err := s.Journal.Detail(r.Context(), chi.URLParam(r, "id"), since)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) journalErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, journal.ErrBadLimit):
		writeErrCode(w, http.StatusBadRequest, "bad_limit", err.Error())
	case errors.Is(err, journal.ErrNotFound):
		writeErrCode(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, journal.ErrUnavailable):
		writeErrCode(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	default:
		if s.Log != nil {
			s.Log.Error("journal read failed", "err", err)
		}
		writeErrCode(w, http.StatusInternalServerError, "internal", "the journal could not be read")
	}
}
