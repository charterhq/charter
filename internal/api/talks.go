package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// Talks are conversations of a person with an agent in the UI, about no object (spec 025, S3).

func (s *Server) talkVisible(ctx context.Context, id string) error {
	_, err := s.Engine.TalkVisible(ctx, s.scope(ctx), id)
	return err
}

// talkSeen lets a request about talk {id} in: the person of the talk to everything, an administrator to
// read, which is written to the audit log first. Others get the 404 of what does not exist.
func (s *Server) talkSeen(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		own, err := s.Engine.TalkVisible(r.Context(), s.scope(r.Context()), id)
		switch {
		case errors.Is(err, access.ErrNotFound), err == nil && !own && r.Method != http.MethodGet:
			writeNotFound(w)
			return
		case err != nil:
			s.objectErr(w, err)
			return
		case !own:
			what := "conversation"
			if p := r.URL.Path; !strings.HasSuffix(p, id) {
				what = p[strings.LastIndex(p, "/")+1:] // messages, events
			}
			if err := s.Engine.TalkRead(r.Context(), actor(r.Context()), id, what); err != nil {
				s.objectErr(w, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) talker(ctx context.Context) run.Person {
	c := who(ctx)
	p := run.Person{Actor: actor(ctx), Groups: c.Groups}
	if c.Kind != KindPerson && c.Account != uuid.Nil {
		// a token of a person is let in where the person is; not known who it is, it is let in nowhere it is asked
		login, groups, err := s.accounts().Known(ctx, c.Account)
		if err != nil {
			s.Log.Error("the person of a token", "token", c.Token, "err", err)
		}
		p.Login, p.Groups = login, groups
	}
	return p
}

type talkMessage struct {
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
}

func readTalkMessage(w http.ResponseWriter, r *http.Request) (talkMessage, bool) {
	var m talkMessage
	if !readJSON(w, r, &m) {
		return m, false
	}
	if m.MessageID == "" || strings.TrimSpace(m.Text) == "" {
		writeErr(w, http.StatusBadRequest, "message_id and text are required")
		return m, false
	}
	return m, true
}

// startTalk: POST /v1/agents/{name}/conversations {"message_id", "text"} → 201 {"conversation", "run_id",
// "seq"}. A talk is made by its first message; the same message_id again gives the same talk with 200.
// 409 agent_held (paused, stopped), no_talk: nobody can talk to the agent here now.
func (s *Server) startTalk(w http.ResponseWriter, r *http.Request) {
	m, ok := readTalkMessage(w, r)
	if !ok {
		return
	}
	sc := s.scope(r.Context())
	if sc.Account() == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "a conversation is of an account")
		return
	}
	id, runID, seq, dup, err := s.Engine.StartTalk(r.Context(), sc, chi.URLParam(r, "name"), s.talker(r.Context()), m.MessageID, m.Text)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	t, err := s.Engine.Talk(r.Context(), sc.Account(), id)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	code := http.StatusCreated
	if dup {
		code = http.StatusOK
	}
	writeJSON(w, code, map[string]any{"conversation": t, "run_id": runID, "seq": seq})
}

// getTalk: GET /v1/conversations/{id} – the talk with its open waits; last_seq is where its stream goes on.
func (s *Server) getTalk(w http.ResponseWriter, r *http.Request) {
	t, err := s.Engine.Talk(r.Context(), s.scope(r.Context()).Account(), chi.URLParam(r, "id"))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// updateTalk: PATCH /v1/conversations/{id} {"title"?, "archived"?}
func (s *Server) updateTalk(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title    *string `json:"title"`
		Archived *bool   `json:"archived"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	t, err := s.Engine.UpdateTalk(r.Context(), s.scope(r.Context()).Account(), chi.URLParam(r, "id"), req.Title, req.Archived)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// talkMessages: GET /v1/conversations/{id}/messages?before=&after=&limit=
func (s *Server) talkMessages(w http.ResponseWriter, r *http.Request) {
	msgs, err := s.Engine.TalkMessages(r.Context(), chi.URLParam(r, "id"), s.messagePage(r))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

// talkMemory: GET /v1/conversations/{id}/memory → {"conversation", "used", "boundary_seq", "missing", "summary"?, "updated_at"}: how
// much of the talk the agent remembers. Messages up to boundary_seq it knows by the summary only.
func (s *Server) talkMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.Engine.TalkMemory(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// sayTalk: POST /v1/conversations/{id}/messages {"message_id", "text"} → 202 {"run_id", "seq", "duplicate"}.
func (s *Server) sayTalk(w http.ResponseWriter, r *http.Request) {
	m, ok := readTalkMessage(w, r)
	if !ok {
		return
	}
	runID, seq, dup, err := s.Engine.SayTalk(r.Context(), s.scope(r.Context()), chi.URLParam(r, "id"), s.talker(r.Context()), m.MessageID, m.Text)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": runID, "seq": seq, "duplicate": dup})
}

// talkEvents: GET /v1/conversations/{id}/events?after={seq} – as the events of an object.
func (s *Server) talkEvents(w http.ResponseWriter, r *http.Request) {
	s.streamEvents(w, r, s.Engine.TalkEvents, s.talkVisible)
}

// stopTalk: POST /v1/conversations/{id}/stop → {"stopped": N}: the answer under way is cut. 409 run_acting
// when it already acts.
func (s *Server) stopTalk(w http.ResponseWriter, r *http.Request) {
	n, err := s.Engine.StopTalk(r.Context(), chi.URLParam(r, "id"), actor(r.Context()))
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"stopped": n})
}

// rateTalk: PUT /v1/conversations/{id}/messages/{seq}/rating – as the rating of an answer about an object.
func (s *Server) rateTalk(w http.ResponseWriter, r *http.Request) {
	seq, value, ok := readRating(w, r)
	if !ok {
		return
	}
	rating, polarity, err := s.Engine.RateTalk(r.Context(), chi.URLParam(r, "id"), seq, caller(r.Context()), value)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeRating(w, rating, polarity)
}

// waitSeen says whether the caller sees wait id and whether as one who answers any wait of the agent: the
// platform and the owner of the agent. Others see it by their role on its object or as the person of its talk.
// The platform too is asked whether it sees the agent: an agent of another organization is not its own.
func (s *Server) waitSeen(w http.ResponseWriter, r *http.Request, id string) (of run.WaitOf, anyWait, ok bool) {
	ctx, sc := r.Context(), s.scope(r.Context())
	of, err := s.Engine.WaitTarget(ctx, id)
	if errors.Is(err, run.ErrWaitNotFound) {
		writeNotFound(w)
		return of, false, false
	}
	if err == nil {
		if err = s.agents().Visible(ctx, sc, of.Agent); err == nil {
			return of, true, true
		}
	}
	if !errors.Is(err, registry.ErrNotFound) {
		s.Log.Error("wait", "wait", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return of, false, false
	}
	author := of.Author != uuid.Nil && of.Author == sc.Account()
	if !author && (of.Object == nil || s.objectVisible(ctx, *of.Object) != nil) {
		writeNotFound(w)
		return of, false, false
	}
	return of, false, true
}

// getWait: GET /v1/waits/{id} – an open wait with the parameters of its action and the fingerprint an answer
// names, for whoever may answer it. 409 wait_closed. What waits in the talk of another person was said there:
// the read goes to the audit log.
func (s *Server) getWait(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !s.waitRead(w, r, id) {
		return
	}
	v, err := s.Engine.OpenWait(r.Context(), id)
	s.writeWait(w, v, err)
}

// previewWait: POST /v1/waits/{id}/preview {"steps": [ids]} → {"steps": [...]}: what becomes of every step when only
// these are agreed to. Nothing is written; an answer names the steps that are still waiting here.
func (s *Server) previewWait(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Steps []string `json:"steps"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "body is not JSON")
		return
	}
	if !s.waitRead(w, r, id) {
		return
	}
	steps, err := s.Engine.PreviewAnswer(r.Context(), id, req.Steps)
	s.writeWait(w, map[string]any{"steps": steps}, err)
}

func (s *Server) writeWait(w http.ResponseWriter, v any, err error) {
	if errors.Is(err, run.ErrWaitClosed) {
		writeErrCode(w, http.StatusConflict, "wait_closed", err.Error())
		return
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// waitRead lets whoever may answer a wait read it; it writes the refusal itself.
func (s *Server) waitRead(w http.ResponseWriter, r *http.Request, id string) bool {
	of, anyWait, ok := s.waitSeen(w, r, id)
	if !ok {
		return false
	}
	sc := s.scope(r.Context())
	if !anyWait {
		may, err := s.Engine.MayAnswer(r.Context(), id, sc.Account())
		if err != nil {
			s.objectErr(w, err)
			return false
		}
		if !may {
			writeNotFound(w)
			return false
		}
	}
	if of.Author != uuid.Nil && of.Author != sc.Account() {
		if err := s.Engine.TalkRead(r.Context(), actor(r.Context()), id, "wait"); err != nil {
			s.objectErr(w, err)
			return false
		}
	}
	return true
}
