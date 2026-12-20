package journal_test

import (
	"errors"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

func TestParseFilterErrors(t *testing.T) {
	for q, code := range map[string]string{
		"period=2h":                                         "bad_window",
		"period=24h&from=2026-01-01T00:00:00Z":              "bad_window",
		"from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z": "bad_window",
		"from=yesterday&to=2026-01-01T00:00:00Z":            "bad_window",
		"tz=Mars/Base":                                      "bad_tz",
		"color=red":                                         "bad_filter",
		"agent=a&agent!=a":                                  "bad_filter",
		"category=happy":                                    "bad_filter",
		"error=maybe":                                       "bad_filter",
	} {
		v, _ := url.ParseQuery(q)
		_, err := journal.ParseFilter(v, time.Now())
		var br *journal.BadRequest
		if !errors.As(err, &br) || br.Code != code {
			t.Errorf("%s: %v, want %s", q, err, code)
		}
	}
	f := filter(t, "tz=Europe/Berlin&period=7d")
	if f.Loc.String() != "Europe/Berlin" || f.Window() != 7*24*time.Hour || !f.Relative {
		t.Fatalf("filter %+v", f)
	}
	if f := filter(t, ""); f.Window() != 24*time.Hour {
		t.Fatalf("default window %v", f.Window())
	}
}

// The window is by received_at; values by comma, exclusion with "!", error=true.
func TestFilters(t *testing.T) {
	s := newStand(t, journal.Options{})
	a := s.add(run{})
	b := s.add(run{Agent: "beta", Status: "failed"})
	c := s.add(run{Agent: "gamma", FailedSteps: 2})
	d := s.add(run{Agent: "beta", Model: "m2"})
	old := s.add(run{Ago: 48 * time.Hour})
	if _, err := s.pool.Exec(tenant.Background(), `UPDATE runs SET trigger_type = '', model = '' WHERE id = $1`, d); err != nil {
		t.Fatal(err)
	}
	feed := func(q string) []string {
		t.Helper()
		f, err := s.j.For(everything).Feed(tenant.Background(), journal.FeedRequest{Filter: filter(t, q), Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		got := ids(f)
		slices.Sort(got)
		return got
	}
	sorted := func(v ...string) []string { slices.Sort(v); return v }
	for q, want := range map[string][]string{
		"":                     sorted(a, b, c, d),
		"period=7d":            sorted(a, b, c, d, old),
		"agent=beta,gamma":     sorted(b, c, d),
		"agent!=beta":          sorted(a, c),
		"agent=beta&model!=m2": sorted(b, d),
		"error=true":           sorted(b, c),
		"error=false":          sorted(a, d),
		"status=failed":        sorted(b),
		"category=failed":      sorted(b),
		"category=undeclared":  sorted(a, c, d),
		"trigger=message":      nil,
		"trigger=-":            sorted(d),
		"trigger!=-":           sorted(a, b, c),
		"model=-,m2":           sorted(d),
		"trigger=-,event":      sorted(a, b, c, d),
	} {
		if got := feed(q); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", q, got, want)
		}
	}
}
