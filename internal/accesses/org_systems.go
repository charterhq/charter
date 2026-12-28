package accesses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// orgSystemsSince is the migration after which a key is kept with its server: a core before it does not know the systems
// of organizations.
const orgSystemsSince = 87

// Who may let the core go to an address that is no public one (Systems.PrivateAddresses).
const (
	PrivateByOperator = "operator"
	PrivateOff        = "off"
)

// ServerClient is the HTTP client for the server of a system: nil for one of the file, which is reached wherever the
// file says. That of a system an organization added checks every connection it makes.
func ServerClient(y *integration.System, private string) (*http.Client, error) {
	if !y.OfOrg() {
		return nil, nil
	}
	_, _, policy, err := netguard.Server(y.URL, y.Added.Private && private != PrivateOff)
	if err != nil {
		return nil, fmt.Errorf("%w: the installation closed the address", driver.ErrNotSent)
	}
	return policy.Client(0, nil), nil
}

// NewSystem is a system an administrator adds, as the form has it.
type NewSystem struct {
	integration.OrgDraft
	Values map[string]string
	// SignIn is a sign-in the person has just ended, instead of Values.
	SignIn uuid.UUID
	// AllowPrivate: the person was shown the address and lets the core go there.
	AllowPrivate bool
	// Keys is whose keys it takes, "" – nobody was asked.
	Keys string
	// KeyName is the name of the key of the administrator, Digest what the check showed.
	KeyName, Digest string
	// Entry is the server of the catalogue the form was opened from, "" – added by its address.
	Entry string
}

// Checked is what a server showed before anything is kept.
type Checked struct {
	Tools   []CheckedTool `json:"tools"`
	Reads   int           `json:"reads"`
	Changes int           `json:"changes"`
	// Proof is what told a good key from a wrong one: list, function or none.
	Proof  string `json:"proof"`
	Digest string `json:"digest"`
	// Name is a free name for the system in packages.
	Name string `json:"name,omitempty"`
	// Keyless: the server was asked without a key, and there is nothing to tell. Proof is none.
	Keyless bool `json:"keyless,omitempty"`

	shown  []integration.ShownTool
	defs   []driver.ToolDef
	signIn *comeIn
}

// CheckedTool is a function by the words of the server.
type CheckedTool struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Words  string `json:"words,omitempty"`
	Effect string `json:"effect"`
	// Checks: the function reads and needs no arguments, so it may tell a good key from a wrong one.
	Checks bool `json:"checks,omitempty"`
}

// MayAllowPrivate says whether an administrator may let the core go to a private address: who runs the installation,
// and the administrators of its only organization, unless the installation says otherwise.
func (s *Systems) MayAllowPrivate(ctx context.Context, operator bool) (bool, error) {
	switch {
	case s.PrivateAddresses == PrivateOff:
		return false, nil
	case operator:
		return true, nil
	case s.PrivateAddresses == PrivateByOperator:
		return false, nil
	}
	var orgs int
	err := s.Pool.QueryRow(tenant.System(ctx, tenant.Installation), `SELECT count(*) FROM (SELECT 1 FROM organizations LIMIT 2) o`).Scan(&orgs)
	return orgs == 1, err
}

// draft is the system of the form with its address looked at: nothing went there yet.
func (s *Systems) draft(ctx context.Context, n NewSystem, operator bool) (*integration.System, error) {
	n.URL = strings.TrimSpace(n.URL)
	may, err := s.MayAllowPrivate(ctx, operator)
	if err != nil {
		return nil, err
	}
	if n.AllowPrivate && !may {
		e := refuse(http.StatusForbidden, "address_private", "you may not let Charter go to this address")
		e.Data = map[string]any{"may_allow": false}
		return nil, e
	}
	origin, host, _, err := netguard.Server(n.URL, n.AllowPrivate)
	// not even when allowed: the metadata of a cloud machine and the like
	never := errors.Is(err, netguard.ErrPrivate)
	if err == nil && !n.AllowPrivate {
		err = netguard.Policy{AnyPort: true}.Resolve(ctx, s.Resolver, host)
	}
	why := ""
	switch {
	case err == nil:
	case never:
		return nil, refuse(http.StatusUnprocessableEntity, "address_closed", "Charter goes to this address in no case")
	case errors.Is(err, netguard.ErrPlain):
		why = "not_encrypted"
	case errors.Is(err, netguard.ErrLocal), errors.Is(err, netguard.ErrPrivate):
		why = "private"
	case origin == "":
		return nil, invalid("url", "the address of the server is https:// and a name, without a user name in it")
	default:
		return nil, refuse(http.StatusBadGateway, "server_unreachable", "no such address is found: check the name")
	}
	if why != "" {
		e := refuse(http.StatusForbidden, "address_private", "Charter goes to this address only when it is allowed")
		e.Data = map[string]any{"may_allow": may, "origin": origin, "why": why}
		return nil, e
	}
	y, field, problem := integration.NewOrgSystem(n.OrgDraft, origin)
	if y == nil {
		return nil, invalid(field, problem)
	}
	y.Added.Private = n.AllowPrivate
	return y, nil
}

