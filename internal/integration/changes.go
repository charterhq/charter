package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Change is one change of a system by a connection as it was decided: what people see before they approve it
// and what is compared once more when it leaves.
type Change struct {
	Access   string `json:"access"`
	System   string `json:"system"`
	Function string `json:"function"`
	// Title and FunctionTitle are the words of the installation, ActsAs whose key it is ("" – not known).
	Title         string `json:"title"`
	FunctionTitle string `json:"function_title"`
	ActsAs        string `json:"acts_as,omitempty"`
	KeyRev        int    `json:"key_rev"`
	Address       string `json:"address"`
	Digest        string `json:"digest"`
	Mode          string `json:"mode"`
	// Target is what is changed, by the arguments the installation named; Origin where the key of the event
	// with the same value came from.
	Target string `json:"target,omitempty"`
	// TargetFrom is "step.field" of a target that is not there yet: a change before this one creates it.
	TargetFrom string `json:"target_from,omitempty"`
	Origin     string `json:"origin,omitempty"`
	// Recipient is who gets the message: the value of the argument and its name, when the owner named it.
	Recipient      string `json:"recipient,omitempty"`
	RecipientTitle string `json:"recipient_title,omitempty"`
	// Unchecked: the installation does not say how an answer shows that it is done, so an answer without an error
	// is taken for it.
	Unchecked bool `json:"unchecked,omitempty"`
}

// SameAs says whether the change is the one people approved: the same key and address, the function they saw,
// the same recipient. The mode may differ. A target that was to come has come since: whether from the change people saw, the
// run checks when it puts it in.
func (c Change) SameAs(o Change) bool {
	return c.Access == o.Access && c.System == o.System && c.Function == o.Function && c.KeyRev == o.KeyRev && c.Address == o.Address &&
		c.Digest == o.Digest && (c.Target == o.Target || o.Target == "" && o.TargetFrom != "") && c.Recipient == o.Recipient
}

// TargetOf is what the arguments change: the values of the target of the function joined with a slash, as the key
// of an event is; "" when one is missing or is no plain value.
func (f SystemFunction) TargetOf(args json.RawMessage) string {
	return valuesOf(args, f.Target)
}

// RecipientOf is who the arguments write to.
func (f SystemFunction) RecipientOf(args json.RawMessage) string {
	if f.Recipient == nil {
		return ""
	}
	return valuesOf(args, []string{f.Recipient.Arg})
}

func valuesOf(args json.RawMessage, names []string) string {
	var m map[string]json.RawMessage
	if len(names) == 0 || json.Unmarshal(args, &m) != nil {
		return ""
	}
	var out []string
	for _, n := range names {
		raw := strings.TrimSpace(string(m[n]))
		var s string
		switch {
		case raw == "" || raw == "null" || raw[0] == '{' || raw[0] == '[':
			return ""
		case raw[0] == '"':
			if json.Unmarshal(m[n], &s) != nil {
				return ""
			}
		default:
			s = raw
		}
		if s == "" {
			return ""
		}
		out = append(out, s)
	}
	return strings.Join(out, "/")
}

// Stop is a system people stopped: Org is uuid.Nil when it is stopped everywhere.
type Stop struct {
	Org    uuid.UUID
	Reason string
}

// Stopped says whether a system is stopped for an organization, and why. A stop everywhere is of the system of the file:
// one the organization added is another, whatever its name.
func (s *Snapshot) Stopped(system string, org uuid.UUID) (string, bool) {
	own := s.OrgSystems[orgSystem{org, system}] != nil
	i := slices.IndexFunc(s.SystemStops[system], func(p Stop) bool { return p.Org == uuid.Nil && !own || p.Org == org })
	if i < 0 {
		return "", false
	}
	return s.SystemStops[system][i].Reason, true
}

func loadSystemStops(ctx context.Context, q querier) (map[string][]Stop, error) {
	rows, err := q.Query(ctx, `SELECT system, coalesce(org, '00000000-0000-0000-0000-000000000000'), reason FROM system_stops ORDER BY org NULLS FIRST`)
	if err != nil {
		return nil, fmt.Errorf("stops of systems: %w", err)
	}
	defer rows.Close()
	out := map[string][]Stop{}
	for rows.Next() {
		var name string
		var p Stop
		if err := rows.Scan(&name, &p.Org, &p.Reason); err != nil {
			return nil, err
		}
		out[name] = append(out[name], p)
	}
	return out, rows.Err()
}
