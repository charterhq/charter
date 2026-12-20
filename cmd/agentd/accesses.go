package main

import (
	"strconv"
	"time"

	"github.com/charterhq/charter/internal/config"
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
