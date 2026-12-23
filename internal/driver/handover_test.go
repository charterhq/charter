package driver

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFinish(t *testing.T) {
	step := func() (context.Context, context.CancelCauseFunc) {
		return context.WithCancelCause(context.Background())
	}

	ctx, cut := step()
	fin, done := Finish(ctx, 0)
	cut(ErrHandover)
	time.Sleep(20 * time.Millisecond)
	if !HandingOver(ctx) || fin.Err() != nil {
		t.Fatalf("a handover cut what has to finish: %v", fin.Err())
	}
	done()
	if fin.Err() == nil {
		t.Fatal("not released")
	}

	ctx, cut = step()
	fin, done = Finish(ctx, 30*time.Millisecond)
	defer done()
	cut(ErrHandover)
	select {
	case <-fin.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the grace has no end")
	}

	ctx, cut = step()
	fin, done = Finish(ctx, 0)
	defer done()
	stop := errors.New("stopped by people")
	cut(stop)
	select {
	case <-fin.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a stop does not reach it")
	}
	if !errors.Is(context.Cause(fin), stop) {
		t.Fatalf("cause %v", context.Cause(fin))
	}

	late, end := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer end()
	fin, done = Finish(late, 0)
	defer done()
	<-fin.Done()
	if !errors.Is(fin.Err(), context.DeadlineExceeded) {
		t.Fatalf("the deadline of the step: %v", fin.Err())
	}
}
