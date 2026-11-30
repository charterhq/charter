package journal

// categoryExpr is the category of a run in SQL, by the columns of the covering index; the categories
// cover every run without overlap. Before the results of runs (a later slice) a finished run is
// failed, a turn of a conversation, or a run of an agent that declares no results.
func categoryExpr(q *query, stuck []string) string {
	return `(CASE WHEN r.state <> 'done' THEN CASE WHEN r.id = ANY(` + q.arg(stuck) + `::uuid[]) THEN 'stuck' ELSE 'running' END
		WHEN r.status <> 'ok' THEN 'failed'
		WHEN r.trigger_type = 'message' THEN 'conversation'
		ELSE 'undeclared' END)`
}
