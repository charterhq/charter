package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// FR-030, story 2.1: any command stops with any setting of the old tool gateway, before migrations,
// naming the settings it found.
func TestLegacyToolSettings(t *testing.T) {
	for _, name := range []string{"CHARTER_MCP_URL", "CHARTER_MCP_KEYS_FILE", "CHARTER_MCP_TOOL_SEPARATOR"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "x")
			t.Setenv("CHARTER_DATABASE_URL", "postgres://nobody@127.0.0.1:1/none")
			for _, cmd := range [][]string{{"migrate"}, {"serve"}, {"apply", "x"}, {"integrations", "apply", "f"}} {
				err := runMain(slog.New(slog.DiscardHandler), secret.NewSet(nil), cmd)
				if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "integrations file") {
					t.Fatalf("%v: %v", cmd, err)
				}
			}
		})
	}
}

// TestReleaseCheckTypo: a setting the core does not understand stops it before it takes any work.
func TestReleaseCheckTypo(t *testing.T) {
	pool := testdb.New(t)
	t.Setenv("CHARTER_DATABASE_URL", pool.Config().ConnString())
	t.Setenv("CHARTER_LISTEN", "127.0.0.1:0")
	t.Setenv("CHARTER_API_TOKENS", "ops:a-token-of-the-test")
	t.Setenv("CHARTER_RELEASE_CHECK", "no")
	var said bytes.Buffer
	err := runMain(slog.New(slog.NewTextHandler(&said, nil)), secret.NewSet(nil), []string{"serve"})
	if err == nil || !strings.Contains(err.Error(), "CHARTER_RELEASE_CHECK") {
		t.Fatalf("%v\n%s", err, said.String())
	}
}

// Story 2.5: the job of a rollout applies the file before the replicas start; --only-if-empty skips a
// registry that has one; a stale file with --expect is refused.
func TestIntegrationsApplyCommand(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	t.Setenv("CHARTER_SECRET_GW", "gateway-key-0123456789")
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("a.yaml", `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: gw, ref: "env:CHARTER_SECRET_GW", origin: "https://tools-gw.example.com"}
mcp_servers:
  - {name: gateway, url: "https://tools-gw.example.com/mcp", refs: "*", auth: {type: header, secret: gw}, agents: [ticket-triage]}
`)
	var out, errw bytes.Buffer
	log := slog.New(slog.DiscardHandler)
	if err := integrationsApply(ctx, log, secret.NewSet(nil), pool, []string{"apply", a, "--only-if-empty"}, &out, &errw); err != nil {
		t.Fatalf("%v: %s", err, errw.String())
	}
	if !strings.Contains(out.String(), "new binding env:CHARTER_SECRET_GW") {
		t.Fatalf("output %s", out.String())
	}
	out.Reset()
	if err := integrationsApply(ctx, log, secret.NewSet(nil), pool, []string{"apply", a, "--only-if-empty"}, &out, &errw); err != nil || !strings.Contains(out.String(), "registry is not empty, skipped") {
		t.Fatalf("second only-if-empty: %v %s", err, out.String())
	}
	b := write("b.yaml", strings.Replace(mustRead(t, a), "agents: [ticket-triage]", "agents: [ticket-triage, report-bot]", 1))
	errw.Reset()
	if err := integrationsApply(ctx, log, secret.NewSet(nil), pool, []string{"apply", b, "--expect", "sha256:stale"}, &out, &errw); err == nil || !strings.Contains(errw.String(), "expect_mismatch") {
		t.Fatalf("stale expect: %v %s", err, errw.String())
	}
	errw.Reset()
	if err := integrationsApply(ctx, log, secret.NewSet(nil), pool, []string{"apply", b}, &out, &errw); err != nil || !strings.Contains(errw.String(), "no --expect") {
		t.Fatalf("without expect: %v %s", err, errw.String())
	}
	var by string
	_ = pool.QueryRow(ctx, `SELECT applied_by FROM integrations_state`).Scan(&by)
	if by != "agentd" {
		t.Fatalf("applied by %q", by)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
