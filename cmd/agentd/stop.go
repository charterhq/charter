package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/charterhq/charter/internal/integration"
)

// signals are the requests to stop: the first one asks to finish, the second one not to wait any longer.
type signals struct {
	first, second context.Context
}

func watchSignals() (signals, func()) {
	first, one := context.WithCancel(context.Background())
	second, two := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	quit := make(chan struct{})
	go func() {
		for _, next := range []context.CancelFunc{one, two} {
			select {
			case <-ch:
				next()
			case <-quit:
				return
			}
		}
	}()
	return signals{first: first, second: second}, func() {
		signal.Stop(ch)
		close(quit)
		one()
		two()
	}
}

// finishMargin is what is left after the longest call to write its outcome and close what is open.
const finishMargin = time.Minute

// lastCall is how long a call that has left the core may still take after everything else was given away; script is
// the limit of a script, 0 where runners do not come: a script may be of another core.
func lastCall(snap *integration.Snapshot, script time.Duration) time.Duration {
	longest := max(script, integration.DefaultCallTimeout) // of a system a package describes
	for _, s := range snap.Servers {
		longest = max(longest, s.CallTimeout)
	}
	for _, s := range snap.Systems {
		longest = max(longest, s.CallTimeout)
	}
	for _, s := range snap.OrgSystems {
		longest = max(longest, s.CallTimeout)
	}
	return longest + finishMargin
}
