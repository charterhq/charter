package api

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
)

// Examples are the cases of the evaluation set of a package, tried one at a time (spec 025, story 5): the
// scenario runs on the input of the case as a trial, with no action, no function that changes anything and
// no channel. What the case expects stands beside; the checks of code are answered here, the criteria in
// words are for the person who looks.

type example struct {
	Scenario string `json:"scenario"`
	// Title is what the scenario does, in the words of the package.
	Title      string          `json:"title,omitempty"`
	Connection string          `json:"connection"`
	Case       string          `json:"case"`
	Input      json.RawMessage `json:"input"`
	Expects    []expectation   `json:"expects"`
	// Unfit is why the case is for agentctl eval only: it stands on a package, an answer or an object of its own.
	Unfit string       `json:"unfit,omitempty"`
	Last  *exampleLast `json:"last,omitempty"`
}

// expectation is one check of the case: Pass is nil when a person judges, or nothing was tried yet.
type expectation struct {
	Check  string `json:"check"`
	Pass   *bool  `json:"pass,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type exampleLast struct {
	run.Trial
	// Stale says the draft has changed since the trial.
	Stale bool `json:"stale,omitempty"`
	// Tool is the action a run would go on to, with Result.ActionArgs.
	Tool string `json:"tool,omitempty"`
}

type examples struct {
	// CanTry says the caller is the one whose accesses a trial reads with; others see the cases only.
	CanTry bool      `json:"can_try"`
	Items  []example `json:"items"`
}

// The cases that cannot be tried as a trial.
const (
	unfitStand  = "stand"  // it stands on a package or an answer of its own
	unfitObject = "object" // it goes on an object with a state
)

// inputOf is the input a trial of the case gets: a scenario over an object takes the event alone, the trial
// makes a new object beside it.
func inputOf(sc *pkg.Scenario, c pkg.Case) (json.RawMessage, string) {
	if c.BaseDir != "" || len(c.Trial) > 0 {
		return c.Input, unfitStand
	}
	if sc.Spec.Object == nil {
		return c.Input, ""
	}
	var in struct {
		Object struct {
			State map[string]any `json:"state"`
		} `json:"object"`
		Event json.RawMessage `json:"event"`
	}
	if json.Unmarshal(c.Input, &in) != nil || len(in.Event) == 0 || len(in.Object.State) > 0 {
		return c.Input, unfitObject
	}
	return in.Event, ""
}

// connectionFor is the connection a scenario is tried with: one that works, else any that enables it.
func connectionFor(p *pkg.Package, scenario string) string {
	found := ""
	for _, name := range slices.Sorted(maps.Keys(p.Connections)) {
		c := p.Connections[name]
		if !slices.Contains(c.Spec.Scenarios, scenario) {
			continue
		}
		if c.Spec.Status == run.ConnActive {
			return name
		}
		if found == "" {
			found = name
		}
	}
	return found
}

func loadExamples(x run.ExamplesOf) (*pkg.Package, error) {
	fsys, err := publish.Files(x.Files)
	if err != nil {
		return nil, err
	}
	p, problems := pkg.Load(fsys)
	if problems != nil {
		e := &run.PublishError{Code: "invalid", Msg: "the package has problems"}
		for _, pr := range problems {
			e.Problems = append(e.Problems, pr.String())
		}
		return nil, e
	}
	return p, nil
}

// examplesOf reads what the request names: the draft of an object, or the version of an agent that works now.
// ok is false when the answer is written.
func (s *Server) examplesOf(w http.ResponseWriter, r *http.Request) (x run.ExamplesOf, p *pkg.Package, ok bool) {
	var err error
	if name := chi.URLParam(r, "name"); name != "" {
		if !s.ownAgent(w, r, name) {
			return x, nil, false
		}
		x, err = s.Engine.AgentExamples(r.Context(), name)
	} else {
		x, err = s.Engine.DraftExamples(r.Context(), chi.URLParam(r, "id"))
	}
	if err == nil {
		p, err = loadExamples(x)
	}
	switch {
	case err == nil:
		return x, p, true
	case errors.Is(err, run.ErrNoFiles):
		writeErrCode(w, http.StatusConflict, "no_files", err.Error())
	case errors.Is(err, run.ErrNoPublish):
		writeErrCode(w, http.StatusConflict, "no_package", err.Error())
	case errors.Is(err, run.ErrNoVersion):
		writeNotFound(w)
	default:
		s.objectErr(w, err)
	}
	return x, nil, false
}

// listExamples: GET /v1/agents/{name}/examples, GET /v1/objects/{id}/draft/examples – the cases with the last
// result of each, the results for the one who may try them.
func (s *Server) listExamples(w http.ResponseWriter, r *http.Request) {
	x, p, ok := s.examplesOf(w, r)
	if !ok {
		return
	}
	account := who(r.Context()).Account
	out := examples{CanTry: account != uuid.Nil && account == x.Owner, Items: []example{}}
	var last map[[2]string]run.Trial
	if out.CanTry {
		var err error
		if last, err = s.Engine.LastTrials(r.Context(), x); err != nil {
			s.objectErr(w, err)
			return
		}
	}
	for _, ref := range p.Agent.Spec.Scenarios {
		sc := p.Scenarios[ref.Name]
		conn := connectionFor(p, ref.Name)
		if sc == nil || conn == "" {
			continue
		}
		for _, c := range sc.Cases {
			ex := example{Scenario: ref.Name, Title: sc.Metadata.Description, Connection: conn, Case: c.ID, Expects: []expectation{}}
			ex.Input, ex.Unfit = inputOf(sc, c)
			var res *run.EvalResult
			if t, ok := last[[2]string{ref.Name, c.ID}]; ok {
				ex.Last = &exampleLast{Trial: t, Stale: t.Digest != "" && t.Digest != x.Digest}
				if t.State == run.TrialDone && t.Result != nil && t.Result.Problem == "" {
					res = t.Result
					if res.Action {
						ex.Last.Tool = sc.Spec.Action
					}
				}
			}
			ex.Expects = expects(c, res)
			out.Items = append(out.Items, ex)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// expects is what the case wants, answered for the result where code can answer.
func expects(c pkg.Case, res *run.EvalResult) []expectation {
	out := []expectation{}
	var got run.EvalResult
	if res != nil {
		got = *res
	}
	for _, ch := range c.Assert(got.Output, got.Action, got.Outcome) {
		e := expectation{Check: ch.Check}
		if res != nil {
			e.Pass, e.Detail = &ch.Pass, ch.Detail
		}
		out = append(out, e)
	}
	for _, j := range c.JudgeCriteria() {
		out = append(out, expectation{Check: j})
	}
	return out
}

// tryExample: POST /v1/agents/{name}/trials, POST /v1/objects/{id}/draft/trials {"scenario", "case"} → 202 {"id"}; for a
// draft also {"scenario", "text" | "input"} and {"real": true} → 202 {"ids", "held"} (tryInput).
// Only the one whose accesses it reads with: 403 not_owner. A trial of the case under way is that trial.
func (s *Server) tryExample(w http.ResponseWriter, r *http.Request) {
	var req tryRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Case == "" && (req.Real || req.Text != "" || len(req.Input) > 0) {
		s.tryInput(w, r, req)
		return
	}
	x, p, ok := s.examplesOf(w, r)
	if !ok {
		return
	}
	account := who(r.Context()).Account
	if account == uuid.Nil || account != x.Owner {
		writeErrCode(w, http.StatusForbidden, "not_owner", run.ErrTrialNotOwner.Error())
		return
	}
	sc, conn := p.Scenarios[req.Scenario], connectionFor(p, req.Scenario)
	i := -1
	if sc != nil && conn != "" {
		i = slices.IndexFunc(sc.Cases, func(c pkg.Case) bool { return c.ID == req.Case })
	}
	if i < 0 {
		writeNotFound(w)
		return
	}
	input, unfit := inputOf(sc, sc.Cases[i])
	if unfit != "" {
		writeErrCode(w, http.StatusUnprocessableEntity, "unfit", "this case runs in agentctl eval only")
		return
	}
	id, err := s.Engine.TryCase(r.Context(), run.TrialRequest{Object: x.Object, Version: x.Version, Connection: conn, Scenario: req.Scenario,
		Case: req.Case, Input: input, By: account})
	if errors.Is(err, run.ErrTrialNotOwner) { // handed over meanwhile
		writeErrCode(w, http.StatusForbidden, "not_owner", err.Error())
		return
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	// a trial spends the model: who tried what goes to the audit
	name := p.Agent.Metadata.Name
	if err := s.agents().Audit(r.Context(), actor(r.Context()), audit.EvalRun, name,
		map[string]any{"trial": id, "scenario": req.Scenario, "case": req.Case, "draft": x.Object != uuid.Nil}); err != nil {
		s.Log.Error("audit of a trial", "agent", name, "err", err)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id})
}

// getTrial: GET /v1/trials/{id} – for the one whose accesses it read with; to everyone else it is not there.
func (s *Server) getTrial(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	t, err := s.Engine.TrialOf(r.Context(), id, who(r.Context()).Account)
	if errors.Is(err, run.ErrNoTrial) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}
