package run

import (
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

type roundPort struct{ driver.ScopedTools }

func (roundPort) AnswerNow() bool { return true }

// The guard over the tools of a step hides nothing the driver of the model asks them.
func TestOwnPortTellsToAnswerNow(t *testing.T) {
	for want, port := range map[bool]driver.ScopedTools{true: roundPort{}, false: noTools{}} {
		var p driver.ScopedTools = ownPort{ScopedTools: port}
		if n, ok := p.(driver.AnswerNow); !ok || n.AnswerNow() != want {
			t.Errorf("the port under it says %v", want)
		}
	}
}
