package journal_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// Pages by the cursor neither repeat nor miss a run, also when new runs arrive between pages.
func TestFeedCursor(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	var all []string
	for i := range 25 {
		all = append(all, s.add(run{Ago: time.Duration(i+1) * time.Minute}))
	}
	// several runs at the same moment: the id breaks the tie
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET received_at = date_trunc('second', now()) - interval '30 minutes' WHERE id = ANY($1::uuid[])`, all[5:10]); err != nil {
		t.Fatal(err)
	}
	var seen []string
	cursor := ""
	for page := 0; ; page++ {
		f, err := s.j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, ""), Limit: 7, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ids(f)...)
		if page == 0 {
			s.add(run{Ago: time.Second}) // a newer run comes between pages: it is not in the older pages
		}
		if f.NextCursor == nil {
			break
		}
		cursor = *f.NextCursor
	}
	got := slices.Clone(seen)
	slices.Sort(got)
	want := slices.Clone(all)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("pages gave %d runs (%d distinct), want %d", len(seen), len(slices.Compact(got)), len(all))
	}

	for _, bad := range []string{"%%%", "bm90LWEtY3Vyc29y"} {
		_, err := s.j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, ""), Limit: 7, Cursor: bad})
		var br *journal.BadRequest
		if !errors.As(err, &br) || br.Code != "bad_cursor" {
			t.Fatalf("cursor %q: %v", bad, err)
		}
	}
}

// since: what changed after since − 15s, plus the runs stuck now; live updates watch up to 24 hours.
func TestFeedSince(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	opt := journal.Options{RescueAfter: 10 * time.Minute}
	quiet := s.add(run{Ago: time.Hour})
	stuck := s.add(run{Ago: time.Hour, State: "model", StateChangedAgo: time.Hour})
	changed := s.add(run{Ago: time.Hour})
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET updated_at = now() WHERE id = $1`, changed); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-5 * time.Second)
	f, err := journal.New(s.pool, opt).For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, ""), Limit: 50, Since: &since})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(f)
	if !slices.Contains(got, stuck) || !slices.Contains(got, changed) || slices.Contains(got, quiet) {
		t.Fatalf("since gave %v; stuck %s, changed %s, quiet %s", got, stuck, changed, quiet)
	}
	for q, code := range map[string]string{"period=7d": "live_window"} {
		_, err := s.j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, q), Limit: 50, Since: &since})
		var br *journal.BadRequest
		if !errors.As(err, &br) || br.Code != code {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_, err = s.j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, ""), Limit: 50, Since: &since, Cursor: "x"})
	var br *journal.BadRequest
	if !errors.As(err, &br) || br.Code != "bad_cursor" {
		t.Fatalf("since with a cursor: %v", err)
	}
}
