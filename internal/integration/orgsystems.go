package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
	known   map[string]bool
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
	coalesce((SELECT a.username FROM accounts a WHERE a.id = o.added_by), ''), o.tools, coalesce(o.known, '{}')`

func scanOrgSystem(row pgx.Row) (*System, error) {
	var y System
	var o OrgSystem
	var name string
	var spec []byte
	var tools []listedTool
	var known []string
	if err := row.Scan(&o.ID, &o.Org, &name, &spec, &o.Rev, &o.Keys, &o.Asked, &o.Proof, &o.Private, &o.AddedBy, &tools, &known); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(spec, &y); err != nil {
		return nil, fmt.Errorf("system %s of an organization: %w", name, err)
	}
	o.known = setOf(known)
	// what the row and not the spec says: whoever wrote the spec gives no right by it
	y.Name, y.Owner, y.Added = name, OwnerOrg, &o
	y.AnyOrg, y.Orgs, y.Auto, y.OwnAddress, y.IsolatedKeys = true, nil, false, false, o.Keys == KeysEach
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
	if !s.OfOrg() {
		return c.KeySystem == ""
	}
	if len(s.secretFields()) == 0 {
		return c.Key == ""
	}
	return c.KeySystem == s.Added.ID.String() && c.KeyServer == s.URL
}

// ErrOtherServer is a key that was entered for another server than the one the name means now.
var ErrOtherServer = errors.New("integration: the key was entered for another server")
