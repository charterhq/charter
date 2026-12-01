package journal

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxBuckets is how many columns a histogram may have.
const maxBuckets = 5000

// histTop is how many agents a histogram grouped by agent names; the rest go to "other".
const histTop = 10

// Bucket is a column of the histogram: its start in the zone of the request and the runs by group.
type Bucket struct {
	T  time.Time        `json:"t"`
	By map[string]int64 `json:"by"`
}

// Histogram is the runs of the window by time; Bucket is the width of a column in seconds (a day or
// a week for long windows, from the local midnight).
type Histogram struct {
	Bucket  int64    `json:"bucket"`
	Buckets []Bucket `json:"buckets"`
}

// HistogramRequest asks for the runs of the window by group (status, category or agent) with an
// explicit width of a column in seconds, or zero for the width the server picks.
type HistogramRequest struct {
	Filter Filter
	Group  string
	Bucket int64
}

const (
	day  = 24 * 60 * 60
	week = 7 * day
)

// width is the column the server picks for a window.
func width(w time.Duration) int64 {
	switch {
	case w <= 2*time.Hour:
		return 60
	case w <= 24*time.Hour:
		return 600
	case w <= 7*24*time.Hour:
		return 3600
	case w <= 90*24*time.Hour:
		return day
	}
	return week
}

// ParseHistogram reads group and bucket next to the filter.
func ParseHistogram(f Filter, group, bucket string) (HistogramRequest, error) {
	req := HistogramRequest{Filter: f, Group: group}
	if req.Group == "" {
		req.Group = "status"
	}
	if !slices.Contains([]string{"status", "category", "agent"}, req.Group) {
		return req, bad("bad_group", "group is status, category or agent")
	}
	if bucket != "" {
		n, err := strconv.ParseInt(bucket, 10, 64)
		if err != nil || n < 1 {
			return req, bad("bad_bucket", "bucket is a number of seconds")
		}
		req.Bucket = n
	}
	return req, nil
}

// Histogram counts the runs of the window by column and group; empty columns are filled.
func (j *Reader) Histogram(ctx context.Context, req HistogramRequest) (Histogram, error) {
	f := req.Filter
	w := req.Bucket
	if w == 0 {
		w = width(f.Window())
	}
	if f.Window()/time.Duration(w)/time.Second > maxBuckets {
		return Histogram{}, bad("too_many_buckets", "the window has more than %d columns of %ds", maxBuckets, w)
	}
	starts := columns(f, w)
	h := Histogram{Bucket: w, Buckets: make([]Bucket, len(starts))}
	at := make(map[int64]int, len(starts))
	for i, t := range starts {
		h.Buckets[i] = Bucket{T: t, By: map[string]int64{}}
		at[t.Unix()] = i
	}
	type cell struct {
		t   time.Time
		key string
		n   int64
	}
	var cells []cell
	err := j.read(ctx, func(tx pgx.Tx) error {
		stuck, err := j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		q := &query{}
		cond := f.where(q, stuck, "")
		var col string
		switch {
		case w == day || w == week:
			unit := "day"
			if w == week {
				unit = "week"
			}
			tz := q.arg(f.Loc.String())
			col = `(date_trunc('` + unit + `', r.received_at AT TIME ZONE ` + tz + `) AT TIME ZONE ` + tz + `)`
		default:
			col = `date_bin(` + q.arg(strconv.FormatInt(w, 10)+" seconds") + `::interval, r.received_at, ` + q.arg(starts[0]) + `::timestamptz)`
		}
		var key string
		switch req.Group {
		case "status":
			key = `CASE WHEN r.state <> 'done' THEN 'running' ELSE coalesce(nullif(r.status, ''), 'ok') END`
		case "category":
			key = categoryExpr(q, stuck)
		default:
			key = "r.agent"
		}
		rows, err := tx.Query(ctx, `SELECT `+col+` AS t, `+key+` AS k, count(*) FROM runs r WHERE `+cond+` GROUP BY 1, 2`, q.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c cell
			if err := rows.Scan(&c.t, &c.key, &c.n); err != nil {
				return err
			}
			cells = append(cells, c)
		}
		return rows.Err()
	})
	if err != nil {
		return Histogram{}, err
	}
	if req.Group == "agent" {
		total := map[string]int64{}
		for _, c := range cells {
			total[c.key] += c.n
		}
		names := make([]string, 0, len(total))
		for k := range total {
			names = append(names, k)
		}
		slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(total[b], total[a]), cmp.Compare(a, b)) })
		if len(names) > histTop {
			rest := map[string]bool{}
			for _, k := range names[histTop:] {
				rest[k] = true
			}
			for i := range cells {
				if rest[cells[i].key] {
					cells[i].key = "other"
				}
			}
		}
	}
	for _, c := range cells {
		if i, ok := at[c.t.Unix()]; ok {
			h.Buckets[i].By[c.key] += c.n
		}
	}
	return h, nil
}

// columns are the starts of the columns over the window: a day and a week from the local midnight
// of the zone (a week from Monday), shorter widths on a grid from the local midnight of the first day.
func columns(f Filter, w int64) []time.Time {
	from := f.From.In(f.Loc)
	midnight := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, f.Loc)
	var out []time.Time
	switch w {
	case day, week:
		t := midnight
		step := 1
		if w == week {
			t = t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7))
			step = 7
		}
		for ; t.Before(f.To); t = t.AddDate(0, 0, step) {
			if !t.AddDate(0, 0, step).After(f.From) {
				continue
			}
			out = append(out, t)
		}
	default:
		d := time.Duration(w) * time.Second
		t := midnight.Add(f.From.Sub(midnight) / d * d)
		for ; t.Before(f.To); t = t.Add(d) {
			out = append(out, t)
		}
	}
	return out
}
