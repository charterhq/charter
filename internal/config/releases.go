package config

import (
	"fmt"
	"strings"
)

// ReleaseCheck says whether the core asks which releases of Charter are out (CHARTER_RELEASE_CHECK, on by default).
func ReleaseCheck() (bool, error) {
	switch v := strings.TrimSpace(Env("CHARTER_RELEASE_CHECK")); v {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, fmt.Errorf("CHARTER_RELEASE_CHECK is on or off, got %q", v)
	}
}

// Folder is the folder of an installation made by the installer, on its host (CHARTER_FOLDER); "" – made another way.
func Folder() string { return strings.TrimSpace(Env("CHARTER_FOLDER")) }
