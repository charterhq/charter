package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// agents is the store of agents.
func (s *Server) agents() *registry.Store { return &registry.Store{Pool: s.Pool, Points: s.Points} }

// agentDoc is an agent as the section "Agents" reads it (spec 012, contracts/api.md): who it is and how
// its connections run (registry.Row), its state and mode, and what goes on in it. Without the journal
// the activity is null and the state unknown (stopped is still known by the switches).
type agentDoc struct {
	registry.Row
	State        string            `json:"state"`
	Mode         string            `json:"mode"`
	Now          *agentNow         `json:"now"`
	Day          *journal.Day      `json:"day"`
	Open         *journal.Open     `json:"open"`
	LastRunAt    *time.Time        `json:"last_run_at"`
	LastFinished *journal.Finished `json:"last_finished"`
}

// agentNow is the scenario with the most runs going on (by name on a tie), its label from the package
// and how many runs of the agent go on in all.
type agentNow struct {
	Scenario string `json:"scenario"`
	Label    string `json:"label"`
	Running  int    `json:"running"`
}

// agentDocs adds to the agents their activity, state and mode: the queries of the activity and of the
// packages are the same for one agent or many.
func (s *Server) agentDocs(ctx context.Context, sc access.Scope, rows []registry.Row) ([]agentDoc, map[string]*journal.AgentActivity, map[string]run.Package, error) {
	names := make([]string, len(rows))
	for i, a := range rows {
		names[i] = a.Name
	}
	var acts map[string]*journal.AgentActivity
	if s.Journal != nil {
		var err error
		acts, err = s.Journal.For(sc).Activity(ctx, names)
		if errors.Is(err, journal.ErrUnavailable) {
			acts = nil
		} else if err != nil {
			return nil, nil, nil, err
		}
	}
	pkgs, err := s.agents().LatestPackages(ctx, sc, names)
	if err != nil {
		return nil, nil, nil, err
	}
	docs := make([]agentDoc, len(rows))
	for i, a := range rows {
		d := agentDoc{Row: a, Mode: run.AgentMode(a.Connections)}
		act := acts[a.Name]
		d.State = registry.AgentState(a.SwitchStates(), a.ConnectionNames(), act)
		if act != nil {
			d.Day, d.Open, d.LastRunAt, d.LastFinished = &act.Day, &act.Open, act.LastRunAt, act.LastFinished
			d.Now = nowOf(act, pkgs[a.Name])
		}
		docs[i] = d
	}
	return docs, acts, pkgs, nil
}

// nowOf is what an agent does now: its scenario with the most runs going on; nil when none goes on.
func nowOf(a *journal.AgentActivity, p run.Package) *agentNow {
	if a.Open.Running == 0 {
		return nil
	}
	best, most := "", 0
	for name, sa := range a.Scenarios {
		if sa.Running > most || sa.Running == most && sa.Running > 0 && name < best {
			best, most = name, sa.Running
		}
	}
	return &agentNow{Scenario: best, Label: p.ScenarioLabel(best), Running: a.Open.Running}
}

