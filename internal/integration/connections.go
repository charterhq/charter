package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/secret"
)

// States of a connection as the base keeps them.
const (
	ConnectionOK      = "ok"
	ConnectionRefused = "refused"
	ConnectionRevoked = "revoked"
	// OwnerLeft is the check_reason of a connection taken back because its owner is no member any more.
	OwnerLeft = "owner_left"
	// OtherAccount is the held_reason of a connection whose key is of another account now.
	OtherAccount = "other_account"
)

// Modes of a change an owner agrees to.
const (
	ModeApproval = "approval"
	ModeAuto     = "auto"
)

// Agreed is what an owner agreed an agent may do with one function of a system.
type Agreed struct {
	// Digest tells the function the owner saw from what the server shows later.
	Digest string `json:"digest"`
	Effect string `json:"effect"`
	// Mode of a change: approval or auto.
	Mode      string           `json:"mode,omitempty"`
	Recipient *AgreedRecipient `json:"recipient,omitempty"`
	// Origins are where the target of a change without asking may come from: the webhooks of the agent and the
	// paths of their bodies the owner was shown.
	Origins []string  `json:"origins,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// AgreedRecipient is who the agent may write to: the exact value of the argument and its name for people.
type AgreedRecipient struct {
	Arg   string `json:"arg"`
	Value string `json:"value"`
	Title string `json:"title"`
}

// SystemConnection is the connection of an agent to a system. The values of its secret fields live in
// secret_values; the snapshot never holds them.
type SystemConnection struct {
	ID    string
	Agent string
	Org   uuid.UUID
	// Object is the draft it is of, then Agent is ""; "" once the agent is published.
	Object  string
	System  string
	Owner   string
	Address string
	Fields  map[string]string
	// Secrets are the names of the secret fields that were entered.
	Secrets []string
	// KeyRev counts the values the connection worked with, whichever key they are of.
	KeyRev int
	// Key is the key of its owner it works with; "" – the value is of the connection alone. ValuesName is where it is.
	Key, ValuesName string
	// KeySystem and KeyServer are what the key was entered for: a system of the organization and its address, "" – of the file.
	KeySystem, KeyServer string
	// SignIn: the key is a sign-in, its token is asked for by Key.
	SignIn bool
	// Held is why the agreement does not hold though the key works: the owner agrees anew.
	Held   string
	ActsAs string
	State  string
	// Functions are what is agreed and in force, by function.
	Functions map[string]Agreed
	// Seen are the digests the server showed last.
	Seen map[string]string
	// Draft is what is agreed for the draft of the agent; For is that draft when these Functions are of it and
	// not those in force.
	Draft *DraftAgreed
	For   string
}

// DraftAgreed is what an owner agreed to for the draft Object of a working agent.
type DraftAgreed struct {
	Object    string            `json:"object"`
	Functions map[string]Agreed `json:"functions"`
}

// ConnectionSecretPrefix starts the names of the keys of connections in secret_values.
const ConnectionSecretPrefix = "sys-"

// ConnectionSecretName is the name of the value of a secret field of a connection in a revision of its key: a value
// of the revision before never stands in for one that could not be read.
func ConnectionSecretName(id string, rev int, field string) string {
	return ConnectionSecretPrefix + id + "-" + strconv.Itoa(rev) + "-" + strings.ReplaceAll(field, "_", "-")
}

// KeySecretPrefix starts the names of the values of the keys people have.
const KeySecretPrefix = "key-"

var keySecretRe = regexp.MustCompile(`^key-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-`)

// IsKeySecret says whether a name in secret_values is of a key of a person; other names may begin with key- too.
func IsKeySecret(name string) bool { return keySecretRe.MatchString(name) }

// KeySecretName is the name of the value of a secret field of what is kept under valuesName.
func KeySecretName(valuesName, field string) string {
	return valuesName + "-" + strings.ReplaceAll(field, "_", "-")
}

func (c *SystemConnection) secretName(field string) string {
	if c.ValuesName != "" {
		return KeySecretName(c.ValuesName, field)
	}
	return ConnectionSecretName(c.ID, c.KeyRev, field)
}

// SystemOf is the system of the name when it is open to the organization of the agent, else nil.
func (s *Snapshot) SystemOf(agent access.AgentKey, name string) *System {
	if s == nil {
		return nil
	}
	org := agent.Norm().Org
	y := s.Named(org, name)
	if y == nil || !y.OpenTo(s.SystemOrgs[org]) {
		return nil
	}
	return y
}

// SystemConnectionOf is the connection of an agent to a system, or nil. A revoked one is a connection too: the
// agent does not go back to an access of the file. object is the draft a trial goes on: its own connection, or
// that of the agent it changes, by what is agreed for the draft.
func (s *Snapshot) SystemConnectionOf(agent access.AgentKey, object, system string) *SystemConnection {
	if s == nil {
		return nil
	}
	if object != "" {
		if c := s.SystemConnections[draftKeyOf(object, system)]; c != nil {
			return c
		}
	}
	c := s.SystemConnections[accessKeyOf(agent.Norm(), system)]
	if c != nil && object != "" && c.Draft != nil && c.Draft.Object == object {
		over := *c
		over.Functions, over.For = c.Draft.Functions, object
		return &over
	}
	return c
}

// draftKeyOf is the key of the connection of a draft among SystemConnections; no name of an agent is like it.
func draftKeyOf(object, system string) string { return "\x1e" + object + "\x1f" + system }

// BySystem says whether a function goes by the connection of its owner and not by a server of the file: the
// agent has one, a revoked one too, or nothing else serves the function and the installation knows the system.
func (s *Snapshot) BySystem(agent access.AgentKey, object, ref, function string) bool {
	if s.SystemConnectionOf(agent, object, ref) != nil {
		return true
	}
	if s.SystemOf(agent, ref) == nil {
		return false
	}
	srv, ok := s.Resolve(ref)
	if !ok || !srv.Admits(agent) {
		return true
	}
	if function == "*" || srv.IsRead(ref, function) {
		return false
	}
	_, granted := s.Grant(agent, ref, function)
	return !granted
}

// SystemReason says why an agent may not use a function of a system by its connection on a path; "" – it may.
// Whose the connection is the guard asks at the call.
func (s *Snapshot) SystemReason(agent access.AgentKey, object, ref, function, path string) string {
	c, y := s.SystemConnectionOf(agent, object, ref), s.SystemOf(agent, ref)
	if y == nil {
		return ReasonForbidden
	}
	var agreed *Agreed
	if c != nil {
		if a, ok := c.Functions[function]; ok {
			agreed = &a
		}
	}
	f, known := y.For(function, agreed)
	if known {
		if ok, _ := y.Open(f); !ok {
			return ReasonForbidden
		}
	} else if !y.Takes(function) {
		return ReasonForbidden
	}
	if _, stopped := s.Stopped(ref, agent.Norm().Org); stopped {
		return ReasonStopped
	}
	off := func(owner string) string {
		if !y.Catalogued() {
			return ""
		}
		return s.SwitchesOf(ref, agent.Norm().Org, owner).Off(y, function, f.Effect)
	}
	if off("") == OffOrganization {
		return ReasonClosedByAdmin
	}
	switch {
	case c == nil:
		return ReasonNotConnectedSystem
	case c.State == ConnectionRevoked:
		return ReasonRevoked
	case !y.KeyFits(c):
		return ReasonNotConnectedSystem
	case off(c.Owner) != "":
		return ReasonSwitchedOff
	case c.Held != "":
		return ReasonNeedsConsent
	case c.State == ConnectionRefused:
		return ReasonKeyRefused
	}
	if !y.AddressAllowed(s.Owners, c.Address) {
		return ReasonAddressClosed
	}
	if agreed == nil || agreed.Effect != f.Effect {
		return ReasonNeedsConsent
	}
	a := *agreed
	if d, ok := y.Shown(function, c.Seen); ok && d != a.Digest {
		return ReasonFunctionChanged
	}
	switch {
	case a.Effect == EffectChange && path != PathAction:
		return ReasonLoopChange
	case a.Effect == EffectRead && path == PathAction:
		return ReasonNotAChange
	}
	return ""
}

// AddressAllowed says whether a connection may still work at its address: one the platform names, or one of the owner
// where the installation lets owners go.
func (y *System) AddressAllowed(o Owners, address string) bool {
	if slices.Contains(y.Addresses, address) || address == "" && len(y.Addresses) == 0 && !y.OwnAddress {
		return true
	}
	u, err := url.Parse(address)
	return y.OwnAddress && err == nil && u.Hostname() != "" && o.HostAllowed(u.Hostname())
}

// secretFields are the secret fields of the system as the file names them now.
func (y *System) secretFields() []string {
	var out []string
	for _, f := range y.Auth.Fields {
		if f.Secret {
			out = append(out, f.Name)
		}
	}
	return out
}

// connectionRefs are the references of the keys of the connections: the store reads them, so the masker knows
// their values before any request goes out.
func (s *Snapshot) connectionRefs() []secret.Ref {
	var out []secret.Ref
	for _, c := range s.SystemConnections {
		if c.State == ConnectionRevoked || c.Key != "" {
			continue
		}
		for _, f := range c.Secrets {
			if r, err := secret.ParseRef(secret.BackendDB + ":" + c.secretName(f)); err == nil {
				out = append(out, r)
			}
		}
	}
	return out
}

// ConnectionValues reads the values of the fields of a connection: the plain ones it holds, the secret ones
// from the store.
func (s *Snapshot) ConnectionValues(ctx context.Context, store *secret.Store, y *System, c *SystemConnection) (map[string]string, error) {
	if !y.KeyFits(c) {
		return nil, ErrOtherServer
	}
	if c.SignIn {
		return map[string]string{SignInKey: c.Key}, nil
	}
	out := map[string]string{}
	for k, v := range c.Fields {
		out[k] = v
	}
	for _, f := range y.secretFields() {
		r, err := secret.ParseRef(secret.BackendDB + ":" + c.secretName(f))
		if err != nil {
			return nil, err
		}
		v, err := store.Value(ctx, r)
		if err != nil {
			return nil, err
		}
		out[f] = v
	}
	return out, nil
}

// Values of a key that is a sign-in: SignInKey is the id of the key, whose token somebody has to ask for, and TokenField
// that token. No field of a system has such a name.
const (
	SignInKey  = "$key"
	TokenField = "$token"
)

// ErrHeaders is a connection whose values do not make the headers of a request.
var ErrHeaders = errors.New("integration: the values of the connection make no request")

// Headers are the headers of a request to the server of the system with the values of the fields and the
// address of the system. They hold the key: never into a journal, a log or an error.
func (y *System) Headers(address string, values map[string]string) (map[string]string, error) {
	out := map[string]string{}
	bad := false
	if t := values[TokenField]; t != "" {
		// what the system wants besides the key stays; how it takes a key says nothing of a token
		for _, h := range y.Auth.Headers {
			if len(h.Basic) == 0 && !templateRe.MatchString(h.Value) {
				out[h.Name] = h.Value
			}
		}
		if strings.ContainsFunc(t, func(r rune) bool { return r < 0x21 || r == 0x7f }) {
			return nil, ErrHeaders
		}
		out["Authorization"] = "Bearer " + t
		return out, nil
	}
	for _, h := range y.Auth.Headers {
		if len(h.Basic) == 2 {
			name, pass := values[h.Basic[0]], values[h.Basic[1]]
			bad = bad || name == "" || pass == "" || strings.Contains(name, ":")
			out[h.Name] = "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":"+pass))
			continue
		}
		v := templateRe.ReplaceAllStringFunc(h.Value, func(m string) string {
			name := m[1 : len(m)-1]
			x := values[name]
			if name == AddressField {
				x = address
			}
			bad = bad || x == ""
			return x
		})
		if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			bad = true
		}
		out[h.Name] = v
	}
	if bad {
		return nil, ErrHeaders
	}
	return out, nil
}

// FunctionDigest tells one function of a server from another: its name, what it does and its arguments. Words
// for people are not in it, nor is the order of lists, nor, of a read, the defaults: a server writes those
// anew with every start.
func FunctionDigest(name, effect string, schema json.RawMessage) string {
	var v any
	if json.Unmarshal(schema, &v) != nil {
		v = map[string]any{}
	}
	b, _ := json.Marshal([]any{name, effect, bareSchema(v, effect == EffectRead)})
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// schemaMaps are the keywords of JSON Schema whose value maps names to schemas: a name there may be "title".
var schemaMaps = []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"}

func bareSchema(v any, read bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, el := range x {
			switch {
			case slices.Contains([]string{"title", "description", "examples", "$comment"}, k), k == "default" && read:
				continue
			case slices.Contains(schemaMaps, k):
				if m, ok := el.(map[string]any); ok {
					inner := map[string]any{}
					for n, s := range m {
						inner[n] = bareSchema(s, read)
					}
					out[k] = inner
					continue
				}
			case k == "required" || k == "enum":
				if l, ok := el.([]any); ok {
					out[k] = sortedList(l)
					continue
				}
			case k == "const":
				out[k] = el
				continue
			}
			out[k] = bareSchema(el, read)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = bareSchema(el, read)
		}
		return out
	}
	return v
}

func sortedList(l []any) []any {
	out := slices.Clone(l)
	key := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	sort.SliceStable(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

// AnswerOf is an answer of a function as a document: servers put the JSON of their answer into a text, some of
// them under the key result.
func AnswerOf(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	for range 3 {
		if m, ok := v.(map[string]any); ok && len(m) == 1 {
			if s, ok := m["result"].(string); ok {
				v = s
			}
		}
		s, ok := v.(string)
		if !ok {
			return v
		}
		var inner any
		if json.Unmarshal([]byte(s), &inner) != nil {
			return v
		}
		v = inner
	}
	return v
}

// Find is the value of the path in an answer of a function.
func Find(raw json.RawMessage, path string) (any, bool) { return eventmap.Select(AnswerOf(raw), path) }

func loadSystemOrgs(ctx context.Context, q querier) (map[uuid.UUID]string, error) {
	rows, err := q.Query(ctx, `SELECT id, slug FROM organizations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var slug string
		if err := rows.Scan(&id, &slug); err != nil {
			return nil, err
		}
		out[id] = slug
	}
	return out, rows.Err()
}

