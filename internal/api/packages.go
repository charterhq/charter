package api

import (
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/skills"
)

// publish takes a package as tar.gz, checks it like agentctl validate and stores the version.
// Re-publishing the same version with the same content is a no-op; with other content it is refused.
// An account publishes its own agents and new names; the platform any agent, and a new name for the
// owner it names. Someone else's name is refused before skills are fetched.
//
//	POST /v1/packages?git_sha=<sha>&owner=<account id>   body: tar.gz of the package directory
//	POST /v1/packages?dry_run=true                       checks it and fetches its skills, stores nothing
func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who, sc := caller(ctx), s.scope(ctx)
	if !sc.Admin() && sc.Account() == uuid.Nil {
		writeErrCode(w, http.StatusForbidden, "forbidden", "a service token does not publish packages")
		return
	}
	fsys, err := pkg.Unpack(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	head, problems := pkg.Load(fsys)
	if problems != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "package has problems", "problems": problems})
		return
	}
	m := head.Agent.Metadata
	owner, ok := s.packageOwner(w, r, sc)
	if !ok {
		return
	}
	name, err := s.agents().CheckName(ctx, sc, m.Name, owner, s.ToolKeys)
	if writeNameErr(w, err) {
		return
	}
	if err != nil {
		s.Log.Error("publish", "agent", m.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !name.Exists && owner == uuid.Nil {
		writeErrCode(w, http.StatusUnprocessableEntity, "owner_required", "a new agent needs an owner: ?owner=<account id>")
		return
	}
	if name.Exists {
		owner = name.Owner
	}
	dry := r.URL.Query().Get("dry_run") == "true"
	fetch := publish.FetchKeep
	if dry {
		fetch = publish.FetchDry
	}
	var sk publish.Skills
	if s.Skills != nil {
		res := *s.Skills
		res.By = who
		sk = res.For(owner)
	}
	l, problems, err := publish.FromFS(ctx, fsys, s.formatNames(), sk, fetch)
	if problems != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "package has problems", "problems": problems})
		return
	}
	var se *skills.Error
	if errors.As(err, &se) {
		out := map[string]any{"error": se.Msg, "code": se.Code}
		for k, v := range se.Extra {
			out[k] = v
		}
		writeJSON(w, se.Status(), out)
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	p, stored, src := l.Package, l.Stored, l.Source
	if err := publish.CheckFunctions(stored, s.ScriptRules, false); err != nil {
		var pe *run.PublishError
		if errors.As(err, &pe) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": pe.Msg, "code": pe.Code, "problems": pe.Problems})
			return
		}
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Settings.CheckActions(ctx, stored, m.Name); err != nil {
		var pe *run.PublishError
		if errors.As(err, &pe) {
			code := http.StatusUnprocessableEntity
			if pe.Code == "core_too_old" {
				code = http.StatusConflict
			}
			writeErrCode(w, code, pe.Code, pe.Msg)
			return
		}
		s.Log.Error("publish", "agent", m.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// from git people wrote the scripts: an access not entered yet is a warning, not a refusal
	accessWarnings, _ := publish.CheckIntegrations(stored, access.AgentOf(ctx, m.Name), owner, s.installation(ctx).Registry, false)
	if dry {
		conns, err := s.agents().PublishedStates(ctx, m.Name, stored)
		if err != nil {
			s.Log.Error("publish", "agent", m.Name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		out := map[string]any{"agent": m.Name, "version": m.Version, "owner": owner, "new": !name.Exists, "dry_run": true,
			"connections": conns, "skills": skillsOrEmpty(l.Skills), "functions": publish.FunctionSummaries(stored, access.AgentOf(ctx, m.Name), s.installation(ctx)),
			"warnings": append([]string{}, slices.Concat(l.Warnings, problemTexts(p.Warnings), publish.FunctionWarnings(stored, access.AgentOf(ctx, m.Name), s.installation(ctx)), accessWarnings)...)}
		writeJSON(w, http.StatusOK, out)
		return
	}
	sha := r.URL.Query().Get("git_sha")
	if sha == "" {
		sha = "api"
	}
	id, err := s.agents().Publish(ctx, sc, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: owner}, m.Version, sha, src, stored, l.Files, actor(ctx))
	if writeNameErr(w, err) {
		return
	}
	if errors.Is(err, registry.ErrVersionChanged) {
		writeErrCode(w, http.StatusConflict, "version_changed", err.Error())
		return
	}
	if errors.Is(err, registry.ErrSchemaChanged) {
		writeErrCode(w, http.StatusUnprocessableEntity, "schema_changed", err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.Log != nil {
		s.Log.Info("package published", "agent", m.Name, "version", m.Version, "version_id", id, "by", who, "git_sha", sha)
	}
	conns, err := s.agents().ConnectionStates(ctx, m.Name)
	if err != nil {
		s.Log.Error("publish", "agent", m.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// a publication of the platform granted the connections as they declare; of an owner, nothing
	out := map[string]any{"agent": m.Name, "version": m.Version, "version_id": id, "owner": owner, "new": !name.Exists,
		"connections": conns, "skills": skillsOrEmpty(l.Skills), "functions": publish.FunctionSummaries(stored, access.AgentOf(ctx, m.Name), s.installation(ctx))}
	warnings := append(pkg.Problems{}, p.Warnings...)
	for _, msg := range l.Warnings {
		warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: msg})
	}
	if s.Live != nil {
		// what the installation says of the tools of the package: it never stops a publication
		if a, err := integration.DecodeAgent(m.Name, m.Version, stored); err == nil {
			for _, msg := range s.Live.Snapshot().With(p.Systems).PackageWarnings(access.AgentOf(ctx, m.Name), a.Scenarios) {
				warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: msg})
			}
		}
	}
	if kept, err := s.agents().KeptOver(ctx, m.Name, m.Version); err != nil {
		s.Log.Error("publish", "agent", m.Name, "err", err)
	} else if kept != "" {
		warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: "version " + kept + " stays current: it was made in the settings of the agent after " + m.Version})
	}
	for _, msg := range append(publish.FunctionWarnings(stored, access.AgentOf(ctx, m.Name), s.installation(ctx)), accessWarnings...) {
		warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: msg})
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	writeJSON(w, http.StatusOK, out)
}

