// Package accesses keeps the accesses owners of agents enter for integrations of their packages (spec
// 019): the address the owner works at and the fields the core puts into a request. The core checks the
// key at once, keeps the secret fields as db values and never gives them back.
package accesses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/net/publicsuffix"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/secret"
)

// Error is a refusal with the status and the code of the API (contracts/api.md of spec 019).
type Error struct {
	Status int
	Code   string
	Msg    string
	// Detail is what the system itself answered, without the key.
	Detail string
	// Data are facts for the one who has to choose, beside the code in the answer.
	Data map[string]any
	// RetryAfter is when the same may be asked again.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Msg }

func refuse(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Reasons a key check ends with besides ok (a closed list: the column check_reason).
const (
	ReasonStatus401 = "status_401"
	ReasonStatus403 = "status_403"
	ReasonStatus    = "status_other"
	ReasonTimeout   = "timeout"
	ReasonTLS       = "tls"
	ReasonDNS       = "dns"
	ReasonConnect   = "connect"
)

// Service keeps the accesses of one installation.
type Service struct {
	Pool   *pgxpool.Pool
	Values *secret.Values
	Live   func() *integration.Snapshot
	// CheckTimeout is CHARTER_ACCESS_CHECK_TIMEOUT.
	CheckTimeout time.Duration
	// Resolver resolves the names owners enter; nil is the system one (tests set their own).
	Resolver *net.Resolver
	// Sync reads the registry again after a write, so the next answer of this replica sees it; nil – the
	// registry catches up on its own.
	Sync func(ctx context.Context) error
}

// synced reads the registry again after a write; a failure is no failure of the write.
func (s *Service) synced(ctx context.Context) {
	if s.Sync != nil {
		_ = s.Sync(ctx)
	}
}

// Target is an integration of the latest version of an agent and who sees what it reads.
type Target struct {
	Agent string
	// Owner is the account that owns the agent: an access counts for it only.
	Owner       uuid.UUID
	Integration pkg.Integration
	// Connections are the connections of the version: whoever writes to the agent there sees what it reads.
	Connections []string
}

// Check is the answer of a key check.
type Check struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status"`
	Reason string `json:"reason"`
}

// Result is what entering an access answers.
type Result struct {
	State  string `json:"state"`
	Origin string `json:"origin"`
	Domain string `json:"domain"`
	Check  Check  `json:"check"`
}

// Right is one line of what an agent may do with an integration, built from an operation, not from the
// words the package gave it.
type Right struct {
	// Host and Path are the facts the right is built from; Text says them in English for logs and APIs.
	Host   string `json:"host"`
	Path   string `json:"path"`
	Text   string `json:"text"`
	Label  string `json:"label,omitempty"`
	Change string `json:"change,omitempty"`
}

// Item is an integration of an agent as its owner sees it.
type Item struct {
	Name      string   `json:"name"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Origin    string   `json:"origin,omitempty"`
	Domain    string   `json:"domain,omitempty"`
	Rights    []Right  `json:"rights"`
	VisibleTo []string `json:"visible_to"`
	Hint      string   `json:"hint"`
	// HostDomain is the domain the package names (a hint, not the truth): the form warns when the
	// address the person enters is elsewhere.
	HostDomain string  `json:"host_domain,omitempty"`
	Fields     []Field `json:"fields"`
	OpsDigest  string  `json:"ops_digest"`
	CheckedAt  *string `json:"checked_at,omitempty"`
	Reason     string  `json:"check_reason,omitempty"`
	// DomainMismatch: the address the person is entering is not on the domain the package names.
	DomainMismatch bool `json:"domain_mismatch,omitempty"`
	// Canary is the last run of the canaries of the published version; nil before the first publication
	// with samples.
	Canary *Canary `json:"canary,omitempty"`
}

// Canary is how the canaries of an integration went: ok of the last run, fails in a row, what they found
// without values.
type Canary struct {
	OK        *bool           `json:"ok"`
	Fails     int             `json:"fails"`
	Broken    bool            `json:"broken"`
	Problems  json.RawMessage `json:"problems"`
	CheckedAt *string         `json:"checked_at,omitempty"`
	Version   string          `json:"version"`
}

// Field is a field the owner enters; a secret one is never shown back.
type Field struct {
	Name   string `json:"name"`
	Label  string `json:"label,omitempty"`
	Secret bool   `json:"secret"`
}

// Domain is the registered domain of a host: what a person recognizes, crm.example.com → example.com.
func Domain(host string) string {
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return d
}

// Rights are the lines of what an agent may read through an integration at origin: from the prefixes.
func Rights(in pkg.Integration, origin string) []Right {
	host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	shown := host
	if shown == "" {
		shown = "…" // the address comes with the access
	}
	var out []Right
	for _, op := range in.Operations {
		p := strings.TrimSuffix(op.Prefix, "/")
		out = append(out, Right{Host: host, Path: p, Text: "read " + shown + p + " and everything under it", Label: op.Label})
	}
	return out
}

// Compare marks the rights of a version against the operations an access agreed to: added lines and
// lines that went away.
func Compare(now []Right, before []Right) []Right {
	had := map[string]bool{}
	for _, r := range before {
		had[r.Text] = true
	}
	has := map[string]bool{}
	var out []Right
	for _, r := range now {
		has[r.Text] = true
		if !had[r.Text] {
			r.Change = "added"
		}
		out = append(out, r)
	}
	for _, r := range before {
		if !has[r.Text] {
			r.Change = "removed"
			out = append(out, r)
		}
	}
	return out
}

// fieldsOf are the fields of the way in of an integration.
func fieldsOf(in pkg.Integration) []Field {
	var out []Field
	for _, f := range in.Auth.AuthFields() {
		out = append(out, Field{Name: f.Name, Label: f.Label, Secret: f.IsSecret()})
	}
	return out
}

// checkFields checks the values a person entered against the fields of the way in: every one, no other,
// a secret long enough, a plain value that cannot change the shape of a request.
func checkFields(in pkg.Integration, values map[string]string) (secrets, plain map[string]string, err error) {
	secrets, plain = map[string]string{}, map[string]string{}
	fields := fieldsOf(in)
	if len(values) != len(fields) {
		return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "enter exactly the fields %s", names(fields))
	}
	for _, f := range fields {
		v, ok := values[f.Name]
		switch {
		case !ok:
			return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "enter exactly the fields %s", names(fields))
		case f.Secret && len(v) < 8:
			return nil, nil, refuse(http.StatusUnprocessableEntity, "too_short", "the field %s is shorter than 8 characters", f.Name)
		case f.Secret:
			secrets[f.Name] = v
		case v == "" || len(v) > 128 || strings.ContainsAny(v, "/?#%\\") || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }):
			return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "the field %s: up to 128 plain characters", f.Name)
		default:
			plain[f.Name] = v
		}
	}
	return secrets, plain, nil
}

func names(fs []Field) string {
	var n []string
	for _, f := range fs {
		n = append(n, f.Name)
	}
	return strings.Join(n, ", ")
}

// Set enters the access of the owner of the agent to an integration of its latest version: the address
// is checked against the policy of the installation and resolved, the key is checked at once, the
// access is written with the operations the owner was shown (digest) and its secret fields as db values.
// A key the system refuses is kept as refused: the owner sees why and enters it again.
func (s *Service) Set(ctx context.Context, by audit.Actor, byAccount uuid.UUID, t Target, rawURL string, values map[string]string, digest string) (Result, error) {
	snap := s.Live()
	o := snap.Owners
	if !o.Enabled {
		return Result{}, refuse(http.StatusForbidden, "policy_off", "this installation does not let owners connect systems")
	}
	if s.Values == nil {
		return Result{}, refuse(http.StatusConflict, "backend_disabled", "%s", secret.ErrBackendOff.Error())
	}
	policy := netguard.Policy{PrivateNetworks: o.PrivateNetworks, Ports: o.Ports, AllowHTTP: o.AllowHTTP}
	origin, host, err := policy.Origin(rawURL)
	if err != nil {
		return Result{}, refuse(http.StatusUnprocessableEntity, "invalid_url", "%s", strings.TrimPrefix(err.Error(), "netguard: "))
	}
	if !o.HostAllowed(host) {
		return Result{}, refuse(http.StatusForbidden, "policy_host", "this installation does not let owners connect %s", host)
	}
	if err := policy.Resolve(ctx, s.Resolver, host); errors.Is(err, netguard.ErrPrivate) {
		return Result{}, refuse(http.StatusForbidden, "policy_private_network", "%s is in a private network this installation keeps closed", host)
	}
	if want := pkg.OpsDigest(t.Integration); digest != want {
		return Result{}, refuse(http.StatusConflict, "stale", "the agent changed after the rights were shown: look at them again")
	}
	secrets, plain, err := checkFields(t.Integration, values)
	if err != nil {
		return Result{}, err
	}
	auth, _ := json.Marshal(t.Integration.Auth)
	a := &integration.IntegrationAccess{Agent: t.Agent, Integration: t.Integration.Name, Origin: origin, Auth: auth, Fields: plain,
		CheckPath: t.Integration.Check}
	check := s.check(ctx, policy, a, secrets)
	state := "ok"
	if !check.OK {
		state = "refused"
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := stillMember(ctx, tx, t.Owner); err != nil {
		return Result{}, err
	}
	if err := ownName(ctx, tx, t); err != nil {
		return Result{}, err
	}
	fieldsJSON, _ := json.Marshal(plain)
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO integration_accesses (agent, integration, owner_account, origin, auth, fields, check_path, ops_digest, state, check_reason, checked_at, set_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), $11)
		ON CONFLICT (agent, integration, org_id) DO UPDATE SET owner_account = $3, origin = $4, auth = $5, fields = $6, check_path = $7,
		    ops_digest = $8, state = $9, check_reason = $10, checked_at = now(), set_by = $11, set_at = now()
		RETURNING id::text`,
		t.Agent, t.Integration.Name, t.Owner, origin, auth, fieldsJSON, t.Integration.Check, digest, state, check.Reason, byAccount).Scan(&id)
	if err != nil {
		return Result{}, err
	}
	// a new key or address: the canaries look at once
	if _, err := tx.Exec(ctx, `UPDATE integration_canaries SET next_at = now() WHERE agent = $1 AND integration = $2`, t.Agent, t.Integration.Name); err != nil {
		return Result{}, err
	}
	keep := []string{}
	for f, v := range secrets {
		name := integration.AccessSecretName(id, f)
		keep = append(keep, name)
		if err := s.Values.Set(ctx, tx, name, v, by.Name); err != nil {
			return Result{}, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name LIKE $1 AND NOT (name = ANY($2))`, "acc-"+id+"-%", keep); err != nil {
		return Result{}, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AccessSet, "integration:"+t.Agent+"/"+t.Integration.Name,
		map[string]any{"origin": origin, "state": state, "reason": check.Reason, "ops_digest": digest})); err != nil {
		return Result{}, err
	}
	if err := bump(ctx, tx); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	s.synced(ctx)
	return Result{State: state, Origin: origin, Domain: Domain(host), Check: check}, nil
}

// ownName refuses an access to a name that is not the owner's: an agent of someone else, or a name
// without an agent another account entered an access for first (an access of a draft holds the name).
func ownName(ctx context.Context, tx pgx.Tx, t Target) error {
	var agentOwner *uuid.UUID
	var shared bool
	// the agent of the organization of the work, or a shared one: an access to a shared agent is
	// entered in the default organization only (spec 022)
	err := tx.QueryRow(ctx, `SELECT owner_id, org_id <> charter_org() FROM agents
		WHERE name = $1 AND (org_id = charter_org() OR visible_to = 'installation')`, t.Agent).Scan(&agentOwner, &shared)
	switch {
	case err == nil:
		if shared {
			return refuse(http.StatusForbidden, "forbidden", "agent %s is shared by the installation: its accesses are not entered here", t.Agent)
		}
		if agentOwner == nil || *agentOwner != t.Owner {
			return refuse(http.StatusForbidden, "forbidden", "agent %s is someone else's", t.Agent)
		}
		return nil
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	var other bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM integration_accesses WHERE agent = $1 AND owner_account <> $2 AND org_id = charter_org())`,
		t.Agent, t.Owner).Scan(&other); err != nil {
		return err
	}
	if other {
		return refuse(http.StatusForbidden, "forbidden", "the name %s is held by an access of someone else", t.Agent)
	}
	return nil
}

// Preview is what the form of an access shows before the key: the integration of the target with its
// state and the rights the core built; with the address the person is entering, the rights, the hint
// and the warning are about its domain.
func (s *Service) Preview(ctx context.Context, t Target, rawURL string) (Item, error) {
	items, err := s.List(ctx, t.Agent, t.Owner, []pkg.Integration{t.Integration}, t.Connections)
	if err != nil {
		return Item{}, err
	}
	it := items[0]
	if rawURL == "" {
		return it, nil
	}
	o := s.Live().Owners
	origin, host, err := netguard.Policy{PrivateNetworks: o.PrivateNetworks, Ports: o.Ports, AllowHTTP: o.AllowHTTP}.Origin(rawURL)
	if err != nil {
		return Item{}, refuse(http.StatusUnprocessableEntity, "invalid_url", "%s", strings.TrimPrefix(err.Error(), "netguard: "))
	}
	d := Domain(host)
	it.Domain, it.Hint, it.Rights = d, hint(t.Integration.Hint, d), Rights(t.Integration, origin)
	it.DomainMismatch = it.HostDomain != "" && it.HostDomain != d
	return it, nil
}

// Recheck checks the key of an access again and keeps the answer.
func (s *Service) Recheck(ctx context.Context, by audit.Actor, t Target) (Result, error) {
	a := s.Live().IntegrationAccessOf(access.AgentOf(ctx, t.Agent), t.Integration.Name)
	if a == nil {
		return Result{}, refuse(http.StatusNotFound, "not_found", "nobody connected %s yet", t.Integration.Name)
	}
	if s.Values == nil {
		return Result{}, refuse(http.StatusConflict, "backend_disabled", "%s", secret.ErrBackendOff.Error())
	}
	secrets := map[string]string{}
	for _, f := range a.SecretFields() {
		r, err := secret.ParseRef(a.SecretRef(f))
		if err != nil {
			return Result{}, err
		}
		v, err := s.Values.Read(ctx, r)
		if err != nil {
			return Result{}, err
		}
		secrets[f] = v
	}
	o := s.Live().Owners
	check := s.check(ctx, netguard.Policy{PrivateNetworks: o.PrivateNetworks, Ports: o.Ports, AllowHTTP: o.AllowHTTP}, a, secrets)
	state := "ok"
	if !check.OK {
		state = "refused"
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE integration_accesses SET state = $2, check_reason = $3, checked_at = now() WHERE id = $1`, a.ID, state, check.Reason); err != nil {
		return Result{}, err
	}
	// the owner asks: the canaries look at once too
	if _, err := tx.Exec(ctx, `UPDATE integration_canaries SET next_at = now() WHERE agent = $1 AND integration = $2`, a.Agent, a.Integration); err != nil {
		return Result{}, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AccessChecked, "integration:"+t.Agent+"/"+t.Integration.Name, map[string]any{"state": state, "reason": check.Reason})); err != nil {
		return Result{}, err
	}
	if err := bump(ctx, tx); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	s.synced(ctx)
	host := strings.TrimPrefix(strings.TrimPrefix(a.Origin, "https://"), "http://")
	return Result{State: state, Origin: a.Origin, Domain: Domain(strings.Split(host, ":")[0]), Check: check}, nil
}

// Consent agrees the access of the owner of the target to its operations (of the latest version or of
// a draft): digest is what the owner was shown.
func (s *Service) Consent(ctx context.Context, by audit.Actor, t Target, digest string) error {
	if want := pkg.OpsDigest(t.Integration); digest != want {
		return refuse(http.StatusConflict, "stale", "the agent changed after the rights were shown: look at them again")
	}
	return s.write(ctx, by, audit.AccessConsented, t, map[string]any{"ops_digest": digest},
		`UPDATE integration_accesses SET ops_digest = $3 WHERE agent = $1 AND integration = $2 AND owner_account = $4`,
		t.Agent, t.Integration.Name, digest, t.Owner)
}

// Delete takes an access and its secret values away.
func (s *Service) Delete(ctx context.Context, by audit.Actor, agent, name string) error {
	t := Target{Agent: agent, Integration: pkg.Integration{Name: name}}
	return s.write(ctx, by, audit.AccessRevoked, t, nil, `
		WITH gone AS (DELETE FROM integration_accesses WHERE agent = $1 AND integration = $2 RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'acc-' || id || '-%' FROM gone)`, agent, name)
}

func (s *Service) write(ctx context.Context, by audit.Actor, action audit.Action, t Target, details any, sql string, args ...any) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 && action != audit.AccessRevoked {
		return refuse(http.StatusNotFound, "not_found", "nobody connected %s yet", t.Integration.Name)
	}
	if err := audit.Write(ctx, tx, by.Entry(action, "integration:"+t.Agent+"/"+t.Integration.Name, details)); err != nil {
		return err
	}
	if err := bump(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.synced(ctx)
	return nil
}

// bump tells the replicas: the registry and the db values changed.
func bump(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1`)
	return err
}

// check sends the check of the integration with the access: 2xx is a key that works.
func (s *Service) check(ctx context.Context, policy netguard.Policy, a *integration.IntegrationAccess, secrets map[string]string) Check {
	put, err := a.Put(secrets)
	if err != nil {
		return Check{Reason: ReasonStatus}
	}
	target := a.Origin + put.Base + a.CheckPath
	if put.Param != "" {
		sep := "?"
		if strings.Contains(a.CheckPath, "?") {
			sep = "&"
		}
		target += sep + url.QueryEscape(put.Param) + "=" + url.QueryEscape(put.ParamValue)
	}
	timeout := s.CheckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, done := context.WithTimeout(ctx, timeout)
	defer done()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Check{Reason: ReasonConnect}
	}
	req.Header.Set("User-Agent", "charter-access-check")
	req.Header.Set("Accept", "application/json")
	if put.Header != "" {
		req.Header.Set(put.Header, put.Value)
	}
	resp, err := policy.Client(timeout, s.Resolver).Do(req)
	if err != nil {
		var dns *net.DNSError
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return Check{Reason: ReasonTimeout}
		case errors.As(err, &dns):
			return Check{Reason: ReasonDNS}
		case strings.Contains(err.Error(), "tls"), strings.Contains(err.Error(), "x509"):
			return Check{Reason: ReasonTLS}
		}
		return Check{Reason: ReasonConnect}
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Check{OK: true, Status: resp.StatusCode}
	case resp.StatusCode == http.StatusUnauthorized:
		return Check{Status: resp.StatusCode, Reason: ReasonStatus401}
	case resp.StatusCode == http.StatusForbidden:
		return Check{Status: resp.StatusCode, Reason: ReasonStatus403}
	}
	return Check{Status: resp.StatusCode, Reason: ReasonStatus}
}

