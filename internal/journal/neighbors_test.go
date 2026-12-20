package journal_test

import (
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// Five runs before and five after of the same object or conversation, nearest first.
func TestNeighbors(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	set := func(id, objectKey, envelope string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET object_key = $2, envelope = $3::jsonb WHERE id = $1::uuid`, id, objectKey, envelope); err != nil {
			t.Fatal(err)
		}
	}
	// 13 runs of object o1 an hour apart, the 8th from the oldest is the one opened
	var obj []string
	for i := 13; i >= 1; i-- {
		id := s.add(run{Ago: time.Duration(i) * time.Hour})
		set(id, "o1", `{}`)
		obj = append(obj, id)
	}
	other := s.add(run{Ago: 90 * time.Minute}) // another object
	set(other, "o2", `{}`)
	beta := s.add(run{Agent: "beta", Ago: 150 * time.Minute}) // the same key of another agent
	set(beta, "o1", `{}`)

	n, err := s.j.For(everything).Neighbors(ctx, obj[7])
	if err != nil {
		t.Fatal(err)
	}
	want := func(name string, got []journal.Run, ids ...string) {
		t.Helper()
		if len(got) != len(ids) {
			t.Fatalf("%s: %d runs, want %d", name, len(got), len(ids))
		}
		for i, r := range got {
			if r.ID != ids[i] {
				t.Fatalf("%s[%d] = %s, want %s", name, i, r.ID, ids[i])
			}
		}
	}
	if n.By == nil || *n.By != (journal.NeighborKey{Kind: "object", Key: "o1"}) {
		t.Fatalf("by %+v", n.By)
	}
	want("before", n.Before, obj[6], obj[5], obj[4], obj[3], obj[2])
	want("after", n.After, obj[8], obj[9], obj[10], obj[11], obj[12])

	// a conversation: only its runs, not the other conversation of the same object
	var conv []string
	for i := 3; i >= 1; i-- {
		id := s.add(run{Ago: time.Duration(i) * time.Minute})
		set(id, "o3", `{"conversation":{"id":"c1"}}`)
		conv = append(conv, id)
	}
	c2 := s.add(run{Ago: 150 * time.Second})
	set(c2, "o3", `{"conversation":{"id":"c2"}}`)
	if n, err = s.j.For(everything).Neighbors(ctx, conv[1]); err != nil {
		t.Fatal(err)
	}
	if n.By == nil || *n.By != (journal.NeighborKey{Kind: "conversation", Key: "c1"}) {
		t.Fatalf("by %+v", n.By)
	}
	want("conversation before", n.Before, conv[0])
	want("conversation after", n.After, conv[2])

	// a run of neither has none
	alone := s.add(run{})
	if n, err = s.j.For(everything).Neighbors(ctx, alone); err != nil || len(n.Before)+len(n.After) != 0 || n.By != nil {
		t.Fatalf("alone: %+v %v", n, err)
	}
	if _, err = s.j.For(everything).Neighbors(ctx, "00000000-0000-4000-8000-999999999999"); err != journal.ErrNotFound {
		t.Fatalf("no run: %v", err)
	}
}