func loadSystemConnections(ctx context.Context, q querier) (map[string]*SystemConnection, error) {
	rows, err := q.Query(ctx, `SELECT c.id::text, c.agent, c.org_id, coalesce(c.object_id::text, ''), c.system, c.owner_account::text, c.address,
		coalesce(k.fields, c.fields), coalesce(k.secrets, c.secrets), c.key_rev, c.acts_as, c.state, c.functions, c.seen, c.draft,
		coalesce(k.id::text, ''), coalesce(k.values_name, ''), c.held_reason, coalesce(k.org_system::text, ''), coalesce(k.server, ''),
		EXISTS (SELECT 1 FROM key_sign_ins i WHERE i.key_id = k.id AND i.values_name = k.values_name)
		FROM system_connections c LEFT JOIN system_keys k ON k.id = c.key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*SystemConnection{}
	for rows.Next() {
		c := &SystemConnection{}
		if err := rows.Scan(&c.ID, &c.Agent, &c.Org, &c.Object, &c.System, &c.Owner, &c.Address, &c.Fields, &c.Secrets, &c.KeyRev, &c.ActsAs, &c.State,
			&c.Functions, &c.Seen, &c.Draft, &c.Key, &c.ValuesName, &c.Held, &c.KeySystem, &c.KeyServer, &c.SignIn); err != nil {
			return nil, err
		}
		k := accessKeyOf(access.AgentKey{Org: c.Org, Name: c.Agent}, c.System)
		if c.Object != "" {
			k = draftKeyOf(c.Object, c.System)
		}
		out[k] = c
	}
	return out, rows.Err()
}

// loadKeyRefs are the references of every key people have, whether an agent works with it or not: the masker knows
// the values of all of them. The secrets by which servers know the organization are among them.
func loadKeyRefs(ctx context.Context, q querier) ([]secret.Ref, error) {
	rows, err := q.Query(ctx, `SELECT values_name, unnest(secrets) FROM system_keys WHERE state <> 'revoked'
		UNION ALL SELECT k.values_name, unnest(ARRAY['access', 'refresh']) FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name WHERE k.state <> 'revoked' AND i.renews
		UNION ALL SELECT k.values_name, 'access' FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name WHERE k.state <> 'revoked' AND NOT i.renews
		UNION ALL SELECT values_name, 'secret' FROM oauth_clients WHERE auth_method <> 'none'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secret.Ref
	for rows.Next() {
		var name, field string
		if err := rows.Scan(&name, &field); err != nil {
			return nil, err
		}
		if r, err := secret.ParseRef(secret.BackendDB + ":" + KeySecretName(name, field)); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}
