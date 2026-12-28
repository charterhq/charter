package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// evalCase runs one case of a package evaluation set through the model part of the run steps.
// The package is not published: it comes in the body like for publish, nothing is recorded.
//
//	POST /v1/eval?scenario=<name>&case=<id>[&connection=<name>]   body: tar.gz of the package directory
//
// With a connection the case runs with that team's parameters and knowledge.
func (s *Server) evalCase(w http.ResponseWriter, r *http.Request) {
	who, sc := caller(r.Context()), s.scope(r.Context())
	// a case spends the model of the installation: a platform token or a token with an owner, never a
	// service token
	if !sc.Admin() && sc.Account() == uuid.Nil {
		writeErr(w, http.StatusForbidden, "a service token does not evaluate packages")
		return
	}
	scenario, caseID := r.URL.Query().Get("scenario"), r.URL.Query().Get("case")
	fsys, err := pkg.Unpack(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	p, problems := pkg.Load(fsys)
	if problems != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "package has problems", "problems": problems})
		return
	}
	src := p.Scenarios[scenario]
	if src == nil {
		writeErr(w, http.StatusNotFound, "no scenario "+scenario)
		return
	}
	var c *pkg.Case
	for i := range src.Cases {
		if src.Cases[i].ID == caseID {
			c = &src.Cases[i]
		}
	}
	if c == nil {
		writeErr(w, http.StatusNotFound, "no case "+caseID+" in scenario "+scenario)
		return
	}
	raw, err := pkg.Compile(p)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var st struct {
		Scenarios   map[string]run.Scenario   `json:"scenarios"`
		Connections map[string]run.Connection `json:"connections"`
		Object      *run.ObjectSpec           `json:"object"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	scn, agent := st.Scenarios[scenario], p.Agent.Metadata.Name
	// an agent of someone else is not there for the caller: one of the caller's own, or a new name the
	// registry of integrations gives nothing to (it would reach the functions meant for another)
	_, err = s.agents().CheckName(r.Context(), sc, agent, sc.Account(), s.ToolKeys)
	switch {
	case errors.Is(err, registry.ErrNameTaken):
		writeNotFound(w)
		return
	case errors.Is(err, registry.ErrToolKey):
		writeErrCode(w, http.StatusConflict, "tool_key", err.Error())
		return
	case err != nil:
		s.Log.Error("eval", "agent", agent, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	var conn *run.Connection
	if name := r.URL.Query().Get("connection"); name != "" {
		c, ok := st.Connections[name]
		if !ok {
			writeErr(w, http.StatusNotFound, "no connection "+name)
			return
		}
		conn = &c
	}

	s.evals.Add(1) // a core that stops waits for it as for a step
	defer s.evals.Add(-1)
	started := time.Now()
	var objectSchema json.RawMessage
	if st.Object != nil {
		objectSchema = json.RawMessage(st.Object.Schema)
	}
	digest, err := pkg.SourceDigest(fsys)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// a script of a case runs code on a runner: an evaluation has no journal, the audit tells who ran which
	onScript := func(ctx context.Context, f driver.ScriptFunction) {
		if err := s.agents().Audit(ctx, actor(r.Context()), audit.ScriptsEval, agent,
			map[string]any{"function": f.Name, "digest": f.Digest, "package": digest, "scenario": scenario, "case": caseID}); err != nil {
			s.Log.Error("audit of a script in an eval", "agent", agent, "err", err)
		}
	}
	res, err := s.Engine.Evaluate(r.Context(), agent, scn, conn, c.Params, c.Input,
		run.EvalOptions{ObjectSchema: objectSchema, Catalog: c.Catalog, Scope: sc, Version: "eval:" + digest, OnScript: onScript, Trial: c.Trial, Gathered: c.Gathered, Connect: c.Connect, Links: c.Links, Base: c.Base, Files: c.Files})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "model step: "+err.Error())
		return
	}
	out := struct {
		Agent      string            `json:"agent"`
		Version    string            `json:"version"`
		Scenario   string            `json:"scenario"`
		Case       string            `json:"case"`
		Pass       bool              `json:"pass"`
		Checks     []pkg.CheckResult `json:"checks"`
		JudgeUsage *driver.Usage     `json:"judge_usage,omitempty"`
		Seconds    float64           `json:"seconds"`
		run.EvalResult
	}{Agent: agent, Version: p.Agent.Metadata.Version, Scenario: scenario, Case: caseID, EvalResult: res, Checks: []pkg.CheckResult{}}

	judged := c.Input
	if res.Input != nil {
		judged = res.Input
	}
	if res.Unasked {
		out.Checks = c.AssertOutcome(res.Outcome) // there is no answer to check besides
	} else if res.Problem == "" {
		out.Checks = append(c.Assert(res.Output, res.ActionIDs(), res.Outcome), c.AssertChanged(res.Changed)...)
		out.Checks = append(out.Checks, c.AssertCalled(res.Called)...)
		out.Checks = append(out.Checks, c.AssertStarts(res.Starts, res.Offers)...)
		if criteria := c.JudgeCriteria(); len(criteria) > 0 {
			class := s.JudgeClass
			if class == "" {
				class = scn.ModelClass
			}
			verdicts, usage, err := s.Engine.Judge(r.Context(), agent, class, criteria, judged, res.Output)
			out.JudgeUsage = &usage
			if err != nil {
				out.Checks = append(out.Checks, pkg.CheckResult{Check: "judge", Detail: err.Error()})
			}
			for _, v := range verdicts {
				out.Checks = append(out.Checks, pkg.CheckResult{Check: v.Criterion, Pass: v.Pass, Detail: v.Reason})
			}
		}
	}
	out.Pass = res.Problem == ""
	for _, ch := range out.Checks {
		out.Pass = out.Pass && ch.Pass
	}
	out.Seconds = time.Since(started).Seconds()
	// a case spends the model: who ran which and what it cost goes to the audit
	cost := res.Usage.Cost
	if out.JudgeUsage != nil {
		cost += out.JudgeUsage.Cost
	}
	if err := s.agents().Audit(r.Context(), actor(r.Context()), audit.EvalRun, agent,
		map[string]any{"version": out.Version, "scenario": scenario, "case": caseID, "pass": out.Pass, "cost": cost,
			"tokens_in": res.Usage.InputTokens, "tokens_out": res.Usage.OutputTokens}); err != nil {
		s.Log.Error("audit of an eval", "agent", agent, "err", err)
	}
	if s.Log != nil {
		s.Log.Info("eval case", "agent", agent, "version", out.Version, "scenario", scenario, "case", caseID, "pass", out.Pass, "by", who)
	}
	writeJSON(w, http.StatusOK, out)
}
