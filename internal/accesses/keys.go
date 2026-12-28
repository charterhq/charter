package accesses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
)

// The word of a person on whose account a new key is, where the system does not tell (Given.Account).
const (
	AccountSame  = "same"
	AccountOther = "other"
)

// maxKeyName bounds the name of a key, in characters.
const maxKeyName = 80

// Given is a key for an agent: one the person has (Key), or the fields of a new one.
type Given struct {
	Key uuid.UUID
	// Name is how the person calls a new key; "" – the core names it.
	Name    string
	Address string
	Values  map[string]string
	// SignIn is a sign-in the person has just ended, instead of Values.
	SignIn uuid.UUID
	// Account is same or other, when the core asked (account_changed).
	Account string
}

// KeyRef names a key where its agent is shown.
type KeyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// KeyItem is a key as its person sees it.
type KeyItem struct {
	ID string `json:"id"`
	// SignIn: the person signed in, there is no key to paste. EndsAt is when they have to again, nil – not known; Renews
	// says that till then it goes on by itself, and TokenEndsAt when it stops if it does not.
	SignIn      bool       `json:"sign_in,omitempty"`
	Renews      bool       `json:"renews,omitempty"`
	EndsAt      *time.Time `json:"ends_at,omitempty"`
	TokenEndsAt *time.Time `json:"token_ends_at,omitempty"`
	System      string     `json:"system"`
	Title       string     `json:"title"`
	Name        string     `json:"name"`
	Address     string     `json:"address,omitempty"`
	// AddressGone: the installation closed the address, nothing is sent there.
	AddressGone bool       `json:"address_gone,omitempty"`
	ActsAs      string     `json:"acts_as,omitempty"`
	State       string     `json:"state"`
	Reason      string     `json:"reason,omitempty"`
	SetAt       time.Time  `json:"set_at"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	// Links: the links the person sends to its address are read with it.
	Links bool `json:"links,omitempty"`
	// Unproved: the server did not show that it looks at keys, so nobody knows whether this one is good.
	Unproved bool       `json:"unproved,omitempty"`
	Agents   []KeyAgent `json:"agents"`
}

// KeyAgent is an agent that works with a key, or a draft (Object, then Agent is "").
type KeyAgent struct {
	Agent  string `json:"agent,omitempty"`
	Object string `json:"object,omitempty"`
	Title  string `json:"title,omitempty"`
	State  string `json:"state"`
	// Held is why its owner agrees anew before it goes there.
	Held string `json:"held_reason,omitempty"`
	// Reads, Asks and Auto are how many functions it may call: to read, to change with a question, to change by itself.
	Reads int `json:"reads"`
	Asks  int `json:"asks"`
	Auto  int `json:"auto"`
	// Waits are the open questions about its changes: another key closes them.
	Waits int `json:"waits"`

	connection string
	agreed     bool
}

// keyRow is a key as the base has it.
type keyRow struct {
	id                                                   uuid.UUID
	system, address, name, values, actsAs, state, reason string
	fields                                               map[string]string
	secrets                                              []string
	// readsLinks: the person chose it to read the links to its address.
	readsLinks bool
	// signIn: it is a sign-in and no pasted key.
	signIn bool
	// orgSystem and server are what the key was entered for, "" – a system of the file.
	orgSystem, server string
}

const keyColumns = `id, system, address, name, values_name, acts_as, state, check_reason, fields, secrets, reads_links, coalesce(org_system::text, ''), server,
	EXISTS (SELECT 1 FROM key_sign_ins i WHERE i.key_id = system_keys.id AND i.values_name = system_keys.values_name)`

func scanKey(row pgx.Row) (*keyRow, error) {
	k := &keyRow{}
	err := row.Scan(&k.id, &k.system, &k.address, &k.name, &k.values, &k.actsAs, &k.state, &k.reason, &k.fields, &k.secrets, &k.readsLinks, &k.orgSystem, &k.server, &k.signIn)
	if errors.Is(err, pgx.ErrNoRows) {
		// a key of somebody else is no key either: the answer does not tell them apart
		return nil, refuse(http.StatusNotFound, "key_unknown", "you have no such key")
	}
	return k, err
}

// key is a key of the person; lock takes it for a change.
func (s *Systems) key(ctx context.Context, q pgxQuerier, owner, id uuid.UUID, lock bool) (*keyRow, error) {
	sql := `SELECT ` + keyColumns + ` FROM system_keys WHERE id = $1 AND account_id = $2 AND org_id = charter_org()`
	if lock {
		sql += ` FOR UPDATE`
	}
	return scanKey(q.QueryRow(ctx, sql, id, owner))
}

// keyValues reads the value of a key.
func (s *Systems) keyValues(ctx context.Context, y *integration.System, k *keyRow) (map[string]string, error) {
	c := &integration.SystemConnection{ValuesName: k.values, Fields: k.fields, Key: k.id.String(), KeySystem: k.orgSystem, KeyServer: k.server, SignIn: k.signIn}
	v, err := s.Live().ConnectionValues(ctx, s.Store, y, c)
	if err != nil {
		return nil, refuse(http.StatusConflict, "no_value", "the key of %s cannot be read: enter it again", y.Title)
	}
	return v, nil
}

// account says what becomes of the agreements made for the key before when another one takes its place: they hold, or
// are held until the owner agrees anew, and whose the key is now. Where it cannot be told the person says.
func account(wasAddress, was, address, now, word string) (held bool, actsAs string, err error) {
	named := was != "" && now != ""
	switch word {
	case AccountOther:
		return true, now, nil
	case "", AccountSame:
	default:
		return false, "", refuse(http.StatusUnprocessableEntity, "invalid", "account is same or other")
	}
	if wasAddress == address && (named && was == now || !named && word == AccountSame) {
		if now == "" {
			now = was
		}
		return false, now, nil
	}
	e := refuse(http.StatusConflict, "account_changed", "the key is of another account, or the system does not say whose it is")
	e.Data = map[string]any{"was": was, "now": now, "address_changed": wasAddress != address}
	return false, "", e
}

// told puts who a refusal of account is about into it.
func told(err error, agents []KeyAgent) error {
	var e *Error
	if errors.As(err, &e) && e.Code == "account_changed" {
		waits := 0
		for _, a := range agents {
			waits += a.Waits
		}
		e.Data["agents"], e.Data["waits"] = agents, waits
	}
	return err
}

// keyName is the name of a new key: as given, or free among those of the person. It never holds the value: people
// and models see the name.
func keyName(ctx context.Context, tx pgx.Tx, owner uuid.UUID, y *integration.System, name string, secrets map[string]string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if n := len([]rune(name)); n > maxKeyName {
		return "", refuse(http.StatusUnprocessableEntity, "invalid", "the name of a key is up to %d characters", maxKeyName)
	}
	if err := nameHolds(name, secrets); err != nil {
		return "", err
	}
	if name != "" {
		return name, nil
	}
	base := []rune(y.Title)
	if len(base) > maxKeyName-6 {
		base = base[:maxKeyName-6]
	}
	name = string(base)
	for n := 2; ; n++ {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_keys WHERE org_id = charter_org() AND account_id = $1 AND system = $2 AND lower(name) = lower($3))`,
			owner, y.Name, name).Scan(&taken); err != nil || !taken {
			return name, err
		}
		name = string(base) + " " + strconv.Itoa(n)
	}
}

