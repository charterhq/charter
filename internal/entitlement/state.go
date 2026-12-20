package entitlement

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// rank orders states by how much they stop: the stricter has the higher rank.
func rank(s State) int {
	switch s {
	case ReadOnly:
		return 1
	case Stopped:
		return 2
	}
	return 0
}

// Valid says whether s is a state an organization may be in.
func (s State) Valid() bool { return s == Active || s == ReadOnly || s == Stopped }

// OrgState is the state an organization acts in now, and who put it there.
type OrgState struct {
	State  State  // the effective state: the stricter of the admin's and the resolver's
	Admin  State  // the state the admin set
	Source string // "admin" | "resolver" | "" while active
	Reason string // the admin's reason, when the admin set it
}

// states remembers the last state the resolver gave for an organization, for when it fails.
type states struct {
	mu   sync.Mutex
	last map[uuid.UUID]State
}

// OrgState is the effective state of org: the stricter of what its admin set (from memory) and what
// the resolver answers; on a tie the admin's. A resolver that fails gives its last answer, or active:
// a failure never stops an organization (spec 021).
func (p *Points) OrgState(ctx context.Context, org uuid.UUID) OrgState {
	if p == nil || org == uuid.Nil {
		return OrgState{State: Active, Admin: Active}
	}
	out := OrgState{State: Active, Admin: Active}
	if o := p.orgs.Get(org); o != nil && o.State.Valid() {
		out.Admin, out.Reason = o.State, o.Reason
	}
	res := Active
	if _, open := p.resolver.(OSS); !open {
		res = p.resolverState(ctx, org)
	}
	switch {
	case rank(out.Admin) >= rank(res) && out.Admin != Active:
		out.State, out.Source = out.Admin, "admin"
	case res != Active:
		out.State, out.Source, out.Reason = res, "resolver", ""
	default:
		out.Reason = ""
	}
	return out
}

// Holds says whether an organization may be in a state other than active: the resolver may say so,
// or an admin set one. The open build with every organization active asks nothing.
func (p *Points) Holds() bool {
	if p == nil {
		return false
	}
	if _, open := p.resolver.(OSS); !open {
		return true
	}
	return p.orgs.held()
}

// Managed refuses an action that manages agents (a publication, a resume, a transfer, a connection, a
// new object) in an organization that is not active: *Denied with reason org_state, or nil.
func (p *Points) Managed(ctx context.Context, org uuid.UUID) error {
	if !p.Holds() {
		return nil
	}
	if st := p.OrgState(ctx, org); st.State != Active {
		return &Denied{Reason: "org_state", Source: st.Source, State: st.State}
	}
	return nil
}

func (p *Points) resolverState(ctx context.Context, org uuid.UUID) State {
	ctx, cancel := context.WithTimeout(ctx, DecideTimeout)
	defer cancel()
	type answer struct {
		s   State
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- answer{err: fmt.Errorf("the resolver panicked: %v", r)}
			}
		}()
		s, err := p.resolver.OrgState(ctx, org)
		ch <- answer{s, err}
	}()
	var a answer
	select {
	case a = <-ch:
	case <-ctx.Done():
		a.err = errors.New("the resolver did not answer in time")
	}
	if a.err == nil && !a.s.Valid() {
		a.err = fmt.Errorf("the resolver answered an unknown state %q", a.s)
	}
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	if a.err == nil {
		if p.st.last == nil {
			p.st.last = map[uuid.UUID]State{}
		}
		p.st.last[org] = a.s
		return a.s
	}
	if s, ok := p.st.last[org]; ok {
		p.log.Warn("entitlement resolver failed on the state, the last answer stands", "org", org, "state", s, "err", a.err)
		return s
	}
	p.log.Warn("entitlement resolver failed on the state without a last answer: active", "org", org, "err", a.err)
	return Active
}

// held says whether an admin put some organization in a state other than active.
func (o *Orgs) held() bool {
	if o == nil {
		return false
	}
	for _, org := range o.cur.Load().byID {
		if org.State != Active {
			return true
		}
	}
	return false
}

// SetState puts org in state with reason, in a transaction of its own with the audit, and rereads at
// once. A state other than active needs a reason.
func (st *OverrideStore) SetState(ctx context.Context, org uuid.UUID, by audit.Actor, state State, reason string) error {
	return st.write(ctx, func(tx pgx.Tx) error {
		var r *string
		if state != Active {
			r = &reason
		}
		tag, err := tx.Exec(ctx, `UPDATE organizations SET state = $2, state_reason = $3, state_by = $4, state_at = now(),
			generation = generation + 1 WHERE id = $1`, org, string(state), r, nilUUID(by.Account))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNoOrg
		}
		return audit.Write(ctx, tx, by.Entry(audit.OrganizationState, org.String(), map[string]any{"state": state, "reason": reason}).In(org))
	})
}

// ErrNoOrg is an organization the installation does not have.
var ErrNoOrg = errors.New("no such organization")
