package journal

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// BadRequest is a request the journal cannot read: Code is the code of the API (bad_window, bad_tz,
// bad_filter, bad_cursor, bad_limit, live_window).
type BadRequest struct{ Code, Msg string }

func (e *BadRequest) Error() string { return e.Msg }

func bad(code, format string, args ...any) error {
	return &BadRequest{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// periods are the relative windows a person picks.
var periods = map[string]time.Duration{
	"15m": 15 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour,
	"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour,
}

// fields are the filters of the journal and the column each reads; category is computed (category.go).
var fields = map[string]string{
	"status":     "r.status",
	"agent":      "r.agent",
	"scenario":   "r.scenario",
	"connection": "r.connection",
	"trigger":    "r.trigger_type",
	"model":      "r.model",
	"category":   "", // categoryExpr
	// the result of a run (S3a): empty until something sets it
	"polarity":       "r.eff_polarity",
	"outcome":        "r.outcome_id",
	"outcome_source": "r.outcome_source",
	// the owner of the agent of a run, for the platform only
	"owner": "(SELECT a.owner_id::text FROM agents a WHERE a.name = r.agent)",
}

// NoValue is the value of a filter for a run without the value ("trigger=-").
const NoValue = "-"

// nullable are the fields a run may have no value of.
var nullable = map[string]bool{"polarity": true, "outcome": true, "outcome_source": true}

// FacetFields are the fields with values and counts, in the order the UI shows them.
var FacetFields = []string{"status", "category", "polarity", "outcome", "outcome_source", "agent", "scenario", "connection", "trigger", "model", "error", "owner"}

var categories = []string{"stuck", "running", "positive", "negative", "neutral", "failed", "conversation", "undeclared", "no_outcome"}

// Filter is the window and the filters of a request.
type Filter struct {
	From, To time.Time
	Loc      *time.Location
	// Relative is true for a period: the window ends now.
	Relative bool
	In, Out  map[string][]string
	Error    *bool

	// scoped is set by Scoped: the runs are of the agents of owners only
	scoped bool
	owners []uuid.UUID
}

// ParseFilter reads the window and the filters from the query: period or from and to, tz, a value
// list per field ("status=failed,invalid"), an exclusion with "!" ("agent!=builder"), error=true.
// NoValue stands for a run without the value: the facets give it as "", which a list cannot carry.
func ParseFilter(q url.Values, now time.Time) (Filter, error) {
	f := Filter{Loc: time.UTC, In: map[string][]string{}, Out: map[string][]string{}}
	if tz := q.Get("tz"); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil || strings.HasPrefix(tz, "Local") {
			return f, bad("bad_tz", "unknown time zone %q", tz)
		}
		f.Loc = loc
	}
	period, from, to := q.Get("period"), q.Get("from"), q.Get("to")
	switch {
	case period != "" && (from != "" || to != ""):
		return f, bad("bad_window", "period goes without from and to")
	case from != "" || to != "":
		var err error
		if f.From, err = time.Parse(time.RFC3339, from); err != nil {
			return f, bad("bad_window", "from is a time in RFC 3339")
		}
		if f.To, err = time.Parse(time.RFC3339, to); err != nil {
			return f, bad("bad_window", "to is a time in RFC 3339")
		}
		if !f.From.Before(f.To) {
			return f, bad("bad_window", "from is before to")
		}
	default:
		if period == "" {
			period = "24h"
		}
		d, ok := periods[period]
		if !ok {
			return f, bad("bad_window", "period is one of 15m, 1h, 24h, 7d, 30d, 90d")
		}
		f.From, f.To, f.Relative = now.Add(-d), now, true
	}
	for key, vals := range q {
		name, out := strings.CutSuffix(key, "!")
		switch name {
		case "period", "from", "to", "tz", "limit", "cursor", "since", "fields", "q", "group", "bucket":
			continue
		case "error":
			if out || len(vals) != 1 || (vals[0] != "true" && vals[0] != "false") {
				return f, bad("bad_filter", "error is true or false")
			}
			v := vals[0] == "true"
			f.Error = &v
			continue
		}
		if _, ok := fields[name]; !ok {
			return f, bad("bad_filter", "unknown filter %q", name)
		}
		var list []string
		for _, v := range vals {
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s == NoValue {
					list = append(list, "")
				} else if s != "" {
					list = append(list, s)
				}
			}
		}
		if len(list) == 0 {
			continue
		}
		if name == "category" {
			for _, c := range list {
				if !slices.Contains(categories, c) {
					return f, bad("bad_filter", "unknown category %q", c)
				}
			}
		}
		if out {
			f.Out[name] = append(f.Out[name], list...)
		} else {
			f.In[name] = append(f.In[name], list...)
		}
	}
	for name := range f.In {
		if len(f.Out[name]) > 0 {
			return f, bad("bad_filter", "%s is both kept and excluded", name)
		}
	}
	return f, nil
}

// Window is how long the window is.
func (f Filter) Window() time.Duration { return f.To.Sub(f.From) }

// query collects the arguments of a statement.
type query struct{ args []any }

func (q *query) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

// where is the condition of the window and the filters over runs r, by the columns of the covering
// index of the journal. skip leaves out the filter of one field: the counts of a field do not filter
// by the field itself. stuck are the ids of stuck runs, for the category.
func (f Filter) where(q *query, stuck []string, skip string) string {
	conds := []string{"r.received_at >= " + q.arg(f.From), "r.received_at < " + q.arg(f.To)}
	if f.scoped {
		conds = append(conds, "r.agent IN (SELECT name FROM agents WHERE owner_id = ANY("+q.arg(f.owners)+"::uuid[]))")
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys) // a stable statement for the same filters
	for _, name := range keys {
		if name == skip {
			continue
		}
		if len(f.In[name]) == 0 && len(f.Out[name]) == 0 {
			continue
		}
		col := fields[name]
		if name == "category" {
			col = categoryExpr(q, stuck)
		}
		if nullable[name] { // a run without the value has it as "": kept by NoValue, not excluded by another
			col = "coalesce(" + col + ", '')"
		}
		if in := f.In[name]; len(in) > 0 {
			conds = append(conds, col+" = ANY("+q.arg(in)+"::text[])")
		}
		if out := f.Out[name]; len(out) > 0 {
			conds = append(conds, "NOT ("+col+" = ANY("+q.arg(out)+"::text[]))")
		}
	}
	if f.Error != nil && skip != "error" {
		cond := errorExpr
		if !*f.Error {
			cond = "NOT (" + errorExpr + ")"
		}
		conds = append(conds, cond)
	}
	return strings.Join(conds, " AND ")
}

// errorExpr: a run has failed steps, or it finished not ok.
const errorExpr = "(r.failed_steps > 0 OR (r.state = 'done' AND r.status <> 'ok'))"
