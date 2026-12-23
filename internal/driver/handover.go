package driver

import (
	"context"
	"errors"
	"time"
)

// ErrHandover is why a step is cut when its core stops before the step ends: another core takes the step.
var ErrHandover = errors.New("the core stops, another one takes the step")

// HandingOver says whether the work of ctx was cut to be handed over.
func HandingOver(ctx context.Context) bool { return errors.Is(context.Cause(ctx), ErrHandover) }

// Finish is ctx for what must not be cut halfway when a step is handed over: a change of another system from its
// mark to its outcome, a message with the row that remembers it. Every other end of ctx – its deadline, a stop by
// people – ends it as well. After the handover it has grace left, 0 for no limit but its own.
func Finish(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	out, cut := context.WithCancelCause(context.WithoutCancel(ctx))
	done := func() {}
	if at, ok := ctx.Deadline(); ok {
		out, done = context.WithDeadline(out, at)
	}
	unhook := context.AfterFunc(ctx, func() {
		switch {
		case errors.Is(context.Cause(ctx), context.DeadlineExceeded): // out has the same deadline
		case !HandingOver(ctx):
			cut(context.Cause(ctx))
		case grace > 0:
			t := time.AfterFunc(grace, func() { cut(ErrHandover) })
			context.AfterFunc(out, func() { t.Stop() })
		}
	})
	return out, func() {
		unhook()
		done()
		cut(context.Canceled)
	}
}
