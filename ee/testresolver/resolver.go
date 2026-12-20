//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

// Package testresolver is a resolver of entitlements for the tests of a build with the ee tag: it proves
// that code outside the core changes the answers of the core. CHARTER_ENTITLEMENTS=test chooses it;
// CHARTER_TEST_ENTITLEMENTS_OFF lists the names it turns off, comma-separated.
package testresolver

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
)

// Name is the name of the resolver.
const Name = "test"

// OffEnv lists the names the resolver turns off.
const OffEnv = "CHARTER_TEST_ENTITLEMENTS_OFF"

func init() {
	entitlement.Provide(Name, func(env entitlement.Env) (entitlement.Resolver, error) {
		off := map[string]bool{}
		for _, n := range strings.Split(env.Getenv(OffEnv), ",") {
			if n = strings.TrimSpace(n); n != "" {
				off[n] = true
			}
		}
		return resolver{off: off}, nil
	})
}

type resolver struct{ off map[string]bool }

func (r resolver) Decide(_ context.Context, name string, _ entitlement.Subject) (entitlement.Decision, error) {
	return entitlement.Decision{Allowed: !r.off[name]}, nil
}

func (resolver) OrgState(context.Context, uuid.UUID) (entitlement.State, error) {
	return entitlement.Active, nil
}
