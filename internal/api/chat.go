package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
)

// Builder names the agent that writes agents and its connection (CHARTER_BUILDER).
type Builder struct {
	Agent      string `json:"agent"`
	Connection string `json:"connection"`
}

type chatView struct {
	// Builder is null when the installation names none, it is not published, or the caller may not talk to it.
	Builder       *Builder               `json:"builder"`
	Drafts        []run.ChatDraft        `json:"drafts"`
	Conversations []run.ChatConversation `json:"conversations"`
	Next          *string                `json:"next"`
}

// chat: GET /v1/chat?limit=&before= – the list of the chat with agents: the drafts of the caller and
// the conversations about them, a page of drafts at a time.
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := run.ChatFilter{Limit: 50}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			writeErrCode(w, http.StatusBadRequest, "invalid", "limit is a number from 1 to 200")
			return
		}
		f.Limit = n
	}
	if v := q.Get("before"); v != "" {
		cur, err := decodeCursor(v)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid", "before is not a cursor of this list")
			return
		}
		f.Before = &cur
	}
	out := chatView{Drafts: []run.ChatDraft{}, Conversations: []run.ChatConversation{}}
	b, err := s.builderOf(r)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	out.Builder = b
	f.Member = who(r.Context()).Account
	if s.Builder == nil || f.Member == uuid.Nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	// the drafts a person has a role on stay theirs also when the builder no longer lets them in
	f.Agent, f.Connection = s.Builder.Agent, s.Builder.Connection
	limit := f.Limit
	f.Limit++ // one more says whether there is a next page
	if out.Drafts, out.Conversations, err = s.Engine.ChatPage(r.Context(), s.scope(r.Context()), f); err != nil {
		s.objectErr(w, err)
		return
	}
	if len(out.Drafts) > limit {
		extra := out.Drafts[limit].ID
		out.Drafts = out.Drafts[:limit]
		talks := out.Conversations[:0]
		for _, c := range out.Conversations {
			if c.Object != extra {
				talks = append(talks, c)
			}
		}
		out.Conversations = talks
		last := out.Drafts[limit-1]
		next := encodeCursor(run.ObjectCursor{UpdatedAt: last.UpdatedAt, ID: last.ID})
		out.Next = &next
	}
	writeJSON(w, http.StatusOK, out)
}

// builderOf is the builder of the installation when the caller may talk to it, nil otherwise: whoever
// may not does not learn it exists.
func (s *Server) builderOf(r *http.Request) (*Builder, error) {
	if s.Builder == nil {
		return nil, nil
	}
	c, b := who(r.Context()), *s.Builder
	owns, err := s.ownsAgent(r, b.Agent)
	if err != nil {
		return nil, err
	}
	err = s.Engine.MayTalk(r.Context(), b.Agent, b.Connection, c.Name, c.Groups)
	switch {
	case err == nil:
		return &b, nil
	case errors.Is(err, driver.ErrForbidden), errors.Is(err, run.ErrNoWebSource):
		if owns { // the owner of the agent starts objects of it without a source that lets people in
			return &b, nil
		}
		return nil, nil
	case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrNoConnection):
		return nil, nil
	}
	return nil, err
}
