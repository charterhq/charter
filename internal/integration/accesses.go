package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/secret"
	"github.com/google/uuid"
)

// IntegrationAccess is an access an owner of an agent entered for an integration of its package
// (spec 019): the address the owner works at, the plain fields and the references of the secret ones.
// The values of secret fields live in secret_values; the snapshot never holds them.
type IntegrationAccess struct {
	ID    string
	Agent string
	// Org is the organization of the agent and of the access
	Org         uuid.UUID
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
	// Broken: the canaries failed past CHARTER_CANARY_FAILS in a row; the functions of the integration
	// answer that it is broken, only canaries call it.
	Broken bool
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

// accessKeyOf is the key of an access in IntegrationAccesses: agent and integration, and the
// organization of the agent when it is not the default one.
func accessKeyOf(agent access.AgentKey, integration string) string {
	k := agent.Name + "\x1f" + integration
	if agent.Default() {
		return k
	}
	return agent.Org.String() + "\x1f" + k
}

// IntegrationAccessOf is the access of an agent to an integration, or nil: an access is of the agent of
// its organization.
func (s *Snapshot) IntegrationAccessOf(agent access.AgentKey, integration string) *IntegrationAccess {
	if s == nil {
		return nil
	}
	return s.IntegrationAccesses[accessKeyOf(agent.Norm(), integration)]
}

// loadIntegrationAccesses reads the accesses owners of agents entered.
func loadIntegrationAccesses(ctx context.Context, q querier) (map[string]*IntegrationAccess, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, a.agent, a.org_id, a.integration, a.owner_account::text, a.origin, a.auth, a.fields, a.check_path,
		       coalesce(a.ops_digest, ''), a.state, coalesce(c.broken, false)
		FROM integration_accesses a
		LEFT JOIN integration_canaries c ON c.agent = a.agent AND c.integration = a.integration AND c.org_id = a.org_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*IntegrationAccess{}
	for rows.Next() {
		a := &IntegrationAccess{}
		var fields []byte
		if err := rows.Scan(&a.ID, &a.Agent, &a.Org, &a.Integration, &a.Owner, &a.Origin, &a.Auth, &fields, &a.CheckPath, &a.OpsDigest, &a.State, &a.Broken); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(fields, &a.Fields); err != nil {
			return nil, err
		}
		out[accessKeyOf(access.AgentKey{Org: a.Org, Name: a.Agent}, a.Integration)] = a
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

// AccessAuth is the way in of an access: the auth of the integration when the access was entered.
type AccessAuth struct {
	Type     string `json:"type"`
	Header   string `json:"header,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Template string `json:"template,omitempty"`
	Username string `json:"username,omitempty"`
	Param    string `json:"param,omitempty"`
	Base     string `json:"base,omitempty"`
	Fields   []struct {
		Name   string `json:"name"`
		Secret *bool  `json:"secret,omitempty"`
	} `json:"fields,omitempty"`
}

// Put is what the core puts into a request of an access: a header, a base of the path, a query
// parameter. Its values hold secrets: never into a journal or a log.
type Put struct {
	Header, Value     string
	Base              string
	Param, ParamValue string
}

var fieldRef = regexp.MustCompile(`\{([a-z][a-z0-9_]{0,15})\}`)

// ErrAuth is an access whose way in or values do not make a request.
var ErrAuth = errors.New("integration: the access does not make a request")

// Put builds what goes into a request from the values of the fields of the access: the secret ones the
// caller read from the store, the plain ones of the access.
func (a *IntegrationAccess) Put(secrets map[string]string) (Put, error) {
	var auth AccessAuth
	if err := json.Unmarshal(a.Auth, &auth); err != nil {
		return Put{}, ErrAuth
	}
	values := map[string]string{}
	for k, v := range a.Fields {
		values[k] = v
	}
	for k, v := range secrets {
		values[k] = v
	}
	bad := false
	fill := func(s string, enc func(string) string) string {
		return fieldRef.ReplaceAllStringFunc(s, func(m string) string {
			v, ok := values[m[1:len(m)-1]]
			if !ok || v == "" {
				bad = true
			}
			return enc(v)
		})
	}
	raw := func(s string) string { return s }
	var p Put
	switch auth.Type {
	case "header":
		p.Header = auth.Header
		if auth.Template != "" {
			p.Value = fill(auth.Template, raw)
		} else {
			p.Value = strings.TrimSpace(auth.Scheme + " " + values["key"])
			bad = bad || values["key"] == ""
		}
	case "basic":
		user := auth.Username
		if user == "" {
			user = values["username"]
		}
		bad = bad || user == "" || values["key"] == ""
		p.Header, p.Value = "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+values["key"]))
	case "query":
		p.Param, p.ParamValue = auth.Param, values["key"]
		bad = bad || values["key"] == ""
	case "path":
		p.Base = fill(auth.Base, url.PathEscape)
	default:
		return Put{}, ErrAuth
	}
	if bad || strings.ContainsAny(p.Value, "\r\n\x00") {
		return Put{}, ErrAuth
	}
	return p, nil
}

// SameAuth says whether two ways in are the same: an access counts only for the way it was entered with.
func SameAuth(a, b json.RawMessage) bool {
	canon := func(raw json.RawMessage) string {
		var v any
		if json.Unmarshal(raw, &v) != nil {
			return "\x00"
		}
		out, _ := json.Marshal(v) // maps marshal with sorted keys
		return string(out)
	}
	return canon(a) == canon(b)
}

// SecretFields are the secret fields of the way in of the access.
func (a *IntegrationAccess) SecretFields() []string { return a.secretFields() }