func nameHolds(name string, secrets map[string]string) error {
	for _, v := range secrets {
		if strings.Contains(name, v) {
			return refuse(http.StatusUnprocessableEntity, "name_holds_key", "the name holds the key itself: give the key another name")
		}
	}
	return nil
}

func nameTaken(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "system_keys_name_idx" {
		return refuse(http.StatusConflict, "name_taken", "you have a key of this name for the system already")
	}
	return err
}

// entered is a key the system has just taken: its fields and what it showed.
type entered struct {
	address        string
	secrets, plain map[string]string
	proved         proof
	signIn         *comeIn
}

// enter looks at the fields of a key and proves it at the system; nothing is written.
func (s *Systems) enter(ctx context.Context, by audit.Actor, person uuid.UUID, y *integration.System, g Given) (*entered, error) {
	if y.Keyless() {
		return nil, noKeys()
	}
	if s.Values == nil {
		return nil, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	address, err := s.addressOf(ctx, y, g.Address)
	if err != nil {
		return nil, err
	}
	e, values := &entered{address: address}, g.Values
	if g.SignIn != uuid.Nil {
		if len(g.Values) > 0 {
			return nil, errBothKeys
		}
		if e.signIn, err = s.readySignIn(ctx, person, y.Name, y.URL, g.SignIn); err != nil {
			return nil, err
		}
		e.secrets, e.plain = map[string]string{"token": e.signIn.access}, map[string]string{}
		values = map[string]string{integration.TokenField: e.signIn.access}
	} else if e.secrets, e.plain, err = systemFields(y, g.Values); err != nil {
		return nil, err
	}
	e.proved, err = s.typed(ctx, by, person, y, address, values)
	if e.signIn != nil {
		err = settle(ctx, err, func() (err error) {
			e.proved, err = s.prove(ctx, y, address, values)
			return err
		})
	}
	if err != nil {
		return nil, err
	}
	return e, nil
}

// settle asks again while the system refuses a token its service gave a moment ago: not all of its servers may know it yet.
func settle(ctx context.Context, err error, ask func() error) error {
	for wait := time.Second; wait < 8*time.Second; wait *= 2 {
		var e *Error
		if !errors.As(err, &e) || e.Code != "not_accepted" {
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
		err = ask()
	}
	return err
}

// writeValue keeps the value of a key under a name of its own.
func (s *Systems) writeValue(ctx context.Context, tx pgx.Tx, by audit.Actor, e *entered) (valuesName string, fields []string, err error) {
	if e.signIn != nil {
		// they are there since the browser came back, and none has the name of a field: see the migration
		return e.signIn.values, []string{}, nil
	}
	valuesName = integration.KeySecretPrefix + uuid.NewString()
	for f, v := range e.secrets {
		if err := s.Values.Set(ctx, tx, integration.KeySecretName(valuesName, f), v, by.Name); err != nil {
			return "", nil, err
		}
		fields = append(fields, f)
	}
	sort.Strings(fields)
	return valuesName, fields, nil
}

// addKey writes a new key of the person.
func (s *Systems) addKey(ctx context.Context, tx pgx.Tx, by audit.Actor, owner uuid.UUID, y *integration.System, name string, e *entered) (*keyRow, error) {
	name, err := keyName(ctx, tx, owner, y, name, e.secrets)
	if err != nil {
		return nil, err
	}
	values, names, err := s.writeValue(ctx, tx, by, e)
	if err != nil {
		return nil, err
	}
	fields, _ := json.Marshal(e.plain)
	of, server := enteredFor(y)
	k, err := scanKey(tx.QueryRow(ctx, `INSERT INTO system_keys (account_id, system, address, name, fields, secrets, values_name, acts_as, state, checked_at, org_system, server)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'ok', now(), $9, $10) RETURNING `+keyColumns, owner, y.Name, e.address, name, fields, names, values, e.proved.actsAs, of, server))
	if err != nil {
		return nil, nameTaken(err)
	}
	if err := e.signIn.take(ctx, tx, k.id); err != nil {
		return nil, err
	}
	k.signIn = e.signIn != nil
	return k, audit.Write(ctx, tx, by.Entry(audit.KeySet, "key:"+k.id.String(), map[string]any{"system": y.Name, "address": e.address, "acts_as": e.proved.actsAs}))
}

// enteredFor is what a key of the system is kept with: the system and its address, nothing for one of the file.
func enteredFor(y *integration.System) (*uuid.UUID, string) {
	if !y.OfOrg() {
		return nil, ""
	}
	return &y.Added.ID, y.URL
}

// stillThere refuses a key that was proved at a system that is another one by now: removed, changed or added under the
// same name meanwhile. The state of the registry is locked.
func (s *Systems) stillThere(ctx context.Context, tx pgx.Tx, y *integration.System) error {
	var id uuid.UUID
	var rev int
	err := tx.QueryRow(ctx, `SELECT id, rev FROM org_systems WHERE org_id = charter_org() AND name = $1`, y.Name).Scan(&id, &rev)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && !y.OfOrg():
		return nil
	case err == nil && y.OfOrg() && y.Added.ID == id && y.Added.Rev == rev:
		return nil
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	return refuse(http.StatusConflict, "stale", "%s was changed meanwhile: look at it again", y.Title)
}

// alone refuses a second owner of a system that may mix their keys, and a key for a system that is there no more.
func (s *Systems) alone(ctx context.Context, tx pgx.Tx, y *integration.System, owner uuid.UUID) error {
	if err := s.stillThere(ctx, tx, y); err != nil {
		return err
	}
	if y.IsolatedKeys {
		return nil
	}
	others, err := s.others(ctx, tx, y, owner)
	if err == nil && others {
		err = refuse(http.StatusConflict, "one_owner", "%s takes the key of one owner here, and somebody has one: they delete it, or an administrator takes it back", y.Title)
	}
	return err
}

// beginKeys starts a change of the keys of a person: the membership, then the state of the registry, as begin does.
func (s *Systems) beginKeys(ctx context.Context, owner uuid.UUID) (pgx.Tx, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err = stillMember(ctx, tx, owner); err == nil {
		_, err = tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`)
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func (s *Systems) commitKeys(ctx context.Context, tx pgx.Tx) error {
	if err := bump(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.synced(ctx)
	return nil
}

// catalogued says whether the organization or the installation names the system: only then its key serves several
// agents. A system a package describes is known to that agent alone, and its key stays with the connection.
func (s *Systems) catalogued(ctx context.Context, name string) bool { return s.named(ctx, name) != nil }

// named is the system the name means in the organization of ctx, nil – none or one of a package.
func (s *Systems) named(ctx context.Context, name string) *integration.System {
	return s.Live().Named(access.AgentOf(ctx, "").Norm().Org, name)
}

// Connect lets an agent work with a key of its owner: one they have, or a new one. What the agent may do is agreed to
// after that, for each agent apart.
func (s *Systems) Connect(ctx context.Context, by audit.Actor, byAccount uuid.UUID, t SystemTarget, g Given) (_ SystemItem, err error) {
	y, err := s.system(ctx, t)
	if err != nil {
		return SystemItem{}, err
	}
	if !s.catalogued(ctx, y.Name) {
		if g.Key != uuid.Nil {
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "key_unfit", "%s is described by this agent alone: it has a key of its own", y.Title)
		}
		if g.SignIn != uuid.Nil {
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "no_sign_in", "%s is described by this agent alone: it takes a key", y.Title)
		}
		return s.enterOwn(ctx, by, byAccount, t, y, g.Address, g.Values)
	}
	var had *keyRow
	var e *entered
	if y.Keyless() {
		if g.Key != uuid.Nil || len(g.Values) > 0 {
			return SystemItem{}, noKeys()
		}
		e = &entered{}
		if e.address, err = s.addressOf(ctx, y, g.Address); err != nil {
			return SystemItem{}, err
		}
		if e.proved, err = s.typed(ctx, by, t.Owner, y, e.address, nil); err != nil {
			return SystemItem{}, err
		}
	} else if g.Key != uuid.Nil {
		if had, err = s.key(ctx, s.Pool, t.Owner, g.Key, false); err != nil {
			return SystemItem{}, err
		}
		if had.system != y.Name || had.state == integration.ConnectionRevoked {
			return SystemItem{}, refuse(http.StatusUnprocessableEntity, "key_unfit", "this key does not work at %s: choose another", y.Title)
		}
		values, err := s.keyValues(ctx, y, had)
		if err != nil {
			return SystemItem{}, err
		}
		p, err := s.prove(ctx, y, had.address, values)
		if err != nil {
			return SystemItem{}, err
		}
		if p.actsAs == "" {
			p.actsAs = had.actsAs
		}
		e = &entered{address: had.address, proved: p}
	} else if e, err = s.enter(ctx, by, t.Owner, y, g); err != nil {
		return SystemItem{}, err
	}
	saved := had != nil || y.Keyless() // a key they have is no new one
	defer s.kept(ctx, by, y, e.address, e.proved, &saved, &err)
	y = s.shown(ctx, y, e.proved.defs)
	tx, err := s.begin(ctx, t, func(tx pgx.Tx) error { return stillMember(ctx, tx, t.Owner) })
	if err != nil {
		return SystemItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := s.alone(ctx, tx, y, t.Owner); err != nil {
		return SystemItem{}, err
	}
	var k *keyRow
	var key *uuid.UUID
	if y.Keyless() {
		k = &keyRow{}
	} else if had != nil {
		if k, err = s.key(ctx, tx, t.Owner, g.Key, true); err == nil && k.values != had.values {
			err = refuse(http.StatusConflict, "stale", "the key was changed meanwhile: look at it again")
		}
		if err == nil {
			// the system has just taken it: that is so for the other agents with it too
			err = markKey(ctx, tx, k.id, k.values, integration.ConnectionOK, "", e.proved.actsAs)
		}
	} else {
		k, err = s.addKey(ctx, tx, by, t.Owner, y, g.Name, e)
	}
	if err != nil {
		return SystemItem{}, err
	}
	if !y.Keyless() {
		key = &k.id
	}
	prev, err := s.row(ctx, tx, t, true)
	if err != nil {
		return SystemItem{}, err
	}
	held, actsAs := false, e.proved.actsAs
	if prev != nil && (prev.bare != y.Keyless() || y.Keyless() && prev.address != e.address) {
		// with a key it acts as another account than without one: what was agreed is agreed anew
		if _, err := tx.Exec(ctx, `UPDATE system_connections SET functions = '{}', schemas = '{}', draft = NULL, waiting = NULL WHERE id = $1`, prev.id); err != nil {
			return SystemItem{}, err
		}
	} else if !y.Keyless() && prev.agreedBefore() {
		if held, actsAs, err = account(prev.address, prev.actsAs, e.address, actsAs, g.Account); err != nil {
			a := KeyAgent{Agent: t.Agent, State: prev.state}
			if ofDraft(t) {
				a.Agent, a.Object = "", t.Object.String()
			}
			if werr := tx.QueryRow(ctx, `SELECT count(*) FROM waits w JOIN drafts d ON d.id = w.draft_id WHERE w.state = 'open' AND d.access_id = $1`, prev.id).Scan(&a.Waits); werr != nil {
				return SystemItem{}, werr
			}
			return SystemItem{}, told(err, []KeyAgent{a})
		}
		held = held || prev.held != ""
	}
	state, why, heldWhy := integration.ConnectionOK, "", ""
	if held {
		state, why, heldWhy = integration.ConnectionRefused, integration.OtherAccount, integration.OtherAccount
	}
	seen, _ := json.Marshal(ofTarget(y, t, e.proved.digests))
	if prev != nil {
		_, err = tx.Exec(ctx, `UPDATE system_connections SET owner_account = $2, address = $3, fields = '{}', acts_as = $4, state = $5, check_reason = $6, held_reason = $7,
			checked_at = now(), seen = $8, seen_at = now(), set_by = $9, set_at = now(), key_rev = key_rev + 1, key_id = $10,
			secrets = CASE WHEN $10::uuid IS NULL THEN '{}' ELSE secrets END WHERE id = $1`,
			prev.id, t.Owner, e.address, actsAs, state, why, heldWhy, seen, byAccount, key)
	} else {
		var object *uuid.UUID
		agent := t.Agent
		if ofDraft(t) {
			object, agent = &t.Object, ""
		}
		_, err = tx.Exec(ctx, `INSERT INTO system_connections (agent, object_id, system, owner_account, address, acts_as, state, checked_at, seen, seen_at, set_by, key_id)
			VALUES ($1, $2, $3, $4, $5, $6, 'ok', now(), $7, now(), $8, $9)`, agent, object, y.Name, t.Owner, e.address, actsAs, seen, byAccount, key)
	}
	if err != nil {
		return SystemItem{}, err
	}
	details := map[string]any{"address": e.address, "acts_as": actsAs}
	if key != nil {
		details["key"] = key
	}
	if g.Account != "" {
		details["account"] = g.Account
	}
	if err := s.commit(ctx, tx, by, audit.AccessSet, t, details); err != nil {
		return SystemItem{}, err
	}
	saved = true
	return s.Item(ctx, t)
}

// Keys are the keys of the person, those that do not work first. system narrows them, "" – of every system.
func (s *Systems) Keys(ctx context.Context, owner uuid.UUID, system string) ([]KeyItem, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, system, address, name, acts_as, state, check_reason, set_at, checked_at, revoked_at, i.key_id IS NOT NULL, coalesce(i.renews, false), i.ends_at,
			CASE WHEN NOT i.renews THEN i.expires_at END,
			reads_links OR state <> 'revoked' AND count(*) FILTER (WHERE state <> 'revoked') OVER (PARTITION BY system, address) = 1
		FROM system_keys LEFT JOIN (SELECT key_id, values_name AS vn, renews, ends_at, expires_at FROM key_sign_ins) i ON i.key_id = id AND i.vn = values_name
		WHERE org_id = charter_org() AND account_id = $1 AND ($2 = '' OR system = $2) ORDER BY state = 'ok', system, lower(name)`, owner, system)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := s.Live()
	read := map[string][]string{} // the addresses whose links are read, by system
	for _, y := range s.linkSystems(ctx) {
		read[y.Name] = y.Addresses
	}
	out := []KeyItem{}
	var ids []uuid.UUID
	for rows.Next() {
		it := KeyItem{Agents: []KeyAgent{}}
		var id uuid.UUID
		if err := rows.Scan(&id, &it.System, &it.Address, &it.Name, &it.ActsAs, &it.State, &it.Reason, &it.SetAt, &it.CheckedAt, &it.RevokedAt, &it.SignIn, &it.Renews, &it.EndsAt, &it.TokenEndsAt, &it.Links); err != nil {
			return nil, err
		}
		it.Links = it.Links && slices.Contains(read[it.System], it.Address)
		it.ID, it.Title = id.String(), it.System
		if y := s.named(ctx, it.System); y != nil {
			it.Title, it.AddressGone = y.Title, !y.AddressAllowed(live.Owners, it.Address)
			it.Unproved = y.OfOrg() && y.Added.Proof == integration.ProofNone
		} else {
			it.AddressGone = true
		}
		out, ids = append(out, it), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	of, err := agentsOf(ctx, s.Pool, ids, false)
	for i := range out {
		if a := of[out[i].ID]; a != nil {
			out[i].Agents = a
		}
	}
	return out, err
}

// OwnKey is a key of the person for a system one agent describes itself: it stays with that agent and changes there.
type OwnKey struct {
	System string `json:"system"`
	Agent  string `json:"agent,omitempty"`
	Object string `json:"object,omitempty"`
	Title  string `json:"title,omitempty"`
	ActsAs string `json:"acts_as,omitempty"`
	State  string `json:"state"`
}

// OwnKeys are the keys of the person the installation has no system for.
func (s *Systems) OwnKeys(ctx context.Context, owner uuid.UUID) ([]OwnKey, error) {
	rows, err := s.Pool.Query(ctx, `SELECT c.system, c.agent, coalesce(c.object_id::text, ''), coalesce((SELECT o.title FROM objects o WHERE o.id = c.object_id), ''), c.acts_as, c.state
		FROM system_connections c WHERE c.org_id = charter_org() AND c.owner_account = $1 AND c.key_id IS NULL AND c.state <> 'revoked' ORDER BY c.system, c.agent, c.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OwnKey{}
	for rows.Next() {
		var k OwnKey
		if err := rows.Scan(&k.System, &k.Agent, &k.Object, &k.Title, &k.ActsAs, &k.State); err != nil {
			return nil, err
		}
		if !s.catalogued(ctx, k.System) {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

// Taken says that the system takes the key of one person here and somebody else has one: no key of the owner gets in.
func (s *Systems) Taken(ctx context.Context, y *integration.System, owner uuid.UUID) (bool, error) {
	if y.IsolatedKeys {
		return false, nil
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return s.others(ctx, tx, y, owner)
}

type pgxRows interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// agentsOf are the agents and drafts that work with the keys, by key; lock takes their connections for a change.
func agentsOf(ctx context.Context, q pgxRows, keys []uuid.UUID, lock bool) (map[string][]KeyAgent, error) {
	sql := `SELECT c.key_id::text, c.id::text, c.agent, coalesce(c.object_id::text, ''),
			coalesce((SELECT o.title FROM objects o WHERE o.id = c.object_id), ''), c.state, c.held_reason,
			CASE WHEN c.functions = '{}' AND c.waiting IS NOT NULL THEN c.waiting -> 'functions' ELSE c.functions END,
			c.functions <> '{}' OR c.draft IS NOT NULL OR c.waiting IS NOT NULL,
			(SELECT count(*) FROM waits w JOIN drafts d ON d.id = w.draft_id WHERE w.state = 'open' AND d.access_id = c.id)
		FROM system_connections c WHERE c.key_id = ANY($1) ORDER BY c.id`
	if lock {
		sql += ` FOR UPDATE OF c`
	}
	rows, err := q.Query(ctx, sql, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]KeyAgent{}
	for rows.Next() {
		var key string
		var a KeyAgent
		var fns map[string]integration.Agreed
		if err := rows.Scan(&key, &a.connection, &a.Agent, &a.Object, &a.Title, &a.State, &a.Held, &fns, &a.agreed, &a.Waits); err != nil {
			return nil, err
		}
		for _, f := range fns {
			switch {
			case f.Effect == integration.EffectRead:
				a.Reads++
			case f.Mode == integration.ModeAuto:
				a.Auto++
			default:
				a.Asks++
			}
		}
		out[key] = append(out[key], a)
	}
	return out, rows.Err()
}

// anyAgreed says whether somebody agreed to what one of the agents does: then it matters whose the next key is.
func anyAgreed(agents []KeyAgent) bool {
	for _, a := range agents {
		if a.agreed {
			return true
		}
	}
	return false
}

// AddKey keeps a new key of the person; no agent works with it yet.
func (s *Systems) AddKey(ctx context.Context, by audit.Actor, owner uuid.UUID, system string, g Given) (_ KeyItem, err error) {
	y, err := s.catalogue(ctx, system)
	if err != nil {
		return KeyItem{}, err
	}
	e, err := s.enter(ctx, by, owner, y, g)
	if err != nil {
		return KeyItem{}, err
	}
	saved := false
	defer s.kept(ctx, by, y, e.address, e.proved, &saved, &err)
	s.shown(ctx, y, e.proved.defs)
	tx, err := s.beginKeys(ctx, owner)
	if err != nil {
		return KeyItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := s.alone(ctx, tx, y, owner); err != nil {
		return KeyItem{}, err
	}
	k, err := s.addKey(ctx, tx, by, owner, y, g.Name, e)
	if err != nil {
		return KeyItem{}, err
	}
	if err := s.commitKeys(ctx, tx); err != nil {
		return KeyItem{}, err
	}
	saved = true
	return s.KeyItem(ctx, owner, k.id)
}

// catalogue is a system of the installation, open to the organization.
func (s *Systems) catalogue(ctx context.Context, name string) (*integration.System, error) {
	return s.system(ctx, SystemTarget{System: name})
}

// KeyItem is one key of the person.
func (s *Systems) KeyItem(ctx context.Context, owner, id uuid.UUID) (KeyItem, error) {
	k, err := s.key(ctx, s.Pool, owner, id, false)
	if err != nil {
		return KeyItem{}, err
	}
	items, err := s.Keys(ctx, owner, k.system)
	if err != nil {
		return KeyItem{}, err
	}
	for _, it := range items {
		if it.ID == id.String() {
			return it, nil
		}
	}
	return KeyItem{}, refuse(http.StatusNotFound, "key_unknown", "you have no such key")
}

// RenameKey gives a key another name; the value is looked at so that the name does not hold it.
func (s *Systems) RenameKey(ctx context.Context, by audit.Actor, owner, id uuid.UUID, name string) (KeyItem, error) {
	if strings.TrimSpace(name) == "" {
		return KeyItem{}, refuse(http.StatusUnprocessableEntity, "invalid", "a key has a name")
	}
	k, err := s.key(ctx, s.Pool, owner, id, false)
	if err != nil {
		return KeyItem{}, err
	}
	y, err := s.catalogue(ctx, k.system)
	if err != nil {
		return KeyItem{}, err
	}
	hidden := map[string]string{}
	if values, err := s.keyValues(ctx, y, k); err == nil {
		for _, f := range k.secrets {
			hidden[f] = values[f]
		}
	}
	tx, err := s.beginKeys(ctx, owner)
	if err != nil {
		return KeyItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if name, err = keyName(ctx, tx, owner, y, name, hidden); err != nil {
		return KeyItem{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE system_keys SET name = $2 WHERE id = $1`, id, name); err != nil {
		return KeyItem{}, nameTaken(err)
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.KeyRenamed, "key:"+id.String(), map[string]any{"system": k.system})); err != nil {
		return KeyItem{}, err
	}
	if err := s.commitKeys(ctx, tx); err != nil {
		return KeyItem{}, err
	}
	return s.KeyItem(ctx, owner, id)
}

// CheckKey proves a key again: what it shows is of all its agents.
func (s *Systems) CheckKey(ctx context.Context, by audit.Actor, owner, id uuid.UUID) (KeyItem, error) {
	k, err := s.key(ctx, s.Pool, owner, id, false)
	if err != nil {
		return KeyItem{}, err
	}
	if k.state == integration.ConnectionRevoked {
		return KeyItem{}, refuse(http.StatusConflict, "key_revoked", "an administrator took this key back: enter another")
	}
	y, err := s.catalogue(ctx, k.system)
	if err != nil {
		return KeyItem{}, err
	}
	if _, _, err := s.proveKept(ctx, by, owner, y, k); err != nil {
		return KeyItem{}, err
	}
	return s.KeyItem(ctx, owner, id)
}

// proveKept proves the value a key has and marks the key and its agents by the answer: state is ok or refused.
func (s *Systems) proveKept(ctx context.Context, by audit.Actor, owner uuid.UUID, y *integration.System, k *keyRow) (state string, p proof, err error) {
	values, err := s.keyValues(ctx, y, k)
	if err != nil {
		return "", proof{}, err
	}
	p, err = s.prove(ctx, y, k.address, values)
	state = integration.ConnectionOK
	reason := ""
	var e *Error
	if errors.As(err, &e) && e.Code == "not_accepted" {
		state, reason = integration.ConnectionRefused, e.Code
	} else if err != nil {
		return "", proof{}, err
	}
	tx, err := s.beginKeys(ctx, owner)
	if err != nil {
		return "", proof{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := markKey(ctx, tx, k.id, k.values, state, reason, p.actsAs); err != nil {
		return "", proof{}, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.KeyChecked, "key:"+k.id.String(), map[string]any{"system": k.system, "state": state})); err != nil {
		return "", proof{}, err
	}
	return state, p, s.commitKeys(ctx, tx)
}

// markKey writes what the system said to a value of a key: to the key and to every agent with it. An answer to a value
// that was replaced meanwhile marks nothing. An agent that waits for its owner to agree anew goes on waiting.
func markKey(ctx context.Context, tx pgx.Tx, id uuid.UUID, values, state, reason, actsAs string) error {
	tag, err := tx.Exec(ctx, `UPDATE system_keys SET state = $3, check_reason = $4, checked_at = now(), acts_as = CASE WHEN $5 = '' THEN acts_as ELSE $5 END
		WHERE id = $1 AND values_name = $2 AND state <> 'revoked'`, id, values, state, reason, actsAs)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE system_connections SET checked_at = now(), acts_as = CASE WHEN $4 = '' THEN acts_as ELSE $4 END,
		state = CASE WHEN held_reason = '' THEN $2 ELSE state END, check_reason = CASE WHEN held_reason = '' THEN $3 ELSE check_reason END
		WHERE key_id = $1 AND state <> 'revoked'`, id, state, reason, actsAs)
	return err
}

// ReplaceKey puts another value into a key, for all its agents at once. The connections it touched are returned: the
// open questions about their changes are to be closed.
func (s *Systems) ReplaceKey(ctx context.Context, by audit.Actor, owner, id uuid.UUID, g Given) (_ KeyItem, _ []string, err error) {
	k, err := s.key(ctx, s.Pool, owner, id, false)
	if err != nil {
		return KeyItem{}, nil, err
	}
	y, err := s.catalogue(ctx, k.system)
	if err != nil {
		return KeyItem{}, nil, err
	}
	if g.Address == "" && y.AddressAllowed(s.Live().Owners, k.address) {
		g.Address = k.address
	}
	e, err := s.enter(ctx, by, owner, y, g)
	if err != nil {
		return KeyItem{}, nil, err
	}
	saved := false
	defer s.kept(ctx, by, y, e.address, e.proved, &saved, &err)
	s.shown(ctx, y, e.proved.defs)
	tx, err := s.beginKeys(ctx, owner)
	if err != nil {
		return KeyItem{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := s.alone(ctx, tx, y, owner); err != nil {
		return KeyItem{}, nil, err
	}
	if k, err = s.key(ctx, tx, owner, id, true); err != nil {
		return KeyItem{}, nil, err
	}
	if err := nameHolds(k.name, e.secrets); err != nil {
		return KeyItem{}, nil, err
	}
	of, err := agentsOf(ctx, tx, []uuid.UUID{id}, true)
	if err != nil {
		return KeyItem{}, nil, err
	}
	agents := of[id.String()]
	held, actsAs := false, e.proved.actsAs
	if anyAgreed(agents) {
		if held, actsAs, err = account(k.address, k.actsAs, e.address, actsAs, g.Account); err != nil {
			return KeyItem{}, nil, told(err, agents)
		}
	}
	values, names, err := s.writeValue(ctx, tx, by, e)
	if err != nil {
		return KeyItem{}, nil, err
	}
	fields, _ := json.Marshal(e.plain)
	entered, server := enteredFor(y)
	if _, err := tx.Exec(ctx, `UPDATE system_keys SET address = $2, fields = $3, secrets = $4, values_name = $5, acts_as = $6, state = 'ok', check_reason = '',
		checked_at = now(), set_at = now(), revoked_at = NULL, org_system = $7, server = $8 WHERE id = $1`, id, e.address, fields, names, values, actsAs, entered, server); err != nil {
		return KeyItem{}, nil, err
	}
	if err := e.signIn.take(ctx, tx, id); err != nil {
		return KeyItem{}, nil, err
	}
	touched, err := moveAgents(ctx, tx, agents, id, e.address, actsAs, held)
	if err != nil {
		return KeyItem{}, nil, err
	}
	details := map[string]any{"system": k.system, "agents": namesOf(agents), "acts_as": actsAs}
	if g.Account != "" {
		details["account"] = g.Account
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.KeyReplaced, "key:"+id.String(), details)); err != nil {
		return KeyItem{}, nil, err
	}
	if err := s.commitKeys(ctx, tx); err != nil {
		return KeyItem{}, nil, err
	}
	saved = true
	it, err := s.KeyItem(ctx, owner, id)
	return it, touched, err
}

// moveAgents puts the connections onto the value the key has now. held stops those somebody agreed to something for,
// until their owner agrees anew; one that was held stays so.
func moveAgents(ctx context.Context, tx pgx.Tx, agents []KeyAgent, key uuid.UUID, address, actsAs string, held bool) ([]string, error) {
	ids := make([]string, 0, len(agents))
	for _, a := range agents {
		ids = append(ids, a.connection)
	}
	_, err := tx.Exec(ctx, `UPDATE system_connections c SET key_id = $2, address = $3, acts_as = $4, key_rev = key_rev + 1, checked_at = now(), set_at = now(),
		held_reason = h.why, state = CASE WHEN h.why = '' THEN 'ok' ELSE 'refused' END, check_reason = h.why
		FROM (SELECT id, CASE WHEN held_reason <> '' OR $5 AND (functions <> '{}' OR draft IS NOT NULL OR waiting IS NOT NULL) THEN $6 ELSE '' END AS why
			FROM system_connections WHERE id = ANY($1::uuid[])) h WHERE c.id = h.id`, ids, key, address, actsAs, held, integration.OtherAccount)
	return ids, err
}

func namesOf(agents []KeyAgent) []string {
	out := make([]string, 0, len(agents))
	for _, a := range agents {
		if a.Agent == "" {
			out = append(out, "draft "+a.Object)
			continue
		}
		out = append(out, a.Agent)
	}
	return out
}

// DeleteKey erases a key. Its agents stop, or go on with another key of the person (moveTo). The connections it touched
// are returned, as ReplaceKey does.
func (s *Systems) DeleteKey(ctx context.Context, by audit.Actor, owner, id, moveTo uuid.UUID, word string) ([]string, *ServiceSaid, error) {
	var rights []heldRight
	touched, err := s.deleteKey(ctx, by, owner, id, moveTo, word, &rights)
	if err != nil || len(rights) == 0 {
		return touched, nil, err
	}
	return touched, s.said(&rights[0], s.letGo(ctx, by, &rights[0])), nil
}

func (s *Systems) deleteKey(ctx context.Context, by audit.Actor, owner, id, moveTo uuid.UUID, word string, rights *[]heldRight) ([]string, error) {
	tx, err := s.beginKeys(ctx, owner)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	k, err := s.key(ctx, tx, owner, id, true)
	if err != nil {
		return nil, err
	}
	of, err := agentsOf(ctx, tx, []uuid.UUID{id}, true)
	if err != nil {
		return nil, err
	}
	agents := of[id.String()]
	details := map[string]any{"system": k.system, "agents": namesOf(agents)}
	touched := []string{}
	for _, a := range agents {
		touched = append(touched, a.connection)
	}
	if moveTo != uuid.Nil {
		n, err := s.key(ctx, tx, owner, moveTo, true)
		if err != nil {
			return nil, err
		}
		if n.id == k.id || n.system != k.system || n.state != integration.ConnectionOK {
			return nil, refuse(http.StatusUnprocessableEntity, "key_unfit", "the agents go on with another key of the same system that works")
		}
		held, actsAs := false, n.actsAs
		if anyAgreed(agents) {
			if held, actsAs, err = account(k.address, k.actsAs, n.address, actsAs, word); err != nil {
				return nil, told(err, agents)
			}
		}
		if _, err := moveAgents(ctx, tx, agents, n.id, n.address, actsAs, held); err != nil {
			return nil, err
		}
		details["moved_to"] = n.id
		if word != "" {
			details["account"] = word
		}
	}
	if *rights, err = s.held(ctx, tx, `k.id = $1`, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM system_keys WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.KeyDeleted, "key:"+id.String(), details)); err != nil {
		return nil, err
	}
	return touched, s.commitKeys(ctx, tx)
}

// RevokeKey is the word of an administrator: the value of the key of any person of the organization is erased and its
// agents stop. The person sees that it happened.
func (s *Systems) RevokeKey(ctx context.Context, by audit.Actor, id uuid.UUID) ([]string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return nil, err
	}
	k, err := scanKey(tx.QueryRow(ctx, `SELECT `+keyColumns+` FROM system_keys WHERE id = $1 AND org_id = charter_org() AND state <> 'revoked' FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	of, err := agentsOf(ctx, tx, []uuid.UUID{id}, true)
	if err != nil {
		return nil, err
	}
	agents := of[id.String()]
	rights, err := s.held(ctx, tx, `k.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE system_keys SET state = 'revoked', check_reason = '', revoked_at = now(), reads_links = false WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.KeyRevoked, "key:"+id.String(), map[string]any{"system": k.system, "agents": namesOf(agents)})); err != nil {
		return nil, err
	}
	touched := []string{}
	for _, a := range agents {
		touched = append(touched, a.connection)
	}
	if err := s.commitKeys(ctx, tx); err != nil {
		return nil, err
	}
	s.letAllGo(ctx, by, rights)
	return touched, nil
}

// OrgKey is a key as an administrator sees it: whose it is and what stops without it, never what the person calls it.
// ID tells apart two keys of one person; the person sees it too.
type OrgKey struct {
	ID        string       `json:"id"`
	System    string       `json:"system"`
	Title     string       `json:"title"`
	Owner     string       `json:"owner"`
	ActsAs    string       `json:"acts_as,omitempty"`
	State     string       `json:"state"`
	SetAt     time.Time    `json:"set_at"`
	CheckedAt *time.Time   `json:"checked_at,omitempty"`
	RevokedAt *time.Time   `json:"revoked_at,omitempty"`
	Agents    []OrgKeyUser `json:"agents"`
}

// OrgKeyUser is an agent that works with a key; "" – a draft, whose title is of its owner alone.
type OrgKeyUser struct {
	Agent string `json:"agent,omitempty"`
	State string `json:"state"`
}

// OrgKeys are the keys of everybody in the organization.
func (s *Systems) OrgKeys(ctx context.Context) ([]OrgKey, error) {
	rows, err := s.Pool.Query(ctx, `SELECT k.id, k.system, a.username, k.acts_as, k.state, k.set_at, k.checked_at, k.revoked_at
		FROM system_keys k JOIN accounts a ON a.id = k.account_id WHERE k.org_id = charter_org() ORDER BY k.system, a.username, k.set_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrgKey{}
	var ids []uuid.UUID
	for rows.Next() {
		k := OrgKey{Agents: []OrgKeyUser{}}
		var id uuid.UUID
		if err := rows.Scan(&id, &k.System, &k.Owner, &k.ActsAs, &k.State, &k.SetAt, &k.CheckedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		k.ID, k.Title = id.String(), k.System
		if y := s.named(ctx, k.System); y != nil {
			k.Title = y.Title
		}
		out, ids = append(out, k), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	of, err := agentsOf(ctx, s.Pool, ids, false)
	for i := range out {
		for _, a := range of[out[i].ID] {
			out[i].Agents = append(out[i].Agents, OrgKeyUser{Agent: a.Agent, State: a.State})
		}
	}
	return out, err
}
