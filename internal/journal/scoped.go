package journal

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
)

// Scoped reads the journal within a scope: the platform every run, an owner the runs of the agents
// of the account, a service token nothing. It is the only way to read the journal.
type Scoped struct {
	j     *Reader
	scope access.Scope
}

type customPlans struct{}

// plan is ctx of a read of the scope. The reads of an owner plan for their values: a plan made once for
// any value of the organization and the owners (the generic plan of a prepared statement) reads the
// whole window of the organization through its index instead of the few agents of the owner (spec 022,
// bench.md). The platform reads its organization whole, its generic plans hold.
func (s *Scoped) plan(ctx context.Context) context.Context {
	if s.scope.Admin() {
		return ctx
	}
	return context.WithValue(ctx, customPlans{}, true)
}

// For is the journal as scope sees it.
func (j *Reader) For(scope access.Scope) *Scoped { return &Scoped{j: j, scope: scope} }

// filter cuts f to the scope; the owner field is the platform's.
func (s *Scoped) filter(f Filter) (Filter, error) {
	if !s.scope.Admin() && (len(f.In["owner"]) > 0 || len(f.Out["owner"]) > 0) {
		return f, bad("bad_filter", "unknown filter %q", "owner")
	}
	sc := s.scope
	f.scope = &sc
	return f, nil
}

// visible says whether the scope sees run id: ErrNotFound when not, the same as a run that is not there.
func (s *Scoped) visible(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return ErrNotFound
	}
	return s.j.read(ctx, func(tx pgx.Tx) error {
		var a access.Args
		where := "r.id = " + a.Arg(id) + "::uuid AND " + access.RowSeen("r", a.Arg, s.scope)
		var ok bool
		err := tx.QueryRow(ctx, `SELECT true FROM runs r WHERE `+where, a...).Scan(&ok)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
}

// Feed is the runs of the window, newest first.
func (s *Scoped) Feed(ctx context.Context, req FeedRequest) (Feed, error) {
	f, err := s.filter(req.Filter)
	if err != nil {
		return Feed{}, err
	}
	req.Filter = f
	return s.j.feed(s.plan(ctx), req)
}

// Facets are the values of the fields with their counts; the owner field only for the platform.
func (s *Scoped) Facets(ctx context.Context, req FacetsRequest) (Facets, error) {
	f, err := s.filter(req.Filter)
	if err != nil {
		return Facets{}, err
	}
	req.Filter = f
	if !s.scope.Admin() {
		if slices.Contains(req.Fields, "owner") {
			return Facets{}, bad("bad_filter", "unknown field %q", "owner")
		}
		if len(req.Fields) == 0 {
			req.Fields = slices.DeleteFunc(slices.Clone(FacetFields), func(n string) bool { return n == "owner" })
		}
	}
	return s.j.facets(s.plan(ctx), req)
}

// Stats are the numbers of the window.
func (s *Scoped) Stats(ctx context.Context, f Filter) (Stats, error) {
	f, err := s.filter(f)
	if err != nil {
		return Stats{}, err
	}
	return s.j.stats(s.plan(ctx), f)
}

// Histogram counts the runs of the window by column and group.
func (s *Scoped) Histogram(ctx context.Context, req HistogramRequest) (Histogram, error) {
	f, err := s.filter(req.Filter)
	if err != nil {
		return Histogram{}, err
	}
	req.Filter = f
	return s.j.histogram(s.plan(ctx), req)
}

// Detail reads a run the scope sees.
func (s *Scoped) Detail(ctx context.Context, id string, since *time.Time) (Detail, error) {
	if err := s.visible(ctx, id); err != nil {
		return Detail{}, err
	}
	return s.j.detail(ctx, s.scope, id, since)
}

// ErrContentClosed means the run is of a talk of another person: the scope sees the run, not what was said.
var ErrContentClosed = errors.New("the run answers in a conversation of another person: what was said there is not shown")

// open is visible for a read of what was said in the run.
func (s *Scoped) open(ctx context.Context, id string) error {
	if err := s.visible(ctx, id); err != nil {
		return err
	}
	return s.j.read(ctx, func(tx pgx.Tx) error {
		a := access.Args{id}
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT `+access.RunOpen("r", a.Arg, s.scope)+` FROM runs r WHERE r.id = $1::uuid`, a...).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrContentClosed
		}
		return nil
	})
}

// Body is the body of a step of a run the scope sees; the read goes to the audit.
func (s *Scoped) Body(ctx context.Context, actor audit.Actor, id string, seq int64) (Body, error) {
	if err := s.open(ctx, id); err != nil {
		return Body{}, err
	}
	return s.j.body(ctx, actor, id, seq)
}

// Context is what a model call of a run the scope sees saw; the read goes to the audit.
func (s *Scoped) Context(ctx context.Context, actor audit.Actor, id string, seq int64) (CallContext, error) {
	if err := s.open(ctx, id); err != nil {
		return CallContext{}, err
	}
	return s.j.callContext(ctx, actor, id, seq)
}

// Neighbors are the runs before and after a run the scope sees, of the same object or conversation:
// the same agent, so in the scope too.
func (s *Scoped) Neighbors(ctx context.Context, id string) (Neighbors, error) {
	if err := s.visible(ctx, id); err != nil {
		return Neighbors{}, err
	}
	return s.j.neighbors(ctx, id)
}
