package secret

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/tenant"
)

// A value of an organization is masked in its work and in the log of the core, not in the work of
// another organization: there a masked guess would tell it is someone's secret (spec 022, FR-081).
func TestMaskerOfOrganization(t *testing.T) {
	alpha, beta := uuid.New(), uuid.New()
	s := NewSet([]string{"installation-setting-0123"})
	s.Put("db:shared", "installation-secret-0123")
	s.PutIn(alpha, "db:acc-a-key", "alpha-secret-value-0123")
	s.PutIn(beta, "db:acc-b-key", "beta-secret-value-0123")
	text := "installation-setting-0123 installation-secret-0123 alpha-secret-value-0123 beta-secret-value-0123"
	masked := func(m *Masker, v string) bool { return m.String(v) != v }
	for _, c := range []struct {
		name        string
		m           *Masker
		alpha, beta bool
	}{
		{"core", s.Core(), true, true},
		{"alpha", s.In(tenant.With(context.Background(), alpha)), true, false},
		{"beta", s.For(beta), false, true},
	} {
		if !masked(c.m, "installation-setting-0123") || !masked(c.m, "installation-secret-0123") {
			t.Errorf("%s: a value of the installation is not masked: %s", c.name, c.m.String(text))
		}
		if masked(c.m, "alpha-secret-value-0123") != c.alpha || masked(c.m, "beta-secret-value-0123") != c.beta {
			t.Errorf("%s: %s", c.name, c.m.String(text))
		}
	}
	// a rotated value of alpha stays masked in alpha only
	s.PutIn(alpha, "db:acc-a-key", "alpha-secret-value-4567")
	if !masked(s.For(alpha), "alpha-secret-value-0123") || masked(s.For(beta), "alpha-secret-value-0123") {
		t.Error("a removed value of alpha: masked in alpha only for its 24 hours")
	}
}
