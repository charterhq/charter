package integration

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// Why a function is off for the agents of a person, whatever they agreed to for one of them.
const (
	OffOwner        = "owner"        // the person switched it off
	OffNew          = "new"          // it changes the system, came after the others, and the person has not switched it on
	OffOrganization = "organization" // an administrator closed it
)

// Reasons of a call that is off.
const (
	ReasonSwitchedOff   = "switched_off"
	ReasonClosedByAdmin = "closed_by_admin"
)

// Choice is what a person chose for a function of a system; Effect is what the function did then.
type Choice struct {
	On     bool   `json:"on"`
	Effect string `json:"effect"`
}

// Switches are what stands above the agreements in one system for the agents of one person.
type Switches struct {
	Closed  map[string]bool   // by an administrator
	Choices map[string]Choice // of the person
	Known   map[string]bool   // the functions that change the system and are not new
}

// Off says why the function is off, "" – it is on. effect is what it does now. A word "on" is for what the person saw:
// a function to read that began to change is a new one.
func (w Switches) Off(y *System, function, effect string) string {
	c, chosen := w.Choices[function]
	switch {
	case w.Closed[function]:
		return OffOrganization
	case chosen && !c.On:
		return OffOwner
	case effect != EffectChange || y.described(function) || w.Known[function]:
		return ""
	case chosen && c.Effect == EffectChange:
		return ""
	}
	return OffNew
}

// SwitchesOf are the switches of a person in a system of the installation; owner "" – those of the organization alone.
func (s *Snapshot) SwitchesOf(system string, org uuid.UUID, owner string) Switches {
	known := s.SystemKnown[system]
	if y := s.OrgSystems[orgSystem{org, system}]; y != nil {
		known = y.Added.known
	}
	return Switches{Closed: s.SystemClosed[orgSystem{org, system}], Choices: s.SystemChoices[ownerSystem{org, owner, system}], Known: known}
}

type orgSystem struct {
	org    uuid.UUID
	system string
}

type ownerSystem struct {
	org           uuid.UUID
	owner, system string
}

func (s *Snapshot) loadSwitches(ctx context.Context, q querier) error {
	s.SystemClosed, s.SystemChoices, s.SystemKnown = map[orgSystem]map[string]bool{}, map[ownerSystem]map[string]Choice{}, map[string]map[string]bool{}
	rows, err := q.Query(ctx, `SELECT org_id, system, function FROM system_closed`)
	if err != nil {
		return fmt.Errorf("closed functions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var at orgSystem
		var f string
		if err := rows.Scan(&at.org, &at.system, &f); err != nil {
			return err
		}
		if s.SystemClosed[at] == nil {
			s.SystemClosed[at] = map[string]bool{}
		}
		s.SystemClosed[at][f] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if rows, err = q.Query(ctx, `SELECT org_id, account_id::text, system, functions FROM system_choices`); err != nil {
		return fmt.Errorf("choices of people: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var at ownerSystem
		var c map[string]Choice
		if err := rows.Scan(&at.org, &at.owner, &at.system, &c); err != nil {
			return err
		}
		s.SystemChoices[at] = c
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if rows, err = q.Query(ctx, `SELECT system, functions FROM system_known`); err != nil {
		return fmt.Errorf("known functions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var fns []string
		if err := rows.Scan(&name, &fns); err != nil {
			return err
		}
		s.SystemKnown[name] = setOf(fns)
	}
	return rows.Err()
}

func setOf(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// SwitchesNow reads the switches of a person in a system from the base: for the last look before a change leaves, under
// the lock of the row of the system.
func SwitchesNow(ctx context.Context, q querier, system string, owner uuid.UUID) (Switches, error) {
	var w Switches
	var closed, known []string
	err := q.QueryRow(ctx, `SELECT coalesce((SELECT array_agg(function) FROM system_closed WHERE org_id = charter_org() AND system = $1), '{}'),
		coalesce((SELECT functions FROM system_choices WHERE org_id = charter_org() AND account_id = $2 AND system = $1), '{}'),
		coalesce(CASE WHEN o.id IS NULL THEN (SELECT functions FROM system_known WHERE system = $1) ELSE o.known END, '{}')
		FROM (SELECT 1) one LEFT JOIN org_systems o ON o.org_id = charter_org() AND o.name = $1`, system, owner).Scan(&closed, &w.Choices, &known)
	w.Closed, w.Known = setOf(closed), setOf(known)
	return w, err
}
