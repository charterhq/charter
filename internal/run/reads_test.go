package run

import (
	"context"
	"errors"
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

// An evaluation numbers what its case read and finds an answer kept whole by its number only.
func TestMemSinkReads(t *testing.T) {
	ctx := context.Background()
	m := &memSink{left: 12}
	call := driver.ReadCall{Tool: "crm.list", Args: []byte(`{"q":"x"}`)}
	a, _ := m.Keep(ctx, call, []byte(`"shown"`), 7, false)
	b, _ := m.Keep(ctx, call, []byte(`"ab"`), 4, true)
	c, _ := m.Keep(ctx, call, []byte(`"too long"`), 4, true)
	if a.N != 1 || b.N != 2 || c.N != 3 || a.SHA256 != nil || b.SHA256 == nil || c.SHA256 != nil {
		t.Fatalf("kept %+v %+v %+v", a, b, c)
	}
	if _, text, err := m.Find(ctx, 2); err != nil || string(text) != `"ab"` {
		t.Fatalf("s2: %q %v", text, err)
	}
	for n, want := range map[int]error{1: driver.ErrNotWhole, 3: driver.ErrNotWhole, 0: driver.ErrNoRef, 4: driver.ErrNoRef} {
		if _, _, err := m.Find(ctx, n); !errors.Is(err, want) {
			t.Errorf("s%d: %v, want %v", n, err, want)
		}
	}
	rows := m.rows()
	if rows[1].seen() != `{"answer":"ab","ref":"s2"}` || rows[0].seen() != `"shown"` || !rows[2].Cut {
		t.Fatalf("seen %q %q %+v", rows[1].seen(), rows[0].seen(), rows[2])
	}
	if s := m.sources(); s[0].Args["q"] != "x" {
		t.Fatalf("sources %+v", s)
	}
}