func invalid(field, problem string) *Error {
	e := refuse(http.StatusUnprocessableEntity, "invalid", "%s: %s", field, problem)
	e.Data = map[string]any{"field": field}
	return e
}

// CheckSystem asks the server of a system what it can do, and whether it tells a good key from a wrong one. Nothing is
// kept.
func (s *Systems) CheckSystem(ctx context.Context, by audit.Actor, person uuid.UUID, n NewSystem, operator bool) (Checked, error) {
	y, err := s.draft(ctx, n, operator)
	if err != nil {
		return Checked{}, err
	}
	c, err := s.probe(ctx, by, person, y, n)
	if err != nil {
		return Checked{}, err
	}
	if n.Name != "" {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) (err error) {
			c.Name, err = freeName(ctx, tx, n.Name)
			return err
		})
	}
	return c, err
}

// probe asks the server with the key, and then in a session of its own with a value that is no key. The order matters: a
// server that keeps the first key it saw takes the wrong one too, and is not trusted with several.
func (s *Systems) probe(ctx context.Context, by audit.Actor, person uuid.UUID, y *integration.System, n NewSystem) (Checked, error) {
	values := n.Values
	if s.Values == nil && !y.Keyless() {
		return Checked{}, refuse(http.StatusConflict, "backend_disabled", "keys of people cannot be kept: CHARTER_SECRETS_KEY is not set")
	}
	var secrets map[string]string
	var in *comeIn
	var err error
	if n.SignIn != uuid.Nil {
		if len(values) > 0 || y.Keyless() {
			return Checked{}, errBothKeys
		}
		if in, err = s.readySignIn(ctx, person, "", y.URL, n.SignIn); err != nil {
			return Checked{}, err
		}
		values = map[string]string{integration.TokenField: in.access}
		secrets = values
	} else if secrets, _, err = systemFields(y, values); err != nil {
		return Checked{}, err
	}
	if err := s.countTry(ctx, person); err != nil {
		return Checked{}, err
	}
	ctx, done := context.WithTimeout(ctx, 2*checkTimeout)
	defer done()
	good, err := s.dialWith(y, values)
	if err != nil {
		return Checked{}, serverFailure(y, err)
	}
	defer func() { _ = good.Close() }()
	var defs []driver.ToolDef
	list := func() (err error) {
		if defs, err = good.List(ctx, ""); err != nil {
			err = serverFailure(y, err)
		}
		if e := (*Error)(nil); in != nil && errors.As(err, &e) && e.Code == "sign_in_needed" {
			err = notAccepted(y, "") // the token is what it said no to
		}
		return err
	}
	if err = list(); in != nil {
		err = settle(ctx, err, list)
	}
	if err != nil {
		if e := (*Error)(nil); errors.As(err, &e) && e.Code == "not_accepted" {
			s.rejected(ctx, by, y, y.Origin, e.Code, "")
		}
		return Checked{}, err
	}
	c := Checked{signIn: in, Keyless: y.Keyless(), Tools: []CheckedTool{}, defs: defs, shown: tools.Shown(defs)}
	for _, d := range defs {
		if !y.Takes(d.Name) {
			continue
		}
		t := CheckedTool{Name: d.Name, Title: d.Title, Effect: integration.EffectChange}
		if d.ReadOnlyHint {
			t.Effect, t.Checks = integration.EffectRead, noArgs(d.InputSchema)
			c.Reads++
		} else {
			c.Changes++
		}
		c.Tools = append(c.Tools, t)
	}
	for i, f := range y.WithShown(c.shown).Functions {
		for j := range c.Tools {
			if c.Tools[j].Name == i {
				c.Tools[j].Title, c.Tools[j].Words = f.Title, f.Words
			}
		}
	}
	switch {
	case len(c.Tools) == 0:
		return Checked{}, refuse(http.StatusUnprocessableEntity, "no_tools", "the server answered and shows no functions with this key")
	case len(c.Tools) > integration.MaxShown:
		e := refuse(http.StatusUnprocessableEntity, "too_many_tools", "the server shows %d functions, Charter keeps up to %d", len(c.Tools), integration.MaxShown)
		e.Data = map[string]any{"tools": len(c.Tools), "limit": integration.MaxShown}
		return Checked{}, e
	}
	if y.Keyless() {
		c.Proof = integration.ProofNone
		y.Added.Proof = c.Proof
		c.Digest = y.ShownDigest(c.shown) + "/" + integration.AuthNone
		return c, nil
	}
	wrong := map[string]string{}
	for f, v := range values {
		if _, secret := secrets[f]; secret {
			v = noKey(v)
		}
		wrong[f] = v
	}
	if c.Proof, err = s.tells(ctx, y, good, wrong, c); err != nil {
		return Checked{}, err
	}
	if err := entryReads(ctx, y, good, n); err != nil {
		return Checked{}, err
	}
	y.Added.Proof = c.Proof
	c.Digest = y.ShownDigest(c.shown) + "/" + c.Proof
	return c, nil
}