// List is every integration of a target version with the state of its access, as the owner sees it.
func (s *Service) List(ctx context.Context, agent string, owner uuid.UUID, ins []pkg.Integration, connections []string) ([]Item, error) {
	snap := s.Live()
	out := []Item{}
	for _, in := range ins {
		it := Item{Name: in.Name, Title: in.Title, Hint: hint(in.Hint, ""), Fields: fieldsOf(in), OpsDigest: pkg.OpsDigest(in), VisibleTo: append([]string{}, connections...)}
		it.Rights = Rights(in, "")
		if u, err := url.Parse(in.Host); err == nil && u.Hostname() != "" {
			it.HostDomain = Domain(u.Hostname())
		}
		a := snap.IntegrationAccessOf(access.AgentOf(ctx, agent), in.Name)
		auth, _ := json.Marshal(in.Auth)
		switch {
		case a == nil || a.Owner != owner.String() || !integration.SameAuth(a.Auth, auth):
			it.State = "no_access"
		default:
			it.Origin = a.Origin
			host := strings.Split(strings.TrimPrefix(strings.TrimPrefix(a.Origin, "https://"), "http://"), ":")[0]
			it.Domain, it.Hint = Domain(host), hint(in.Hint, Domain(host))
			it.Rights = Rights(in, a.Origin)
			var checked *time.Time
			if err := s.Pool.QueryRow(ctx, `SELECT checked_at, check_reason FROM integration_accesses WHERE id = $1`, a.ID).Scan(&checked, &it.Reason); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
			if checked != nil {
				c := checked.UTC().Format(time.RFC3339)
				it.CheckedAt = &c
			}
			switch {
			case a.OpsDigest != it.OpsDigest:
				it.State = "needs_consent"
				it.Rights = Compare(it.Rights, agreed(ctx, s.Pool, agent, in.Name, a.Origin))
			case a.State != "ok":
				it.State = "refused"
			case a.Broken:
				it.State = "broken"
			default:
				it.State = "ok"
			}
			c, err := canaryOf(ctx, s.Pool, agent, in.Name)
			if err != nil {
				return nil, err
			}
			it.Canary = c
		}
		out = append(out, it)
	}
	return out, nil
}

