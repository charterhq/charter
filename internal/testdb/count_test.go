package testdb

import (
	"testing"

	"github.com/charterhq/charter/internal/tenant"
)

func TestCounted(t *testing.T) {
	pool := New(t)
	var c Counter
	p := Counted(t, pool, &c)
	ctx := tenant.Background()
	if _, err := p.Exec(ctx, `SELECT 1`); err != nil { // the label of the connection goes first
		t.Fatal(err)
	}
	mark := c.N()
	for range 3 {
		if _, err := p.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	if n := c.Since(mark); n != 3 {
		t.Fatalf("counted %d queries, want 3 (the pool apart is not counted)", n)
	}
}
