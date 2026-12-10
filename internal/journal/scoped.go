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

// For is the journal as scope sees it.
func (j *Reader) For(scope access.Scope) *Scoped { return &Scoped{j: j, scope: scope} }

// filter cuts f to the scope; the owner field is the platform's.
func (s *Scoped) filter(f Filter) (Filter, error) {
	if s.scope.Platform() {
		return f, nil
	}
	if len(f.In["owner"]) > 0 || len(f.Out["owner"]) > 0 {
		return f, bad("bad_filter", "unknown filter %q", "owner")
	}
	f.scoped, f.owners = true, s.scope.Owners()
	if f.owners == nil {
		f.owners = []uuid.UUID{}
	}
	return f, nil
}

// visible says whether the scope sees run id: ErrNotFound when not, the same as a run that is not there.
func (s *Scoped) visible(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return ErrNotFound
	}
	if s.scope.Platform() {
		return nil
	}
	owners := s.scope.Owners()
	if owners == nil {
		owners = []uuid.UUID{}
	}
	return s.j.read(ctx, func(tx pgx.Tx) error {
		var ok bool
		err := tx.QueryRow(ctx, `SELECT true FROM runs r WHERE r.id = $1::uuid
			AND r.agent IN (SELECT name FROM agents WHERE owner_id = ANY($2::uuid[]))`, id, owners).Scan(&ok)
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
	return s.j.feed(ctx, req)
}

// Facets are the values of the fields with their counts; the owner field only for the platform.
func (s *Scoped) Facets(ctx context.Context, req FacetsRequest) (Facets, error) {
	f, err := s.filter(req.Filter)
	if err != nil {
		return Facets{}, err
	}
	req.Filter = f
	if !s.scope.Platform() {
		if slices.Contains(req.Fields, "owner") {
			return Facets{}, bad("bad_filter", "unknown field %q", "owner")
		}
		if len(req.Fields) == 0 {
			req.Fields = slices.DeleteFunc(slices.Clone(FacetFields), func(n string) bool { return n == "owner" })
		}
	}
	return s.j.facets(ctx, req)
}

// Stats are the numbers of the window.
func (s *Scoped) Stats(ctx context.Context, f Filter) (Stats, error) {
	f, err := s.filter(f)
	if err != nil {
		return Stats{}, err
	}
	return s.j.stats(ctx, f)
}

// Histogram counts the runs of the window by column and group.
func (s *Scoped) Histogram(ctx context.Context, req HistogramRequest) (Histogram, error) {
	f, err := s.filter(req.Filter)
	if err != nil {
		return Histogram{}, err
	}
	req.Filter = f
	return s.j.histogram(ctx, req)
}

// Detail reads a run the scope sees.
func (s *Scoped) Detail(ctx context.Context, id string, since *time.Time) (Detail, error) {
	if err := s.visible(ctx, id); err != nil {
		return Detail{}, err
	}
	return s.j.detail(ctx, id, since)
}

// Body is the body of a step of a run the scope sees; the read goes to the audit.
func (s *Scoped) Body(ctx context.Context, actor audit.Actor, id string, seq int64) (Body, error) {
	if err := s.visible(ctx, id); err != nil {
		return Body{}, err
	}
	return s.j.body(ctx, actor, id, seq)
}

// Context is what a model call of a run the scope sees saw; the read goes to the audit.
func (s *Scoped) Context(ctx context.Context, actor audit.Actor, id string, seq int64) (CallContext, error) {
	if err := s.visible(ctx, id); err != nil {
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
