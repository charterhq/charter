package config

import (
	"fmt"
	"strconv"
	"strings"
)

// Journal is how the journal keeps the bodies of steps.
type Journal struct {
	// MaxBody is the limit of the input and of the output of one step, in bytes, after masking.
	MaxBody int
	// MaxRunBodies is the limit of all bodies of one run, in bytes.
	MaxRunBodies int
	// BodiesOff stops writing new bodies for the whole installation.
	BodiesOff bool
}

// JournalSettings reads CHARTER_JOURNAL_MAX_BODY, CHARTER_JOURNAL_MAX_RUN_BODIES and
// CHARTER_JOURNAL_BODIES. A wrong value is an error that names the variable.
func JournalSettings() (Journal, error) {
	var j Journal
	var err error
	if j.MaxBody, err = bytesVar("CHARTER_JOURNAL_MAX_BODY", 262144, 1024, 16777216); err != nil {
		return Journal{}, err
	}
	if j.MaxRunBodies, err = bytesVar("CHARTER_JOURNAL_MAX_RUN_BODIES", 52428800, 1048576, 1073741824); err != nil {
		return Journal{}, err
	}
	switch v := strings.TrimSpace(Env("CHARTER_JOURNAL_BODIES")); v {
	case "", "on":
	case "off":
		j.BodiesOff = true
	default:
		return Journal{}, fmt.Errorf("CHARTER_JOURNAL_BODIES must be on or off, got %q", v)
	}
	return j, nil
}

func bytesVar(name string, def, lo, hi int) (int, error) {
	v := strings.TrimSpace(Env(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be a number of bytes from %d to %d, got %q", name, lo, hi, v)
	}
	return n, nil
}
