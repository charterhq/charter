package tools

import (
	"encoding/json"
	"testing"
)

// One system writes an id as a number and takes it as text, or the other way round.
func TestTyped(t *testing.T) {
	input := json.RawMessage(`{"properties":{"s":{"type":"string"},"n":{"type":"integer"},"any":{},"maybe":{"anyOf":[{"type":"string"},{"type":"null"}]},"both":{"type":["string","integer"]}}}`)
	for _, c := range []struct {
		arg   string
		value any
		text  string
		want  string
	}{
		{"s", 412.0, "412", `"412"`}, {"n", 412.0, "412", `412`}, {"n", "412", "412", `412`}, {"n", "0412", "0412", `"0412"`}, {"n", "OPS-1", "OPS-1", `"OPS-1"`},
		{"any", 412.0, "412", `412`}, {"any", "412", "412", `"412"`}, {"maybe", 412.0, "412", `"412"`}, {"both", 412.0, "412", `412`}, {"nowhere", "x", "x", `"x"`},
	} {
		if got := string(typed(input, c.arg, c.value, c.text)); got != c.want {
			t.Errorf("%s of %v: %s, want %s", c.arg, c.value, got, c.want)
		}
	}
}
