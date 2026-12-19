package journal

// categoryExpr is the category of a run in SQL, by the columns of the covering index; the categories
// cover every run without overlap, in the order of FR-027: stuck, running, its effective polarity,
// not successful, a turn of a conversation, results not declared, no result.
func categoryExpr(q *query, stuck []string) string {
	return `(CASE WHEN r.state <> 'done' THEN CASE WHEN r.id = ANY(` + q.arg(stuck) + `::uuid[]) THEN 'stuck' ELSE 'running' END
		WHEN r.eff_polarity IS NOT NULL THEN r.eff_polarity
		WHEN r.status <> 'ok' THEN 'failed'
		WHEN r.trigger_type = 'message' THEN 'conversation'
		WHEN NOT r.outcomes_declared THEN 'undeclared'
		ELSE 'no_outcome' END)`
}
