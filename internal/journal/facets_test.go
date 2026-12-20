package journal_test

import (
	"fmt"
	"testing"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

func counts(f journal.Facet) map[string]int64 {
	out := map[string]int64{}
	for _, v := range f.Values {
		out[v.Value] = v.Count
	}
	return out
}

// A field counts over every filter but its own; the top 20 come with the rest as other; picked values
// always come; q searches the values; fields asks for some.
func TestFacets(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	for i := range 3 {
		s.add(run{Agent: "alpha", Scenario: fmt.Sprintf("s%d", i)})
	}
	s.add(run{Agent: "beta", Status: "failed", Scenario: "s0"})
	for i := range 25 { // more scenarios than the top
		s.add(run{Agent: "gamma", Scenario: fmt.Sprintf("x%02d", i)})
	}
	s.add(run{Agent: "gamma", Scenario: "x00"})

	f, err := s.j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, "agent=alpha")})
	if err != nil {
		t.Fatal(err)
	}
	if c := counts(f.Fields["agent"]); c["alpha"] != 3 || c["beta"] != 1 || c["gamma"] != 26 {
		t.Fatalf("agent without its own filter %v", c)
	}
	if c := counts(f.Fields["status"]); c["ok"] != 3 || len(c) != 1 {
		t.Fatalf("status under agent=alpha %v", c)
	}
	if c := counts(f.Fields["error"]); c["false"] != 3 {
		t.Fatalf("error %v", c)
	}

	f, err = s.j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, "agent=gamma&scenario=x24,nothing"), Fields: []string{"scenario"}})
	if err != nil {
		t.Fatal(err)
	}
	sc := f.Fields["scenario"]
	if len(f.Fields) != 1 {
		t.Fatalf("fields %v", f.Fields)
	}
	c := counts(sc)
	// the top: x00 with 2, then 19 of the rest by name; x24 is picked, so it comes with its count; nothing – with zero
	if c["x00"] != 2 || c["x24"] != 1 || c["nothing"] != 0 || len(sc.Values) != 22 {
		t.Fatalf("scenario values %d: %v", len(sc.Values), c)
	}
	var shown int64
	for _, v := range sc.Values {
		shown += v.Count
	}
	if shown+sc.Other != 26 {
		t.Fatalf("shown %d + other %d, want 26", shown, sc.Other)
	}

	f, err = s.j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, ""), Fields: []string{"agent"}, Q: "AM"})
	if err != nil {
		t.Fatal(err)
	}
	if c := counts(f.Fields["agent"]); len(c) != 1 || c["gamma"] != 26 {
		t.Fatalf("q=AM %v", c)
	}
	if _, err := s.j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, ""), Fields: []string{"color"}}); err == nil {
		t.Fatal("an unknown field passed")
	}
}
