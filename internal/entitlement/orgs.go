package entitlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tenant"
)

// OrgPollPeriod is how often a replica compares the generations of the organizations with its own.
const OrgPollPeriod = time.Second

// Org is an organization as a replica holds it: the state its admin set and what its admin restricts.
type Org struct {
	ID         uuid.UUID
	Name       string
	State      State
	Reason     string
	By         uuid.UUID
	At         time.Time
	Generation int64
	Overrides  map[string]Override
}

// Override is what an admin of an organization set on a name: off, kept for the platform role, or
// limited. It only restricts: the stricter of it and the resolver wins.
type Override struct {
	Name      string
	Enabled   bool
	AdminOnly bool
	Limits    []Limit
	SetBy     uuid.UUID
	SetAt     time.Time
}

// Orgs hold the organizations of the installation in the memory of a replica, so that an action asks
// nothing of the database to learn the state and the overrides. A replica compares the generations
// once a second and rereads on a change; the replica that wrote calls Sync at once.
type Orgs struct {
	cur  atomic.Pointer[orgsSnap]
	pool *pgxpool.Pool
	log  *slog.Logger
	mu   sync.Mutex // one reload at a time
}

type orgsSnap struct {
	byID       map[uuid.UUID]*Org
	overridden bool // some organization has an override: the points ask
}

// NewOrgs reads the organizations of the installation.
func NewOrgs(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) (*Orgs, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	o := &Orgs{pool: pool, log: log}
	snap, err := o.read(ctx)
	if err != nil {
		return nil, err
	}
	o.cur.Store(snap)
	return o, nil
}

// Get is the organization id as the replica holds it; nil for no organizations or an unknown id.
func (o *Orgs) Get(id uuid.UUID) *Org {
	if o == nil {
		return nil
	}
	return o.cur.Load().byID[id]
}

// Overridden says whether an admin restricted anything in some organization.
func (o *Orgs) Overridden() bool {
	return o != nil && o.cur.Load().overridden
}

// Sync compares the generations with the database and rereads on a change.
func (o *Orgs) Sync(ctx context.Context) error {
	if o == nil || o.pool == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	// every organization: unlabelled, a database of several would refuse it
	rows, err := o.pool.Query(tenant.System(ctx, tenant.Startup), `SELECT id, generation FROM organizations`)
	if err != nil {
		return err
	}
	gens, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (struct {
		id  uuid.UUID
		gen int64
	}, error) {
		var v struct {
			id  uuid.UUID
			gen int64
		}
		err := r.Scan(&v.id, &v.gen)
		return v, err
	})
	if err != nil {
		return err
	}
	cur := o.cur.Load()
	same := len(gens) == len(cur.byID)
	for _, g := range gens {
		if org, ok := cur.byID[g.id]; !ok || org.Generation != g.gen {
			same = false
			break
		}
	}
	if same {
		return nil
	}
	snap, err := o.read(ctx)
	if err != nil {
		return err
	}
	o.cur.Store(snap)
	o.log.Info("organizations changed", "organizations", len(snap.byID))
	return nil
}

// Run syncs once a second until ctx ends; a failure keeps what the replica holds.
func (o *Orgs) Run(ctx context.Context) {
	if o == nil || o.pool == nil {
		return
	}
	t := time.NewTicker(OrgPollPeriod)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := o.Sync(ctx); err != nil {
			if !failing && ctx.Err() == nil {
				o.log.Warn("organizations: sync failed, the last known stand", "err", err)
			}
			failing = true
			continue
		}
		failing = false
	}
}

