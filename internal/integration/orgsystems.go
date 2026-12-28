package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Who a system is of, besides OwnerFile.
const (
	OwnerOrg     = "organization" // an administrator added it for the organization
	OwnerPackage = "package"      // the package of one agent describes it
)

// What told a good key from a wrong one when a system was added.
const (
	ProofList     = "list"     // the server gives its list to a good key alone
	ProofFunction = "function" // it gives the list to anybody, and a function that reads tells
	ProofNone     = "none"     // nothing did
)

// Whose keys a system of an organization takes.
const (
	KeysOne  = "one"
	KeysEach = "each"
)

// SignIn is a page where people sign in to a system instead of entering a key: the server that gives tokens and what it is
// asked for.
type SignIn struct {
	Issuer    string   `json:"issuer"`
	Resource  string   `json:"resource,omitempty"`
	Scopes    []string `json:"scopes,omitempty"`
	EndsAfter int      `json:"ends_after,omitempty"`
}

// OrgSystem is what is known of a system an organization added, besides what a system of the file has too.
type OrgSystem struct {
	ID  uuid.UUID
	Org uuid.UUID
	Rev int
	// Keys is one or each; Asked – an administrator was asked and answered.
	Keys  string
	Asked bool
	Proof string
	// Private: somebody let the core go to the address though it is not a public one.
	Private bool
	// AddedBy is the username of who added it, "" when they left.
	AddedBy string
	// SignIn is how people sign in there, nil – nobody found out: they enter a key, or the catalogue knows.
	SignIn *SignIn
	// ByItself are the changes an administrator lets agents make without a question, by function.
	ByItself map[string]ByItself
	known    map[string]bool
}

// ByItself is the word of an administrator that a change is easily put back, and which argument names what is changed. It
// is about the function as it was shown then: once the server shows other arguments, it says nothing.
type ByItself struct {
	Target string `json:"target"`
	Digest string `json:"digest"`
}

// OfOrg says whether an administrator added the system for the organization.
func (s *System) OfOrg() bool { return s.Added != nil }

// Catalogued says whether every agent of an organization may be connected to the system: the installation names it or
// an administrator added it. The other kind is known to one package alone.
func (s *System) Catalogued() bool { return s.Owner == OwnerFile || s.OfOrg() }

// Named is the system the name means in an organization: its own comes first, then that of the file, open to it or not.
func (s *Snapshot) Named(org uuid.UUID, name string) *System {
	if s == nil {
		return nil
	}
	if y := s.OrgSystems[orgSystem{org, name}]; y != nil {
		return y
	}
	return s.Systems[name]
}

// AddOrgSystem puts a system of an organization into a snapshot that is not shared yet.
func (s *Snapshot) AddOrgSystem(y *System) {
	if s.OrgSystems == nil {
		s.OrgSystems = map[orgSystem]*System{}
	}
	s.OrgSystems[orgSystem{y.Added.Org, y.Name}] = y
}

const orgSystemColumns = `o.id, o.org_id, o.name, o.spec, o.rev, o.keys, o.keys_at IS NOT NULL, o.proof, o.private_at IS NOT NULL,
	coalesce((SELECT a.username FROM accounts a WHERE a.id = o.added_by), ''), o.tools, coalesce(o.known, '{}'), o.sign_in, o.by_itself`

func scanOrgSystem(row pgx.Row) (*System, error) {
	var y System
	var o OrgSystem
	var name string
	var spec []byte
	var tools []listedTool
	var known []string
	if err := row.Scan(&o.ID, &o.Org, &name, &spec, &o.Rev, &o.Keys, &o.Asked, &o.Proof, &o.Private, &o.AddedBy, &tools, &known, &o.SignIn, &o.ByItself); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(spec, &y); err != nil {
		return nil, fmt.Errorf("system %s of an organization: %w", name, err)
	}
	o.known = setOf(known)
	// what the row and not the spec says: whoever wrote the spec gives no right by it
	y.Name, y.Owner, y.Added = name, OwnerOrg, &o
	y.AnyOrg, y.Orgs, y.Auto, y.OwnAddress, y.IsolatedKeys = true, nil, len(o.ByItself) > 0, false, o.Keys == KeysEach || y.Keyless()
	return y.withListed(tools), nil
}