// canaryOf is the last run of the canaries of an integration, nil before any.
func canaryOf(ctx context.Context, pool *pgxpool.Pool, agent, name string) (*Canary, error) {
	c := &Canary{}
	var checked *time.Time
	err := pool.QueryRow(ctx, `SELECT ok, fails, broken, problems, checked_at, version FROM integration_canaries
		WHERE agent = $1 AND integration = $2`, agent, name).Scan(&c.OK, &c.Fails, &c.Broken, &c.Problems, &checked, &c.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if checked != nil {
		at := checked.UTC().Format(time.RFC3339)
		c.CheckedAt = &at
	}
	return c, nil
}

// agreed are the rights an access agreed to, as far as the core can tell: the operations of the latest
// version whose digest the access keeps; none when that version is gone.
func agreed(ctx context.Context, pool *pgxpool.Pool, agent, name, origin string) []Right {
	rows, err := pool.Query(ctx, `SELECT package FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 20`, agent)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var digest string
	_ = pool.QueryRow(ctx, `SELECT coalesce(ops_digest, '') FROM integration_accesses WHERE agent = $1 AND integration = $2`, agent, name).Scan(&digest)
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			continue
		}
		var st pkg.Stored
		if json.Unmarshal(raw, &st) != nil {
			continue
		}
		for _, in := range st.Agent.Spec.Integrations {
			if in.Name == name && pkg.OpsDigest(in) == digest {
				return Rights(in, origin)
			}
		}
	}
	return nil
}

// hint is the hint of the package for the form: before the address is known no link and no address
// survives; after, only links to the domain the person entered (the package cannot send a person to
// another site).
func hint(text, domain string) string {
	return linkRe.ReplaceAllStringFunc(text, func(m string) string {
		raw := strings.TrimRight(m, ".,;:)")
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw // a bare host: parse it as an address
		}
		u, err := url.Parse(raw)
		if err == nil && domain != "" && u.Hostname() != "" && (u.Hostname() == domain || strings.HasSuffix(u.Hostname(), "."+domain)) {
			return m
		}
		return "[link removed]"
	})
}

// linkRe finds addresses in a hint: with a scheme, or a bare host with a dot and a path.
var linkRe = regexp.MustCompile(`(?i)\b(?:https?://[^\s<>()\[\]]+|[a-z0-9-]+(?:\.[a-z0-9-]+)+\.[a-z]{2,}(?:/[^\s<>()\[\]]*)?)`)
