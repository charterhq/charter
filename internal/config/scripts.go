package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ScriptLimits are limits of one call of a package script.
type ScriptLimits struct {
	Timeout, CPU   time.Duration
	Memory, Output int64
}

// Scripts are the settings of package scripts and their runners (contracts/config.md of spec 014).
type Scripts struct {
	// Listen is the address of the runner listener; empty – no scripts on this installation.
	Listen string
	// Runners map a runner token to its pool.
	Runners map[string]string
	// QueueWait is how long a call waits for a runner; AgentCalls bounds the calls of one agent at once.
	QueueWait  time.Duration
	AgentCalls int
	// MaxArgs bounds the arguments of a call, MaxFiles the folder of a script.
	MaxArgs, MaxFiles int64
	// Default limits of a function that names none, and the ceilings a package may not pass.
	Default, Max ScriptLimits
	// Proxy limits of one call (S5).
	ProxyRequests             int
	ProxyResponse, ProxyTotal int64
	ProxyTimeout              time.Duration
}

// ScriptsSettings reads CHARTER_RUNNER_* and CHARTER_SCRIPTS_*. A runner token equal to an API token
// is an error: a runner would get the API.
func ScriptsSettings() (Scripts, error) {
	s := Scripts{Listen: strings.TrimSpace(Env("CHARTER_RUNNER_LISTEN"))}
	var err error
	if s.Runners, err = tokensFrom("CHARTER_RUNNER_TOKENS"); err != nil {
		return Scripts{}, err
	}
	api, err := Tokens()
	if err != nil {
		return Scripts{}, err
	}
	for tok, pool := range s.Runners {
		if _, same := api[tok]; same {
			return Scripts{}, fmt.Errorf("CHARTER_RUNNER_TOKENS: the token of pool %q is also an API token", pool)
		}
	}
	durs := []struct {
		name     string
		def, max time.Duration
		into     *time.Duration
	}{
		{"CHARTER_SCRIPTS_QUEUE_WAIT", 30 * time.Second, 10 * time.Minute, &s.QueueWait},
		{"CHARTER_SCRIPTS_DEFAULT_TIMEOUT", time.Minute, time.Hour, &s.Default.Timeout},
		{"CHARTER_SCRIPTS_MAX_TIMEOUT", 10 * time.Minute, time.Hour, &s.Max.Timeout},
		{"CHARTER_SCRIPTS_DEFAULT_CPU", 30 * time.Second, time.Hour, &s.Default.CPU},
		{"CHARTER_SCRIPTS_MAX_CPU", 10 * time.Minute, time.Hour, &s.Max.CPU},
		{"CHARTER_SCRIPTS_PROXY_TIMEOUT", 30 * time.Second, 10 * time.Minute, &s.ProxyTimeout},
	}
	for _, d := range durs {
		if *d.into, err = durationVar(d.name, d.def, time.Second, d.max); err != nil {
			return Scripts{}, err
		}
	}
	sizes := []struct {
		name        string
		def, lo, hi int64
		into        *int64
	}{
		{"CHARTER_SCRIPTS_MAX_ARGS", 256 << 10, 1 << 10, 1 << 20, &s.MaxArgs},
		{"CHARTER_SCRIPTS_MAX_FILES", 1 << 20, 1 << 10, 2 << 20, &s.MaxFiles},
		{"CHARTER_SCRIPTS_DEFAULT_MEMORY", 256 << 20, 16 << 20, 16 << 30, &s.Default.Memory},
		{"CHARTER_SCRIPTS_MAX_MEMORY", 1 << 30, 16 << 20, 16 << 30, &s.Max.Memory},
		{"CHARTER_SCRIPTS_DEFAULT_OUTPUT", 1 << 20, 1 << 10, 16 << 20, &s.Default.Output},
		{"CHARTER_SCRIPTS_MAX_OUTPUT", 4 << 20, 1 << 10, 16 << 20, &s.Max.Output},
		{"CHARTER_SCRIPTS_PROXY_RESPONSE", 8 << 20, 1 << 10, 256 << 20, &s.ProxyResponse},
		{"CHARTER_SCRIPTS_PROXY_TOTAL", 32 << 20, 1 << 10, 1 << 30, &s.ProxyTotal},
	}
	for _, z := range sizes {
		if *z.into, err = sizeVar(z.name, z.def, z.lo, z.hi); err != nil {
			return Scripts{}, err
		}
	}
	ints := []struct {
		name        string
		def, lo, hi int
		into        *int
	}{
		{"CHARTER_SCRIPTS_AGENT_CALLS", 2, 1, 1000, &s.AgentCalls},
		{"CHARTER_SCRIPTS_PROXY_REQUESTS", 50, 1, 10000, &s.ProxyRequests},
	}
	for _, n := range ints {
		v := strings.TrimSpace(Env(n.name))
		*n.into = n.def
		if v == "" {
			continue
		}
		k, err := strconv.Atoi(v)
		if err != nil || k < n.lo || k > n.hi {
			return Scripts{}, fmt.Errorf("%s must be a number from %d to %d, got %q", n.name, n.lo, n.hi, v)
		}
		*n.into = k
	}
	if s.Default.Timeout > s.Max.Timeout || s.Default.CPU > s.Max.CPU || s.Default.Memory > s.Max.Memory || s.Default.Output > s.Max.Output {
		return Scripts{}, fmt.Errorf("CHARTER_SCRIPTS_DEFAULT_* must not pass CHARTER_SCRIPTS_MAX_*")
	}
	return s, nil
}

func durationVar(name string, def, lo, hi time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(Env(name))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < lo || d > hi {
		return 0, fmt.Errorf("%s must be a duration from %s to %s, got %q", name, lo, hi, v)
	}
	return d, nil
}

// ParseSize reads a size in bytes with an optional suffix Ki, Mi or Gi.
func ParseSize(v string) (int64, error) {
	v = strings.TrimSpace(v)
	mul := int64(1)
	for _, u := range []struct {
		s string
		m int64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}} {
		if strings.HasSuffix(v, u.s) {
			v, mul = strings.TrimSuffix(v, u.s), u.m
			break
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("not a size: %q", v)
	}
	return n * mul, nil
}

func sizeVar(name string, def, lo, hi int64) (int64, error) {
	v := strings.TrimSpace(Env(name))
	if v == "" {
		return def, nil
	}
	n, err := ParseSize(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be a size from %d to %d bytes (suffix Ki, Mi or Gi allowed), got %q", name, lo, hi, v)
	}
	return n, nil
}
