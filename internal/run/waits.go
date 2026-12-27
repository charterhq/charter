package run

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// approverRole is the condition that the account in param has a role on the object of run r that may
// answer its wait: a member with a role from the approvers of the scenario of version v, an owner by
// default; the person of a talk is its owner. One fragment for resolve and the list of waits (spec 012, FR-021): what the list shows is
// what an answer lets through.
func approverRole(param string) string {
	return `(EXISTS (SELECT 1 FROM object_members m WHERE m.object_id = r.object_id AND m.account_id = ` + param + `
		               AND m.role IN (SELECT jsonb_array_elements_text(coalesce(
		                   v.package -> 'scenarios' -> r.scenario -> 'approval' -> 'approvers', '["owner"]'))))
		       OR EXISTS (SELECT 1 FROM conversations tc WHERE tc.id = r.conversation_id AND tc.account_id = ` + param + `
		               AND coalesce(v.package -> 'scenarios' -> r.scenario -> 'approval' -> 'approvers', '["owner"]') ? 'owner'))`
}

// mayAnswer is the condition that the account in param may answer the wait of draft d of run r: other when the
// action is not a change by a connection of the owner; such a change goes with the key of the owner of the agent,
// and nobody else says yes to it, not the platform either.
func mayAnswer(param, other string) string {
	return `(CASE WHEN d.access_id IS NULL THEN ` + other + ` ELSE EXISTS (SELECT 1 FROM agents ao
		WHERE ao.name = r.agent AND ao.org_id = r.org_id AND ao.owner_id = ` + param + `) END)`
}

