package accesses

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tools"
)

// Systems keeps the connections of agents to systems of the installation (spec 027): the key of the owner,
// checked by a call before anything is kept, and what the owner agreed the agent may do there.
type Systems struct {
	// Catalog finds the entry of the address of a server, nil – that of the release.
	Catalog func(address string) (*catalog.Entry, error)
	Pool    *pgxpool.Pool
	Values  *secret.Values
	// Store reads the keys that are kept already.
	Store *secret.Store
	Live  func() *integration.Snapshot
	// Dial builds a client of the server of a system with the headers of a key.
	Dial tools.SystemFactory
	Mask func(context.Context, string) string
	Sync func(ctx context.Context) error
	// Resolver is for tests; nil is the one of the host.
	Resolver *net.Resolver
	// PrivateAddresses is who may let the core go to an address that is no public one: "", operator or off.
	PrivateAddresses string
	// PublicURL is where a browser reaches the core: people come back there from the page of a service.
	PublicURL string
	Log       *slog.Logger
	// Tell writes to the owner of the agents in their direct messages, when one of these agents has them; nil – there is no chat.
	Tell func(ctx context.Context, agents []string, text string) error

	renewing singleflight.Group
}

// checkTimeout bounds the calls that prove a key: a person waits for them.
const checkTimeout = 20 * time.Second

// SystemTarget is a system a package uses and whose agent it is.
type SystemTarget = run.SystemUse

// States of a connection and of a function people and models see besides those of the base.
const (
	StateNoAccess     = "no_access"
	StateNeedsConsent = "needs_consent"
	StateChanged      = "changed"
	StateForbidden    = "forbidden"
	StateOff          = "off" // switched off for every agent of the owner
	StateStopped      = "stopped"
)

// SystemItem is a connection as its owner sees it: what is asked for and what is agreed. It names the system
// and never the server behind it.
type SystemItem struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Title string `json:"title"`
	State string `json:"state"`
	// Placement is where the core writes the system in the draft when the owner agrees; nil – the package names it.
	Placement *run.Placement `json:"placement,omitempty"`
	// Stopped is why people stopped the system here: nothing goes there, whatever the state says.
	Stopped *string `json:"stopped,omitempty"`
	// OwnerLeft: the owner was removed from the organization and the key was erased.
	OwnerLeft bool `json:"owner_left,omitempty"`
	// Held is why nothing goes there though the key works: other_account – the owner agrees anew.
	Held string `json:"held_reason,omitempty"`
	// Taken: the system takes the key of one person here, and somebody else has one.
	Taken bool `json:"taken,omitempty"`
	// Server is where the key goes, without the path: a path may hold a secret of who added it. AddedBy is who added
	// the system, for one of the organization.
	Server  string `json:"server,omitempty"`
	AddedBy string `json:"added_by,omitempty"`
	// Unproved: the server did not show that it looks at keys, so nobody knows whether the key is good.
	Unproved bool `json:"unproved,omitempty"`
	// Keyless: nobody enters a key there, and everybody acts as one account.
	Keyless bool `json:"keyless,omitempty"`
	// SignIn: a person may sign in on the page of the service instead of pasting a key.
	SignIn *SignInWay `json:"sign_in,omitempty"`
	// Own: the package of the agent describes the system, so its key is of this agent alone and has no name.
	Own bool `json:"own,omitempty"`
	// Key is the key of the owner it works with; nil – the key is of this agent alone.
	Key       *KeyRef  `json:"key,omitempty"`
	ActsAs    string   `json:"acts_as,omitempty"`
	Address   string   `json:"address,omitempty"`
	Addresses []string `json:"addresses"`
	// OwnAddress: the owner enters the address of their system.
	OwnAddress bool                      `json:"own_address,omitempty"`
	Hint       string                    `json:"hint,omitempty"`
	Fields     []integration.SystemField `json:"fields"`
	// SharedWithLive: the key is of the published agent too.
	SharedWithLive bool `json:"shared_with_live,omitempty"`
	// Digest is what the owner looks at: the agreement is to it and to nothing else.
	Digest    string           `json:"digest,omitempty"`
	CheckedAt *string          `json:"checked_at,omitempty"`
	Functions []SystemFunction `json:"functions"`
	// Unused: the latest version asks for nothing there; the key is still kept.
	Unused bool `json:"unused,omitempty"`
	// Waits: what is shown as allowed more than before works when every connection of the agent runs its latest
	// version; till then the version that works keeps to what it had.
	Waits bool `json:"waits,omitempty"`
}

// SystemFunction is a function the package asks for.
type SystemFunction struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Effect string `json:"effect"`
	Undo   bool   `json:"undo"`
	// Listed: only the server names the function, Words are its own of it.
	Listed      bool   `json:"listed,omitempty"`
	Words       string `json:"words,omitempty"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	Mode        string `json:"mode,omitempty"`
	AutoAllowed bool   `json:"auto_allowed"`
	// AutoReason is why a change the installation lets go without asking is asked about all the same: no_target –
	// no event of the agent says what it is about.
	AutoReason     string                       `json:"auto_reason,omitempty"`
	NeedsRecipient bool                         `json:"needs_recipient,omitempty"`
	Recipient      *integration.AgreedRecipient `json:"recipient,omitempty"`
	// Origins are where the target of a change without asking comes from; none – every change is asked about.
	Origins []string `json:"origins,omitempty"`
	// Off is why it is off for every agent of the owner, whatever is agreed here: owner, new, organization.
	Off string `json:"off,omitempty"`
	// Request is what the core sends for a function without a server, and Answer the names of what the agent gets of it:
	// the title is of whoever described the system.
	Request string   `json:"request,omitempty"`
	Answer  []string `json:"answer,omitempty"`
}

// Choice is how the owner lets the agent make a change.
type Choice struct {
	Mode string `json:"mode"`
	// Recipient is the only one who gets the messages of the function; a mode without asking needs one.
	Recipient string `json:"recipient"`
	// When is when the agent makes the change: it goes into the package and not into the agreement.
	When string `json:"when,omitempty"`
}

// connectionRow is a connection as the base has it.
type connectionRow struct {
	id, address, actsAs, state string
	reason                     string // why it is in the state, as the core wrote it
	held                       string // why the agreement does not hold though the key works
	key                        *uuid.UUID
	keyName, keyState          string
	owner                      uuid.UUID
	object                     *uuid.UUID
	keyRev                     int
	bare                       bool // it was connected without a key
	functions                  map[string]integration.Agreed
	draft, waiting             *draftAgreement
	seen                       map[string]string
	checked                    *time.Time
}

// draftAgreement is what the owner agreed to for a version of a working agent that is not in force: of the draft
// Object, or published already ("").
type draftAgreement struct {
	Object    string                        `json:"object,omitempty"`
	Functions map[string]integration.Agreed `json:"functions"`
	Schemas   map[string]modelSchema        `json:"schemas"`
}

// modelSchema is what the model sees of a function.
type modelSchema struct {
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// maxSchema bounds what is kept of one function.
const maxSchema = 32 << 10

func (s *Systems) row(ctx context.Context, q pgxQuerier, t SystemTarget, lock bool) (*connectionRow, error) {
	where, of := `c.agent = $1 AND c.object_id IS NULL`, any(t.Agent)
	if ofDraft(t) {
		where, of = `c.object_id = $1`, t.Object
	}
	sql := `SELECT c.id::text, c.address, c.acts_as, c.state, c.check_reason, c.held_reason, c.key_id, coalesce(k.name, ''), coalesce(k.state, ''),
			c.owner_account, c.object_id, c.key_rev, c.functions, c.draft, c.waiting, c.seen, c.checked_at, c.key_id IS NULL AND cardinality(c.secrets) = 0
		FROM system_connections c LEFT JOIN system_keys k ON k.id = c.key_id WHERE ` + where + ` AND c.system = $2 AND c.org_id = charter_org()`
	if lock {
		sql += ` FOR UPDATE OF c`
	}
	c := &connectionRow{}
	err := q.QueryRow(ctx, sql, of, t.System).Scan(&c.id, &c.address, &c.actsAs, &c.state, &c.reason, &c.held, &c.key, &c.keyName, &c.keyState, &c.owner, &c.object, &c.keyRev, &c.functions, &c.draft, &c.waiting, &c.seen, &c.checked, &c.bare)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// ofDraft says whether the connection is of a draft and not of an agent: nobody published it yet.
func ofDraft(t SystemTarget) bool { return t.Object != uuid.Nil && !t.Live }

// ofChanges says whether the target is what a draft changes in an agent that works: agreed to apart, it holds from the
// next version on.
func ofChanges(t SystemTarget) bool { return t.Object != uuid.Nil && t.Live && !t.Same }

// draftOf is the draft of the target as the snapshot names it.
func draftOf(t SystemTarget) string {
	if t.Object == uuid.Nil {
		return ""
	}
	return t.Object.String()
}

// agreedBefore says whether somebody agreed to something for the connection that would hold with another key.
func (c *connectionRow) agreedBefore() bool {
	return c != nil && c.state != integration.ConnectionRevoked && (len(c.functions) > 0 || c.draft != nil || c.waiting != nil)
}

type pgxQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Systems) raise(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1`); err != nil {
		return err
	}
	s.synced(ctx)
	return nil
}