func loadOrgSystems(ctx context.Context, q querier, where string, args ...any) ([]*System, error) {
	rows, err := q.Query(ctx, `SELECT `+orgSystemColumns+` FROM org_systems o `+where+` ORDER BY o.name`, args...)
	if err != nil {
		return nil, fmt.Errorf("systems of organizations: %w", err)
	}
	defer rows.Close()
	out := []*System{}
	for rows.Next() {
		y, err := scanOrgSystem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, y)
	}
	return out, rows.Err()
}

// SystemNow is the system the name means in the organization of ctx as the base has it, its row held: by share for a
// change that leaves, for update for a change of the system itself. nil – there is none.
func SystemNow(ctx context.Context, tx pgx.Tx, name string, update bool) (*System, error) {
	lock := ` FOR SHARE`
	if update {
		lock = ` FOR UPDATE`
	}
	y, err := scanOrgSystem(tx.QueryRow(ctx, `SELECT `+orgSystemColumns+` FROM org_systems o WHERE o.org_id = charter_org() AND o.name = $1`+lock+` OF o`, name))
	if !errors.Is(err, pgx.ErrNoRows) {
		return y, err
	}
	return FileSystemNow(ctx, tx, name, update)
}

// FileSystemNow is SystemNow of the systems of the file alone.
func FileSystemNow(ctx context.Context, tx pgx.Tx, name string, update bool) (*System, error) {
	lock := ` FOR SHARE`
	if update {
		lock = ` FOR UPDATE`
	}
	var spec []byte
	err := tx.QueryRow(ctx, `SELECT spec FROM integration_systems WHERE name = $1`+lock, name).Scan(&spec)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var y System
	return &y, json.Unmarshal(spec, &y)
}

// KeyFits says whether the key of a connection was entered for this system. The system says what it takes and not the
// key: one of a system of the file has no server written, and that lets it into no system of an organization.
func (s *System) KeyFits(c *SystemConnection) bool {
	bare := c.Key == "" && len(c.Secrets) == 0
	switch {
	case s.Keyless():
		return bare
	case s.OfOrg():
		return c.KeySystem == s.Added.ID.String() && c.KeyServer == s.URL
	case bare && s.Owner == OwnerFile:
		return false // connected when the system took no key
	}
	return c.KeySystem == ""
}

// ErrOtherServer is a key that was entered for another server than the one the name means now.
var ErrOtherServer = errors.New("integration: the key was entered for another server")

// KeyField is the field with the key of a system an organization adds: the form asks for one.
const KeyField = "key"

// OrgDraft is a system as an administrator describes it.
type OrgDraft struct {
	Name, Title, About, Category string
	URL                          string
	// Header carries the key after Prefix; both empty – Authorization: Bearer.
	Header, Prefix string
	// NoKey: the server asks for none.
	NoKey bool
	// CheckFunction is a function that reads and tells a good key from a wrong one, when the list does not.
	CheckFunction string
	// Fixed are headers besides the key, the same for everybody: a workspace, an account. They are no secret.
	Fixed map[string]string
}

// maxFixed is how many headers a system may have besides that of the key.
const maxFixed = 4

// keyHead says whether a header may be sent for a system: none of the connection or of the protocol.
func keyHead(name string) bool {
	low := strings.ToLower(name)
	return tokenRe.MatchString(name) && !slices.Contains(badHeads, low) && !slices.Contains(keptHeads, low) && !strings.HasPrefix(low, "proxy-") && !strings.HasPrefix(low, "mcp-")
}

// keptHeads are headers of the protocol itself: a key does not go in one.
var keptHeads = []string{"accept", "content-type", "last-event-id", "user-agent"}

