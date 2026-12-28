package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/account"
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
	if err := s.orgPeople(r, out); err != nil {
		s.Log.Error("organization", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// orgPeople says to a member who administers the organization, whether they are alone in it – then nobody is spoken of as
// somebody else – and whether the caller may let the core go to a private address.
func (s *Server) orgPeople(r *http.Request, out map[string]any) error {
	ctx, org := r.Context(), who(r.Context()).Org
	if org == uuid.Nil {
		return nil
	}
	admins, people, err := s.accounts().Administrators(ctx, org)
	if err != nil {
		return err
	}
	out["administrators"], out["alone"], out["may_allow_private"] = admins, people <= 1, false
	if s.Systems != nil && s.admin(ctx) {
		out["may_allow_private"], err = s.Systems.MayAllowPrivate(ctx, s.platform(ctx))
	}
	return err
}

// putOrgState: PUT /v1/organization/state {state, reason} – an administrator pauses (read_only), stops
// or brings back its organization. A stop cuts what asks the model now and closes the open waits.
func (s *Server) putOrgState(w http.ResponseWriter, r *http.Request) {
	if org, ok := s.setOrgState(w, r, orgOf(r.Context())); ok {
		s.writeOrganization(w, r, org)
	}
}

// setOrgState reads {state, reason} and sets it on org; false after an answer of a refusal.
func (s *Server) setOrgState(w http.ResponseWriter, r *http.Request, org uuid.UUID) (uuid.UUID, bool) {
	var req struct {
		State  entitlement.State `json:"state"`
		Reason string            `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return org, false
	}
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case !req.State.Valid():
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_state", "state is active, read_only or stopped")
		return org, false
	case req.State != entitlement.Active && req.Reason == "":
		writeErrCode(w, http.StatusUnprocessableEntity, "reason_required", "a state other than active needs a reason")
		return org, false
	}
	ctx := r.Context()
	if err := s.overrides().SetState(ctx, org, actor(ctx), req.State, req.Reason); err != nil {
		s.Log.Error("organization state", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return org, false
	}
	if req.State == entitlement.Stopped && s.Engine != nil {
		if _, err := s.Engine.StopOrg(ctx, org, req.Reason); err != nil {
			// the periodic stop of the leader cuts the rest within OrgStopInterval
			s.Log.Warn("organization stopped, runs not cut yet", "err", err)
		}
	}
	return org, true
}

// writeOrganization answers with organization org as GET /v1/organization shows it.
func (s *Server) writeOrganization(w http.ResponseWriter, r *http.Request, org uuid.UUID) {
	out, err := s.orgInfo(r.Context(), org)
	if err != nil {
		s.Log.Error("organization", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, out)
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

// listMembers: GET /v1/organization/members – the members of the organization of the request with
// their roles; its administrators.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	ms, err := s.accounts().Members(r.Context(), orgOf(r.Context()))
	if err != nil {
		s.Log.Error("members", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": ms})
}

// addMember: POST /v1/organization/members {issuer, subject, username, role} – a person becomes a
// member, or a member gets the role. 204 whether the account existed or not: the answer tells nothing
// of the accounts of the installation.
func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	var req struct {
		account.Person
		Role string `json:"role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Role == "" {
		req.Role = account.RoleMember
	}
	req.Person = s.person(req.Person)
	switch err := s.accounts().AddMember(r.Context(), orgOf(r.Context()), req.Person, req.Role, actor(r.Context())); {
	case errors.Is(err, account.ErrBadRole), errors.Is(err, account.ErrNoPerson):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_member", err.Error())
	case errors.Is(err, account.ErrLastAdmin):
		writeErrCode(w, http.StatusConflict, "last_admin", err.Error())
	case err != nil:
		s.Log.Error("add member", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// setMemberRole: PUT /v1/organization/members/{account} {role}.
func (s *Server) setMemberRole(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role string `json:"role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "account"))
	if err != nil {
		writeNotFound(w)
		return
	}
	s.memberChanged(w, r, s.accounts().SetRole(r.Context(), orgOf(r.Context()), id, req.Role, actor(r.Context())))
}

// removeMember: DELETE /v1/organization/members/{account}.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "account"))
	if err != nil {
		writeNotFound(w)
		return
	}
	forget := func() {}
	if s.Systems != nil && s.Systems.Values != nil {
		if f, err := s.Systems.HoldRights(r.Context(), actor(r.Context()), id); err == nil {
			forget = f
		} else {
			s.Log.Warn("the services of a person who leaves are not asked to forget them", "account", id, "err", err)
		}
	}
	err = s.accounts().RemoveMember(r.Context(), orgOf(r.Context()), id, actor(r.Context()))
	if err == nil {
		forget()
	}
	if err == nil && s.Live != nil {
		_ = s.Live.Sync(r.Context()) // the keys of the person stop here at once, on the other replicas within 2 seconds
	}
	if err == nil && s.Engine != nil {
		// nobody is asked about a change that cannot go any more; one approved meanwhile is refused when it leaves
		if _, err := s.Engine.CancelLeaverWaits(r.Context(), id, caller(r.Context())); err != nil {
			s.Log.Warn("the waits of a person who left stay open", "account", id, "err", err)
		}
	}
	s.memberChanged(w, r, err)
}

func (s *Server) memberChanged(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, account.ErrNotMember):
		writeNotFound(w)
	case errors.Is(err, account.ErrLastAdmin):
		writeErrCode(w, http.StatusConflict, "last_admin", err.Error())
	case errors.Is(err, account.ErrBadRole):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_member", err.Error())
	case err != nil:
		s.Log.Error("member", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
