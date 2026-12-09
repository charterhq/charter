package run

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charterhq/charter/internal/quote"
	"github.com/charterhq/charter/internal/render"
)

// eventChecks is the journal event of a check of the result: what it found and what it counted.
const eventChecks = "run.checks"

// checkResult is what the checks template of a scenario found in a result.
type checkResult struct {
	render.CheckResult
	Counts  map[string]int
	Attempt int
}

// checkResult runs the checks of the scenario over the output of the run; quotes are searched in what
// the model got: the input, the knowledge and the answers of the calls of the run.
func (e *Engine) checkResult(ctx context.Context, r runRow) (checkResult, error) {
	res := checkResult{Attempt: 1}
	if strings.HasPrefix(r.Error, validationPrefix) {
		res.Attempt = 2
	}
	c := r.Scn.Checks
	if c.CountItems != "" {
		res.Counts = countBy(r.Output, c.CountItems, c.CountBy)
	}
	sources, err := e.checkSources(ctx, r)
	if err != nil {
		return res, err
	}
	res.CheckResult, err = render.Checks(c.Template, e.renderRun(r, ""), r.Input, r.Output, sources)
	return res, err
}

// event is the journal record of the check.
func (c checkResult) event(r runRow) journalEvent {
	data := map[string]any{"attempt": c.Attempt, "problems": nz(c.Problems), "warnings": nz(c.Warnings),
		"quotes": map[string]any{"checked": c.QuotesChecked, "by_outcome": quoteCounts(c.Quotes)}}
	if c.Counts != nil {
		data["counts"] = c.Counts
	}
	id := r.ID
	return journalEvent{Kind: eventChecks, RunID: &id, Agent: r.Agent, Scenario: r.Scenario, Data: data}
}

func nz(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// countBy counts the items of a top-level array of the output by the value of their field; an item
// without the field, or with a value that is not a string, counts under "".
func countBy(output json.RawMessage, items, field string) map[string]int {
	var o map[string]json.RawMessage
	counts := map[string]int{}
	if json.Unmarshal(output, &o) != nil {
		return counts
	}
	var list []map[string]any
	if json.Unmarshal(o[items], &list) != nil {
		return counts
	}
	for _, it := range list {
		v, _ := it[field].(string)
		counts[fmt.Sprint(v)]++
	}
	return counts
}

// quoteCounts names the outcomes of quote for people reading the journal.
func quoteCounts(q map[string]int) map[string]int {
	out := map[string]int{"found": 0, "other_source": 0, "not_found": 0, "unverifiable": 0}
	for k, n := range q {
		if k == quote.Found {
			out["found"] += n
		} else {
			out[k] += n
		}
	}
	return out
}