// entryReads makes the call of the catalogue that fails when what a server asks for besides the key is wrong. The call
// is of the release, never of the form: the server may not have marked it as one that reads.
func entryReads(ctx context.Context, y *integration.System, b tools.Backend, n NewSystem) error {
	if n.Entry == "" || len(n.Fixed) == 0 {
		return nil
	}
	e, err := catalog.Find(n.Entry, y.URL)
	if err != nil || e == nil || e.Reads == nil {
		return err
	}
	args, err := json.Marshal(e.Reads.Args)
	if err != nil {
		return err
	}
	res, err := b.Call(ctx, "", e.Reads.Function, args)
	var te *driver.ToolError
	switch {
	case errors.As(err, &te), err == nil && integration.Failed(res):
		return invalid("fixed", "the server finds nothing by this value")
	case err != nil:
		return serverFailure(y, err)
	}
	return nil
}

// tells says what of the server tells a good key from a wrong one. Only a plain no counts: a server that is busy or
// slow has said nothing about the key.
func (s *Systems) tells(ctx context.Context, y *integration.System, good tools.Backend, wrong map[string]string, c Checked) (string, error) {
	bad, err := s.dialWith(y, wrong)
	if err != nil {
		return "", serverFailure(y, err)
	}
	defer func() { _ = bad.Close() }()
	if _, err := bad.List(ctx, ""); refusedKey(err) {
		return integration.ProofList, nil
	} else if err != nil {
		return "", serverFailure(y, err)
	}
	fn := y.Check.Function
	if fn == "" {
		return integration.ProofNone, nil
	}
	fits := false
	for _, t := range c.Tools {
		fits = fits || t.Name == fn && t.Checks
	}
	if !fits {
		return "", invalid("check_function", "choose a function that reads and needs no arguments")
	}
	ask := func(b tools.Backend) (ok bool, err error) {
		res, err := b.Call(ctx, "", fn, json.RawMessage(`{}`))
		var te *driver.ToolError
		switch {
		case errors.As(err, &te), refusedKey(err):
			return false, nil
		case err != nil:
			return false, serverFailure(y, err)
		}
		return !integration.Failed(res), nil
	}
	if ok, err := ask(good); err != nil {
		return "", err
	} else if !ok {
		return "", notAccepted(y, "")
	}
	ok, err := ask(bad)
	if err != nil {
		return "", err
	}
	if ok {
		return integration.ProofNone, nil
	}
	return integration.ProofFunction, nil
}

