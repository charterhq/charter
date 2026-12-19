package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/config"
)

func TestScriptsSettings(t *testing.T) {
	clean(t)
	t.Setenv("CHARTER_RUNNER_LISTEN", ":8090")
	t.Setenv("CHARTER_RUNNER_TOKENS", "qa:runner-token-000000001,ops:runner-token-000000002")
	t.Setenv("CHARTER_SCRIPTS_DEFAULT_MEMORY", "128Mi")
	s, err := config.ScriptsSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.Listen != ":8090" || s.Runners["runner-token-000000001"] != "qa" || s.Default.Memory != 128<<20 ||
		s.QueueWait != 30*time.Second || s.Max.Timeout != 10*time.Minute || s.AgentCalls != 2 || s.MaxFiles != 1<<20 {
		t.Fatalf("settings: %+v", s)
	}
}

func TestScriptsSettingsRefuse(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"CHARTER_SCRIPTS_QUEUE_WAIT", "soon", "CHARTER_SCRIPTS_QUEUE_WAIT"},
		{"CHARTER_SCRIPTS_MAX_MEMORY", "1Ti", "CHARTER_SCRIPTS_MAX_MEMORY"},
		{"CHARTER_SCRIPTS_DEFAULT_TIMEOUT", "30m", "must not pass"},
		{"CHARTER_RUNNER_TOKENS", "qa:short", "at least 16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean(t)
			t.Setenv(tc.name, tc.value)
			if _, err := config.ScriptsSettings(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("same as api", func(t *testing.T) {
		clean(t)
		t.Setenv("CHARTER_API_TOKENS", "ops:shared-token-0000000001")
		t.Setenv("CHARTER_RUNNER_TOKENS", "qa:shared-token-0000000001")
		if _, err := config.ScriptsSettings(); err == nil || !strings.Contains(err.Error(), "also an API token") {
			t.Fatalf("got %v", err)
		}
	})
}
