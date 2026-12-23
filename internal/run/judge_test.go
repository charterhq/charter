package run

import (
	"strings"
	"testing"
)

// The judge writes its answer in the order it is shown: a verdict before the reason contradicts it at times.
func TestJudgeReasonsBeforeVerdict(t *testing.T) {
	for name, text := range map[string]string{"instructions": judgeInstructions, "schema": string(judgeSchema)} {
		for rest := text; ; {
			reason, pass := strings.Index(rest, `"reason"`), strings.Index(rest, `"pass"`)
			if reason < 0 && pass < 0 {
				if rest == text {
					t.Errorf("%s: names neither the reason nor the verdict", name)
				}
				break
			}
			if reason < 0 || pass < reason {
				t.Errorf("%s: the verdict stands before the reason:\n%s", name, text)
				break
			}
			rest = rest[pass+len(`"pass"`):]
		}
	}
}
