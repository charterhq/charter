package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// Objects are business objects of agents with memory: object (for the builder – a draft agent and its
// brief). The endpoints are experimental until a second agent uses them: they may change without
// keeping compatibility.

// objectErr maps an object call error to a status and a code.
func (s *Server) objectErr(w http.ResponseWriter, err error) {
	if writeDenied(w, err) {
		return
	}
	var conflict *run.FieldConflictError
	var invalid *run.InvalidError
	var incomplete *run.IncompleteError
	var notReady *run.NotReadyError
	var badFiles *run.FilesError
	var refused *run.PublishError
	var member *run.MemberError
	var closed *run.TalkClosedError
	var question *run.QuestionClosedError
	switch {
	case errors.As(err, &question):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "question_closed", "questions": question.Questions})
	case errors.Is(err, run.ErrPlaceNotConfirmed):
		writeErrCode(w, http.StatusConflict, "not_confirmed", err.Error())
	case errors.Is(err, run.ErrNoRole):
		writeErrCode(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.As(err, &closed):
		code := "no_talk"
		if closed.Reason == run.TalkPaused || closed.Reason == run.TalkStopped {
			code = "agent_held"
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": code, "reason": closed.Reason})
	case errors.Is(err, run.ErrQuote):
		writeErrCode(w, http.StatusUnprocessableEntity, "no_quote", err.Error())
	case errors.Is(err, run.ErrRunActing):
		writeErrCode(w, http.StatusConflict, "run_acting", err.Error())
	case errors.As(err, &member):
		writeErrCode(w, http.StatusUnprocessableEntity, member.Code, member.Error())
	case errors.As(err, &refused):
		status := http.StatusUnprocessableEntity
		switch refused.Code {
		case "version_changed", "base_changed", "conflict", "no_changes", "source_git", "no_files", "builder_off":
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"error": refused.Error(), "code": refused.Code, "problems": refused.Problems})
	case errors.Is(err, run.ErrCloneOther):
		writeErrCode(w, http.StatusUnprocessableEntity, "other_agent", err.Error())
	case errors.Is(err, run.ErrPublishOff):
		writeErrCode(w, http.StatusConflict, "not_enabled", err.Error())
	case errors.As(err, &badFiles):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the files of the message are wrong", "code": "invalid", "problems": badFiles.Problems})
	case errors.As(err, &notReady):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "not_ready", "problems": notReady.Problems})
	case errors.Is(err, run.ErrNoAction):
		writeNotFound(w)
	case errors.Is(err, run.ErrActionBusy):
		writeErrCode(w, http.StatusConflict, "busy", err.Error())
	case errors.As(err, &incomplete):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "code": "incomplete", "missing": incomplete.Missing})
	case errors.Is(err, run.ErrRevConflict):
		writeErrCode(w, http.StatusConflict, "rev_conflict", err.Error())
	case errors.Is(err, run.ErrTransitionBusy):
		writeErrCode(w, http.StatusConflict, "busy", err.Error())
	case errors.Is(err, run.ErrNoPreparation):
		writeErrCode(w, http.StatusNotFound, "no_preparation", err.Error())
	case errors.Is(err, run.ErrNoTransition):
		writeErrCode(w, http.StatusConflict, "no_transition", err.Error())
	case errors.Is(err, run.ErrNotRated):
		writeErrCode(w, http.StatusConflict, "not_rated", err.Error())
	case errors.Is(err, run.ErrObjectNotFound), errors.Is(err, run.ErrConversationNotFound), errors.Is(err, run.ErrMessageNotFound):
		writeNotFound(w)
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "field_conflict",
			"field": conflict.Field, "rev": conflict.Rev, "current": conflict.Current})
	case errors.As(err, &invalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the state schema refuses the edit", "code": "invalid",
			"problems": invalid.Problems})
	case errors.Is(err, run.ErrFrozen):
		writeErrCode(w, http.StatusConflict, "frozen", err.Error())
	case errors.Is(err, run.ErrArchived):
		writeErrCode(w, http.StatusConflict, "archived", err.Error())
	case errors.Is(err, run.ErrNoObjectSpec), errors.Is(err, run.ErrNoWebSource):
		writeErrCode(w, http.StatusConflict, "not_enabled", err.Error())
	case errors.Is(err, driver.ErrForbidden):
		writeErrCode(w, http.StatusForbidden, "forbidden", err.Error())
	default:
		if st := acceptStatus(err); st != http.StatusInternalServerError {
			writeAcceptErr(w, err)
			return
		}
		s.Log.Error("object call", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// objectVisible says whether the caller sees object id: access.ObjectVisible over the pool.
func (s *Server) objectVisible(ctx context.Context, id string) error {
	return access.ObjectVisible(ctx, s.Pool, s.scope(ctx), id)
}

// objectSeen lets a request about object {id} in when the caller sees the object (access.ObjectVisible):
// the owner of its agent, a role on it by account, the platform. Others get the 404 of what does not exist.
func (s *Server) objectSeen(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := s.objectVisible(r.Context(), chi.URLParam(r, "id"))
		switch {
		case errors.Is(err, access.ErrNotFound):
			writeNotFound(w)
		case err != nil:
			s.objectErr(w, err)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// ownsAgent says whether the caller owns agent (or is the platform): the owner of an agent sees every
// object of it and answers every wait of it.
func (s *Server) ownsAgent(r *http.Request, agent string) (bool, error) {
	err := s.agents().Visible(r.Context(), s.scope(r.Context()), agent)
	if errors.Is(err, registry.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// mayTalkOn says whether the caller may talk to the agent of the object: a role on it is not enough once the agent
// is closed or its web source names others. The owner of the agent, the administrators and service tokens pass; a
// token of a person may what the person may.
func (s *Server) mayTalkOn(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.enters(w, r, id, false)
}

// mayRunOn is mayTalkOn for what starts a run over the object without a word: the members of an object of an agent
// nobody talks to in the UI start it as well.
func (s *Server) mayRunOn(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.enters(w, r, id, true)
}

func (s *Server) enters(w http.ResponseWriter, r *http.Request, id string, noChat bool) bool {
	err := s.entersObject(r, id)
	if err == nil || noChat && errors.Is(err, run.ErrNoWebSource) {
		return true
	}
	s.objectErr(w, err)
	return false
}

func (s *Server) entersObject(r *http.Request, id string) error {
	if who(r.Context()).Account == uuid.Nil {
		return nil
	}
	v, err := s.Engine.GetObject(r.Context(), id)
	if err != nil {
		return err
	}
	if owns, err := s.ownsAgent(r, v.Agent); err != nil || owns {
		return err
	}
	return s.Engine.MayTalk(r.Context(), v.Agent, v.Connection, s.talker(r.Context()))
}

// owner says whether the caller may change roles: an owner of the object by account, the owner of
// its agent, or the platform.
func (s *Server) owner(r *http.Request, v run.ObjectView) (bool, error) {
	if acct := who(r.Context()).Account; acct != uuid.Nil {
		for _, m := range v.Members {
			if m.Account == acct.String() && m.Role == "owner" {
				return true, nil
			}
		}
	}
	return s.ownsAgent(r, v.Agent)
}

// bodyMost is the largest body of a request but a file.
const bodyMost = 1 << 20

// bodyTooLarge answers 413 when a body was over the limit; what to do about it is said by whoever sent it.
func bodyTooLarge(w http.ResponseWriter, err error) bool {
	var over *http.MaxBytesError
	if !errors.As(err, &over) {
		return false
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": fmt.Sprintf("the body is larger than %d bytes", over.Limit), "code": "too_large", "limit": over.Limit})
	return true
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bodyMost)).Decode(v); err != nil {
		if bodyTooLarge(w, err) {
			return false
		}
		writeErr(w, http.StatusBadRequest, "body is not JSON: "+err.Error())
		return false
	}
	return true
}

// createObject: POST /v1/agents/{agent}/objects {"connection", "title", "attrs", "from"}
// With from the new object starts as a copy of that one, by the x-charter-clone marks of the schema.
func (s *Server) createObject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Connection string         `json:"connection"`
		Title      string         `json:"title"`
		Attrs      map[string]any `json:"attrs"`
		From       string         `json:"from"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Connection == "" {
		writeErr(w, http.StatusBadRequest, "connection is required")
		return
	}
	c, agent := who(r.Context()), chi.URLParam(r, "agent")
	owns, err := s.ownsAgent(r, agent)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	// whoever may not talk to the agent does not learn it exists: the 404 of what is not there
	if c.Account != uuid.Nil && !owns {
		if err := s.Engine.MayTalk(r.Context(), agent, req.Connection, s.talker(r.Context())); err != nil {
			if errors.Is(err, driver.ErrForbidden) || errors.Is(err, run.ErrNoVersion) || errors.Is(err, run.ErrNoConnection) ||
				errors.Is(err, run.ErrNoWebSource) {
				writeNotFound(w)
				return
			}
			s.objectErr(w, err)
			return
		}
	}
	var v run.ObjectView
	if req.From != "" {
		// the source is checked first: its agent is said only to someone who sees it
		if err := s.objectVisible(r.Context(), req.From); errors.Is(err, access.ErrNotFound) {
			writeNotFound(w)
			return
		} else if err != nil {
			s.objectErr(w, err)
			return
		}
		v, err = s.Engine.CloneObject(r.Context(), agent, req.Connection, req.Title, req.From, actor(r.Context()))
	} else {
		v, err = s.Engine.CreateObject(r.Context(), agent, req.Connection, req.Title, req.Attrs, actor(r.Context()))
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// listObjects: GET /v1/agents/{agent}/objects?connection=&archived=&stage=&cursor=&limit=&mine=1
// The owner of the agent and the platform see every object of it, others the objects where they have
// a role by account; mine=1 – only those for everyone.
func (s *Server) listObjects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := run.ObjectFilter{Agent: chi.URLParam(r, "agent"), Connection: q.Get("connection"), Archived: q.Get("archived") == "true", Stage: q.Get("stage")}
	owns, err := s.ownsAgent(r, f.Agent)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if !owns || q.Get("mine") == "1" {
		f.Member = who(r.Context()).Account
		if f.Member == uuid.Nil {
			writeJSON(w, http.StatusOK, map[string]any{"objects": []any{}})
			return
		}
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if c := q.Get("cursor"); c != "" {
		cur, err := decodeCursor(c)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad cursor")
			return
		}
		f.Before = &cur
	}
	list, err := s.Engine.ListObjects(r.Context(), f)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	out := map[string]any{"objects": list}
	if n := len(list); n > 0 && (f.Limit <= 0 && n == 50 || n == f.Limit) {
		out["next_cursor"] = encodeCursor(run.ObjectCursor{UpdatedAt: list[n-1].UpdatedAt, ID: list[n-1].ID})
	}
	writeJSON(w, http.StatusOK, out)
}

func encodeCursor(c run.ObjectCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.UpdatedAt.Format(time.RFC3339Nano) + "|" + c.ID))
}

func decodeCursor(s string) (run.ObjectCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return run.ObjectCursor{}, err
	}
	at, id, ok := strings.Cut(string(b), "|")
	if !ok {
		return run.ObjectCursor{}, errors.New("bad cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	return run.ObjectCursor{UpdatedAt: t, ID: id}, err
}

// getObject: GET /v1/objects/{id} – the snapshot; last_seq is where its event stream continues.
func (s *Server) getObject(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	v, err := s.Engine.GetObject(r.Context(), id)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// updateObject: PATCH /v1/objects/{id} {"title"?, "attrs"?}; attrs are merged, null removes a key.
func (s *Server) updateObject(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Title *string        `json:"title"`
		Attrs map[string]any `json:"attrs"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.Engine.UpdateObjectAs(r.Context(), id, run.ObjectUpdate{Title: req.Title, Attrs: req.Attrs}, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// archiveObject: DELETE /v1/objects/{id} – the object goes to the archive, nothing is deleted.
func (s *Server) archiveObject(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	archived := true
	v, err := s.Engine.UpdateObjectAs(r.Context(), id, run.ObjectUpdate{Archived: &archived}, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// editState: PATCH /v1/objects/{id}/state {"fields": {"<name>": {"value": ..., "rev": N}}}
// value null clears the field; rev is the field's rev the edit is based on.
func (s *Server) editState(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Fields map[string]run.FieldEdit `json:"fields"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.Fields) == 0 {
		writeErr(w, http.StatusBadRequest, "fields are required")
		return
	}
	v, err := s.Engine.EditState(r.Context(), id, req.Fields, caller(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// startTransition: POST /v1/objects/{id}/transitions {"to", "rev", "places"?} – a person with a role on the object
// asks to move it to the next stage; the run opens a wait people answer with /v1/waits/{id}/resolve. places are the
// channels of the answers of a new agent in shadow, by connection; other ones replace the wait that is open.
func (s *Server) startTransition(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		To     string            `json:"to"`
		Rev    int64             `json:"rev"`
		Places map[string]string `json:"places"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "to is required")
		return
	}
	if !s.mayRunOn(w, r, id) {
		return
	}
	runID, err := s.Engine.StartTransitionWith(r.Context(), id, req.To, req.Rev, req.Places, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if runID == "" {
		// a transition without an action: the object moved already
		writeJSON(w, http.StatusOK, map[string]string{"stage": req.To})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID})
}

// startObjectRun: POST /v1/objects/{id}/runs {"scenario", "rev"} – a person with a role on the object
// starts a scenario of the package over it, a review say; the run answers in the object's stream.
func (s *Server) startObjectRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Scenario string `json:"scenario"`
		Rev      int64  `json:"rev"`
		Answer   string `json:"answer"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Scenario == "" {
		writeErr(w, http.StatusBadRequest, "scenario is required")
		return
	}
	if !s.mayRunOn(w, r, id) {
		return
	}
	var runID string
	var err error
	if req.Answer != "" {
		runID, err = s.Engine.StartOffered(r.Context(), id, req.Scenario, req.Answer, actor(r.Context()))
	} else {
		runID, err = s.Engine.StartObjectRun(r.Context(), id, req.Scenario, req.Rev, actor(r.Context()))
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID})
}

// startPrepare: POST /v1/objects/{id}/prepare {"to"} – a person with a role on the object starts everything the
// package runs before the transition; 200 when it goes on already or nothing is left to do.
func (s *Server) startPrepare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To string `json:"to"`
		// First is a scenario over the object to run before the steps: it mends what they are made of.
		First string `json:"first"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "to is required")
		return
	}
	if !s.mayRunOn(w, r, chi.URLParam(r, "id")) {
		return
	}
	p, started, err := s.Engine.StartPrepareFrom(r.Context(), chi.URLParam(r, "id"), req.To, req.First, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	status := http.StatusOK
	if started {
		status = http.StatusAccepted
	}
	writeJSON(w, status, p)
}

// stopPrepare: DELETE /v1/objects/{id}/prepare – the step that runs is cut, what the steps before it wrote stays.
func (s *Server) stopPrepare(w http.ResponseWriter, r *http.Request) {
	p, err := s.Engine.StopPrepare(r.Context(), chi.URLParam(r, "id"), actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// answerQuestions: POST /v1/objects/{id}/answers {"to", "rev", "answers": {"<id>": {"option"} or {"text"}}} – a person
// with a role on the object answers questions of the preparation; it goes on when none is left.
func (s *Server) answerQuestions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To      string                `json:"to"`
		Rev     int64                 `json:"rev"`
		Answers map[string]run.Answer `json:"answers"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "to is required")
		return
	}
	if !s.mayRunOn(w, r, chi.URLParam(r, "id")) {
		return
	}
	out, err := s.Engine.AnswerQuestions(r.Context(), chi.URLParam(r, "id"), req.To, req.Rev, req.Answers, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// setMembers: PUT /v1/objects/{id}/members [{"person", "role"}] – owners and the platform only.
func (s *Server) setMembers(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	v, err := s.Engine.GetObject(r.Context(), id)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if ok, err := s.owner(r, v); err != nil {
		s.objectErr(w, err)
		return
	} else if !ok {
		writeErrCode(w, http.StatusForbidden, "forbidden", "only an owner changes roles")
		return
	}
	var members []run.Member
	if !readJSON(w, r, &members) {
		return
	}
	v, err = s.Engine.SetMembers(r.Context(), id, members, actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// openConversation: POST /v1/objects/{id}/conversations {"title"?} → the conversation and its first message.
func (s *Server) openConversation(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Title string `json:"title"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	if !s.mayTalkOn(w, r, id) {
		return
	}
	c, m, err := s.Engine.OpenConversation(r.Context(), id, req.Title, caller(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"conversation": c, "message": m})
}

// updateConversation: PATCH /v1/objects/{id}/conversations/{cid} {"title"?, "archived"?}
func (s *Server) updateConversation(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Title    *string `json:"title"`
		Archived *bool   `json:"archived"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	c, err := s.Engine.UpdateConversation(r.Context(), id, chi.URLParam(r, "cid"), req.Title, req.Archived, caller(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// listMessages: GET /v1/objects/{id}/conversations/{cid}/messages?before=&after=&limit=
func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	p := s.messagePage(r)
	msgs, err := s.Engine.Messages(r.Context(), id, chi.URLParam(r, "cid"), p)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

// conversationMemory: GET /v1/objects/{id}/conversations/{cid}/memory, as talkMemory.
func (s *Server) conversationMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.Engine.ConversationMemory(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "cid"))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) messagePage(r *http.Request) run.MessagePage {
	q := r.URL.Query()
	var p run.MessagePage
	p.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	p.After, _ = strconv.ParseInt(q.Get("after"), 10, 64)
	p.Limit, _ = strconv.Atoi(q.Get("limit"))
	if who(r.Context()).Kind == KindPerson {
		p.Person = caller(r.Context())
	}
	return p
}

// rateMessage: PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating {"value": "up"|"down"|null}
// → {"rating", "polarity"}. Only a person rates, one who may talk to the agent; a repeated rating
// replaces the earlier one, null takes it back.
func (s *Server) rateMessage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	seq, value, ok := readRating(w, r)
	if !ok || !s.mayTalkOn(w, r, id) {
		return
	}
	rating, polarity, err := s.Engine.RateMessage(r.Context(), id, chi.URLParam(r, "cid"), seq, caller(r.Context()), value)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeRating(w, rating, polarity)
}

// readRating reads a rating of message {seq}: "" takes it back.
func readRating(w http.ResponseWriter, r *http.Request) (seq int64, value string, ok bool) {
	if who(r.Context()).Kind != KindPerson {
		writeErrCode(w, http.StatusForbidden, "forbidden", "only a person rates an answer")
		return 0, "", false
	}
	seq, err := strconv.ParseInt(chi.URLParam(r, "seq"), 10, 64)
	if err != nil {
		writeNotFound(w)
		return 0, "", false
	}
	var req struct {
		Value *string `json:"value"`
	}
	if !readJSON(w, r, &req) {
		return 0, "", false
	}
	if req.Value != nil {
		value = *req.Value
		if value != run.RatingUp && value != run.RatingDown {
			writeErrCode(w, http.StatusBadRequest, "bad_value", `value is "up", "down" or null`)
			return 0, "", false
		}
	}
	return seq, value, true
}

func writeRating(w http.ResponseWriter, rating string, polarity *string) {
	var out struct {
		Rating   *string `json:"rating"`
		Polarity *string `json:"polarity"`
	}
	if rating != "" {
		out.Rating = &rating
	}
	out.Polarity = polarity
	writeJSON(w, http.StatusOK, out)
}

// say: POST /v1/objects/{id}/conversations/{cid}/messages {"message_id", "text", "parts"} → 202 {"run_id", "seq", "duplicate"}.
// The author is the caller; message_id is the client's id, unique within the conversation. Parts attach
// the caller's draft files ({"type": "file", "id"}) and links ({"type": "link", "url"}); with parts the
// text may be empty.
func (s *Server) say(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		MessageID string     `json:"message_id"`
		Text      string     `json:"text"`
		Parts     []sentPart `json:"parts"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.MessageID == "" || (strings.TrimSpace(req.Text) == "" && len(req.Parts) == 0) {
		writeErr(w, http.StatusBadRequest, "message_id and text or parts are required")
		return
	}
	if strings.HasPrefix(req.MessageID, run.ConnectedMessage) {
		writeErr(w, http.StatusBadRequest, "message_id starts with "+run.ConnectedMessage+": the core writes such messages itself")
		return
	}
	att, problems := messageParts(req.Parts)
	if len(problems) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the parts of the message are wrong", "code": "invalid", "problems": problems})
		return
	}
	p := s.talker(r.Context())
	att.Account, att.Token, att.Login = p.Account, who(r.Context()).Kind != KindPerson, p.Login
	if att.Quote != nil {
		att.Quote.Account = who(r.Context()).Account
	}
	if !s.mayTalkOn(w, r, id) {
		return
	}
	runID, seq, dup, err := s.Engine.Say(r.Context(), id, chi.URLParam(r, "cid"), req.MessageID, caller(r.Context()), p.Groups, req.Text, att)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": runID, "seq": seq, "duplicate": dup})
}