// NewOrgSystem makes the system of a draft; a problem names the field and says what is wrong with it. The address is
// checked apart, with who lets the core go there.
func NewOrgSystem(d OrgDraft, origin string) (*System, string, string) {
	line := func(v string, limit int) bool {
		return utf8.RuneCountInString(v) <= limit && !strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f })
	}
	d.Title, d.About, d.Category = strings.TrimSpace(d.Title), strings.TrimSpace(d.About), strings.TrimSpace(d.Category)
	d.Header, d.Prefix = strings.TrimSpace(d.Header), strings.TrimSpace(d.Prefix)
	if !d.NoKey && d.Header == "" && d.Prefix == "" {
		d.Header, d.Prefix = "Authorization", "Bearer"
	}
	u, err := url.Parse(d.URL)
	switch {
	case d.Title == "" || !line(d.Title, maxListedTitle):
		return nil, "title", fmt.Sprintf("one line of up to %d characters", maxListedTitle)
	case !line(d.About, maxAbout):
		return nil, "about", fmt.Sprintf("one line of up to %d characters", maxAbout)
	case !line(d.Category, maxCategory):
		return nil, "category", fmt.Sprintf("one line of up to %d characters", maxCategory)
	case err != nil || u.RawQuery != "" || u.Fragment != "" || len(d.URL) > 2000:
		return nil, "url", "an address without a query or fragment: a key goes in a header"
	case d.NoKey && (d.Header != "" || d.Prefix != ""):
		return nil, "header", "without a key there is no header for it"
	case d.NoKey && d.CheckFunction != "":
		return nil, "check_function", "without a key there is nothing to check"
	case d.NoKey:
	case !keyHead(d.Header):
		return nil, "header", "this header cannot carry a key"
	case !line(d.Prefix, 40) || strings.ContainsAny(d.Prefix, "{}"):
		return nil, "prefix", "up to 40 characters without braces"
	}
	s := &System{Name: d.Name, Owner: OwnerOrg, Title: d.Title, About: d.About, Category: d.Category, URL: d.URL, Origin: origin, CallTimeout: DefaultCallTimeout, ListTTL: DefaultListTTL,
		MaxResultBytes: DefaultSystemResultBytes, Addresses: []string{}, Orgs: []string{}, AnyOrg: true, AnyTool: true, Functions: map[string]SystemFunction{},
		Auth:  SystemAuth{Fields: []SystemField{{Name: KeyField, Secret: true}}, Headers: []SystemHeader{{Name: d.Header, Value: strings.TrimSpace(d.Prefix + " {" + KeyField + "}")}}},
		Check: SystemCall{Function: d.CheckFunction}, Added: &OrgSystem{}}
	if d.NoKey {
		s.Auth = SystemAuth{None: true, Fields: []SystemField{}, Headers: []SystemHeader{}}
	}
	if len(d.Fixed) > maxFixed || d.NoKey && len(d.Fixed) > 0 {
		return nil, "fixed", fmt.Sprintf("up to %d headers besides the key", maxFixed)
	}
	for _, name := range slices.Sorted(maps.Keys(d.Fixed)) {
		v := strings.TrimSpace(d.Fixed[name])
		if !keyHead(name) || strings.EqualFold(name, d.Header) || strings.EqualFold(name, "authorization") || v == "" || !line(v, 200) || strings.ContainsAny(v, "{}") {
			return nil, "fixed", name + ": a header of its own with one line up to 200 characters without braces"
		}
		s.Auth.Headers = append(s.Auth.Headers, SystemHeader{Name: name, Value: v})
	}
	return s, "", ""
}

// OrgSystemName says whether a system of an organization may have the name.
func OrgSystemName(name string) bool {
	return ownNameRe.MatchString(name) && name != ScriptRef && name != CoreRef
}

// MaxShown is how many functions of a server the core keeps.
const MaxShown = maxListed

