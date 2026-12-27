package config

import "testing"

func TestModelWindows(t *testing.T) {
	t.Setenv("CHARTER_MODEL_WINDOWS", "")
	if m, err := ModelWindows(); err != nil || m != nil {
		t.Fatalf("not set: %v %v", m, err)
	}
	t.Setenv("CHARTER_MODEL_WINDOWS", `{"fast":128000,"*":32000}`)
	if m, err := ModelWindows(); err != nil || m["fast"] != 128000 || m["*"] != 32000 {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{`128000`, `{"fast":"128k"}`, `{"fast":128}`} {
		t.Setenv("CHARTER_MODEL_WINDOWS", bad)
		if _, err := ModelWindows(); err == nil {
			t.Errorf("%s is taken", bad)
		}
	}
}
