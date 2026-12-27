package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/run"
)

// draftErr answers the errors of the draft of a published agent.
func (s *Server) draftErr(w http.ResponseWriter, err error) {
	var ce *run.ConnectError
	switch {
	case errors.Is(err, run.ErrNoStep):
		writeErrCode(w, http.StatusUnprocessableEntity, "step_unknown", err.Error())
	case errors.As(err, &ce):
		writeErrCode(w, http.StatusUnprocessableEntity, ce.Code, ce.Msg)
	case errors.Is(err, run.ErrNoDraft), errors.Is(err, run.ErrNoDraftFile):
		writeNotFound(w)
	default:
		s.objectErr(w, err)
	}
}

// openDraft: POST /v1/agents/{name}/draft – opens the draft of a published agent for who may change it:
// 201 with a new one, 200 with the one it has. 409 with why there is none: source_git, no_files,
// builder_off; 422 when the package does not load in this core.
func (s *Server) openDraft(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	owns, err := s.ownsAgent(r, name)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if !owns {
		writeNotFound(w)
		return
	}
	b, err := s.builderOf(r)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if b == nil {
		writeErrCode(w, http.StatusConflict, "builder_off", "no agent here changes published agents")
		return
	}
	id, created, err := s.Engine.OpenAgentDraft(r.Context(), name, b.Agent, b.Connection, actor(r.Context()))
	if err != nil {
		s.draftErr(w, err)
		return
	}
	d, err := s.Engine.GetAgentDraft(r.Context(), id)
	if err != nil {
		s.draftErr(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, d)
}

// getDraft: GET /v1/objects/{id}/draft – what the draft changes and what it stands on.
func (s *Server) getDraft(w http.ResponseWriter, r *http.Request) {
	d, err := s.Engine.GetAgentDraft(r.Context(), chi.URLParam(r, "id"))
	s.answerDraft(w, d, err)
}

// getDraftFile: GET /v1/objects/{id}/draft/files?path= – a file as the base has it and as the draft makes it.
func (s *Server) getDraftFile(w http.ResponseWriter, r *http.Request) {
	f, err := s.Engine.GetDraftFile(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("path"))
	s.answerDraft(w, f, err)
}

// getDraftSteps: GET /v1/objects/{id}/draft/steps – what the draft changes in other systems, step by step.
func (s *Server) getDraftSteps(w http.ResponseWriter, r *http.Request) {
	d, err := s.Engine.DraftSteps(r.Context(), chi.URLParam(r, "id"))
	s.answerDraft(w, d, err)
}

// setDraftStep: PATCH /v1/objects/{id}/draft/steps {"scenario", "step", "asks"?, "important"?} – what a person chooses for
// a step by hand.
func (s *Server) setDraftStep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scenario  string `json:"scenario"`
		Step      string `json:"step"`
		Asks      *bool  `json:"asks"`
		Important *bool  `json:"important"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Scenario == "" || req.Step == "" || req.Asks == nil && req.Important == nil {
		writeErr(w, http.StatusBadRequest, "scenario, step and one of asks and important are required")
		return
	}
	d, err := s.Engine.SetDraftStep(r.Context(), chi.URLParam(r, "id"), req.Scenario, req.Step, draft.StepChoice{Ask: req.Asks, Important: req.Important}, caller(r.Context()))
	s.answerDraft(w, d, err)
}

// rebaseDraft: POST /v1/objects/{id}/draft/rebase – moves the changes to the current version.
func (s *Server) rebaseDraft(w http.ResponseWriter, r *http.Request) {
	d, err := s.Engine.RebaseDraft(r.Context(), chi.URLParam(r, "id"), actor(r.Context()))
	s.answerDraft(w, d, err)
}

// resolveDraft: POST /v1/objects/{id}/draft/resolve {"path", "take": "draft" | "base"} – decides a conflict.
func (s *Server) resolveDraft(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Take string `json:"take"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Path == "" || req.Take != "draft" && req.Take != "base" {
		writeErrCode(w, http.StatusBadRequest, "invalid", "path and take (draft or base) are required")
		return
	}
	d, err := s.Engine.ResolveDraft(r.Context(), chi.URLParam(r, "id"), req.Path, req.Take, actor(r.Context()))
	s.answerDraft(w, d, err)
}

// resetDraft: POST /v1/objects/{id}/draft/reset {"path"?} – forgets the changes of a file, of all without a path.
func (s *Server) resetDraft(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	d, err := s.Engine.ResetDraft(r.Context(), chi.URLParam(r, "id"), req.Path, actor(r.Context()))
	s.answerDraft(w, d, err)
}

func (s *Server) answerDraft(w http.ResponseWriter, v any, err error) {
	if err != nil {
		s.draftErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