// listAgents: GET /v1/agents?owner= – the agents the caller sees with their state and activity; owner
// (an account id) narrows them, for the platform only.
func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	sc := s.scope(r.Context())
	var owner *uuid.UUID
	if v := r.URL.Query().Get("owner"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil || !sc.Platform() {
			writeErrCode(w, http.StatusBadRequest, "bad_filter", "unknown filter: owner")
			return
		}
		owner = &id
	}
	asOf := time.Now().UTC()
	rows, err := s.agents().List(r.Context(), sc, owner)
	if err != nil {
		s.Log.Error("list agents", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	docs, _, _, err := s.agentDocs(r.Context(), sc, rows)
	if err != nil {
		s.Log.Error("list agents", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": docs, "as_of": asOf})
}

// agentPage is one agent as its page reads it: the row of the list and the live counters of its nodes.
type agentPage struct {
	agentDoc
	Nodes *agentNodes `json:"nodes"`
}

// agentNodes are the live counters of the nodes of an agent (contracts/api.md): objects by stage, and
// by scenario what goes on, the day, the last run and the run that goes on now.
type agentNodes struct {
	Stages    []registry.StageCount `json:"stages"`
	Scenarios []nodeScenario        `json:"scenarios"`
}

type nodeScenario struct {
	Scenario  string           `json:"scenario"`
	Running   int              `json:"running"`
	Stuck     int              `json:"stuck"`
	Waiting   int              `json:"waiting"`
	DayRuns   int              `json:"day_runs"`
	DayFailed int              `json:"day_failed"`
	LastRunAt *time.Time       `json:"last_run_at"`
	Live      *journal.LiveRun `json:"live"`
}

// getAgent: GET /v1/agents/{name} – one agent as in the list, with the live counters of its nodes;
// someone else's is not found. Without the journal the scenarios of the nodes are empty.
func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	sc := s.scope(r.Context())
	name := chi.URLParam(r, "name")
	row, err := s.agents().Get(r.Context(), sc, name)
	if errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
		return
	}
	if err == nil {
		var docs []agentDoc
		var acts map[string]*journal.AgentActivity
		var pkgs map[string]run.Package
		if docs, acts, pkgs, err = s.agentDocs(r.Context(), sc, []registry.Row{row}); err == nil {
			var nodes *agentNodes
			if nodes, err = s.agentNodes(r.Context(), sc, name, acts[name], pkgs[name]); err == nil {
				writeJSON(w, http.StatusOK, agentPage{agentDoc: docs[0], Nodes: nodes})
				return
			}
		}
	}
	s.Log.Error("get agent", "agent", name, "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// agentNodes are the counters of the nodes of agent name: the scenarios of its latest version (latest,
// read once with the agent) and any other that has runs going on or in 24 hours.
func (s *Server) agentNodes(ctx context.Context, sc access.Scope, name string, act *journal.AgentActivity, latest run.Package) (*agentNodes, error) {
	stages, err := s.agents().ObjectStages(ctx, sc, name)
	if err != nil {
		return nil, err
	}
	nodes := &agentNodes{Stages: stages, Scenarios: []nodeScenario{}}
	if act == nil || s.Journal == nil {
		return nodes, nil
	}
	var names []string
	seenName := map[string]bool{}
	for scn := range latest.Scenarios {
		names, seenName[scn] = append(names, scn), true
	}
	for scn := range act.Scenarios {
		if !seenName[scn] {
			names, seenName[scn] = append(names, scn), true
		}
	}
	sort.Strings(names)
	live, last, err := s.Journal.For(sc).Live(ctx, name, names)
	if errors.Is(err, journal.ErrUnavailable) {
		return nodes, nil
	}
	if err != nil {
		return nil, err
	}
	for _, scn := range names {
		n := nodeScenario{Scenario: scn, LastRunAt: last[scn], Live: live[scn]}
		if a := act.Scenarios[scn]; a != nil {
			n.Running, n.Stuck, n.Waiting, n.DayRuns, n.DayFailed = a.Running, a.Stuck, a.Waiting, a.DayRuns, a.DayFailed
		}
		nodes.Scenarios = append(nodes.Scenarios, n)
	}
	return nodes, nil
}

// getTopology: GET /v1/agents/{name}/topology – the topology of the latest version (contracts/api.md);
// the client asks again when the digest of the agent changes.
func (s *Server) getTopology(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	raw, version, digest, err := s.agents().Latest(r.Context(), s.scope(r.Context()), name)
	if errors.Is(err, registry.ErrNotFound) {
		writeNotFound(w)
		return
	}
	var stored pkg.Stored
	if err == nil {
		err = json.Unmarshal(raw, &stored)
	}
	if err != nil {
		s.Log.Error("topology", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, pkg.Topology(stored, name, version, digest))
}

// setSwitch: POST /v1/agents/{name}/pause|stop|resume {connection, reason} – the owner holds as
// *_owner, the platform as *_platform; what the platform holds only the platform changes. A pause lets
// begun runs and open waits finish; a stop closes the waits and cuts the runs asking the model.
func (s *Server) setSwitch(hold registry.Hold) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Connection string `json:"connection"`
			Reason     string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
		reason := strings.TrimSpace(req.Reason)
		if n := utf8.RuneCountInString(reason); n == 0 || n > 500 {
			writeErr(w, http.StatusBadRequest, "reason is required, up to 500 characters")
			return
		}
		name := chi.URLParam(r, "name")
		err := s.agents().Switch(r.Context(), s.scope(r.Context()), name, req.Connection, hold, actor(r.Context()), reason)
		switch {
		case errors.Is(err, registry.ErrNotFound):
			writeNotFound(w)
			return
		case errors.Is(err, registry.ErrOffPlatform):
			writeErrCode(w, http.StatusConflict, "off_platform", err.Error())
			return
		case errors.Is(err, registry.ErrStopped):
			writeErrCode(w, http.StatusConflict, "stopped", err.Error())
			return
		case err != nil:
			s.Log.Error("switch", "agent", name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		state := map[registry.Hold]string{registry.HoldOn: "on", registry.HoldPaused: "paused", registry.HoldOff: "stopped"}[hold]
		resp := map[string]any{"agent": name, "connection": req.Connection, "state": state}
		if hold == registry.HoldOff {
			// the stop also closes what waits for approval and cuts what asks the model; a repeat is safe
			n, err := s.Engine.CancelWaits(r.Context(), name, req.Connection, caller(r.Context()))
			if err != nil {
				s.Log.Error("cancel waits", "agent", name, "err", err)
				writeErr(w, http.StatusInternalServerError, "stopped, but open approvals were not closed: "+err.Error())
				return
			}
			resp["cancelled_waits"] = n
			c, err := s.Engine.CancelRunning(r.Context(), name, req.Connection, actor(r.Context()), reason)
			if err != nil {
				s.Log.Error("cancel runs", "agent", name, "err", err)
				writeErr(w, http.StatusInternalServerError, "stopped, but running runs were not cut: "+err.Error())
				return
			}
			resp["cancelled_runs"] = c
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// transferAgent: POST /v1/agents/{name}/transfer {account} – hands an agent to another account. The platform only.
func (s *Server) transferAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	to, err := uuid.Parse(req.Account)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", "account must be an account id")
		return
	}
	name := chi.URLParam(r, "name")
	err = s.agents().Transfer(r.Context(), name, to, actor(r.Context()))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"agent": name, "owner": to})
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case errors.Is(err, registry.ErrNoAccount):
		writeErrCode(w, http.StatusUnprocessableEntity, "unknown_account", err.Error())
	default:
		s.Log.Error("transfer agent", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// listRuns: GET /v1/runs?agent=&status=&limit= – the latest runs the caller sees.
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	out, err := s.Engine.Runs(r.Context(), s.scope(r.Context()), q.Get("agent"), q.Get("status"), limit)
	if err != nil {
		s.Log.Error("list runs", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// getRun: GET /v1/runs/{id} – a run with its usage, stages and waits; someone else's is not found.
func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	doc, err := s.Engine.RunDoc(r.Context(), s.scope(r.Context()), id)
	if errors.Is(err, run.ErrRunNotFound) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.Log.Error("get run", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(doc)
}

// setLive: PUT /v1/agents/{name}/connections/{c}/live {version, mode, reply_redirect} – the platform
// grants a connection on the version that waits; DELETE takes the grant away and closes the open
// waits of the connection.
func (s *Server) setLive(grant bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, conn := chi.URLParam(r, "name"), chi.URLParam(r, "c")
		if !grant {
			n, err := s.Engine.RevokeConnection(r.Context(), name, conn, actor(r.Context()))
			switch {
			case errors.Is(err, run.ErrNoGrant):
				writeNotFound(w)
			case err != nil:
				s.Log.Error("revoke", "agent", name, "connection", conn, "err", err)
				writeErr(w, http.StatusInternalServerError, "internal error")
			default:
				writeJSON(w, http.StatusOK, map[string]any{"agent": name, "connection": conn, "cancelled_waits": n})
			}
			return
		}
		var req run.GrantRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || req.Version == "" {
			writeErr(w, http.StatusBadRequest, "body is {version, mode, reply_redirect}")
			return
		}
		cv, err := s.Engine.GrantConnection(r.Context(), name, conn, req, actor(r.Context()))
		switch {
		case errors.Is(err, run.ErrNoVersion), errors.Is(err, run.ErrNoConnection):
			writeNotFound(w)
		case errors.Is(err, run.ErrVersionMismatch):
			writeErrCode(w, http.StatusConflict, "version_mismatch", err.Error())
		case errors.Is(err, run.ErrBadGrant):
			writeErr(w, http.StatusBadRequest, err.Error())
		case err != nil:
			s.Log.Error("grant", "agent", name, "connection", conn, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
		default:
			pending := cv.Pending
			if pending == nil {
				pending = []string{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"agent": name, "connection": conn, "effective": cv.Mode, "pending": pending,
				"mode": req.Mode, "reply_redirect": req.ReplyRedirect})
		}
	}
}

// installation is what a summary of package scripts reads here: the registry of integrations and the
// runners connected now (unknown without a runner listener on this replica).
func (s *Server) installation(ctx context.Context) publish.Installation {
	var in publish.Installation
	if s.Live != nil {
		in.Registry = s.Live.Snapshot()
	}
	if s.Scripts != nil {
		if st, err := s.Scripts.Status(ctx); err == nil {
			in.Runners = st.RuntimesByPool()
		}
	}
	return in
}

// listWaits: GET /v1/waits?agent=&after= – the open approvals the caller may answer, the oldest first
// (spec 012, FR-020, FR-021); agent narrows them to one agent, a name not seen gives none. A page holds
// run.WaitsLimit of them; next, when there are more, is the after of the next page; total is how many
// there are from after on (all of them on the first page).
func (s *Server) listWaits(w http.ResponseWriter, r *http.Request) {
	sc := s.scope(r.Context())
	var after *uuid.UUID
	if a := r.URL.Query().Get("after"); a != "" {
		id, err := uuid.Parse(a)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_after", "after is the id of a wait")
			return
		}
		after = &id
	}
	rows, total, err := s.Engine.OpenWaits(r.Context(), run.Caller{Platform: sc.Platform(), Account: sc.Account(), Name: caller(r.Context()), Org: sc.Org()},
		r.URL.Query().Get("agent"), after)
	if err != nil {
		s.Log.Error("list waits", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := map[string]any{"waits": rows, "total": total}
	if len(rows) < total {
		out["next"] = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

// getFlow: GET /v1/agents/{name}/flow?period=24h|7d|30d – the life of the object of the agent over the
// period (7d by default): how far objects get, stand and go back, how often each transition moves them.
func (s *Server) getFlow(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	period := r.URL.Query().Get("period")
	if period == "" {
		period = "7d"
	}
	if _, ok := run.FlowPeriods[period]; !ok {
		writeErrCode(w, http.StatusBadRequest, "invalid_period", "period is 24h, 7d or 30d")
		return
	}
	doc, err := s.agents().Flow(r.Context(), s.scope(r.Context()), name, period)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case errors.Is(err, registry.ErrNoObject):
		writeErrCode(w, http.StatusConflict, "not_enabled", err.Error())
	case err != nil:
		s.Log.Error("flow", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, doc)
	}
}

// patchAgent: PATCH /v1/agents/{name} {"alias"?, "color"?} – the settings of the agent in this
// installation (spec 012, FR-040); a field not given stays, null or "" clears it. The owner and the
// platform. The answer is the agent as GET /v1/agents/{name} gives it.
func (s *Server) patchAgent(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "the body is a JSON object")
		return
	}
	field := func(k string) (registry.Optional, bool) {
		raw, ok := body[k]
		if !ok {
			return registry.Optional{}, true
		}
		if string(raw) == "null" {
			return registry.Optional{Set: true}, true
		}
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return registry.Optional{}, false
		}
		return registry.Optional{Set: true, Value: v}, true
	}
	alias, okA := field("alias")
	color, okC := field("color")
	if !okA {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_alias", registry.ErrInvalidAlias.Error())
		return
	}
	if !okC {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_color", registry.ErrInvalidColor.Error())
		return
	}
	name := chi.URLParam(r, "name")
	// visible_to: the platform shares an agent of the default organization with every organization of
	// the installation, or takes it back (spec 022)
	if raw, ok := body["visible_to"]; ok {
		var to string
		if json.Unmarshal(raw, &to) != nil || to != "org" && to != "installation" {
			writeErrCode(w, http.StatusUnprocessableEntity, "invalid_visible_to", `visible_to is "org" or "installation"`)
			return
		}
		if !s.platform(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "forbidden", "for the platform team")
			return
		}
		switch err := s.agents().SetShared(r.Context(), name, to == "installation", actor(r.Context())); {
		case errors.Is(err, registry.ErrNotFound):
			writeNotFound(w)
			return
		case errors.Is(err, registry.ErrNameTaken):
			writeErrCode(w, http.StatusConflict, "name_taken", "an agent of another organization has the name")
			return
		case errors.Is(err, registry.ErrShareDefault):
			writeErrCode(w, http.StatusConflict, "share_default", err.Error())
			return
		case err != nil:
			s.Log.Error("agent visibility", "agent", name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	err := s.agents().Settings(r.Context(), s.scope(r.Context()), name, alias, color, actor(r.Context()))
	switch {
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case errors.Is(err, registry.ErrInvalidAlias):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_alias", err.Error())
	case errors.Is(err, registry.ErrInvalidColor):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_color", err.Error())
	case errors.Is(err, registry.ErrAliasTaken):
		writeErrCode(w, http.StatusConflict, "alias_taken", err.Error())
	case err != nil:
		s.Log.Error("agent settings", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		s.getAgent(w, r)
	}
}

// getVersions: GET /v1/agents/{name}/versions – the versions of the agent, the newest first, with what
// each changed against the one before it with files (spec 012, FR-071). The owner and the platform.
func (s *Server) getVersions(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	rows, total, err := s.agents().Versions(r.Context(), s.scope(r.Context()), name)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case err != nil:
		s.Log.Error("versions", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"versions": rows, "total": total})
	}
}

// getVersionFiles: GET /v1/agents/{name}/versions/{version}/files[?path=] – the files of a version
// without their content, or one file with it (spec 012, FR-070, FR-072).
func (s *Server) getVersionFiles(w http.ResponseWriter, r *http.Request) {
	name, version, path := chi.URLParam(r, "name"), chi.URLParam(r, "version"), r.URL.Query().Get("path")
	sc := s.scope(r.Context())
	var out any
	var err error
	if path == "" {
		var files []registry.FileRow
		files, err = s.agents().Files(r.Context(), sc, name, version)
		out = map[string]any{"version": version, "files": files}
	} else {
		var f registry.FileRow
		f, err = s.agents().File(r.Context(), sc, name, version, path)
		out = map[string]any{"version": version, "path": f.Path, "size": f.Size, "sha256": f.SHA256, "content": f.Content, "truncated": f.Truncated}
	}
	switch {
	case errors.Is(err, registry.ErrNotFound):
		writeNotFound(w)
	case err != nil:
		s.Log.Error("version files", "agent", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, out)
	}
}
