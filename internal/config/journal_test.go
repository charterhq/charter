package config

import (
	"strings"
	"testing"
)

func TestJournalSettings(t *testing.T) {
	j, err := JournalSettings()
	if err != nil || j != (Journal{MaxBody: 262144, MaxRunBodies: 52428800}) {
		t.Fatalf("defaults %+v %v", j, err)
	}
	t.Setenv("CHARTER_JOURNAL_MAX_BODY", "1024")
	t.Setenv("CHARTER_JOURNAL_MAX_RUN_BODIES", "1073741824")
	t.Setenv("CHARTER_JOURNAL_BODIES", "off")
	if j, err = JournalSettings(); err != nil || j != (Journal{MaxBody: 1024, MaxRunBodies: 1073741824, BodiesOff: true}) {
		t.Fatalf("set %+v %v", j, err)
	}
	t.Setenv("CHARTER_JOURNAL_BODIES", "on")
	if j, err = JournalSettings(); err != nil || j.BodiesOff {
		t.Fatalf("on %+v %v", j, err)
	}
	for _, c := range []struct{ name, value string }{
		{"CHARTER_JOURNAL_MAX_BODY", "1023"}, {"CHARTER_JOURNAL_MAX_BODY", "16777217"}, {"CHARTER_JOURNAL_MAX_BODY", "x"},
		{"CHARTER_JOURNAL_MAX_RUN_BODIES", "1048575"}, {"CHARTER_JOURNAL_MAX_RUN_BODIES", "1073741825"},
		{"CHARTER_JOURNAL_BODIES", "yes"},
	} {
		t.Run(c.name+"="+c.value, func(t *testing.T) {
			t.Setenv(c.name, c.value)
			if _, err := JournalSettings(); err == nil || !strings.Contains(err.Error(), c.name) {
				t.Fatalf("%v", err)
			}
		})
	}
}
