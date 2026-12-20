package api

import (
	"errors"
	"net/http"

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
}

type entitlementLim struct {
	Limit  int64   `json:"limit"`
	Used   *int64  `json:"used"`
	Period *string `json:"period"`
	Per    string  `json:"per"`
}

// entitlements: GET /v1/entitlements[?agent=] – what the caller may do now, by name, for the UI to
// show what is not available and why. A service token reads nothing.
func (s *Server) entitlements(w http.ResponseWriter, r *http.Request) {
	c := who(r.Context())
	sub := entitlement.Subject{Org: c.Org, Account: c.Account, Token: c.Token, Admin: s.platform(r.Context()), Agent: r.URL.Query().Get("agent")}
	items := []entitlementItem{}
	for _, n := range entitlement.Names() {
		d := n.Def()
		dec := s.Points.Decide(r.Context(), n, sub)
		it := entitlementItem{Name: d.Name, Kind: d.Kind.String(), Title: d.Title, Allowed: dec.Allowed, Limits: []entitlementLim{}}
		for _, l := range dec.Limits {
			lim := entitlementLim{Limit: l.N, Per: string(l.Per)}
			if c.Org != uuid.Nil {
				used, err := s.usage().Used(r.Context(), n, sub, l)
				if err != nil {
					s.Log.Error("entitlements", "err", err)
					writeErr(w, http.StatusInternalServerError, "internal error")
					return
				}
				lim.Used = used
			}
			if l.Period != "" {
				p := string(l.Period)
				lim.Period = &p
			}
			if d.Kind == entitlement.Meter && l.N <= 0 {
				it.Allowed = false
			}
			it.Limits = append(it.Limits, lim)
		}
		if !it.Allowed {
			reason, source := "disabled", "resolver"
			if len(dec.Limits) > 0 && dec.Allowed {
				reason = "limit"
			}
			it.Reason, it.Source = &reason, &source
		}
		// a limit reached is not available either: the next action would be refused
		for _, l := range it.Limits {
			if it.Allowed && l.Used != nil && *l.Used >= l.Limit {
				reason, source := "limit", "resolver"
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
