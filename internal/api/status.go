package api

import (
	"context"
	"net/http"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/tenant"
)

// Tenancy is how organizations are kept apart in the database (spec 022, FR-013): RLS is "on" when the
// role of the core is held by the policies, "bypassed" when it passes them by (a superuser or
// BYPASSRLS: one role, an installation of one organization works as before). Reason says why
// bypassed, or "owner" when the role owns the tables: the policies hold it, but it can lift them.
type Tenancy struct {
	RLS           string `json:"rls"`
	Reason        string `json:"reason"`
	Organizations int    `json:"organizations"`
}

// tenancy reads the role of the core and the number of organizations, over every organization; nil
// without a database.
func (s *Server) tenancy(ctx context.Context) (*Tenancy, error) {
	if s.Pool == nil {
		return nil, nil
	}
	var super, bypass, owner bool
	t := &Tenancy{RLS: "on"}
	err := s.Pool.QueryRow(tenant.System(ctx, tenant.Installation), `
		SELECT r.rolsuper, r.rolbypassrls, pg_has_role(current_user, c.relowner, 'USAGE'), (SELECT count(*) FROM organizations)
		FROM pg_roles r, pg_class c WHERE r.rolname = current_user AND c.oid = 'runs'::regclass`).Scan(&super, &bypass, &owner, &t.Organizations)
	switch {
	case super:
		t.RLS, t.Reason = "bypassed", "superuser"
	case bypass:
		t.RLS, t.Reason = "bypassed", "bypassrls"
	case owner:
		t.Reason = "owner"
	}
	return t, err
}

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
	if s.Pool != nil {
		if cores, err := replica.List(r.Context(), s.Pool); err == nil {
			out["cores"] = cores
		} else {
			s.Log.Warn("cores of the installation", "err", err)
		}
	}
	if t, err := s.tenancy(r.Context()); err != nil {
		s.Log.Warn("tenancy", "err", err)
	} else if t != nil {
		out["tenancy"] = t
	}
	if s.platform(r.Context()) && s.Engine != nil {
		if p := s.Engine.Places(); p != nil {
			out["chat_places"] = p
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