// WaitRow is an open wait as the section "Agents" lists it (contracts/api.md, GET /v1/waits).
type WaitRow struct {
	ID       string      `json:"id"`
	As       string      `json:"as"` // platform, owner, author (of a talk) or member: why the caller may answer it
	Agent    WaitAgent   `json:"agent"`
	Scenario string      `json:"scenario"`
	Kind     string      `json:"kind"` // transition or action
	Label    string      `json:"label"`
	Object   *WaitObject `json:"object"`
	// Talk is the talk of the caller the wait is in.
	Talk string `json:"conversation,omitempty"`
	// System is the title of the system the action changes with the key of the owner: it is answered in its run.
	System    string    `json:"system,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Initiator string    `json:"initiator"`
	Since     time.Time `json:"since"`

	version uuid.UUID
}

// WaitAgent is the agent of a wait; a member of an object of someone else's agent sees its name only.
type WaitAgent struct {
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
	Color string `json:"color,omitempty"`
}

// WaitObject is the object a wait is about.
type WaitObject struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Stage string `json:"stage"`
}

// WaitsLimit is how many waits the list gives at most, the oldest first.
var WaitsLimit = 200

// Caller is who asks for the waits: the platform, an account (a person or a token of an owner) and
// its name (a chat knows the initiator by name only).
type Caller struct {
	Platform bool
	Account  uuid.UUID
	Name     string
	// Org is the organization of the caller: waits of agents of another one are not seen
	Org uuid.UUID
}

// OpenWaits are the open approvals the caller may answer, the oldest first, at most WaitsLimit, and how
// many there are; agent narrows them to one agent; after, the id of the last wait of the page before,
// gives the next page, and how many there are from it. The platform any; the owner of the agent any of it;
// a member of the object by its role (approverRole). The initiator of a run whose scenario wants a
// distinct approver does not see it, as resolve does not let him answer it. What a publication checks
// in its content is the answer's to say.
func (e *Engine) OpenWaits(ctx context.Context, c Caller, agent string, after *uuid.UUID) ([]WaitRow, int, error) {
	return OpenWaits(ctx, e.pool, c, agent, after)
}

// OpenWaits is Engine.OpenWaits in q.
func OpenWaits(ctx context.Context, q Querier, c Caller, agent string, after *uuid.UUID) ([]WaitRow, int, error) {
	var account *uuid.UUID
	if c.Account != uuid.Nil {
		account = &c.Account
	}
	rows, err := q.Query(ctx, `
		SELECT w.id::text, w.created_at, r.id::text, r.agent, a.alias, a.color, r.scenario, r.agent_version_id, d.initiator,
		       o.id::text, o.title, o.stage,
		       CASE WHEN $1 THEN 'platform' WHEN a.owner_id = $2 THEN 'owner' WHEN r.conversation_id IS NOT NULL THEN 'author' ELSE 'member' END,
		       coalesce((SELECT c.id::text FROM conversations c WHERE c.id = r.conversation_id AND c.account_id = $2), ''),
		       coalesce(d.bound ->> 'title', ''), count(*) OVER ()
		FROM waits w
		JOIN drafts d ON d.id = w.draft_id
		JOIN runs r ON r.id = w.run_id
		JOIN agent_versions v ON v.id = r.agent_version_id
		JOIN agents a ON a.name = r.agent
		LEFT JOIN objects o ON o.id = r.object_id
		WHERE w.state = 'open' AND w.kind = 'approval' AND ($3 = '' OR r.agent = $3) AND a.org_id = $7::uuid
		  AND `+mayAnswer("$2", "($1 OR a.owner_id = $2 OR "+approverRole("$2")+")")+`
		  AND NOT (coalesce((v.package -> 'scenarios' -> r.scenario -> 'approval' ->> 'distinct_approver')::bool,
		                   (v.package -> 'scenarios' -> r.scenario -> 'question' ->> 'distinct_approver')::bool, false)
		           AND CASE WHEN $2::uuid IS NOT NULL AND coalesce(r.envelope -> 'initiator' ->> 'account', '') <> ''
		                    THEN r.envelope -> 'initiator' ->> 'account' = $2::text
		                    ELSE d.initiator <> '' AND d.initiator = $4 END)
		  AND ($6::uuid IS NULL OR (w.created_at, w.id) > (SELECT a.created_at, a.id FROM waits a WHERE a.id = $6))
		ORDER BY w.created_at, w.id
		LIMIT $5`, c.Platform, account, agent, c.Name, WaitsLimit, after, c.Org)
	if err != nil {
		return nil, 0, err
	}
	total := 0
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitRow, error) {
		var w WaitRow
		var objID, title, stage *string
		err := row.Scan(&w.ID, &w.Since, &w.RunID, &w.Agent.Name, &w.Agent.Alias, &w.Agent.Color, &w.Scenario, &w.version, &w.Initiator,
			&objID, &title, &stage, &w.As, &w.Talk, &w.System, &total)
		if objID != nil {
			w.Object = &WaitObject{ID: *objID, Title: *title, Stage: *stage}
		}
		return w, err
	})
	if err != nil {
		return nil, 0, err
	}
	if out == nil {
		out = []WaitRow{}
	}
	// the words of the package of each run's version: one query for the versions not decoded yet
	var ids []uuid.UUID
	for _, w := range out {
		ids = append(ids, w.version)
	}
	pkgs, _, err := packagesOf(ctx, q, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		w := &out[i]
		w.Kind = "action"
		if strings.HasPrefix(w.Scenario, TransitionPrefix) {
			w.Kind = "transition"
		}
		w.Label = pkgs[w.version].ScenarioLabel(w.Scenario)
		// a member of an object or a person of a talk of someone else's agent sees its name only (FR-052)
		if w.As == "member" || w.As == "author" {
			w.RunID, w.Agent.Alias, w.Agent.Color = "", "", ""
		}
	}
	return out, total, nil
}

// ScenarioLabel is the words of the package for a scenario: the label of its transition or of its
// action over the object, else its description, else its name.
func (p Package) ScenarioLabel(name string) string {
	if p.Object != nil {
		for _, tr := range p.Object.Transitions {
			if TransitionPrefix+tr.To == name && tr.Label != "" {
				return tr.Label
			}
		}
		for _, act := range p.Object.Actions {
			if act.Scenario == name && act.Label != "" {
				return act.Label
			}
		}
	}
	if sc, ok := p.Scenarios[name]; ok && sc.Description != "" {
		return sc.Description
	}
	return name
}
