package integration_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func ownersFile(owners string) string {
	return `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
scripts:
  pools:
    - {name: generated, agents: "*"}
` + owners
}

// The section owners goes to the registry and the snapshot; without it owners may do nothing; it is
// part of the revision; a bad section is refused with its paths.
func TestOwners(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	res, e := apply(t, pool, ownersFile(""), platform, integration.Options{})
	if e != nil {
		t.Fatalf("without owners: %+v", e)
	}
	without := res.Revision
	snap, err := integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Owners.Enabled {
		t.Fatal("owners enabled without the section")
	}
	good := `owners:
  enabled: true
  hosts: {allow: [example.com], deny: ["*.corp.example.com"]}
  private_networks: [10.20.0.0/16]
  ports: [8443, 443]
  generated_pool: generated
  changes: true
`
	res, e = apply(t, pool, ownersFile(good), platform, integration.Options{})
	if e != nil || res.Revision == without {
		t.Fatalf("with owners: %+v %+v", res, e)
	}
	snap, err = integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	o := snap.Owners
	if !o.Enabled || !o.Changes || o.GeneratedPool != "generated" || !slices.Equal(o.Ports, []int{8443}) ||
		!slices.Equal(o.PrivateNetworks, []string{"10.20.0.0/16"}) || !slices.Equal(o.HostsDeny, []string{"corp.example.com"}) {
		t.Fatalf("owners: %+v", o)
	}
	bad := `owners:
  enabled: true
  hosts: {allow: ["exa mple.com"]}
  private_networks: [10.20.0.0]
  ports: [70000]
  generated_pool: nope
`
	_, e = apply(t, pool, ownersFile(bad), platform, integration.Options{})
	if e == nil {
		t.Fatal("a bad section applied")
	}
	msg := e.Error()
	for _, p := range e.Problems {
		msg += "\n" + p.Path + ": " + p.Msg
	}
	for _, want := range []string{"owners.hosts.allow[0]", "owners.private_networks[0]", "owners.ports[0]", "no pool nope"} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in %s", want, msg)
		}
	}
}

func TestHostAllowed(t *testing.T) {
	o := integration.Owners{HostsAllow: []string{"example.com"}, HostsDeny: []string{"corp.example.com"}}
	for host, want := range map[string]bool{
		"example.com": true, "crm.example.com": true, "CRM.Example.com.": true,
		"corp.example.com": false, "git.corp.example.com": false, "badexample.com": false, "other.org": false,
	} {
		if got := o.HostAllowed(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	if !(integration.Owners{}).HostAllowed("anything.example") {
		t.Error("an empty allow lets every host")
	}
}

// An access an owner entered is in the snapshot with the references of its secret fields; the store
// reads them, so the masker knows the values.
func TestIntegrationAccessInSnapshot(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	owner := testdb.Account(t, pool, "https://id.example", "u1", "alice").String()
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO integration_accesses (agent, integration, owner_account, origin, auth, fields, check_path, ops_digest, state, set_by)
		VALUES ('deals', 'crm', $1, 'https://crm.example.com:443',
		        '{"type":"path","base":"/rest/{user}/{key}","fields":[{"name":"user","secret":false},{"name":"key"}]}',
		        '{"user":"1"}', '/profile', 'sha256:x', 'ok', $1) RETURNING id::text`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	snap, err := integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	a := snap.IntegrationAccessOf(access.DefaultAgent("deals"), "crm")
	if a == nil || a.Owner != owner || a.Fields["user"] != "1" || a.OpsDigest != "sha256:x" || a.State != "ok" {
		t.Fatalf("access: %+v", a)
	}
	if snap.IntegrationAccessOf(access.DefaultAgent("deals"), "erp") != nil || snap.IntegrationAccessOf(access.DefaultAgent("other"), "crm") != nil {
		t.Fatal("an access of another agent or integration")
	}
	var refs []string
	for _, r := range snap.LiteralRefs() {
		refs = append(refs, r.Backend+":"+r.Path)
	}
	if want := "db:acc-" + id + "-key"; !slices.Contains(refs, want) || len(refs) != 1 {
		t.Fatalf("refs %v, want only %s: the plain field user is no secret", refs, want)
	}
	if integration.AccessSecretName(id, "api_key") != "acc-"+id+"-api-key" {
		t.Fatal("a field with _ in the name of the value")
	}
}
