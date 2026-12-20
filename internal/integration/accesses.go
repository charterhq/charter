package integration

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/charterhq/charter/internal/secret"
)

// IntegrationAccess is an access an owner of an agent entered for an integration of its package
// (spec 019): the address the owner works at, the plain fields and the references of the secret ones.
// The values of secret fields live in secret_values; the snapshot never holds them.
type IntegrationAccess struct {
	ID          string
	Agent       string
	Integration string
	// Owner is the account that entered the access; the access counts only while it owns the agent.
	Owner     string
	Origin    string
	Auth      json.RawMessage
	Fields    map[string]string
	CheckPath string
	// OpsDigest is the digest of the operations the owner agreed to; "" before an agreement.
	OpsDigest string
	State     string
}

// AccessSecretName is the name of the value of a secret field of an access in secret_values:
// acc-<id>-<field>, a field's _ written as - (a field name has no -).
func AccessSecretName(id, field string) string {
	return "acc-" + id + "-" + strings.ReplaceAll(field, "_", "-")
}

// SecretRef is the reference of the value of a secret field: db:acc-<id>-<field>.
func (a *IntegrationAccess) SecretRef(field string) string {
	return secret.BackendDB + ":" + AccessSecretName(a.ID, field)
}

// secretFields are the secret fields of the way in the access was entered with: one field key unless
// the way names its fields.
func (a *IntegrationAccess) secretFields() []string {
	var auth struct {
		Fields []struct {
			Name   string `json:"name"`
			Secret *bool  `json:"secret"`
		} `json:"fields"`
	}
	_ = json.Unmarshal(a.Auth, &auth)
	if len(auth.Fields) == 0 {
		return []string{"key"}
	}
	var out []string
	for _, f := range auth.Fields {
		if f.Secret == nil || *f.Secret {
			out = append(out, f.Name)
		}
	}
	return out
}

func accessKeyOf(agent, integration string) string { return agent + "\x1f" + integration }

// IntegrationAccessOf is the access of an agent to an integration, or nil.
func (s *Snapshot) IntegrationAccessOf(agent, integration string) *IntegrationAccess {
	if s == nil {
		return nil
	}
	return s.IntegrationAccesses[accessKeyOf(agent, integration)]
}

// loadIntegrationAccesses reads the accesses owners of agents entered.
func loadIntegrationAccesses(ctx context.Context, q querier) (map[string]*IntegrationAccess, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, agent, integration, owner_account::text, origin, auth, fields, check_path, coalesce(ops_digest, ''), state
		FROM integration_accesses`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*IntegrationAccess{}
	for rows.Next() {
		a := &IntegrationAccess{}
		var fields []byte
		if err := rows.Scan(&a.ID, &a.Agent, &a.Integration, &a.Owner, &a.Origin, &a.Auth, &fields, &a.CheckPath, &a.OpsDigest, &a.State); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(fields, &a.Fields); err != nil {
			return nil, err
		}
		out[accessKeyOf(a.Agent, a.Integration)] = a
	}
	return out, rows.Err()
}

// accessRefs are the references of the secret fields of the accesses: the store reads them, so the
// masker knows their values before any request goes out.
func (s *Snapshot) accessRefs() []secret.Ref {
	var out []secret.Ref
	for _, a := range s.IntegrationAccesses {
		for _, f := range a.secretFields() {
			if r, err := secret.ParseRef(a.SecretRef(f)); err == nil {
				out = append(out, r)
			}
		}
	}
	return out
}
