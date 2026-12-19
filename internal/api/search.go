package api

import (
	"net/http"
	"strings"

	"github.com/charterhq/charter/internal/journal"
)

// GET /v1/search?q=&kinds=objects: what the caller sees by a query, for the command palette; up to 8
// of each kind. Without the journal, or when it does not answer in time, 503.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	if s.Journal == nil {
		writeErrCode(w, http.StatusServiceUnavailable, "unavailable", journal.ErrUnavailable.Error())
		return
	}
	q := r.URL.Query()
	var kinds []string
	if v := q.Get("kinds"); v != "" {
		kinds = strings.Split(v, ",")
	}
	out, err := s.Journal.For(s.scope(r.Context())).Search(r.Context(), q.Get("q"), kinds)
	if err != nil {
		s.journalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
