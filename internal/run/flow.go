package run

import (
	"context"
	"sort"
	"time"
)

// The life of the object of an agent over a period (spec 012, FR-003b, contracts/api.md /flow): how
// far objects get, by the events that move them from stage to stage (object_events, type stage) and
// their creation on the first stage of their version – not by runs: a stage moves at the step that
// acts, and an ok run is not a move.

// FlowDoc is the life of the object over a period.
type FlowDoc struct {
	Period      string           `json:"period"`
	AsOf        time.Time        `json:"as_of"`
	Stages      []FlowStage      `json:"stages"`
	Transitions []FlowTransition `json:"transitions"`
}

// FlowStage is a stage: objects that reached it in the period (each once, by a move or by being
// created on it), that stand on it now (archived not), that left it for an earlier stage.
type FlowStage struct {
	ID      string `json:"id"`
	Reached int    `json:"reached"`
	Here    int    `json:"here"`
	Back    int    `json:"back"`
}

// FlowTransition is how many times objects moved onto a stage in the period, by the scenario of the move.
type FlowTransition struct {
	Scenario string `json:"scenario"`
	Count    int    `json:"count"`
}

// FlowPeriods are the periods the life of the object is counted over.
var FlowPeriods = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// Flow is the life of the objects of agent over period; order is the stages of its latest version:
// they come first in that order, a stage objects still stand on or moved to that the version dropped
// comes after them. Archived objects count in reached and back, not in here.
func Flow(ctx context.Context, q Querier, agent string, order []string, period string) (FlowDoc, error) {
	doc := FlowDoc{Period: period, AsOf: time.Now().UTC(), Stages: []FlowStage{}, Transitions: []FlowTransition{}}
	since := doc.AsOf.Add(-FlowPeriods[period])
	by := map[string]*FlowStage{}
	stage := func(id string) *FlowStage {
		if by[id] == nil {
			by[id] = &FlowStage{ID: id}
		}
		return by[id]
	}
	for _, id := range order {
		stage(id)
	}
	// reached and back: one pass over the moves and the creations of the period
	rows, err := q.Query(ctx, `
		WITH moves AS (
			SELECT e.object_id, e.data ->> 'from' AS src, e.data ->> 'to' AS dst
			FROM object_events e JOIN objects o ON o.id = e.object_id
			WHERE o.agent = $1 AND e.type = 'stage' AND e.at >= $2),
		entries AS (
			SELECT object_id, dst AS stage FROM moves
			UNION ALL
			SELECT o.id, v.package -> 'object' -> 'stages' -> 0 ->> 'id' FROM objects o JOIN agent_versions v ON v.id = o.agent_version_id
			WHERE o.agent = $1 AND o.created_at >= $2)
		SELECT 'reached', stage, count(DISTINCT object_id) FROM entries WHERE stage IS NOT NULL GROUP BY stage
		UNION ALL
		SELECT 'back', src, count(DISTINCT object_id) FROM moves
		WHERE array_position($3::text[], dst) < array_position($3::text[], src) GROUP BY src
		UNION ALL
		SELECT 'moved', dst, count(*) FROM moves GROUP BY dst`, agent, since, order)
	if err != nil {
		return FlowDoc{}, err
	}
	moved := map[string]int{}
	for rows.Next() {
		var kind, id string
		var n int
		if err := rows.Scan(&kind, &id, &n); err != nil {
			rows.Close()
			return FlowDoc{}, err
		}
		switch kind {
		case "reached":
			stage(id).Reached = n
		case "back":
			stage(id).Back = n
		case "moved":
			moved[id] = n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return FlowDoc{}, err
	}
	// here: what stands on each stage now
	rows, err = q.Query(ctx, `SELECT stage, count(*) FROM objects WHERE agent = $1 AND archived_at IS NULL GROUP BY stage`, agent)
	if err != nil {
		return FlowDoc{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return FlowDoc{}, err
		}
		stage(id).Here = n
	}
	if err := rows.Err(); err != nil {
		return FlowDoc{}, err
	}
	seen := map[string]bool{}
	for _, id := range order {
		doc.Stages = append(doc.Stages, *by[id])
		seen[id] = true
	}
	var extra []string
	for id := range by {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		doc.Stages = append(doc.Stages, *by[id])
	}
	for _, id := range order {
		if n := moved[id]; n > 0 {
			doc.Transitions = append(doc.Transitions, FlowTransition{Scenario: TransitionPrefix + id, Count: n})
		}
	}
	for _, id := range extra {
		if n := moved[id]; n > 0 {
			doc.Transitions = append(doc.Transitions, FlowTransition{Scenario: TransitionPrefix + id, Count: n})
		}
	}
	return doc, nil
}