func (s *Systems) synced(ctx context.Context) {
	if s.Sync != nil {
		_ = s.Sync(ctx)
	}
}

// system is the system of the target, open to the organization, or a refusal.
func (s *Systems) system(ctx context.Context, t SystemTarget) (*integration.System, error) {
	name := t.System
	y := s.Live().With(t.Own).SystemOf(access.AgentOf(ctx, ""), name)
	if y == nil {
		return nil, refuse(http.StatusNotFound, "system_unknown", "the installation has no system %s for this organization", name)
	}
	return y, nil
}

// asked are the functions the target asks for, sorted: "*" is every open function to read the file describes.
func asked(y *integration.System, t SystemTarget) []string {
	var out []string
	for _, f := range t.Functions {
		if f != "*" {
			out = append(out, f)
			continue
		}
		for _, n := range y.FunctionNames() {
			if ok, _ := y.Allowed(n); ok && !y.Functions[n].Listed && y.Functions[n].Effect == integration.EffectRead {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// Kept are the connections the target has besides those its package uses: a version that is not in force yet may
// not name a system the agent still works in, and its owner takes the key back all the same.
func (s *Systems) Kept(ctx context.Context, t SystemTarget, used []string) ([]SystemItem, error) {
	where, of := `agent = $1 AND object_id IS NULL`, any(t.Agent)
	if ofDraft(t) {
		where, of = `object_id = $1`, t.Object
	}
	rows, err := s.Pool.Query(ctx, `SELECT system FROM system_connections WHERE `+where+` AND org_id = charter_org() AND state <> 'revoked'
		AND NOT (system = ANY($2)) ORDER BY system`, of, used)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []SystemItem
	for _, n := range names {
		y := s.named(ctx, n)
		if y == nil {
			y = &integration.System{Name: n, Title: n}
		}
		t.System, t.Functions = n, nil
		c, err := s.row(ctx, s.Pool, t, false)
		if err != nil {
			return nil, err
		}
		it := s.item(ctx, y, t, c)
		it.Unused, it.Addresses, it.Fields = true, []string{}, []integration.SystemField{}
		out = append(out, it)
	}
	return out, nil
}

// Item is the connection of the target as its owner sees it, without a call to the system.
func (s *Systems) Item(ctx context.Context, t SystemTarget) (SystemItem, error) {
	y, err := s.system(ctx, t)
	if err != nil {
		return SystemItem{}, err
	}
	c, err := s.row(ctx, s.Pool, t, false)
	if err != nil {
		return SystemItem{}, err
	}
	it := s.item(ctx, y, t, c)
	if why, stopped := s.Live().Stopped(t.System, access.AgentOf(ctx, "").Norm().Org); stopped {
		it.Stopped = &why
	}
	if y.Catalogued() {
		w := s.Live().SwitchesOf(y.Name, access.AgentOf(ctx, "").Norm().Org, t.Owner.String())
		for i, f := range it.Functions {
			if f.State != StateForbidden {
				it.Functions[i].Off = w.Off(y, f.Name, f.Effect)
			}
		}
	}
	it.Taken, err = s.Taken(ctx, y, t.Owner)
	return it, err
}

func (s *Systems) item(ctx context.Context, y *integration.System, t SystemTarget, c *connectionRow) SystemItem {
	it := SystemItem{Placement: t.Placement, Kind: "system", Name: y.Name, Title: y.Title, State: StateNoAccess, Addresses: y.Addresses, OwnAddress: y.OwnAddress, Hint: y.Auth.Hint, Fields: y.Auth.Fields,
		Functions: []SystemFunction{}, SharedWithLive: t.Live, Own: !s.catalogued(ctx, y.Name), Keyless: y.Keyless()}
	if y.OfOrg() {
		it.Server, it.AddedBy, it.Unproved = y.Origin, y.Added.AddedBy, y.Added.Proof == integration.ProofNone && !y.Keyless()
		it.SignIn = s.SignInWay(y)
	}
	mine := c != nil && c.owner == t.Owner
	if mine && y.Catalogued() && c.state != integration.ConnectionRevoked && c.bare != y.Keyless() {
		mine = false // the system took a key then and takes none now, or the other way: it is connected anew
	}
	if mine {
		it.State, it.OwnerLeft = c.state, c.state == integration.ConnectionRevoked && c.reason == integration.OwnerLeft
		it.Waits = c.waiting != nil && t.Object == uuid.Nil
		if c.key != nil {
			it.Key = &KeyRef{ID: c.key.String(), Name: c.keyName}
		}
		if c.held != "" {
			it.Held, it.State = c.held, c.keyState // the key works or not; what is agreed does not hold
		}
		if c.state != integration.ConnectionRevoked {
			it.ActsAs, it.Address = c.actsAs, c.address
			it.Digest = shownDigest(y, t, c.address, c.keyRev, c.seen)
			if c.checked != nil {
				at := c.checked.UTC().Format(time.RFC3339)
				it.CheckedAt = &at
			}
		}
	}
	for _, n := range asked(y, t) {
		var agreed *integration.Agreed
		if mine && c.held == "" {
			if a, ok := c.agreed(t)[n]; ok {
				agreed = &a
			}
		}
		f, known := y.For(n, agreed)
		v := SystemFunction{Name: n, Title: f.Title, Effect: f.Effect, Undo: f.Undo, Listed: f.Listed, Words: f.Words, State: StateNeedsConsent, AutoAllowed: y.AutoAllowed(n) && (f.Recipient != nil || len(t.Origins[n]) > 0), NeedsRecipient: f.Recipient != nil,
			Origins: t.Origins[n]}
		if f.Request != nil {
			v.Request, v.Answer = f.Request.Shown(), f.AnswerNames()
		}
		if !v.AutoAllowed && y.AutoAllowed(n) {
			v.AutoReason = integration.ReasonNoTarget
		}
		if !known {
			v.State = StateForbidden
			if y.Takes(n) {
				v.Title, v.Effect, v.Listed, v.Reason = n, integration.EffectChange, true, integration.ReasonNotListed
			}
		} else if ok, why := y.Open(f); !ok {
			v.State, v.Reason = StateForbidden, why
		} else if mine {
			if a := agreed; a != nil && a.Effect == f.Effect {
				v.State, v.Mode, v.Recipient = "ok", a.Mode, a.Recipient
				if d, ok := y.Shown(n, c.seen); ok && d != a.Digest {
					v.State = StateChanged
					if d == "" {
						v.Reason = integration.ReasonNotListed
					}
				}
				if a.Mode == integration.ModeAuto && f.Recipient == nil && !slices.Equal(a.Origins, t.Origins[n]) {
					v.State = StateNeedsConsent // the events the target comes from are others: until the owner looks, a person is asked
				}
			}
		}
		it.Functions = append(it.Functions, v)
	}
	return it
}

// agreed is what is agreed for the target: for the draft of an agent that works, what was agreed for it, else
// for the latest version, which may still wait for the connections of the agent to run it.
func (c *connectionRow) agreed(t SystemTarget) map[string]integration.Agreed {
	switch {
	case ofChanges(t) && c.draft != nil && c.draft.Object == t.Object.String():
		return c.draft.Functions
	case c.waiting != nil:
		return c.waiting.Functions
	}
	return c.functions
}

// Summary is one word for the whole connection: what a model and a badge go by.
func (it SystemItem) Summary() string {
	if it.Stopped != nil {
		return StateStopped
	}
	if it.State != integration.ConnectionOK {
		return it.State
	}
	for _, st := range []string{StateChanged, StateNeedsConsent} {
		if slices.ContainsFunc(it.Functions, func(f SystemFunction) bool { return f.State == st }) {
			return st
		}
	}
	return integration.ConnectionOK
}

// shownDigest is the digest of what the owner is shown: the address, the key, and of every function asked for
// what the server shows, what it does and whether it may go without asking.
func shownDigest(y *integration.System, t SystemTarget, address string, keyRev int, seen map[string]string) string {
	type fn struct {
		Name, Digest, Effect string
		Auto                 bool
		Origins              []string
	}
	var fns []fn
	for _, n := range asked(y, t) {
		if ok, _ := y.Allowed(n); ok {
			d, _ := y.Shown(n, seen)
			if d == "" {
				d = y.Functions[n].ListedDigest // shown to someone before this connection asked for it
			}
			fns = append(fns, fn{n, d, y.Functions[n].Effect, y.AutoAllowed(n), t.Origins[n]})
		}
	}
	shown := []any{address, keyRev, fns}
	if t.Placement != nil {
		shown = append(shown, t.Placement) // where it is written and what it takes the place of
	}
	b, _ := json.Marshal(shown)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Enter is Connect with the fields of a new key.
func (s *Systems) Enter(ctx context.Context, by audit.Actor, byAccount uuid.UUID, t SystemTarget, address string, values map[string]string) (SystemItem, error) {
	return s.Connect(ctx, by, byAccount, t, Given{Address: address, Values: values})
}

// addressOf is the address a key goes to: one the platform names, or one of the owner where the installation lets it.
func (s *Systems) addressOf(ctx context.Context, y *integration.System, address string) (string, error) {
	var err error
	switch {
	case address == "" && len(y.Addresses) == 1:
		address = y.Addresses[0]
	case len(y.Addresses) == 0 && address == "":
	case slices.Contains(y.Addresses, address):
	case !y.OwnAddress:
		return "", refuse(http.StatusUnprocessableEntity, "address_unknown", "choose one of the addresses of %s", y.Title)
	default:
		// the network behind the name is looked at here to tell the owner at once, and again at every connection
		if address, err = connector.Address(ctx, connector.PolicyOf(y, s.Live().Owners, ""), s.Resolver, address); err != nil {
			code, text := "address_invalid", "the address is https:// and a name, without a page of the system"
			if errors.Is(err, netguard.ErrPrivate) || errors.Is(err, netguard.ErrPort) {
				code, text = "address_private", "the address leads into a network the core does not go to"
			}
			return "", refuse(http.StatusUnprocessableEntity, code, "%s", text)
		}
		if !connector.Reachable(y, s.Live().Owners, address) {
			return "", refuse(http.StatusUnprocessableEntity, "address_denied", "this installation does not let agents work at this address")
		}
	}
	return address, nil
}

// enterOwn takes the key of a system the package of the agent describes. Nothing of a key that does not work is kept.
func (s *Systems) enterOwn(ctx context.Context, by audit.Actor, byAccount uuid.UUID, t SystemTarget, y *integration.System, address string, values map[string]string) (_ SystemItem, err error) {
	if s.Values == nil {
		return SystemItem{}, refuse(http.StatusConflict, "backend_disabled", "%s", secret.ErrBackendOff.Error())
	}
	if address, err = s.addressOf(ctx, y, address); err != nil {
		return SystemItem{}, err
	}
	secrets, plain, err := systemFields(y, values)
	if err != nil {
		return SystemItem{}, err
	}
	proved, err := s.typed(ctx, by, t.Owner, y, address, values)
	if err != nil {
		return SystemItem{}, err
	}
	saved := false
	defer s.kept(ctx, by, y, address, proved, &saved, &err)
	y = s.shown(ctx, y, proved.defs)
	tx, err := s.begin(ctx, t, func(tx pgx.Tx) error { return stillMember(ctx, tx, t.Owner) })
	if err != nil {
		return SystemItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// one at a time: who else has the system is counted under the lock of the registry
	if !y.IsolatedKeys {
		others, err := s.others(ctx, tx, y, t.Owner)
		if err != nil {
			return SystemItem{}, err
		}
		if others {
			return SystemItem{}, refuse(http.StatusConflict, "one_owner", "%s takes the key of one owner here, and someone has connected it", y.Title)
		}
	}
	prev, err := s.row(ctx, tx, t, true)
	if err != nil {
		return SystemItem{}, err
	}
	fields, _ := json.Marshal(plain)
	seen, _ := json.Marshal(ofTarget(y, t, proved.digests))
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	var id string
	rev := 1
	switch {
	case prev != nil:
		id, rev = prev.id, prev.keyRev+1
		_, err = tx.Exec(ctx, `UPDATE system_connections SET owner_account = $2, address = $3, fields = $4, acts_as = $5, state = 'ok', check_reason = '',
			checked_at = now(), seen = $6, seen_at = now(), set_by = $7, set_at = now(), key_rev = key_rev + 1, secrets = $8 WHERE id = $1`,
			id, t.Owner, address, fields, proved.actsAs, seen, byAccount, names)
	default:
		var object *uuid.UUID
		agent := t.Agent
		if ofDraft(t) {
			object, agent = &t.Object, ""
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO system_connections (agent, object_id, system, owner_account, address, fields, acts_as, state, checked_at, seen, seen_at, set_by, secrets)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'ok', now(), $8, now(), $9, $10) RETURNING id::text`,
			agent, object, y.Name, t.Owner, address, fields, proved.actsAs, seen, byAccount, names).Scan(&id)
	}
	if err != nil {
		return SystemItem{}, err
	}
	// an agreement is to the functions of one address and of one owner: elsewhere it is given anew
	if prev != nil && (prev.address != address || prev.owner != t.Owner) {
		if _, err := tx.Exec(ctx, `UPDATE system_connections SET functions = '{}', schemas = '{}', draft = NULL, waiting = NULL WHERE id = $1`, id); err != nil {
			return SystemItem{}, err
		}
	}
	keep := []string{}
	for f, v := range secrets {
		name := integration.ConnectionSecretName(id, rev, f)
		keep = append(keep, name)
		if err := s.Values.Set(ctx, tx, name, v, by.Name); err != nil {
			return SystemItem{}, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name LIKE $1 AND NOT (name = ANY($2))`, integration.ConnectionSecretPrefix+id+"-%", keep); err != nil {
		return SystemItem{}, err
	}
	if err := s.commit(ctx, tx, by, audit.AccessSet, t, map[string]any{"address": address, "acts_as": proved.actsAs}); err != nil {
		return SystemItem{}, err
	}
	saved = true
	return s.Item(ctx, t)
}

// stillMember refuses the key of who was removed from the organization while the system looked at it. It holds the
// membership until the transaction ends: a removal waits, and takes the key with the others.
func stillMember(ctx context.Context, tx pgx.Tx, owner uuid.UUID) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM organization_members WHERE org_id = charter_org() AND account_id = $1 FOR KEY SHARE`, owner).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse(http.StatusConflict, "stale", "the owner is not in this organization any more")
	}
	return err
}

// begin starts a change of a connection. The agent is locked first, as its transfer and its grants do, then the
// state of the registry, as an apply does: whoever changes either waits, and nobody waits in a circle. A
// connection of an agent is of its owner of now. first is done before those locks: what takes the draft too.
func (s *Systems) begin(ctx context.Context, t SystemTarget, first ...func(pgx.Tx) error) (pgx.Tx, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range first {
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return nil, err
		}
	}
	if !ofDraft(t) {
		var owner uuid.UUID
		err = tx.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = $1 AND org_id = charter_org() FOR SHARE`, t.Agent).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && owner != t.Owner {
			err = refuse(http.StatusConflict, "stale", "the agent %s has another owner now", t.Agent)
		}
	}
	if err == nil {
		_, err = tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`)
	}
	if err == nil && ofDraft(t) {
		// a publication and an archive take the registry first too: what they did with the draft is seen now
		var gone bool
		err = tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL OR EXISTS (SELECT 1 FROM agent_drafts d WHERE d.object_id = o.id)
			FROM objects o WHERE o.id = $1`, t.Object).Scan(&gone)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		if gone {
			err = refuse(http.StatusConflict, "stale", "the draft is published or archived by now: open the agent")
		}
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// others says whether another owner has the system connected: of the installation, or of the organization that added it.
// The rows of every organization are seen for this one query of the transaction; one that has a system of its own by the
// name uses that one.
func (s *Systems) others(ctx context.Context, tx pgx.Tx, y *integration.System, owner uuid.UUID) (bool, error) {
	if y.OfOrg() {
		var yes bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_connections WHERE org_id = $3 AND system = $1 AND owner_account <> $2 AND state <> 'revoked')
			OR EXISTS (SELECT 1 FROM system_keys WHERE org_id = $3 AND system = $1 AND account_id <> $2 AND state <> 'revoked')`, y.Name, owner, y.Added.Org).Scan(&yes)
		return yes, err
	}
	var mode string
	if err := tx.QueryRow(ctx, `SELECT coalesce(current_setting('charter.mode', true), '')`).Scan(&mode); err != nil {
		return false, err
	}
	set := func(m string) error {
		_, err := tx.Exec(ctx, `SELECT set_config('charter.mode', $1, true)`, m)
		return err
	}
	if err := set("system"); err != nil {
		return false, err
	}
	var yes bool
	if err := tx.QueryRow(ctx, `WITH own AS (SELECT org_id FROM org_systems WHERE name = $1)
		SELECT EXISTS (SELECT 1 FROM system_connections
			WHERE system = $1 AND owner_account <> $2 AND state <> 'revoked' AND org_id NOT IN (SELECT org_id FROM own))
		OR EXISTS (SELECT 1 FROM system_keys WHERE system = $1 AND account_id <> $2 AND state <> 'revoked' AND org_id NOT IN (SELECT org_id FROM own))`, y.Name, owner).Scan(&yes); err != nil {
		return false, err
	}
	return yes, set(mode)
}

func (s *Systems) commit(ctx context.Context, tx pgx.Tx, by audit.Actor, action audit.Action, t SystemTarget, details any) error {
	if err := audit.Write(ctx, tx, by.Entry(action, "system:"+t.Agent+"/"+t.System, details)); err != nil {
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

func systemFields(y *integration.System, values map[string]string) (secrets, plain map[string]string, err error) {
	secrets, plain = map[string]string{}, map[string]string{}
	var want []string
	for _, f := range y.Auth.Fields {
		want = append(want, f.Name)
	}
	if len(values) != len(want) {
		return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "enter exactly the fields %s", strings.Join(want, ", "))
	}
	for _, f := range y.Auth.Fields {
		v, ok := values[f.Name]
		switch {
		case !ok:
			return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "enter exactly the fields %s", strings.Join(want, ", "))
		case strings.ContainsFunc(v, func(r rune) bool { return r < 0x21 || r == 0x7f }):
			return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "the field %s has spaces or line breaks: copy the key again", f.Name)
		case f.Secret && len(v) < secret.MinValueLen:
			return nil, nil, refuse(http.StatusUnprocessableEntity, "too_short", "the field %s is shorter than %d characters", f.Name, secret.MinValueLen)
		case v == "" || len(v) > 4096:
			return nil, nil, refuse(http.StatusUnprocessableEntity, "fields", "the field %s: up to 4096 characters", f.Name)
		case f.Secret:
			secrets[f.Name] = v
		default:
			plain[f.Name] = v
		}
	}
	return secrets, plain, nil
}

// proof is what a key showed: whose it is, when the system tells, and the functions of the server.
type proof struct {
	actsAs  string
	digests map[string]string
	defs    []driver.ToolDef
}

// prove calls the system with the key. Three answers: the key works; the system does not take it; it cannot
// be told now. A server may refuse a key in an answer that looks like any other: only the value the platform
// named proves it.
func (s *Systems) prove(ctx context.Context, y *integration.System, address string, values map[string]string) (proof, error) {
	b, err := s.open(y, address, values)
	if errors.Is(err, integration.ErrHeaders) {
		return proof{}, refuse(http.StatusUnprocessableEntity, "fields", "the values make no request")
	}
	if err != nil {
		return proof{}, s.unproved(y, err)
	}
	headers, _ := y.Headers(address, values)
	defer func() { _ = b.Close() }()
	ctx, done := context.WithTimeout(ctx, checkTimeout)
	defer done()
	// the answer may hold the key as it was entered: it is not in the masker yet
	clean := func(text string) string {
		for _, v := range values {
			if len(v) >= secret.MinValueLen {
				text = strings.ReplaceAll(text, v, "[hidden]")
			}
		}
		for _, v := range headers {
			// as it went: the name and the password of basic are in it encoded
			if _, enc, ok := strings.Cut(v, " "); ok && len(enc) >= secret.MinValueLen {
				text = strings.ReplaceAll(text, enc, "[hidden]")
			}
		}
		if s.Mask != nil {
			text = s.Mask(ctx, text)
		}
		if r := []rune(text); len(r) > 300 {
			text = string(r[:300]) + "…"
		}
		return text
	}
	var res json.RawMessage
	var te *driver.ToolError
	var u driver.Unauthorized
	called := y.Check.Function != "" && (!y.OfOrg() || y.Added.Proof == integration.ProofFunction)
	if called {
		args, _ := json.Marshal(y.Check.Args)
		res, err = b.Call(ctx, "", y.Check.Function, args)
	}
	switch {
	case errors.As(err, &te):
		return proof{}, notAccepted(y, clean(said(te.Text)))
	case errors.As(err, &u) && u.Unauthorized():
		return proof{}, notAccepted(y, "")
	case errors.Is(err, driver.ErrRefused):
		return proof{}, notAccepted(y, clean(err.Error()))
	case err != nil:
		return proof{}, s.unproved(y, err)
	}
	if called && !checked(y, res) {
		return proof{}, notAccepted(y, clean(said(string(res))))
	}
	var p proof
	p.defs, err = b.List(ctx, "")
	if (y.OfOrg() || y.Keyless()) && (errors.As(err, &u) && u.Unauthorized() || errors.Is(err, driver.ErrRefused)) {
		return proof{}, notAccepted(y, "")
	}
	if err != nil {
		return proof{}, s.unproved(y, err)
	}
	if y.Keyless() && len(p.defs) == 0 {
		return proof{}, refuse(http.StatusUnprocessableEntity, "no_tools", "%s answered and shows no functions", y.Title)
	}
	p.digests = tools.Digests(y, p.defs)
	if a := y.ActsAs; a != nil {
		// whose key it is, is a courtesy: without an answer the connection says that it is not known
		args, _ := json.Marshal(a.Args)
		if res, err := b.Call(ctx, "", a.Function, args); err == nil {
			if v, ok := integration.Find(res, a.Path); ok {
				if name, ok := v.(string); ok && len(name) <= 200 {
					p.actsAs = clean(name)
				}
			}
		}
	}
	return p, nil
}

// checked says whether the answer of the check is that of a good key: the installation names a path that must be there;
// of a system an organization added only the server says that something went wrong.
func checked(y *integration.System, res json.RawMessage) bool {
	if y.OfOrg() {
		return !integration.Failed(res)
	}
	_, ok := integration.Find(res, y.Check.Path)
	return ok
}

// recipient reads the name of who gets the messages: the owner sees whom they named and not an id. A value the
// system does not know is refused.
func (s *Systems) recipient(ctx context.Context, y *integration.System, address string, values map[string]string, r integration.Recipient, value string) (string, error) {
	if r.Lookup == nil {
		return value, nil
	}
	b, err := s.open(y, address, values)
	if errors.Is(err, integration.ErrHeaders) {
		return "", refuse(http.StatusUnprocessableEntity, "fields", "the values make no request")
	}
	if err != nil {
		return "", s.unproved(y, err)
	}
	defer func() { _ = b.Close() }()
	ctx, done := context.WithTimeout(ctx, checkTimeout)
	defer done()
	args, _ := json.Marshal(map[string]string{r.LookupArg: value})
	res, err := b.Call(ctx, "", r.Lookup.Function, args)
	var te *driver.ToolError
	if err != nil && !errors.As(err, &te) {
		return "", s.unproved(y, err)
	}
	name, ok := integration.Find(res, r.Lookup.Path)
	title, _ := name.(string)
	if err != nil || !ok || len(title) > 200 {
		return "", refuse(http.StatusUnprocessableEntity, "recipient_invalid", "%s knows nobody by %q", y.Title, value)
	}
	if title == "" {
		title = value // a direct message has no name of its own
	}
	return title, nil
}

func notAccepted(y *integration.System, detail string) *Error {
	e := refuse(http.StatusUnprocessableEntity, "not_accepted", "%s does not take the key", y.Title)
	if y.Keyless() {
		e = refuse(http.StatusUnprocessableEntity, "key_needed", "%s asks for a key, and it was added as one without", y.Title)
	}
	e.Detail = detail
	return e
}

// said is the words of an answer that is a document with an error in it; else the answer as it is.
func said(text string) string {
	m, ok := integration.AnswerOf(json.RawMessage(text)).(map[string]any)
	if !ok {
		return text
	}
	for _, k := range []string{"error", "message", "detail"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return text
}

func (s *Systems) unproved(y *integration.System, _ error) error {
	if y.Keyless() {
		return refuse(http.StatusBadGateway, "server_unreachable", "%s did not answer: try again", y.Title)
	}
	return refuse(http.StatusBadGateway, "check_failed", "%s did not answer, so the key is not checked and not kept: try again", y.Title)
}

// values reads the key that is kept.
func (s *Systems) values(ctx context.Context, y *integration.System, t SystemTarget) (*integration.SystemConnection, map[string]string, error) {
	snap := s.Live()
	c := snap.SystemConnectionOf(access.AgentOf(ctx, t.Agent), draftOf(t), t.System)
	if c == nil || c.Owner != t.Owner.String() || c.State == integration.ConnectionRevoked {
		return nil, nil, refuse(http.StatusNotFound, "not_found", "nobody connected %s yet", y.Title)
	}
	v, err := snap.ConnectionValues(ctx, s.Store, y, c)
	if err != nil {
		return nil, nil, refuse(http.StatusConflict, "no_value", "the key of %s cannot be read: enter it again", y.Title)
	}
	return c, v, nil
}

// Recheck proves the kept key again and learns what the server shows now.
func (s *Systems) Recheck(ctx context.Context, by audit.Actor, t SystemTarget) (SystemItem, error) {
	y, err := s.system(ctx, t)
	if err != nil {
		return SystemItem{}, err
	}
	c, values, err := s.values(ctx, y, t)
	if err != nil {
		return SystemItem{}, err
	}
	if c.Key != "" {
		return s.recheckKey(ctx, by, t, y, c)
	}
	p, err := s.prove(ctx, y, c.Address, values)
	state, reason := integration.ConnectionOK, ""
	var e *Error
	if errors.As(err, &e) && (e.Code == "not_accepted" || e.Code == "key_needed") {
		state, reason = integration.ConnectionRefused, e.Code
	} else if err != nil {
		return SystemItem{}, err
	}
	if state == integration.ConnectionOK {
		y = s.shown(ctx, y, p.defs)
	}
	tx, err := s.begin(ctx, t)
	if err != nil {
		return SystemItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	seen, _ := json.Marshal(ofTarget(y, t, p.digests))
	if _, err := tx.Exec(ctx, `UPDATE system_connections SET state = $3, check_reason = $4, checked_at = now(),
		seen = CASE WHEN $3 = 'ok' THEN $5::jsonb ELSE seen END, acts_as = CASE WHEN $3 = 'ok' AND $6 <> '' THEN $6 ELSE acts_as END
		WHERE id = $1 AND key_rev = $2 AND state <> 'revoked'`, c.ID, c.KeyRev, state, reason, seen, p.actsAs); err != nil {
		return SystemItem{}, err
	}
	if err := s.commit(ctx, tx, by, audit.AccessChecked, t, map[string]any{"state": state}); err != nil {
		return SystemItem{}, err
	}
	return s.Item(ctx, t)
}

// recheckKey is Recheck of a key several agents may work with: all of them learn whether it works, and this one what
// the server shows of its functions.
func (s *Systems) recheckKey(ctx context.Context, by audit.Actor, t SystemTarget, y *integration.System, c *integration.SystemConnection) (SystemItem, error) {
	id, err := uuid.Parse(c.Key)
	if err != nil {
		return SystemItem{}, err
	}
	k, err := s.key(ctx, s.Pool, t.Owner, id, false)
	if err != nil {
		return SystemItem{}, err
	}
	state, p, err := s.proveKept(ctx, by, t.Owner, y, k)
	if err != nil {
		return SystemItem{}, err
	}
	if state == integration.ConnectionOK {
		y = s.shown(ctx, y, p.defs)
		if err := s.Seen(ctx, c.ID, c.KeyRev, ofTarget(y, t, p.digests)); err != nil {
			return SystemItem{}, err
		}
	}
	return s.Item(ctx, t)
}

// Agree is the word of the owner: the agent may call these functions of what the package asks for. digest is
// what they were shown; the server is asked again, and an agreement is never to something they did not see.
// Functions left out are not agreed to.
func (s *Systems) Agree(ctx context.Context, by audit.Actor, t SystemTarget, digest string, choices map[string]Choice) (SystemItem, error) {
	return s.AgreeAnd(ctx, by, t, digest, choices, nil)
}

// AgreeAnd is Agree with something done in the same transaction, both or neither: with is given the arguments of
// the functions as the system shows them.
func (s *Systems) AgreeAnd(ctx context.Context, by audit.Actor, t SystemTarget, digest string, choices map[string]Choice,
	with func(ctx context.Context, tx pgx.Tx, schemas map[string]json.RawMessage) error) (SystemItem, error) {
	y, err := s.system(ctx, t)
	if err != nil {
		return SystemItem{}, err
	}
	want := asked(y, t)
	for n, ch := range choices {
		f := y.Functions[n]
		switch {
		case !slices.Contains(want, n):
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "function_unknown", "the agent does not ask for %s.%s", t.System, n)
		case ch.Mode != "" && ch.Mode != integration.ModeApproval && ch.Mode != integration.ModeAuto || f.Effect == integration.EffectRead && ch.Mode != "":
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "invalid", "%s: the mode of a change is approval or auto", n)
		case ch.Mode == integration.ModeAuto && !y.AutoAllowed(n):
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "auto_forbidden", "%s always waits for a person in this installation", f.Title)
		case ch.Mode == integration.ModeAuto && f.Recipient != nil && ch.Recipient == "":
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "recipient_required", "%s: name who gets the message first", f.Title)
		case ch.Mode == integration.ModeAuto && f.Recipient == nil && len(t.Origins[n]) == 0:
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "no_target", "%s: no event of the agent says what it is about, so every change waits for a person", f.Title)
		case ch.Recipient != "" && (f.Recipient == nil || len(ch.Recipient) > 200):
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "recipient_invalid", "%s: that is nobody a message goes to", f.Title)
		}
		if ok, _ := y.Allowed(n); !ok {
			return SystemItem{}, refuse(http.StatusForbidden, "function_forbidden", "%s.%s is closed in this installation", t.System, n)
		}
	}
	c, values, err := s.values(ctx, y, t)
	if err != nil {
		return SystemItem{}, err
	}
	names := map[string]string{}
	for n, ch := range choices {
		if ch.Recipient != "" {
			if names[n], err = s.recipient(ctx, y, c.Address, values, *y.Functions[n].Recipient, ch.Recipient); err != nil {
				return SystemItem{}, err
			}
		}
	}
	p, err := s.prove(ctx, y, c.Address, values)
	if err != nil {
		return SystemItem{}, err
	}
	for n := range choices {
		if _, ok := p.digests[n]; !ok && y.Functions[n].Listed {
			return SystemItem{}, refuse(http.StatusConflict, "function_gone", "%s has no function %s now", y.Title, n)
		}
	}
	y = s.shown(ctx, y, p.defs) // what a function does and its arguments are of one answer
	stale := refuse(http.StatusConflict, "stale", "what the agent asks for or what %s shows has changed: look at it again", y.Title)
	if shownDigest(y, t, c.Address, c.KeyRev, p.digests) != digest {
		_ = s.Seen(ctx, c.ID, c.KeyRev, ofTarget(y, t, p.digests))
		return SystemItem{}, stale
	}
	agreed, schemas := map[string]integration.Agreed{}, map[string]modelSchema{}
	before := map[string]string{}
	for n, ch := range choices {
		i := slices.IndexFunc(p.defs, func(d driver.ToolDef) bool { return d.Name == n })
		if i < 0 {
			return SystemItem{}, refuse(http.StatusConflict, "function_gone", "%s has no function %s now", y.Title, n)
		}
		d := p.defs[i]
		if len(d.Description)+len(d.InputSchema) > maxSchema {
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "function_large", "the description of %s is larger than %d bytes", n, maxSchema)
		}
		a := integration.Agreed{Digest: p.digests[n], Effect: y.Functions[n].Effect, By: by.Name, At: time.Now().UTC()}
		if a.Effect == integration.EffectChange {
			if a.Mode = ch.Mode; a.Mode == "" {
				a.Mode = integration.ModeApproval
			}
			if ch.Recipient != "" {
				a.Recipient = &integration.AgreedRecipient{Arg: y.Functions[n].Recipient.Arg, Value: ch.Recipient, Title: names[n]}
			}
			if a.Mode == integration.ModeAuto && a.Recipient == nil {
				a.Origins = t.Origins[n]
			}
		}
		agreed[n], schemas[n] = a, modelSchema{Description: d.Description, Schema: y.Functions[n].OpenSchema(d.InputSchema)}
	}
	var first []func(pgx.Tx) error
	if with != nil {
		shown := map[string]json.RawMessage{}
		for n, d := range schemas {
			shown[n] = d.Schema
		}
		first = append(first, func(tx pgx.Tx) error { return with(ctx, tx, shown) })
	}
	tx, err := s.begin(ctx, t, first...)
	if err != nil {
		return SystemItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, err := s.row(ctx, tx, t, true)
	if err != nil {
		return SystemItem{}, err
	}
	if row == nil || row.id != c.ID || row.keyRev != c.KeyRev || row.address != c.Address || row.state == integration.ConnectionRevoked || row.owner != t.Owner {
		return SystemItem{}, stale
	}
	after := map[string]string{}
	for n, a := range agreed {
		if o, ok := row.agreed(t)[n]; ok {
			before[n] = o.Effect + ":" + o.Mode
		}
		after[n] = a.Effect + ":" + a.Mode
		if a.Recipient != nil {
			after[n] += ":" + a.Recipient.Value
		}
	}
	seen, _ := json.Marshal(ofTarget(y, t, p.digests))
	doc := draftAgreement{Functions: agreed, Schemas: schemas}
	var set string
	switch {
	case ofDraft(t):
		set = `functions = $2::jsonb -> 'functions', schemas = $2::jsonb -> 'schemas'`
	case ofChanges(t):
		set, doc.Object = `draft = $2`, t.Object.String() // the agent works by its own agreement until its next version does
		if row.held != "" {
			set += `, functions = '{}', schemas = '{}', waiting = NULL` // that was for another account: the agent waits for its next version
		}
	default:
		set = `waiting = $2` // and by the agreement to the latest one when all its connections run it
		// less than before holds at once, for the version that works too: the owner said ask, and it asks
		now := row.functions
		if now == nil {
			now = map[string]integration.Agreed{}
		}
		if row.held != "" || t.Same {
			set += `, draft = NULL` // for the draft too it was another account, or the draft is the agent itself
		}
		if row.held != "" {
			for n := range now {
				if !slices.Contains(want, n) {
					delete(now, n) // agreed to for another account, and nobody was asked about it now
				}
			}
		}
		for _, n := range want {
			if o, ok := now[n]; ok {
				if a, still := narrowed(o, agreed, n, y.Functions[n].Request != nil); still {
					now[n] = a
				} else {
					delete(now, n)
				}
			}
		}
		b, _ := json.Marshal(now)
		if _, err := tx.Exec(ctx, `UPDATE system_connections SET functions = $2 WHERE id = $1`, c.ID, b); err != nil {
			return SystemItem{}, err
		}
	}
	if row.key != nil {
		// the system has just taken the key: that is so for the other agents with it too
		if err := markKey(ctx, tx, *row.key, c.ValuesName, integration.ConnectionOK, "", p.actsAs); err != nil {
			return SystemItem{}, err
		}
	}
	raw, _ := json.Marshal(doc)
	if _, err = tx.Exec(ctx, `UPDATE system_connections SET `+set+`, seen = $3, state = 'ok', check_reason = '', held_reason = '' WHERE id = $1`, c.ID, raw, seen); err == nil && !ofDraft(t) {
		err = run.PromoteSystems(ctx, tx, t.Agent)
	}
	if err != nil {
		return SystemItem{}, err
	}
	if err := s.commit(ctx, tx, by, audit.AccessConsented, t, map[string]any{"before": before, "after": after, "draft": ofChanges(t)}); err != nil {
		return SystemItem{}, err
	}
	return s.Item(ctx, t)
}

// narrowed is what is in force of a function after the owner agreed anew: everything they took back is gone, what
// they added waits for the version it was asked by. false – they took the function back. direct is a function the core
// sends the request of: its other digest is another version of the package and not another server.
func narrowed(o integration.Agreed, agreed map[string]integration.Agreed, name string, direct bool) (integration.Agreed, bool) {
	a, ok := agreed[name]
	if !ok {
		return o, false
	}
	mode, origins, recipient := a.Mode, a.Origins, a.Recipient
	if o.Mode == integration.ModeApproval && a.Mode == integration.ModeAuto {
		mode, origins, recipient = o.Mode, nil, o.Recipient // more than before waits
	}
	if a.Digest != o.Digest {
		if direct {
			o.Mode, o.Origins, o.Recipient = mode, origins, recipient
			return o, true
		}
		// the server shows another function to every version, and the owner has just looked at it
		o.Digest, o.Effect = a.Digest, a.Effect
	}
	o.Mode, o.Origins, o.Recipient, o.By, o.At = mode, origins, recipient, a.By, a.At
	return o, true
}

// Revoke takes the agreement away, and the key when it is of this agent alone; a key the owner has stays theirs. A published agent keeps the row: without it the agent would go
// back to an access the platform gave it in the file, and the owner said no.
func (s *Systems) Revoke(ctx context.Context, by audit.Actor, t SystemTarget) error {
	tx, err := s.begin(ctx, t)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, err := s.row(ctx, tx, t, true)
	if err != nil {
		return err
	}
	if row == nil || row.owner != t.Owner {
		return refuse(http.StatusNotFound, "not_found", "nobody connected %s yet", t.System)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM secret_values WHERE name LIKE $1`, integration.ConnectionSecretPrefix+row.id+"-%"); err != nil {
		return err
	}
	sql := `UPDATE system_connections SET state = 'revoked', functions = '{}', schemas = '{}', draft = NULL, waiting = NULL, fields = '{}', acts_as = '', held_reason = '', key_id = NULL, key_rev = key_rev + 1 WHERE id = $1`
	if row.object != nil {
		sql = `DELETE FROM system_connections WHERE id = $1`
	}
	if _, err := tx.Exec(ctx, sql, row.id); err != nil {
		return err
	}
	return s.commit(ctx, tx, by, audit.AccessRevoked, t, nil)
}

// Stop stops a system, or starts it again: for one organization, or everywhere with org uuid.Nil. Nothing is taken
// from its connections. A change that has left is not taken back; none leaves after it.
func (s *Systems) Stop(ctx context.Context, by audit.Actor, name string, org uuid.UUID, reason string, stop bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	now := integration.SystemNow
	if org == uuid.Nil {
		now = integration.FileSystemNow // everywhere is the system of the file: what an organization added is another
	}
	if y, err := now(ctx, tx, name, true); err != nil {
		return err
	} else if y == nil {
		return refuse(http.StatusNotFound, "system_unknown", "the installation has no system %s", name)
	}
	var of *uuid.UUID
	if org != uuid.Nil {
		of = &org
	}
	action, sql, args := audit.SystemResume, `DELETE FROM system_stops WHERE system = $1 AND org IS NOT DISTINCT FROM $2`, []any{name, of}
	if stop {
		action, sql = audit.SystemStop, `INSERT INTO system_stops (system, org, reason, stopped_by) VALUES ($1, $2, $3, $4)
			ON CONFLICT (system, org) DO UPDATE SET reason = $3, stopped_by = $4, stopped_at = now()`
		args = append(args, reason, by.Name)
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return refuse(http.StatusConflict, "not_stopped", "%s is not stopped there", name)
	}
	if err := audit.Write(ctx, tx, by.Entry(action, "system:"+name, map[string]any{"everywhere": of == nil, "reason": reason})); err != nil {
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

// State is the connection as a model sees it (run.SystemConnections).
func (s *Systems) State(ctx context.Context, t SystemTarget) (run.SystemState, error) {
	it, err := s.Item(ctx, t)
	if err != nil {
		return run.SystemState{}, err
	}
	out := run.SystemState{State: it.Summary(), ActsAs: it.ActsAs}
	out.SignIn = it.SignIn != nil && (out.State == StateNoAccess || out.State == integration.ConnectionRefused || out.State == integration.ConnectionRevoked)
	for _, f := range it.Functions {
		v := run.SystemFunctionState{Name: f.Name, Effect: f.Effect, State: f.State, Reason: f.Reason, Mode: f.Mode, AutoAllowed: f.AutoAllowed}
		if f.Off != "" {
			v.State, v.Reason = StateOff, f.Off
		}
		out.Functions = append(out.Functions, v)
	}
	return out, nil
}

// How much of the keys of a person a model is told.
const (
	savedKeys      = 20
	savedKeyAgents = 5
)

// SavedKeys are the keys the person may choose for an agent, as a model names them (run.SystemConnections). A draft
// with a key is left out: its title is of its owner.
func (s *Systems) SavedKeys(ctx context.Context, owner uuid.UUID, system string) ([]run.SavedKey, error) {
	items, err := s.Keys(ctx, owner, system)
	if err != nil {
		return nil, err
	}
	var out []run.SavedKey
	for _, it := range items {
		if it.State == integration.ConnectionRevoked || it.AddressGone || len(out) == savedKeys {
			continue
		}
		k := run.SavedKey{Name: it.Name, ActsAs: it.ActsAs, State: it.State}
		for _, a := range it.Agents {
			if a.Agent != "" {
				k.Agents = append(k.Agents, run.SavedKeyAgent{Name: a.Agent, Changes: a.Asks+a.Auto > 0})
			}
		}
		sort.Slice(k.Agents, func(i, j int) bool { return k.Agents[i].Name < k.Agents[j].Name })
		k.Agents = k.Agents[:min(len(k.Agents), savedKeyAgents)]
		out = append(out, k)
	}
	return out, nil
}

// Schemas are the functions agreed for a connection as the model sees them (tools.Connections).
func (s *Systems) Schemas(ctx context.Context, id, object string) (map[string]driver.ToolDef, error) {
	var raw map[string]modelSchema
	if err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN $2 = '' THEN schemas WHEN draft ->> 'object' = $2 THEN draft -> 'schemas' ELSE '{}' END
		FROM system_connections WHERE id = $1`, id, object).Scan(&raw); err != nil {
		return nil, err
	}
	out := map[string]driver.ToolDef{}
	for n, m := range raw {
		out[n] = driver.ToolDef{Name: n, Description: m.Description, InputSchema: m.Schema}
	}
	return out, nil
}

// OwnerOf is the owner of a published agent (tools.Connections).
func (s *Systems) OwnerOf(ctx context.Context, agent string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = $1 AND org_id = charter_org()`, agent).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// Seen keeps what the server shows now (tools.Connections).
func (s *Systems) Seen(ctx context.Context, id string, keyRev int, digests map[string]string) error {
	b, _ := json.Marshal(digests)
	tag, err := s.Pool.Exec(ctx, `UPDATE system_connections SET seen = seen || $2::jsonb, seen_at = now() WHERE id = $1 AND key_rev = $3 AND NOT (seen @> $2::jsonb)`, id, b, keyRev)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return s.raise(ctx)
}

// Shown keeps what the server of a system shows (tools.Connections).
func (s *Systems) Shown(ctx context.Context, y *integration.System, defs []driver.ToolDef) error {
	changed, err := integration.KeepShown(ctx, s.Pool, y, tools.Shown(defs), false)
	if changed {
		s.synced(ctx)
	}
	return err
}

// shown is the system with what its server shows to a key a person has just had proved; it is kept for everybody to
// choose from. That it could not be kept stops nobody.
func (s *Systems) shown(ctx context.Context, y *integration.System, defs []driver.ToolDef) *integration.System {
	if !y.AnyTool {
		return y
	}
	list := tools.Shown(defs)
	if changed, err := integration.KeepShown(ctx, s.Pool, y, list, true); err != nil {
		slog.WarnContext(ctx, "what a server shows is not kept", "system", y.Name, "err", err)
	} else if changed {
		s.synced(ctx)
	}
	return y.WithShown(list)
}

// ofTarget are the digests a connection keeps: of what the file describes and of what its agent asks for, not of
// every function a server has.
func ofTarget(y *integration.System, t SystemTarget, digests map[string]string) map[string]string {
	want := asked(y, t)
	out := map[string]string{}
	for n, d := range digests {
		if !y.Functions[n].Listed || slices.Contains(want, n) {
			out[n] = d
		}
	}
	for _, n := range want {
		if _, ok := out[n]; !ok && y.AnyTool && y.Takes(n) {
			out[n] = "" // asked for, and the server does not show it
		}
	}
	return out
}

// keyRefused is Refused for a key that was sent for its person and for no agent.
func (s *Systems) keyRefused(ctx context.Context, k *keyRow) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		return markKey(ctx, tx, k.id, k.values, integration.ConnectionRefused, "not_accepted", "")
	})
	if err != nil {
		return err
	}
	return s.raise(ctx)
}

// Refused marks a key the system takes no more (tools.Connections): every agent with it stops. A connection that has
// another value by now marks nothing.
func (s *Systems) Refused(ctx context.Context, id string, keyRev int) error {
	marked := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		var key *uuid.UUID
		var values *string
		err := tx.QueryRow(ctx, `SELECT c.key_id, k.values_name FROM system_connections c LEFT JOIN system_keys k ON k.id = c.key_id
			WHERE c.id = $1 AND c.key_rev = $2 AND c.state = 'ok'`, id, keyRev).Scan(&key, &values)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		marked = true
		if key != nil {
			return markKey(ctx, tx, *key, *values, integration.ConnectionRefused, "not_accepted", "")
		}
		_, err = tx.Exec(ctx, `UPDATE system_connections SET state = 'refused', check_reason = 'not_accepted', checked_at = now() WHERE id = $1`, id)
		return err
	})
	if err != nil || !marked {
		return err
	}
	return s.raise(ctx)
}
