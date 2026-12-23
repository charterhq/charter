package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/schema"
)

// inputTrial is what the draft answers on a real input, for the one who made it.
type inputTrial struct {
	ID       uuid.UUID       `json:"id"`
	Scenario string          `json:"scenario"`
	Origin   string          `json:"origin"`
	Title    string          `json:"title"`
	Input    json.RawMessage `json:"input"`
	At       time.Time       `json:"at"`
	State    string          `json:"state"`
	Reason   string          `json:"reason,omitempty"`
	Detail   string          `json:"detail,omitempty"`
	// Outcome is the result in the words of the package; Answer is what people would see, Tool and Args the
	// call a live run would make.
	Outcome *run.Outcome `json:"outcome,omitempty"`
	// Acts: the scenario may act, so no Tool means it would do nothing on this input.
	Acts   bool            `json:"acts,omitempty"`
	Answer string          `json:"answer,omitempty"`
	Tool   string          `json:"tool,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	// Stale: the files of the draft changed after it.
	Stale bool `json:"stale,omitempty"`
}

// takes is a scenario a person may give an input to: Text says its input is one text.
type takes struct {
	Scenario string          `json:"scenario"`
	Title    string          `json:"title"`
	Text     bool            `json:"text"`
	Schema   json.RawMessage `json:"schema,omitempty"`
}

// textField is the one text an input is made of, "" when it needs more than a text.
func textField(raw json.RawMessage) string {
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &s) != nil || len(s.Required) != 1 || s.Properties[s.Required[0]].Type != "string" {
		return ""
	}
	return s.Required[0]
}

// titleOf names an input in a line: what its event is about and the shortest of its texts that is more than a
// word, a subject and not a body.
func titleOf(key string, input json.RawMessage) string {
	var word, text string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			x = strings.Join(strings.Fields(x), " ")
			switch {
			case x == "" || x == key:
			case !strings.Contains(x, " "):
				if word == "" {
					word = x
				}
			case text == "" || len(x) < len(text):
				text = x
			}
		case []any:
			for _, y := range x {
				walk(y)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(x[k])
			}
		}
	}
	var v any
	_ = json.Unmarshal(input, &v)
	walk(v)
	if text == "" {
		text = word
	}
	switch {
	case key == "":
	case text == "":
		text = key
	default:
		text = key + " · " + text
	}
	out := []rune(text)
	if len(out) > 140 {
		out = append(out[:140], '…')
	}
	return string(out)
}

// listTrials: GET /v1/objects/{id}/draft/trials – what the draft answers on the real inputs, for its creator; to
// others who see the draft only that they may not.
func (s *Server) listTrials(w http.ResponseWriter, r *http.Request) {
	x, p, ok := s.examplesOf(w, r)
	if !ok {
		return
	}
	account := who(r.Context()).Account
	out := struct {
		CanTry bool         `json:"can_try"`
		Takes  []takes      `json:"takes"`
		Items  []inputTrial `json:"items"`
	}{CanTry: account != uuid.Nil && account == x.Owner, Takes: []takes{}, Items: []inputTrial{}}
	if !out.CanTry {
		writeJSON(w, http.StatusOK, out)
		return
	}
	for _, ref := range p.Agent.Spec.Scenarios {
		if sc := p.Scenarios[ref.Name]; sc != nil && connectionFor(p, ref.Name) != "" && sc.Spec.Object == nil {
			out.Takes = append(out.Takes, takes{Scenario: ref.Name, Title: sc.Metadata.Description, Text: textField(sc.InputSchema) != "", Schema: sc.InputSchema})
		}
	}
	list, err := s.Engine.DraftTrials(r.Context(), x.Object)
	if err != nil {
		s.objectErr(w, err)
		return
	}
	for _, t := range list {
		it := inputTrial{ID: t.ID, Scenario: t.Scenario, Origin: t.Origin, Title: titleOf(t.Key, t.Input), Input: t.Input, At: t.CreatedAt, State: t.State,
			Reason: t.Reason, Detail: t.Detail, Answer: t.Answer, Stale: t.Digest != "" && t.Digest != x.Digest}
		if t.InputAt != nil {
			it.At = *t.InputAt
		}
		if res := t.Result; res != nil {
			if res.Problem != "" {
				it.State, it.Reason, it.Detail = run.TrialFailed, "answer", res.Problem
			}
			if sc := p.Scenarios[t.Scenario]; sc != nil && sc.Spec.Action != "" {
				it.Acts = true
				if res.Action {
					it.Tool, it.Args = sc.Spec.Action, res.ActionArgs
				}
			}
			if res.Outcome != nil {
				it.Outcome = &run.Outcome{ID: *res.Outcome, Label: *res.Outcome}
				for _, o := range p.Agent.Spec.Outcomes {
					if o.ID == *res.Outcome {
						it.Outcome = &run.Outcome{ID: o.ID, Label: o.Label, Polarity: o.Polarity}
					}
				}
			}
		}
		out.Items = append(out.Items, it)
	}
	writeJSON(w, http.StatusOK, out)
}

// tryInput starts a trial of the draft on what a person gave: a text, or an input by the schema; real – on the
// inputs that came already.
func (s *Server) tryInput(w http.ResponseWriter, r *http.Request, req tryRequest) {
	x, p, ok := s.examplesOf(w, r)
	if !ok {
		return
	}
	account := who(r.Context()).Account
	if x.Object == uuid.Nil {
		writeErrCode(w, http.StatusUnprocessableEntity, "draft_only", "an input is given to a draft: a version is tried on its cases")
		return
	}
	if account == uuid.Nil || account != x.Owner {
		writeErrCode(w, http.StatusForbidden, "not_owner", run.ErrTrialNotOwner.Error())
		return
	}
	var ids []uuid.UUID
	held := ""
	var err error
	if req.Real {
		ids, held, err = s.Engine.TryDraft(r.Context(), x.Object, account)
	} else {
		sc, conn := p.Scenarios[req.Scenario], connectionFor(p, req.Scenario)
		if sc == nil || conn == "" || sc.Spec.Object != nil {
			writeNotFound(w)
			return
		}
		input := req.Input
		if req.Text != "" {
			field := textField(sc.InputSchema)
			if field == "" {
				writeErrCode(w, http.StatusUnprocessableEntity, "not_a_text", "this scenario takes more than a text: give input")
				return
			}
			input, _ = json.Marshal(map[string]string{field: req.Text})
		}
		if len(sc.InputSchema) > 0 {
			if ps := schema.Check(sc.InputSchema, input); len(ps) > 0 {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the input does not fit the scenario", "code": "unfit", "problems": ps})
				return
			}
		}
		var id uuid.UUID
		id, err = s.Engine.TryCase(r.Context(), run.TrialRequest{Object: x.Object, Connection: conn, Scenario: req.Scenario, Input: input, By: account, Origin: run.OriginAsked})
		ids = []uuid.UUID{id}
	}
	if errors.Is(err, run.ErrTrialNotOwner) {
		writeErrCode(w, http.StatusForbidden, "not_owner", err.Error())
		return
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	if err := s.agents().Audit(r.Context(), actor(r.Context()), audit.EvalRun, p.Agent.Metadata.Name,
		map[string]any{"trials": len(ids), "scenario": req.Scenario, "draft": true, "object": chi.URLParam(r, "id")}); err != nil {
		s.Log.Error("audit of a trial", "agent", p.Agent.Metadata.Name, "err", err)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ids": ids, "held": held})
}

type tryRequest struct {
	Scenario string          `json:"scenario"`
	Case     string          `json:"case"`
	Input    json.RawMessage `json:"input"`
	Text     string          `json:"text"`
	Real     bool            `json:"real"`
}
