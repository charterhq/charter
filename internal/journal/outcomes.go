package journal

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// labelCache is how long the words of results are reused: they change only when a version is applied.
const labelCache = 30 * time.Second

// labels are the words of the results of each agent in its current version: agent → id → label.
type labels struct {
	mu  sync.Mutex
	at  time.Time
	all map[string]map[string]string
}

// outcomeLabels reads the words of results from the current version of every agent.
func (j *Reader) outcomeLabels(ctx context.Context, tx pgx.Tx) (map[string]map[string]string, error) {
	j.labels.mu.Lock()
	defer j.labels.mu.Unlock()
	if j.labels.all != nil && time.Since(j.labels.at) < labelCache {
		return j.labels.all, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (agent) agent, jsonb_path_query_array(package, '$.scenarios.*.outcomes[*]')
		FROM agent_versions WHERE applied_at IS NOT NULL ORDER BY agent, applied_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]map[string]string{}
	for rows.Next() {
		var agent string
		var raw []byte
		if err := rows.Scan(&agent, &raw); err != nil {
			return nil, err
		}
		var list []struct{ ID, Label string }
		if json.Unmarshal(raw, &list) != nil {
			continue
		}
		m := map[string]string{}
		for _, o := range list {
			m[o.ID] = o.Label
		}
		all[agent] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	j.labels.all, j.labels.at = all, time.Now()
	return all, nil
}

// label is the words of a result of an agent; nil when its current version does not name it.
func label(all map[string]map[string]string, agent, id string) *string {
	if l, ok := all[agent][id]; ok && l != "" {
		return &l
	}
	return nil
}

// labelRuns puts the words of their results on runs of the feed.
func (j *Reader) labelRuns(ctx context.Context, tx pgx.Tx, runs []Run) error {
	need := false
	for _, r := range runs {
		need = need || r.Outcome != nil
	}
	if !need {
		return nil
	}
	all, err := j.outcomeLabels(ctx, tx)
	if err != nil {
		return err
	}
	for i := range runs {
		if o := runs[i].Outcome; o != nil {
			runs[i].OutcomeLabel = label(all, runs[i].Agent, *o)
		}
	}
	return nil
}

// facetLabels names the values of the outcome field: a label when every agent with that id calls it
// the same, none otherwise – the id is shown then.
func facetLabels(all map[string]map[string]string, values []Value) {
	for i, v := range values {
		var one *string
		for _, m := range all {
			l, ok := m[v.Value]
			if !ok {
				continue
			}
			if one != nil && *one != l {
				one = nil
				break
			}
			one = &l
		}
		values[i].Label = one
	}
}
