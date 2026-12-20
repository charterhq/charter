package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/trial"
)

// accessRate is CHARTER_ACCESS_RATE: requests an hour of one access of an integration; 0 is the default.
func accessRate() int {
	n, err := strconv.Atoi(config.Env("CHARTER_ACCESS_RATE"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// accessCheckTimeout is CHARTER_ACCESS_CHECK_TIMEOUT: the check of a key an owner enters; 0 is 10s.
func accessCheckTimeout() time.Duration {
	d, err := time.ParseDuration(config.Env("CHARTER_ACCESS_CHECK_TIMEOUT"))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// trialSettings are CHARTER_TRIAL_CALLS – calls of one trial of a draft, 5 by default – and
// CHARTER_TRIAL_TIMEOUT – the trial whole, 60s by default, under the timeout of a step.
// canarySettings are CHARTER_CANARY_FAILS – runs in a row that fail before an integration is broken, 3
// by default – CHARTER_CANARY_EVERY – how often the canaries of an integration run, 15m – and
// CHARTER_CANARY_TIMEOUT – a run of the canaries of an integration whole, 60s, under the step timeout.
func canarySettings(step time.Duration) (int, time.Duration, time.Duration, error) {
	fails, every, timeout := trial.DefaultCanaryFails, trial.DefaultCanaryEvery, trial.DefaultTimeout
	if v := config.Env("CHARTER_CANARY_FAILS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return 0, 0, 0, fmt.Errorf("CHARTER_CANARY_FAILS must be a number from 1 to 100, got %q", v)
		}
		fails = n
	}
	if v := config.Env("CHARTER_CANARY_EVERY"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return 0, 0, 0, fmt.Errorf("CHARTER_CANARY_EVERY must be a duration of a minute or more, got %q", v)
		}
		every = d
	}
	if v := config.Env("CHARTER_CANARY_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return 0, 0, 0, fmt.Errorf("CHARTER_CANARY_TIMEOUT must be a duration of a second or more, got %q", v)
		}
		timeout = d
	}
	if timeout >= step {
		return 0, 0, 0, fmt.Errorf("CHARTER_CANARY_TIMEOUT (%s) must be under CHARTER_STEP_TIMEOUT (%s)", timeout, step)
	}
	return fails, every, timeout, nil
}

func trialSettings(step time.Duration) (int, time.Duration, error) {
	calls, timeout := trial.DefaultCalls, trial.DefaultTimeout
	if v := config.Env("CHARTER_TRIAL_CALLS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			return 0, 0, fmt.Errorf("CHARTER_TRIAL_CALLS must be a number from 1 to 50, got %q", v)
		}
		calls = n
	}
	if v := config.Env("CHARTER_TRIAL_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return 0, 0, fmt.Errorf("CHARTER_TRIAL_TIMEOUT must be a duration of a second or more, got %q", v)
		}
		timeout = d
	}
	if timeout >= step {
		return 0, 0, fmt.Errorf("CHARTER_TRIAL_TIMEOUT (%s) must be under CHARTER_STEP_TIMEOUT (%s)", timeout, step)
	}
	return calls, timeout, nil
}
