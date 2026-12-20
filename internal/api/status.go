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
	out := map[string]any{"version": version, "drivers": drivers, "retention_days": s.RetentionDays,
		"scripts": map[string]any{"listen": false}}
	if s.Scripts != nil {
		if st, err := s.Scripts.Status(r.Context()); err == nil {
			out["scripts"] = st
		} else {
			s.Log.Warn("status of scripts", "err", err)
		}
	}
	// the subscribers of action events and how far behind they are (spec 021): the platform's only
	if s.platform(r.Context()) && s.Engine != nil {
		lags, err := s.Engine.SubscriberLags(r.Context())
		if err != nil {
			s.Log.Warn("lags of subscribers", "err", err)
		} else if len(lags) > 0 || s.Points.Subscribed() {
			out["subscribers"] = lags
		}
	}
	writeJSON(w, http.StatusOK, out)
}
