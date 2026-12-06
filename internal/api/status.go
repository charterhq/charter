package api

import (
	"net/http"

	"github.com/charterhq/charter/internal/driver"
)

// status: GET /v1/status → what the installation runs with: which drivers are on, what settings the
// missing ones need, where the journal lives. For the platform and systems only: the settings are
// the platform's business.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	if who(r.Context()).Kind != KindSystem && !s.platform(r.Context()) {
		writeErrCode(w, http.StatusForbidden, "forbidden", "the status of the installation is for the platform")
		return
	}
	version := s.Version
	if version == "" {
		version = "dev"
	}
	var drivers driver.Status
	if s.Status != nil {
		drivers = s.Status() // the tools port turns on with the registry, without a restart
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "drivers": drivers, "retention_days": s.RetentionDays})
}