// ShownDigest tells what a server showed from what it shows later: names, whether each reads, arguments.
func (s *System) ShownDigest(shown []ShownTool) string {
	l, _ := s.listed(shown)
	h := sha256.New()
	for _, t := range l {
		_, _ = fmt.Fprintf(h, "%s\x1f%v\x1f%s\x1e", t.Name, t.Read, t.Digest)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// AddOrgSystem writes a new system of the organization of ctx with what its server showed. Added has what people said:
// whose keys it takes, what proved the key and who let the core go to the address.
func AddOrgSystem(ctx context.Context, tx pgx.Tx, s *System, shown []ShownTool, by uuid.UUID) (*System, error) {
	l, schemas := s.listed(shown)
	known := []string{}
	for _, t := range l {
		if !t.Read {
			known = append(known, t.Name)
		}
	}
	tools, _ := json.Marshal(l)
	args, _ := json.Marshal(schemas)
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO org_systems (name, spec, keys, keys_by, keys_at, proof, private_by, private_at, added_by, tools, schemas, known)
		VALUES ($1, $2, $3, CASE WHEN $4 THEN $7::uuid END, CASE WHEN $4 THEN now() END, $5, CASE WHEN $6 THEN $7::uuid END, CASE WHEN $6 THEN now() END, $7, $8, $9, $10) RETURNING id`,
		s.Name, []byte(systemJSON(s)), s.Added.Keys, s.Added.Asked, s.Added.Proof, s.Added.Private, by, tools, args, known).Scan(&id); err != nil {
		return nil, err
	}
	return scanOrgSystem(tx.QueryRow(ctx, `SELECT `+orgSystemColumns+` FROM org_systems o WHERE o.id = $1`, id))
}

// ChangeOrgSystem writes the words of a system of the organization and whose keys it takes.
func ChangeOrgSystem(ctx context.Context, tx pgx.Tx, s *System, asked bool, by uuid.UUID) error {
	bare := s.withListed(nil)
	_, err := tx.Exec(ctx, `UPDATE org_systems SET spec = $2, keys = $3, keys_by = CASE WHEN $4 THEN $5::uuid ELSE keys_by END, keys_at = CASE WHEN $4 THEN now() ELSE keys_at END,
		rev = rev + 1, updated_at = now() WHERE id = $1`, s.Added.ID, []byte(systemJSON(bare)), s.Added.Keys, asked, by)
	return err
}

// TargetArgs are the arguments of a listed function of the system that may name what is changed: one value, always given.
func TargetArgs(schema json.RawMessage) []string {
	var s struct {
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	out := []string{}
	if json.Unmarshal(schema, &s) != nil {
		return out
	}
	for _, n := range slices.Sorted(maps.Keys(s.Properties)) {
		if t := s.Properties[n].Type; (t == "string" || t == "integer") && slices.Contains(s.Required, n) {
			out = append(out, n)
		}
	}
	return out
}

// OrgSchemas are the arguments of the functions of a system an organization added, as its server showed them last.
func OrgSchemas(ctx context.Context, q querier, id uuid.UUID) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	err := q.QueryRow(ctx, `SELECT schemas FROM org_systems WHERE id = $1`, id).Scan(&out)
	return out, err
}

// LetByItself writes that agents may make a change without a question, or takes it back when target is "". The row is held
// by SystemNow. why says what is wrong with the request, "" – nothing.
func LetByItself(ctx context.Context, tx pgx.Tx, s *System, function, target string) (why string, err error) {
	marks := maps.Clone(s.Added.ByItself)
	if marks == nil {
		marks = map[string]ByItself{}
	}
	if target == "" {
		delete(marks, function)
	} else {
		f, ok := s.Functions[function]
		if !ok || f.Effect != EffectChange || f.ListedDigest == "" {
			return "the server shows no change " + function, nil
		}
		schemas, err := OrgSchemas(ctx, tx, s.Added.ID)
		if err != nil {
			return "", err
		}
		if !slices.Contains(TargetArgs(schemas[function]), target) {
			return target + " does not always name one thing " + function + " changes", nil
		}
		marks[function] = ByItself{Target: target, Digest: f.ListedDigest}
	}
	b, _ := json.Marshal(marks)
	_, err = tx.Exec(ctx, `UPDATE org_systems SET by_itself = $2, updated_at = now() WHERE id = $1`, s.Added.ID, b)
	s.Added.ByItself = marks
	return "", err
}

// CheckWords says what is wrong with the words of a system, "" – nothing.
func CheckWords(title, about, category string) (field, problem string) {
	_, field, problem = NewOrgSystem(OrgDraft{Name: "x", Title: title, About: about, Category: category, URL: "https://x"}, "https://x")
	return field, problem
}
