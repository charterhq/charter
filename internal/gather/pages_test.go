package gather_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/gather"
)

// store gives records 1..n by pages of 50, told by an offset, a number or a cursor.
func store(t *testing.T, n int, total bool, args json.RawMessage) json.RawMessage {
	t.Helper()
	var a struct {
		Offset int
		Page   *int
		Cursor string
	}
	if err := json.Unmarshal(args, &a); err != nil {
		t.Fatal(err)
	}
	from := a.Offset
	if a.Page != nil {
		from = (*a.Page - 1) * 50
	}
	if a.Cursor != "" {
		_, _ = fmt.Sscanf(a.Cursor, "c%d", &from)
	}
	out := map[string]any{"rows": []any{}}
	var rows []any
	for i := from + 1; i <= min(from+50, n); i++ {
		rows = append(rows, map[string]any{"id": i})
	}
	if rows != nil {
		out["rows"] = rows
	}
	if total {
		out["total"] = n
	}
	if from+50 < n {
		out["next"] = fmt.Sprintf("c%d", from+50)
	}
	b, _ := json.Marshal(out)
	return b
}

func TestPages(t *testing.T) {
	offset, number, next := &gather.Pages{Offset: &gather.PageArg{Arg: "offset"}}, &gather.Pages{Number: &gather.PageArg{Arg: "page"}},
		&gather.Pages{Next: &gather.PageNext{Arg: "cursor", From: "$.next"}}
	for name, tc := range map[string]struct {
		pages    *gather.Pages
		n, max   int
		total    bool
		calls    int
		count    int
		complete bool
		why      string
	}{
		"by offset":                  {offset, 209, 500, true, 5, 209, true, ""},
		"by number":                  {number, 209, 500, true, 5, 209, true, ""},
		"by cursor":                  {next, 209, 500, true, 5, 209, true, ""},
		"more than wanted":           {offset, 5000, 500, true, 10, 500, false, gather.WhyLimit},
		"more, not by whole pages":   {number, 5000, 120, true, 3, 120, false, gather.WhyLimit},
		"exactly max":                {offset, 100, 100, true, 2, 100, true, ""},
		"no total, an empty page":    {offset, 209, 500, false, 6, 209, true, ""},
		"no total, the last cursor":  {next, 209, 500, false, 5, 209, true, ""},
		"no total, cut":              {offset, 5000, 100, false, 2, 100, false, gather.WhyUnknownTotal},
		"no total, cut, a next page": {next, 5000, 100, false, 2, 100, false, gather.WhyLimit},
		"nothing":                    {offset, 0, 100, true, 1, 0, true, ""},
	} {
		s := gather.Source{ID: "a", Function: "s.f", Max: tc.max, Total: "$.total", Pages: tc.pages, Items: gather.Items{Path: "$.rows[*]", Key: "$.id"}}
		if got := s.Check(); got != nil {
			t.Fatalf("%s: %v", name, got)
		}
		r, calls := s.Read(), 0
		for more := true; more; {
			var err error
			if more, err = r.Page(store(t, tc.n, tc.total, r.Args())); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if calls++; calls > 30 {
				t.Fatalf("%s: no end", name)
			}
		}
		got, err := r.Result()
		if err != nil || calls != tc.calls || got.Count != tc.count || got.Complete != tc.complete || got.Why != tc.why {
			t.Errorf("%s: %d calls, %d records, complete %v %q, %v", name, calls, got.Count, got.Complete, got.Why, err)
		}
		if n := len(got.Items); n > 0 && fmt.Sprint(got.Items[n-1]) != fmt.Sprintf("map[id:%d]", n) {
			t.Errorf("%s: the last record is %v", name, got.Items[n-1])
		}
	}
}

// A list that moves between two pages shows a record twice, and the one that slipped away is not passed over in silence.
func TestPagesMoving(t *testing.T) {
	s := gather.Source{ID: "a", Function: "s.f", Max: 10, Total: "$.total", Pages: &gather.Pages{Offset: &gather.PageArg{Arg: "o"}}, Items: gather.Items{Path: "$.r[*]", Key: "$.id"}}
	r := s.Read()
	for i, page := range []string{`{"total":4,"r":[{"id":1},{"id":2}]}`, `{"total":4,"r":[{"id":2},{"id":3}]}`, `{"total":4,"r":[]}`} {
		if more, err := r.Page(json.RawMessage(page)); err != nil || more != (i < 2) {
			t.Fatalf("page %d: %v %v", i, more, err)
		}
	}
	if got, err := r.Result(); err != nil || got.Count != 3 || got.Complete || got.Why != gather.WhyPage {
		t.Errorf("%+v %v", got, err)
	}
}

// A function that does not turn pages the way the package says is an error and not a long list of one page.
func TestPagesThatDoNotTurn(t *testing.T) {
	for name, p := range map[string]*gather.Pages{"offset": {Offset: &gather.PageArg{Arg: "o"}}, "next": {Next: &gather.PageNext{Arg: "c", From: "$.next"}}} {
		r := gather.Source{ID: "a", Function: "s.f", Max: 10, Pages: p, Items: gather.Items{Path: "$.r[*]"}}.Read()
		const page = `{"next":"x","r":[{"id":1},{"id":2}]}`
		if more, err := r.Page(json.RawMessage(page)); err != nil || !more {
			t.Fatalf("%s: %v %v", name, more, err)
		}
		if _, err := r.Page(json.RawMessage(page)); err == nil || !strings.Contains(err.Error(), "the same as the one before") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
