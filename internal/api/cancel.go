package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/run"
)

// cancelRun stops a run before its action: the owner of the agent or the platform.
//
//	POST /v1/runs/{id}/cancel {"reason"} → {"run_id", "status", "state_was", "by", "reason", "already"}
//	409 run_finished {"status"}, 409 run_acting {"state"}
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "body must be {\"reason\": \"...\"}")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > 500 {
		writeErr(w, http.StatusBadRequest, "reason is required, up to 500 characters")
		return
	}
	// rights before the state: a finished run of someone else is not found, not finished
	if err := s.Engine.RunVisible(r.Context(), s.scope(r.Context()), id); errors.Is(err, run.ErrRunNotFound) {
		writeNotFound(w)
		return
	} else if err != nil {
		s.Log.Error("cancel run", "run", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	res, err := s.Engine.CancelAs(r.Context(), id, actor(r.Context()), reason)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, res)
	case errors.Is(err, run.ErrRunNotFound):
		writeNotFound(w)
	case errors.Is(err, run.ErrRunFinished):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the run is finished", "code": "run_finished", "status": res.FinishedStatus})
	case errors.Is(err, run.ErrRunActing):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the run already executes its action", "code": "run_acting", "state": res.State})
	default:
		s.Log.Error("cancel run", "run_id", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "cancel failed: "+err.Error())
	}
}
