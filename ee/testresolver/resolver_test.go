//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

package testresolver_test

import (
	"errors"
	"testing"

	"github.com/charterhq/charter/ee/testresolver"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
)

// A build with the ee tag offers the resolver of this package, and its answers are what the core
// refuses.
func TestResolverOfTheBuildTurnsOffANameOfTheCore(t *testing.T) {
	env := map[string]string{entitlement.ResolverEnv: testresolver.Name, testresolver.OffEnv: "agents.create"}
	r, name, err := entitlement.Open(entitlement.Env{Getenv: func(k string) string { return env[k] }})
	if err != nil || name != testresolver.Name {
		t.Fatalf("open: %q %v", name, err)
	}
	p := entitlement.NewPoints(r, nil)
	s := entitlement.Subject{Org: access.DefaultOrg}
	var d *entitlement.Denied
	if err := p.Allowed(tenant.Background(), entitlement.AgentsCreate, s); !errors.As(err, &d) {
		t.Fatalf("agents.create: %v", err)
	}
	if err := p.Allowed(tenant.Background(), entitlement.RunsStart, s); err != nil {
		t.Fatalf("runs.start: %v", err)
	}
}
