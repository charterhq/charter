package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
)

// writeDenied answers a refusal of an entitlement: 403 entitlement_denied with the name, the reason
// and, for a limit, the limit and what is used. 403, not 429: a limit of a month is not cured by a
// retry.
func writeDenied(w http.ResponseWriter, err error) bool {
	var d *entitlement.Denied
	if !errors.As(err, &d) {
		return false
	}
	body := map[string]any{"code": "entitlement_denied", "error": d.Error(), "entitlement": d.Entitlement,
		"reason": d.Reason, "source": d.Source}
	if d.Reason == "limit" {
		body["limit"], body["used"], body["period"], body["per"] = d.Limit, d.Used, nilIfEmpty(string(d.Period)), d.Per
	}
	if d.Reason == "org_state" {
		body["state"] = d.State
	}
	writeJSON(w, http.StatusForbidden, body)
	return true
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// usage builds the store that counts what the limits of the caller use.
func (s *Server) usage() *entitlement.UsageStore {
	return &entitlement.UsageStore{Pool: s.Pool, Points: s.Points}
}

// entitlementItem is a name of the registry as a caller sees it now.
type entitlementItem struct {
	Name    string           `json:"name"`
	Kind    string           `json:"kind"`
	Title   string           `json:"title"`
	Allowed bool             `json:"allowed"`
	Reason  *string          `json:"reason"`
	Source  *string          `json:"source"`
	Limits  []entitlementLim `json:"limits"`
	// what a limit of the name may be counted over and for: for the screen that sets overrides
	Periods []string `json:"periods"`
	Pers    []string `json:"pers"`
}

type entitlementLim struct {
	Limit  int64   `json:"limit"`
	Used   *int64  `json:"used"`
	Period *string `json:"period"`
	Per    string  `json:"per"`
	Source string  `json:"source"`
}

// entitlements: GET /v1/entitlements[?agent=] – what the caller may do now, by name, for the UI to
// show what is not available and why. A service token reads nothing.
func (s *Server) entitlements(w http.ResponseWriter, r *http.Request) {
	c := who(r.Context())
	sub := entitlement.Subject{Org: c.Org, Account: c.Account, Token: c.Token, Admin: s.platform(r.Context()), Agent: r.URL.Query().Get("agent")}
	items := []entitlementItem{}
	for _, n := range entitlement.Names() {
		d := n.Def()
		ans := s.Points.Answer(r.Context(), n, sub)
		it := entitlementItem{Name: d.Name, Kind: d.Kind.String(), Title: d.Title, Allowed: ans.Denied == nil, Limits: []entitlementLim{},
			Periods: []string{}, Pers: []string{}}
		for _, p := range d.Periods {
			it.Periods = append(it.Periods, string(p))
		}
		for _, p := range d.Pers {
			it.Pers = append(it.Pers, string(p))
		}
		if ans.Denied != nil {
			it.Reason, it.Source = &ans.Denied.Reason, &ans.Denied.Source
		}
		for _, b := range ans.Bounds {
			lim := entitlementLim{Limit: b.N, Per: string(b.Per), Source: b.Source}
			if c.Org != uuid.Nil {
				used, err := s.usage().Used(r.Context(), n, sub, b.Limit)
				if err != nil {
					s.Log.Error("entitlements", "err", err)
					writeErr(w, http.StatusInternalServerError, "internal error")
					return
				}
				lim.Used = used
			}
			if b.Period != "" {
				p := string(b.Period)
				lim.Period = &p
			}
			it.Limits = append(it.Limits, lim)
			// a limit reached is not available either: the next action would be refused; a meter
			// limited to nothing is switched off
			if it.Allowed && (d.Kind == entitlement.Meter && b.N <= 0 || lim.Used != nil && *lim.Used >= b.N) {
				reason, source := "limit", b.Source
				it.Allowed, it.Reason, it.Source = false, &reason, &source
			}
		}
		items = append(items, it)
	}
	org := map[string]any{"id": nil, "name": "", "state": entitlement.Active, "effective_state": entitlement.Active, "state_source": nil, "reason": nil}
	if c.Org != uuid.Nil {
		name, err := s.accounts().OrgName(r.Context(), c.Org)
		if err != nil {
			s.Log.Error("entitlements", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		org["id"], org["name"] = c.Org, name
	}
	writeJSON(w, http.StatusOK, map[string]any{"organization": org, "entitlements": items})
}

// overrides builds the store of what admins restrict; it reads and writes the caller's organization
// only.
func (s *Server) overrides() *entitlement.OverrideStore {
	return &entitlement.OverrideStore{Pool: s.Pool, Orgs: s.Points.Orgs()}
}

// listOverrides: GET /v1/entitlements/overrides – what the admin of the caller's organization set.
func (s *Server) listOverrides(w http.ResponseWriter, r *http.Request) {
	list, err := s.overrides().List(r.Context(), who(r.Context()).Org)
	if err != nil {
		s.Log.Error("overrides", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// putOverride: PUT /v1/entitlements/overrides/{name} {enabled, admin_only, limits} – the override of
// a name replaced whole.
func (s *Server) putOverride(w http.ResponseWriter, r *http.Request) {
	n, ok := s.overrideName(w, r)
	if !ok {
		return
	}
	var body entitlement.OverrideBody
	if !readJSON(w, r, &body) {
		return
	}
	ov := body.Override(n.String())
	if err := n.Check(ov); err != nil {
		writeErrCode(w, http.StatusUnprocessableEntity, "invalid_override", err.Error())
		return
	}
	c := who(r.Context())
	ov.SetBy = c.Account
	ov, err := s.overrides().Put(r.Context(), c.Org, actor(r.Context()), ov)
	if err != nil {
		s.Log.Error("override", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// deleteOverride: DELETE /v1/entitlements/overrides/{name} – the name as the resolver alone answers.
func (s *Server) deleteOverride(w http.ResponseWriter, r *http.Request) {
	n, ok := s.overrideName(w, r)
	if !ok {
		return
	}
	if err := s.overrides().Delete(r.Context(), who(r.Context()).Org, actor(r.Context()), n.String()); err != nil {
		s.Log.Error("override", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// overrideName is the name of the path, of the registry, for a caller with an organization.
func (s *Server) overrideName(w http.ResponseWriter, r *http.Request) (entitlement.Name, bool) {
	if who(r.Context()).Org == uuid.Nil {
		writeErrCode(w, http.StatusConflict, "no_organization", "the caller belongs to no organization")
		return entitlement.Name{}, false
	}
	n, ok := entitlement.Lookup(chi.URLParam(r, "name"))
	if !ok {
		writeErrCode(w, http.StatusNotFound, "not_found", "no entitlement "+chi.URLParam(r, "name"))
		return entitlement.Name{}, false
	}
	return n, true
}
