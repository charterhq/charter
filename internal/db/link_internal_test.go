package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/outage"
)

// When the connections are cut: silence of any kind counts, a server that answers with a refusal is there, another
// server is noticed at once, and one that is only slow is not cut again and again.
func TestWatcher(t *testing.T) {
	at := time.Now()
	timeout, refused := look{err: context.DeadlineExceeded}, look{err: errors.New("dial tcp: i/o timeout")}
	one, two, busy := look{server: "one"}, look{server: "two"}, look{err: &pgconn.PgError{Code: "53300"}}
	for name, c := range map[string]struct {
		looks []look
		cuts  []bool
	}{
		"silent, each look in its way": {[]look{one, timeout, refused, refused}, []bool{false, false, false, true}},
		"a short silence":              {[]look{one, timeout, timeout, one}, []bool{false, false, false, false}},
		"another primary at once":      {[]look{one, timeout, two, two}, []bool{false, false, true, false}},
		"it became a standby":          {[]look{one, {server: "one", err: outage.ErrReadOnly}}, []bool{false, true}},
		"full, but there":              {[]look{one, busy, busy, busy, busy}, []bool{false, false, false, false, false}},
	} {
		var w watcher
		for i, l := range c.looks {
			if why, _ := w.after(l, at.Add(time.Duration(i)*lookEvery)); (why != "") != c.cuts[i] {
				t.Errorf("%s: look %d: %q", name, i+1, why)
			}
		}
	}
	// what was connected after the last look that found nobody is connected to the new server, and stays
	next := watcher{}
	for i, l := range []look{one, timeout, two} {
		if why, before := next.after(l, at.Add(time.Duration(i)*lookEvery)); why != "" && !before.Equal(at.Add(lookEvery)) {
			t.Errorf("connections made before %s are cut", before.Sub(at))
		}
	}
	var w watcher
	cuts := 0
	for s := 0; s < 300; s += 3 {
		if why, _ := w.after(timeout, at.Add(time.Duration(s)*time.Second)); why != "" {
			cuts++
		}
	}
	if cuts != 4 { // at 6, 36, 96 and 216 seconds
		t.Errorf("%d cuts in five minutes of silence", cuts)
	}
}
