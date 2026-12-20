package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/entitlement"
)

// orgOf is the organization a caller acts in: its own, or the one of the installation for a caller
// that has none (a service token).
func orgOf(ctx context.Context) uuid.UUID {
	if org := who(ctx).Org; org != uuid.Nil {
		return org
	}
	return access.DefaultOrg
}

// orgInfo is the organization of the caller as GET /v1/organization shows it.
func (s *Server) orgInfo(ctx context.Context, org uuid.UUID) (map[string]any, error) {
	out := map[string]any{"id": nil, "name": "", "state": entitlement.Active, "effective_state": entitlement.Active,
		"state_source": nil, "reason": nil, "state_by": nil, "state_at": nil}
	if org == uuid.Nil {
		return out, nil
	}
	name, err := s.accounts().OrgName(ctx, org)
	if err != nil {
		return nil, err
	}
	st := s.Points.OrgState(ctx, org)
	out["id"], out["name"], out["state"], out["effective_state"] = org, name, st.Admin, st.State
	out["state_source"], out["reason"] = nilIfEmpty(st.Source), nilIfEmpty(st.Reason)
	// one snapshot for both, so who and when come from the same change
	if o := s.Points.Orgs().Get(org); o != nil {
		if o.By != uuid.Nil {
			out["state_by"] = o.By
		}
		if !o.At.IsZero() {
			out["state_at"] = o.At
		}
	}
	return out, nil
}

// organization: GET /v1/organization – the organization of the caller and the state it acts in.
func (s *Server) organization(w http.ResponseWriter, r *http.Request) {
	out, err := s.orgInfo(r.Context(), who(r.Context()).Org)
	if err != nil {
		s.Log.Error("organization", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// putOrgState: PUT /v1/organization/state {state, reason} – the platform pauses (read_only), stops or
// brings back its organization. A stop cuts what asks the model now and closes the open waits.
func (s *Server) putOrgState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State  entitlement.State `json:"state"`
		Reason string            `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case !req.State.Valid():
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_state", "state is active, read_only or stopped")
		return
	case req.State != entitlement.Active && req.Reason == "":
		writeErrCode(w, http.StatusUnprocessableEntity, "reason_required", "a state other than active needs a reason")
		return
	}
	ctx := r.Context()
	org := orgOf(ctx)
	if err := s.overrides().SetState(ctx, org, actor(ctx), req.State, req.Reason); err != nil {
		s.Log.Error("organization state", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if req.State == entitlement.Stopped && s.Engine != nil {
		if _, err := s.Engine.StopOrg(ctx, org, req.Reason); err != nil {
			// the periodic stop of the leader cuts the rest within OrgStopInterval
			s.Log.Warn("organization stopped, runs not cut yet", "err", err)
		}
	}
	s.organization(w, r)
}

// orgActive refuses an action that manages agents in an organization that is read only or stopped:
// 403 entitlement_denied with reason org_state (spec 021). Reading, the overrides and the state itself
// stay open, so the platform can see what happened and bring the organization back.
func (s *Server) orgActive(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if writeDenied(w, s.Points.Managed(r.Context(), orgOf(r.Context()))) {
			return
		}
		next.ServeHTTP(w, r)
	})
}