// packageOwner is the owner a new agent of the caller gets: the account of the caller, or for the
// platform the account it names in ?owner= (uuid.Nil when it names none). Only the platform names one.
func (s *Server) packageOwner(w http.ResponseWriter, r *http.Request, sc access.Scope) (uuid.UUID, bool) {
	ref := r.URL.Query().Get("owner")
	if !sc.Admin() {
		if ref != "" && ref != sc.Account().String() {
			writeErrCode(w, http.StatusForbidden, "forbidden", "only the platform names the owner of a new agent")
			return uuid.Nil, false
		}
		return sc.Account(), true
	}
	if ref == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(ref)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_owner", "owner is an account id")
		return uuid.Nil, false
	}
	known, err := s.accounts().Exists(r.Context(), id)
	if err != nil {
		s.Log.Error("publish", "owner", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return uuid.Nil, false
	}
	if !known {
		writeErrCode(w, http.StatusUnprocessableEntity, "unknown_account", "no account "+ref)
		return uuid.Nil, false
	}
	return id, true
}

// writeNameErr answers a refusal of registry.CheckName: someone else's name or a name the registry
// of integrations gives access to.
func writeNameErr(w http.ResponseWriter, err error) bool {
	if writeDenied(w, err) {
		return true
	}
	switch {
	case errors.Is(err, registry.ErrNameTaken):
		writeErrCode(w, http.StatusConflict, "name_taken", err.Error())
	case errors.Is(err, registry.ErrToolKey):
		writeErrCode(w, http.StatusConflict, "tool_key", err.Error())
	default:
		return false
	}
	return true
}

// formatNames are the webhook formats of the installation besides raw.
func (s *Server) formatNames() map[string]bool {
	out := map[string]bool{}
	for name := range s.Formats {
		out[name] = true
	}
	return out
}

func skillsOrEmpty(s []run.SkillInfo) []run.SkillInfo {
	if s == nil {
		return []run.SkillInfo{}
	}
	return s
}

func problemTexts(ps pkg.Problems) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

// forgetSkill removes a snapshot of a skill: the next publication fetches it again. The platform only.
//
//	DELETE /v1/skills/snapshots?source=&path=&version=
func (s *Server) forgetSkill(w http.ResponseWriter, r *http.Request) {
	if !s.platform(r.Context()) {
		writeErr(w, http.StatusForbidden, "only the platform team forgets snapshots of skills")
		return
	}
	q := r.URL.Query()
	src, p, v := q.Get("source"), q.Get("path"), q.Get("version")
	if src == "" || p == "" || v == "" {
		writeErr(w, http.StatusBadRequest, "source, path and version are required")
		return
	}
	ok, err := skills.Forget(r.Context(), s.Pool, src, p, v, actor(r.Context()))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "no snapshot of "+src+"/"+p+" at "+v)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forgotten": true})
}
