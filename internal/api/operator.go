package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/tenant"
)

// The organizations of the installation, for its operator (spec 022, contracts/api.md). The only place
// that works in an organization the caller is no member of: the operator sets its state.

// listOrganizations: GET /v1/operator/organizations – every organization with its members, agents and
// runs of 30 days.
func (s *Server) listOrganizations(w http.ResponseWriter, r *http.Request) {
	orgs, err := s.accounts().Organizations(r.Context())
	if err != nil {
		s.Log.Error("organizations", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"organizations": orgs})
}

// createOrganization: POST /v1/operator/organizations {name, slug, admin: {issuer, subject, username}}
// – 201 {id}. A second organization needs a role of the core the policies hold: 503 not_pool_ready.
func (s *Server) createOrganization(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string         `json:"name"`
		Slug  string         `json:"slug"`
		Admin account.Person `json:"admin"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.Slug = strings.TrimSpace(req.Name), strings.TrimSpace(req.Slug)
	req.Admin = s.person(req.Admin)
	if req.Name == "" {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_name", "an organization has a name")
		return
	}
	switch why, err := s.accounts().PoolReady(r.Context()); {
	case err != nil:
		s.Log.Error("pool ready", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	case why != "":
		writeErrCode(w, http.StatusServiceUnavailable, "not_pool_ready",
			"the role of the core in the database passes the policies of organizations by ("+why+"): give it a role of its own (README, Roles of the database)")
		return
	}
	id, err := s.accounts().CreateOrganization(r.Context(), req.Name, req.Slug, req.Admin, actor(r.Context()))
	switch {
	case errors.Is(err, account.ErrSlugTaken):
		writeErrCode(w, http.StatusConflict, "slug_taken", err.Error())
	case errors.Is(err, account.ErrBadSlug):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_slug", err.Error())
	case errors.Is(err, account.ErrNoPerson):
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_admin", err.Error())
	case err != nil:
		s.Log.Error("create organization", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	}
}

// person is p with the issuer of the login of the installation when it names none: the UI knows the
// username and the subject of a person, not where they log in.
func (s *Server) person(p account.Person) account.Person {
	if p.Issuer == "" && s.OIDC != nil {
		p.Issuer = s.OIDC.Issuer
	}
	return p
}

// putOrganizationState: PUT /v1/operator/organizations/{id}/state {state, reason} – the operator
// pauses, stops or brings back any organization, in its context.
func (s *Server) putOrganizationState(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return
	}
	known, err := s.accounts().OrgName(r.Context(), id)
	if err != nil {
		s.Log.Error("organization", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if known == "" {
		writeNotFound(w)
		return
	}
	r = r.WithContext(tenant.With(r.Context(), id))
	if org, ok := s.setOrgState(w, r, id); ok {
		s.writeOrganization(w, r, org)
	}
}