// noKey is a value no server gave to anybody, of the shape of the key it stands for: as long, and with the same word in
// front (ghp_, sk-). A server may answer to a key of another shape as to a broken request and not as to a wrong key.
func noKey(key string) string {
	const front, fresh = 16, 16
	v := key[:strings.LastIndexAny(key[:min(len(key), front)], "_-")+1]
	n := max(len(key), len(v)+fresh)
	for len(v) < n {
		v += strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	return v[:n]
}

// noArgs says whether a function may be called without arguments.
func noArgs(schema json.RawMessage) bool {
	var doc struct {
		Required []string `json:"required"`
	}
	return json.Unmarshal(schema, &doc) == nil && len(doc.Required) == 0
}

func (s *Systems) dialWith(y *integration.System, values map[string]string) (tools.Backend, error) {
	return s.open(y, "", values)
}

func refusedKey(err error) bool {
	var u driver.Unauthorized
	return errors.As(err, &u) && u.Unauthorized() || errors.Is(err, driver.ErrRefused)
}

// serverFailure says what is wrong with a server that did not answer as one, each with something to do about it.
func serverFailure(y *integration.System, err error) error {
	is := func(what func(error) bool) bool { return what(err) }
	switch {
	case is(func(err error) bool { var e interface{ SignIn() bool }; return errors.As(err, &e) && e.SignIn() }):
		return refuse(http.StatusUnprocessableEntity, "sign_in_needed", "the server takes no such key: people sign in on the page of its service")
	case refusedKey(err):
		return notAccepted(y, "")
	case is(func(err error) bool {
		var e interface{ Redirected() bool }
		return errors.As(err, &e) && e.Redirected()
	}):
		return refuse(http.StatusUnprocessableEntity, "redirected", "the server sends to another address, and a key does not follow: enter the address it is at")
	case is(func(err error) bool { var e interface{ NotMCP() bool }; return errors.As(err, &e) && e.NotMCP() }):
		return refuse(http.StatusUnprocessableEntity, "not_mcp", "something answers at the address, and it is no MCP server: check the path")
	case is(func(err error) bool { var e interface{ TooBig() bool }; return errors.As(err, &e) && e.TooBig() }):
		return refuse(http.StatusUnprocessableEntity, "answer_too_big", "the server answers with more than Charter reads")
	case is(func(err error) bool { var e interface{ Private() bool }; return errors.As(err, &e) && e.Private() }):
		return refuse(http.StatusForbidden, "address_private", "the name leads into a network Charter does not go to")
	}
	return refuse(http.StatusBadGateway, "server_unreachable", "the server does not answer: check the address and that it is running")
}

// taken says what has the name in the organization of ctx, "" – it is free. The state of the registry is locked by who
// adds a system.
func nameHeld(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	y, err := integration.SystemNow(ctx, tx, name, false)
	if err != nil || y != nil && y.OfOrg() {
		return y != nil, err
	}
	var held bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM integration_systems s WHERE s.name = $1 AND (s.orgs IS NULL OR EXISTS (SELECT 1 FROM organizations o WHERE o.id = charter_org() AND o.slug = ANY(s.orgs))))
		OR EXISTS (SELECT 1 FROM system_keys WHERE org_id = charter_org() AND system = $1 AND state <> 'revoked')
		OR EXISTS (SELECT 1 FROM system_connections WHERE org_id = charter_org() AND system = $1 AND state <> 'revoked')
		OR EXISTS (SELECT 1 FROM agent_versions WHERE org_id = charter_org() AND package -> 'systems' ? $1)`, name).Scan(&held)
	return held, err
}

// freeName is the name, or the first free one after it.
func freeName(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	if !integration.OrgSystemName(name) {
		return "", refuse(http.StatusUnprocessableEntity, "name_invalid", "the short name: lower-case letters, digits and -, 2 to 32")
	}
	try := name
	for n := 2; n < 100; n++ {
		held, err := nameHeld(ctx, tx, try)
		if err != nil || !held {
			return try, err
		}
		end := fmt.Sprintf("-%d", n)
		try = strings.TrimRight(name[:min(len(name), 32-len(end))], "-") + end
	}
	return "", refuse(http.StatusConflict, "name_taken", "the name is taken: choose another")
}

// AddSystem checks the server again and keeps the system with the key of the administrator, both or neither.
func (s *Systems) AddSystem(ctx context.Context, by audit.Actor, person uuid.UUID, n NewSystem, operator bool) (*integration.System, error) {
	if !integration.OrgSystemName(n.Name) {
		return nil, refuse(http.StatusUnprocessableEntity, "name_invalid", "the short name: lower-case letters, digits and -, 2 to 32")
	}
	if n.Keys != "" && n.Keys != integration.KeysOne && n.Keys != integration.KeysEach {
		return nil, invalid("keys", "one or each")
	}
	y, err := s.draft(ctx, n, operator)
	if err != nil {
		return nil, err
	}
	if err := s.coresKnow(ctx, orgSystemsSince); err != nil {
		return nil, err
	}
	c, err := s.probe(ctx, by, person, y, n)
	if err != nil {
		return nil, err
	}
	if c.Digest != n.Digest {
		return nil, refuse(http.StatusConflict, "changed", "the server shows something else than a moment ago: look at it again")
	}
	if y.Keyless() && n.Keys != "" {
		return nil, noKeys()
	}
	if n.Keys == integration.KeysEach && c.Proof == integration.ProofNone {
		return nil, notProved()
	}
	y.Added.Asked, y.Added.Keys = n.Keys != "", n.Keys
	if n.Keys == "" {
		y.Added.Keys = integration.KeysOne
	}
	e := &entered{signIn: c.signIn, plain: map[string]string{}, proved: proof{defs: c.defs}}
	if e.signIn != nil {
		e.secrets = map[string]string{"token": e.signIn.access}
	} else if e.secrets, e.plain, err = systemFields(y, n.Values); err != nil {
		return nil, err
	}
	tx, err := s.beginKeys(ctx, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if held, err := nameHeld(ctx, tx, n.Name); err != nil {
		return nil, err
	} else if held {
		e := refuse(http.StatusConflict, "name_taken", "a system, a key or an agent here has the name %s already", n.Name)
		if free, err := freeName(ctx, tx, n.Name); err == nil {
			e.Data = map[string]any{"free": free}
		}
		return nil, e
	}
	if err := forgetWords(ctx, tx, n.Name); err != nil {
		return nil, err
	}
	private := y.Added.Private
	if y, err = integration.AddOrgSystem(ctx, tx, y, c.shown, person); err != nil {
		return nil, err
	}
	details := map[string]any{"server": y.Origin, "private": private, "reads": c.Reads, "changes": c.Changes}
	if y.Keyless() {
		details["auth"] = integration.AuthNone
	} else {
		details["proof"], details["keys"] = c.Proof, y.Added.Keys
		if _, err := s.addKey(ctx, tx, by, person, y, n.KeyName, e); err != nil {
			return nil, err
		}
		if e.signIn != nil {
			details["auth"] = "sign_in"
			if in, _ := s.signInTo(y); in == nil || in.Issuer == "" || in.Resource == "" {
				// nobody else has to find out where: another server than this one is not gone to later
				how, _ := json.Marshal(integration.SignIn{Issuer: e.signIn.issuer, Resource: e.signIn.resource, Scopes: s.signInOrApp(y).Scopes, EndsAfter: e.signIn.endsAfter})
				if _, err := tx.Exec(ctx, `UPDATE org_systems SET sign_in = $2 WHERE id = $1`, y.Added.ID, how); err != nil {
					return nil, err
				}
			}
		}
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.SystemAdded, "system:"+y.Name, details)); err != nil {
		return nil, err
	}
	return y, s.commitKeys(ctx, tx)
}

func noKeys() *Error {
	return refuse(http.StatusUnprocessableEntity, "keyless", "the system takes no keys: everybody uses it")
}

func notProved() *Error {
	return refuse(http.StatusUnprocessableEntity, "not_proved", "the server did not show that it looks at keys: it takes the key of one person")
}

// forgetWords takes away what was said in the organization of another system that had the name.
func forgetWords(ctx context.Context, tx pgx.Tx, name string) error {
	for _, sql := range []string{`DELETE FROM system_choices WHERE org_id = charter_org() AND system = $1`, `DELETE FROM system_closed WHERE org_id = charter_org() AND system = $1`,
		`DELETE FROM system_stops WHERE org = charter_org() AND system = $1`} {
		if _, err := tx.Exec(ctx, sql, name); err != nil {
			return err
		}
	}
	return nil
}

// AddedSystem is a system of the organization for its administrator, with what leaves together with it.
type AddedSystem struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	About    string `json:"about,omitempty"`
	Category string `json:"category,omitempty"`
	Server   string `json:"server"`
	AddedBy  string `json:"added_by,omitempty"`
	// Keyless: it takes no key, and Proof and Keys say nothing.
	Keyless bool   `json:"keyless,omitempty"`
	Proof   string `json:"proof,omitempty"`
	Keys    string `json:"keys,omitempty"`
	// Asked: an administrator said whose keys it takes.
	Asked    bool     `json:"keys_asked"`
	Private  bool     `json:"private,omitempty"`
	Agents   []string `json:"agents"`
	Drafts   int      `json:"drafts"`
	Waits    int      `json:"waits"`
	KeyCount int      `json:"key_count"`
	// App is the application people sign in by, when the service wants one.
	App *SignInAppNow `json:"app,omitempty"`
}

// ofOrg is a system of the organization in a transaction; update holds it for a change.
func ofOrg(ctx context.Context, tx pgx.Tx, name string, update bool) (*integration.System, error) {
	y, err := integration.SystemNow(ctx, tx, name, update)
	if err == nil && y != nil && !y.OfOrg() {
		return nil, refuse(http.StatusConflict, "of_file", "%s is set up by the file of the installation and changes there", y.Title)
	}
	if err == nil && y == nil {
		err = refuse(http.StatusNotFound, "system_unknown", "the organization has no system %s", name)
	}
	return y, err
}

// AddedSystem shows a system of the organization and whom its removal touches.
func (s *Systems) AddedSystem(ctx context.Context, name string) (AddedSystem, error) {
	var out AddedSystem
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		y, err := ofOrg(ctx, tx, name, false)
		if err != nil {
			return err
		}
		a := y.Added
		out = AddedSystem{Name: y.Name, Title: y.Title, About: y.About, Category: y.Category, Server: y.URL, AddedBy: a.AddedBy, Proof: a.Proof, Keys: a.Keys, Asked: a.Asked, Private: a.Private}
		if y.Keyless() {
			out.Keyless, out.Proof, out.Keys = true, "", ""
		}
		if how := s.signInOrApp(y); how.Issuer != "" {
			e := s.entryOf(y.URL)
			back, _, _ := s.comeBack(how.Issuer, e != nil && e.Returns == catalog.ReturnsHTTPS)
			if out.App, err = appNow(ctx, tx, how.Issuer, back); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `SELECT coalesce(array_agg(c.agent ORDER BY c.agent) FILTER (WHERE c.object_id IS NULL), '{}'), count(*) FILTER (WHERE c.object_id IS NOT NULL),
				(SELECT count(*) FROM waits w JOIN drafts d ON d.id = w.draft_id JOIN system_connections x ON x.id = d.access_id WHERE w.state = 'open' AND x.org_id = charter_org() AND x.system = $1),
				(SELECT count(*) FROM system_keys k WHERE k.org_id = charter_org() AND k.system = $1 AND k.state <> 'revoked')
			FROM system_connections c WHERE c.org_id = charter_org() AND c.system = $1 AND c.state <> 'revoked'`, name).Scan(&out.Agents, &out.Drafts, &out.Waits, &out.KeyCount)
	})
	return out, err
}

// SystemEdit is what an administrator changes; nil – it stays.
type SystemEdit struct {
	Title    *string `json:"title"`
	About    *string `json:"about"`
	Category *string `json:"category"`
	Keys     *string `json:"keys"`
	// ByItself are the changes agents may make without a question: the argument that names what is changed, by function; ""
	// takes the word back.
	ByItself map[string]string `json:"by_itself"`
}

// EditSystem changes the words of a system of the organization and whose keys it takes.
func (s *Systems) EditSystem(ctx context.Context, by audit.Actor, person uuid.UUID, name string, ed SystemEdit) (AddedSystem, error) {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		y, err := ofOrg(ctx, tx, name, true)
		if err != nil {
			return err
		}
		details := map[string]any{}
		for field, p := range map[string]struct {
			to *string
			at *string
		}{"title": {ed.Title, &y.Title}, "about": {ed.About, &y.About}, "category": {ed.Category, &y.Category}} {
			if p.to != nil {
				*p.at = strings.TrimSpace(*p.to)
				details[field] = *p.at
			}
		}
		if field, problem := integration.CheckWords(y.Title, y.About, y.Category); problem != "" {
			return invalid(field, problem)
		}
		if k := ed.Keys; k != nil {
			switch {
			case y.Keyless():
				return noKeys()
			case *k == integration.KeysEach && y.Added.Proof == integration.ProofNone:
				return notProved()
			case *k == integration.KeysOne:
				var people int
				if err := tx.QueryRow(ctx, `SELECT count(DISTINCT account_id) FROM system_keys WHERE org_id = charter_org() AND system = $1 AND state <> 'revoked'`, name).Scan(&people); err != nil {
					return err
				}
				if people > 1 {
					return refuse(http.StatusConflict, "several_owners", "%d people have keys here: all but one delete theirs first, or you take them back", people)
				}
			case *k != integration.KeysEach:
				return invalid("keys", "one or each")
			}
			y.Added.Keys, details["keys"] = *k, *k
		}
		for _, fn := range slices.Sorted(maps.Keys(ed.ByItself)) {
			why, err := integration.LetByItself(ctx, tx, y, fn, strings.TrimSpace(ed.ByItself[fn]))
			if err != nil {
				return err
			}
			if why != "" {
				return invalid("by_itself", why)
			}
			details["by_itself"] = ed.ByItself
		}
		if len(details) == 0 {
			return nil
		}
		if err := integration.ChangeOrgSystem(ctx, tx, y, ed.Keys != nil, person); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(audit.SystemEdited, "system:"+name, details)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
	if err != nil {
		return AddedSystem{}, err
	}
	s.synced(ctx)
	return s.AddedSystem(ctx, name)
}

// RemoveSystem takes a system of the organization away with every key to it, stops its agents there and frees the name.
// It gives the connections that went, for the open questions about them.
func (s *Systems) RemoveSystem(ctx context.Context, by audit.Actor, name string) ([]string, error) {
	var gone []string
	var rights []heldRight
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		y, err := ofOrg(ctx, tx, name, true)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `WITH drafts AS (DELETE FROM system_connections WHERE org_id = charter_org() AND system = $1 AND object_id IS NOT NULL RETURNING id),
			live AS (UPDATE system_connections SET state = 'revoked', functions = '{}', schemas = '{}', draft = NULL, waiting = NULL, fields = '{}', acts_as = '', held_reason = '',
				key_id = NULL, key_rev = key_rev + 1 WHERE org_id = charter_org() AND system = $1 AND object_id IS NULL AND state <> 'revoked' RETURNING id)
			SELECT coalesce(array_agg(id::text), '{}') FROM (SELECT id FROM drafts UNION ALL SELECT id FROM live) c`, name).Scan(&gone); err != nil {
			return err
		}
		var keys int64
		if rights, err = s.held(ctx, tx, `k.org_system = $1`, y.Added.ID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM system_keys WHERE org_id = charter_org() AND org_system = $1`, y.Added.ID)
		if err != nil {
			return err
		}
		keys = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `DELETE FROM org_systems WHERE id = $1`, y.Added.ID); err != nil {
			return err
		}
		app, err := s.forgetApp(ctx, tx, y)
		if err != nil {
			return err
		}
		if err := forgetWords(ctx, tx, name); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by.Entry(audit.SystemRemoved, "system:"+name, map[string]any{"server": y.Origin, "connections": len(gone), "keys": keys, "app": app})); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	s.letAllGo(ctx, by, rights)
	s.synced(ctx)
	return gone, nil
}
