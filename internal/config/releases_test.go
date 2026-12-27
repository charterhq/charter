package config

import "testing"

func TestReleaseCheck(t *testing.T) {
	for _, c := range []struct {
		in      string
		on, bad bool
	}{{"", true, false}, {"on", true, false}, {"off", false, false}, {"false", false, true}, {"Off", false, true}} {
		t.Setenv("CHARTER_RELEASE_CHECK", c.in)
		on, err := ReleaseCheck()
		if on != c.on || (err != nil) != c.bad {
			t.Errorf("%q: %v, %v", c.in, on, err)
		}
	}
}
