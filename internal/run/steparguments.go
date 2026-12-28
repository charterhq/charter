package run

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/draft"
)

// argumentShape is what a schema says of the arguments of a function, or of the field of a result that gives them.
type argumentShape struct {
	Type       any                      `json:"type"`
	Words      string                   `json:"description"`
	Properties map[string]argumentShape `json:"properties"`
	Required   []string                 `json:"required"`
	// Additional is what a schema says of other arguments. Most say nothing: a name they do not list is a mistake all the
	// same, the server drops it in silence.
	Additional json.RawMessage `json:"additionalProperties"`
}

// agreedArguments are what the functions take that the owner of a draft agreed to, by function: as the server showed them
// to the key. link is of the published agent the draft changes, nil for a new one.
func agreedArguments(ctx context.Context, q Querier, object uuid.UUID) (map[string]argumentShape, *agentLink, error) {
	link, err := linkOf(ctx, q, object)
	if err != nil {
		return nil, nil, err
	}
	agent := ""
	if link != nil {
		agent = link.Agent
	}
	// what was agreed for the draft holds before what the published agent works by
	rows, err := q.Query(ctx, `SELECT system, CASE WHEN draft ->> 'object' = ($1::uuid)::text THEN draft -> 'schemas' ELSE schemas END FROM system_connections
		WHERE org_id = charter_org() AND state <> 'revoked' AND (object_id = $1 OR object_id IS NULL AND agent = $2 AND agent <> '') ORDER BY object_id IS NOT NULL`, object, agent)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	taken := map[string]argumentShape{}
	for rows.Next() {
		var system string
		var schemas map[string]struct {
			Schema json.RawMessage `json:"schema"`
		}
		if err := rows.Scan(&system, &schemas); err != nil {
			return nil, nil, err
		}
		for fn, s := range schemas {
			var shape argumentShape
			if json.Unmarshal(s.Schema, &shape) == nil && len(shape.Properties) > 0 { // a schema of another form says nothing here
				taken[system+"."+fn] = shape
			}
		}
	}
	return taken, link, rows.Err()
}

// words are the arguments as the catalog tells them.
func (a argumentShape) words() map[string]string {
	out := map[string]string{}
	for n, p := range a.Properties {
		w := strings.Join(strings.Fields(p.Words), " ")
		if t, ok := p.Type.(string); ok {
			w = strings.TrimSpace(t + ". " + w)
		}
		if slices.Contains(a.Required, n) {
			w = "required, " + w
		}
		out[n] = w
	}
	return out
}

// argumentProblems says which steps of the draft give a function other arguments than it takes, once the owner has agreed
// to it and its schema is known. The package may be written before the system is connected, by names nobody has checked;
// without this it is found out when the agent first works for real.
func (e *Engine) argumentProblems(ctx context.Context, q Querier, o objectRow) ([]string, error) {
	taken, link, err := agreedArguments(ctx, q, o.ID)
	if err != nil || len(taken) == 0 {
		return nil, err
	}
	w := draftWork{}
	if link != nil {
		if w, err = workOn(ctx, q, link); err != nil {
			return nil, err
		}
	}
	files, err := draft.Merge(w.base, changesOf(o))
	if err != nil {
		return nil, nil // the check of the package says it
	}
	texts := map[string]string{}
	for _, f := range files {
		texts[f.Path] = f.Content
	}
	var out []string
	for _, p := range slices.Sorted(maps.Keys(texts)) {
		name, ok := draft.ScenarioOf(p)
		if !ok {
			continue
		}
		var result argumentShape
		if json.Unmarshal([]byte(texts[path.Join("scenarios", name, draft.OutputSchema(texts[p]))]), &result) != nil {
			continue
		}
		for _, s := range draft.Steps(texts[p]) {
			if want, known := taken[s.Function]; known {
				if why := wrongArguments(s, result, want); why != "" {
					out = append(out, fmt.Sprintf("%s, step %q: %s", name, s.Title, why))
				}
			}
		}
	}
	return out, nil
}

// wrongArguments says how the arguments a step gives differ from those its function takes, "" – they do not.
func wrongArguments(s draft.Step, result, want argumentShape) string {
	given := map[string]any{}
	if s.Input != "" {
		result = result.Properties[s.Input]
	}
	for n, p := range result.Properties {
		given[n] = p.Type
	}
	for _, n := range slices.Concat(slices.Collect(maps.Keys(s.From)), s.Drawn) {
		given[n] = nil // its type is of the answer, or a text
	}
	var lacks, extra, other []string
	for _, n := range want.Required {
		if _, ok := given[n]; !ok {
			lacks = append(lacks, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(given)) {
		p, ok := want.Properties[n]
		has, _ := given[n].(string)
		takes, _ := p.Type.(string)
		switch {
		case !ok && (len(want.Additional) == 0 || string(want.Additional) == "false"):
			extra = append(extra, n)
		case ok && has != "" && takes != "" && has != takes && !(has == "integer" && takes == "number"):
			other = append(other, n+" is "+takes+", not "+has)
		}
	}
	var parts []string
	if len(lacks) > 0 {
		parts = append(parts, "it does not get "+strings.Join(lacks, ", "))
	}
	if len(extra) > 0 {
		parts = append(parts, "it has no argument "+strings.Join(extra, ", "))
	}
	if parts = append(parts, other...); len(parts) == 0 {
		return ""
	}
	return s.Function + ": " + strings.Join(parts, "; ")
}
