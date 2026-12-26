package integration

import "testing"

func TestSwitchesOff(t *testing.T) {
	y := &System{Name: "tracker", Owner: OwnerFile, AnyTool: true, Functions: map[string]SystemFunction{
		"assign": {Effect: EffectChange}, "close": {Effect: EffectChange, Listed: true}, "read": {Effect: EffectRead, Listed: true}}}
	on, off := func(e string) *Choice { return &Choice{On: true, Effect: e} }, &Choice{Effect: EffectChange}
	for _, c := range []struct {
		name, fn, effect string
		known, closed    bool
		choice           *Choice
		want             string
	}{
		{"described", "assign", EffectChange, false, false, nil, ""},
		{"described and off", "assign", EffectChange, false, false, off, OffOwner},
		{"a read is on when it comes", "read", EffectRead, false, false, nil, ""},
		{"a change shown first", "close", EffectChange, true, false, nil, ""},
		{"a change that came later", "close", EffectChange, false, false, nil, OffNew},
		{"a new one switched on", "close", EffectChange, false, false, on(EffectChange), ""},
		{"a read that changes now", "read", EffectChange, false, false, nil, OffNew},
		{"the word was for a read", "read", EffectChange, false, false, on(EffectRead), OffNew},
		{"off holds whatever it does", "read", EffectRead, false, false, off, OffOwner},
		{"known and off", "close", EffectChange, true, false, off, OffOwner},
		{"the administrator is stronger", "close", EffectChange, true, true, on(EffectChange), OffOrganization},
		{"gone from the server and known", "gone", EffectChange, true, false, nil, ""},
	} {
		w := Switches{Closed: map[string]bool{c.fn: c.closed}, Known: map[string]bool{c.fn: c.known}}
		if c.choice != nil {
			w.Choices = map[string]Choice{c.fn: *c.choice}
		}
		if got := w.Off(y, c.fn, c.effect); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