func (o *Orgs) read(ctx context.Context) (*orgsSnap, error) {
	ctx = tenant.System(ctx, tenant.Startup) // the limits of every organization
	tx, err := o.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	snap := &orgsSnap{byID: map[uuid.UUID]*Org{}}
	rows, err := tx.Query(ctx, `SELECT id, name, state, coalesce(state_reason, ''), state_by, state_at, generation FROM organizations`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		org := &Org{Overrides: map[string]Override{}}
		var by *uuid.UUID
		var at *time.Time
		var state string
		if err := rows.Scan(&org.ID, &org.Name, &state, &org.Reason, &by, &at, &org.Generation); err != nil {
			rows.Close()
			return nil, err
		}
		org.State = State(state)
		if by != nil {
			org.By = *by
		}
		if at != nil {
			org.At = *at
		}
		snap.byID[org.ID] = org
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ovs, err := readOverrides(ctx, tx, uuid.Nil)
	if err != nil {
		return nil, err
	}
	for org, list := range ovs {
		if o := snap.byID[org]; o != nil {
			for _, ov := range list {
				o.Overrides[ov.Name] = ov
				snap.overridden = true
			}
		}
	}
	return snap, nil
}

// limitJSON is a limit as the API and the table write it.
type limitJSON struct {
	Limit  int64   `json:"limit"`
	Period *string `json:"period"`
	Per    string  `json:"per"`
}

func limitsToJSON(ls []Limit) []limitJSON {
	out := make([]limitJSON, 0, len(ls))
	for _, l := range ls {
		j := limitJSON{Limit: l.N, Per: string(l.Per)}
		if l.Period != "" {
			p := string(l.Period)
			j.Period = &p
		}
		out = append(out, j)
	}
	return out
}

func limitsFromJSON(js []limitJSON) []Limit {
	out := make([]Limit, 0, len(js))
	for _, j := range js {
		l := Limit{N: j.Limit, Per: Per(j.Per)}
		if j.Period != nil {
			l.Period = Period(*j.Period)
		}
		out = append(out, l)
	}
	return out
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readOverrides reads the overrides of org, or of every organization for uuid.Nil, by organization.
func readOverrides(ctx context.Context, q Querier, org uuid.UUID) (map[uuid.UUID][]Override, error) {
	rows, err := q.Query(ctx, `SELECT org_id, name, enabled, admin_only, limits, set_by, set_at FROM entitlement_overrides
		WHERE $1::uuid IS NULL OR org_id = $1 ORDER BY name`, nilUUID(org))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID][]Override{}
	for rows.Next() {
		var id uuid.UUID
		var ov Override
		var raw []byte
		var by *uuid.UUID
		if err := rows.Scan(&id, &ov.Name, &ov.Enabled, &ov.AdminOnly, &raw, &by, &ov.SetAt); err != nil {
			return nil, err
		}
		var js []limitJSON
		if err := json.Unmarshal(raw, &js); err != nil {
			return nil, fmt.Errorf("override %s: %w", ov.Name, err)
		}
		ov.Limits = limitsFromJSON(js)
		if by != nil {
			ov.SetBy = *by
		}
		out[id] = append(out[id], ov)
	}
	return out, rows.Err()
}

// ErrInvalidOverride is an override the registry does not allow: a limit on a switch, a period or a
// scope the name does not count by, a negative limit.
var ErrInvalidOverride = errors.New("invalid override")

// Check says whether ov fits the name n.
func (n Name) Check(ov Override) error {
	if n.d == nil {
		return fmt.Errorf("%w: unknown name", ErrInvalidOverride)
	}
	for _, l := range ov.Limits {
		switch {
		case n.d.Kind == Switch:
			return fmt.Errorf("%w: %s is a switch and takes no limit", ErrInvalidOverride, n.d.Name)
		case l.N < 0:
			return fmt.Errorf("%w: a limit is not negative", ErrInvalidOverride)
		case !contains(n.d.Pers, l.Per):
			return fmt.Errorf("%w: %s is not counted per %q", ErrInvalidOverride, n.d.Name, l.Per)
		case n.d.Kind == Gauge && l.Period != "":
			return fmt.Errorf("%w: %s counts what exists now and takes no period", ErrInvalidOverride, n.d.Name)
		case n.d.Kind == Meter && !contains(n.d.Periods, l.Period):
			return fmt.Errorf("%w: %s is not counted per %q", ErrInvalidOverride, n.d.Name, l.Period)
		}
	}
	return nil
}

// Overrides are the overrides of org as the database has them now.
func Overrides(ctx context.Context, q Querier, org uuid.UUID) ([]Override, error) {
	if org == uuid.Nil {
		return []Override{}, nil
	}
	m, err := readOverrides(ctx, q, org)
	if err != nil {
		return nil, err
	}
	if m[org] == nil {
		return []Override{}, nil
	}
	return m[org], nil
}

// PutOverride replaces the override of ov.Name in org with ov in tx and adds one to the generation of
// the organization. The caller checks ov first (Name.Check) and writes the audit in the same tx.
func PutOverride(ctx context.Context, tx pgx.Tx, org uuid.UUID, ov Override) (Override, error) {
	raw, err := json.Marshal(limitsToJSON(ov.Limits))
	if err != nil {
		return ov, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO entitlement_overrides (org_id, name, enabled, admin_only, limits, set_by, set_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (org_id, name) DO UPDATE SET enabled = excluded.enabled, admin_only = excluded.admin_only,
			limits = excluded.limits, set_by = excluded.set_by, set_at = excluded.set_at
		RETURNING set_at`, org, ov.Name, ov.Enabled, ov.AdminOnly, raw, nilUUID(ov.SetBy)).Scan(&ov.SetAt)
	if err != nil {
		return ov, err
	}
	return ov, bump(ctx, tx, org)
}

// DeleteOverride removes the override of name in org: false when there was none.
func DeleteOverride(ctx context.Context, tx pgx.Tx, org uuid.UUID, name string) (bool, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM entitlement_overrides WHERE org_id = $1 AND name = $2`, org, name)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return true, bump(ctx, tx, org)
}

func bump(ctx context.Context, tx pgx.Tx, org uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE organizations SET generation = generation + 1 WHERE id = $1`, org)
	return err
}

// MarshalJSON writes an override as the API shows it.
func (ov Override) MarshalJSON() ([]byte, error) {
	var by *uuid.UUID
	if ov.SetBy != uuid.Nil {
		by = &ov.SetBy
	}
	return json.Marshal(struct {
		Name      string      `json:"name"`
		Enabled   bool        `json:"enabled"`
		AdminOnly bool        `json:"admin_only"`
		Limits    []limitJSON `json:"limits"`
		SetBy     *uuid.UUID  `json:"set_by"`
		SetAt     time.Time   `json:"set_at"`
	}{ov.Name, ov.Enabled, ov.AdminOnly, limitsToJSON(ov.Limits), by, ov.SetAt})
}

// OverrideBody is the body of PUT /v1/entitlements/overrides/{name}: the override replaced whole,
// enabled by default.
type OverrideBody struct {
	Enabled   *bool       `json:"enabled"`
	AdminOnly bool        `json:"admin_only"`
	Limits    []limitJSON `json:"limits"`
}

// Override is the body as an override of name.
func (b OverrideBody) Override(name string) Override {
	ov := Override{Name: name, Enabled: true, AdminOnly: b.AdminOnly, Limits: limitsFromJSON(b.Limits)}
	if b.Enabled != nil {
		ov.Enabled = *b.Enabled
	}
	return ov
}

// OverrideStore reads and writes the overrides of one organization: a write and its audit go in one
// transaction with generation + 1, and the replica that wrote rereads at once.
type OverrideStore struct {
	Pool *pgxpool.Pool
	Orgs *Orgs
}

// List are the overrides of org.
func (st *OverrideStore) List(ctx context.Context, org uuid.UUID) ([]Override, error) {
	return Overrides(ctx, st.Pool, org)
}

// Put replaces the override of ov.Name in org.
func (st *OverrideStore) Put(ctx context.Context, org uuid.UUID, by audit.Actor, ov Override) (Override, error) {
	err := st.write(ctx, func(tx pgx.Tx) error {
		var err error
		if ov, err = PutOverride(ctx, tx, org, ov); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.EntitlementOverride, ov.Name, ov).In(org))
	})
	return ov, err
}

// Delete removes the override of name in org; a name without one is no error.
func (st *OverrideStore) Delete(ctx context.Context, org uuid.UUID, by audit.Actor, name string) error {
	return st.write(ctx, func(tx pgx.Tx) error {
		removed, err := DeleteOverride(ctx, tx, org, name)
		if err != nil || !removed {
			return err
		}
		return audit.Write(ctx, tx, by.Entry(audit.EntitlementOverride, name, map[string]any{"name": name, "removed": true}).In(org))
	})
}

func (st *OverrideStore) write(ctx context.Context, f func(pgx.Tx) error) error {
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return st.Orgs.Sync(ctx)
}
