package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/skills"
)

// publish takes a package as tar.gz, checks it like agentctl validate and stores the version.
// Re-publishing the same version with the same content is a no-op; with other content it is refused.
//
//	POST /v1/packages?git_sha=<sha>   body: tar.gz of the package directory
//	POST /v1/packages?dry_run=true    checks it and fetches its skills, stores nothing
func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	who := caller(r.Context())
	if !s.Publishers[who] {
		writeErr(w, http.StatusForbidden, "caller "+who+" may not publish packages")
		return
	}
	fsys, err := pkg.Unpack(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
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
		sk = &res
	}
	l, problems, err := publish.FromFS(r.Context(), fsys, s.formatNames(), sk, fetch)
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
	if dry {
		m := p.Agent.Metadata
		out := map[string]any{"agent": m.Name, "version": m.Version, "dry_run": true, "skills": skillsOrEmpty(l.Skills),
			"warnings": append(append([]string{}, l.Warnings...), problemTexts(p.Warnings)...)}
		writeJSON(w, http.StatusOK, out)
		return
	}
	sha := r.URL.Query().Get("git_sha")
	if sha == "" {
		sha = "api"
	}
	m := p.Agent.Metadata
	id, err := registry.ApplySource(r.Context(), s.Pool, registry.Agent{Name: m.Name, Team: m.Team, Owner: m.Owner}, m.Version, sha, src, stored)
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
	out := map[string]any{"agent": m.Name, "version": m.Version, "version_id": id, "skills": skillsOrEmpty(l.Skills)}
	warnings := append(pkg.Problems{}, p.Warnings...)
	for _, msg := range l.Warnings {
		warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: msg})
	}
	if s.Live != nil {
		// what the installation says of the tools of the package: it never stops a publication
		if a, err := integration.DecodeAgent(m.Name, m.Version, stored); err == nil {
			for _, msg := range s.Live.Snapshot().PackageWarnings(m.Name, a.Scenarios) {
				warnings = append(warnings, pkg.Problem{File: "agent.yml", Msg: msg})
			}
		}
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	writeJSON(w, http.StatusOK, out)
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
	who := caller(r.Context())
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
	ok, err := skills.Forget(r.Context(), s.Pool, src, p, v, who)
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
