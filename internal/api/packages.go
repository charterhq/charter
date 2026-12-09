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
)

// publish takes a package as tar.gz, checks it like agentctl validate and stores the version.
// Re-publishing the same version with the same content is a no-op; with other content it is refused.
//
//	POST /v1/packages?git_sha=<sha>   body: tar.gz of the package directory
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
	l, problems, err := publish.FromFS(fsys, s.formatNames())
	if problems != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "package has problems", "problems": problems})
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	p, stored, src := l.Package, l.Stored, l.Source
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
	skills := pkg.SkillInfos(p.SkillFiles)
	if skills == nil {
		skills = []run.SkillInfo{}
	}
	out := map[string]any{"agent": m.Name, "version": m.Version, "version_id": id, "skills": skills}
	warnings := append(pkg.Problems{}, p.Warnings...)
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
