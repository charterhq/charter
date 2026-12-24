package run

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

const (
	// stopPoll is how often a core that finishes its work asks whether people stopped what it still does: its
	// queue no longer hears about that.
	stopPoll = 3 * time.Second
	// handoverGrace is what a short step has to end after the core gave its long ones away.
	handoverGrace = 30 * time.Second
)

// eventHandedOver is a step that went to another core: {"reason": "drain", "state": S} – the core was stopping and
// gave it back, {"reason": "lost", "state": S, "from": A, "to": B} – B found that A is gone,
// {"reason": "orphan", …} – the core itself found that the queue counts a step as its own and nobody does it.
const eventHandedOver = "run.handed_over"

// errStopped cuts a step whose run people stopped while the core finishes its work.
var errStopped = errors.New("the run was stopped")

// begun is the work an engine has started: how much, and how to give away what does not end in time.
type begun struct {
	jobs atomic.Int64
	// expired ends when what is still being done goes to another core
	expired context.Context
	expire  context.CancelFunc

	mu    sync.Mutex
	steps map[int64]begunStep // by the row of the stage
	ids   map[int64]bool      // the jobs of the queue being done
	alone map[int64]bool      // the jobs the queue counts as of this core that it does not do, as of the last look
}

type begunStep struct {
	run, org uuid.UUID
	cut      context.CancelCauseFunc
}

func newBegun() *begun {
	b := &begun{steps: map[int64]begunStep{}, ids: map[int64]bool{}}
	b.expired, b.expire = context.WithCancel(context.Background())
	return b
}

// jobWatch counts the jobs being done and cuts them when their time is over.
type jobWatch struct{ b *begun }

func (jobWatch) IsMiddleware() bool { return true }

func (w jobWatch) Work(ctx context.Context, job *rivertype.JobRow, next func(context.Context) error) error {
	w.b.jobs.Add(1)
	defer w.b.jobs.Add(-1)
	defer w.b.doing(job.ID)()
	ctx, cut := context.WithCancelCause(ctx)
	defer cut(nil)
	defer context.AfterFunc(w.b.expired, func() { cut(driver.ErrHandover) })()
	return next(ctx)
}

// track lets a step be cut by a stop while the core finishes its work; the func forgets it.
func (b *begun) track(r runRow, cut context.CancelCauseFunc) func() {
	b.mu.Lock()
	b.steps[r.StageSeq] = begunStep{run: r.ID, org: r.Org, cut: cut}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.steps, r.StageSeq)
		b.mu.Unlock()
	}
}

// doing remembers that a job is being done; the func forgets it.
func (b *begun) doing(id int64) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ids[id] = true
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.ids, id)
	}
}

// orphans are the jobs of held this core does not do, now and at the last look: one look may come between the fetch
// of a job and its start, or between its end and the word of it to the queue.
func (b *begun) orphans(held []int64) []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	alone, out := map[int64]bool{}, []int64{}
	for _, id := range held {
		if b.ids[id] {
			continue
		}
		if alone[id] = true; b.alone[id] {
			out = append(out, id)
		}
	}
	b.alone = alone
	return out
}

// cut ends the step of the stage seq with a cause.
func (b *begun) cut(seq int64, cause error) {
	b.mu.Lock()
	s, ok := b.steps[seq]
	b.mu.Unlock()
	if ok {
		s.cut(cause)
	}
}

// list is the steps being done, by the row of the stage.
func (b *begun) list() map[int64]begunStep {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.steps)
}

// Running is how many jobs the engine is doing now.
func (e *Engine) Running() int { return int(e.begun.jobs.Load()) }

// Drain takes no more jobs and waits for those begun. When soft ends, what is still being done is handed over to
// another core: a step goes back to the queue at once and costs the run no attempt. ctx bounds the whole.
func (e *Engine) Drain(ctx, soft context.Context) error {
	defer context.AfterFunc(soft, e.begun.expire)()
	watch, end := context.WithCancel(ctx)
	defer end()
	go e.watchStops(watch)
	err := e.client.Stop(ctx)
	e.queue.Close() // after the jobs: the queue writes there what became of them
	return err
}

// watchStops cuts what people stopped while the core drains.
func (e *Engine) watchStops(ctx context.Context) {
	t := time.NewTicker(stopPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := e.cutStoppedOrgs(ctx); err != nil && ctx.Err() == nil {
			e.log.Warn("stopping: the stopped organizations are not read", "err", err)
		}
		for seq, s := range e.begun.list() {
			var open bool
			err := e.pool.QueryRow(tenant.With(ctx, s.org), `SELECT EXISTS (SELECT 1 FROM run_steps WHERE run_id = $1 AND seq = $2 AND status = 'running')`,
				s.run, seq).Scan(&open)
			if err == nil && !open {
				s.cut(errStopped)
			}
		}
	}
}
