package run

import (
	"encoding/json"
	"testing"
)

func TestOpenText(t *testing.T) {
	for in, want := range map[string]string{
		`"{\"key\":\"A-1\"}"`: `{"key":"A-1"}`,
		`" [1,2] "`:           `[1,2]`,
		`{"key":"A-1"}`:       `{"key":"A-1"}`,
		`"done"`:              `"done"`,
		`"{broken"`:           `"{broken"`,
		`"12"`:                `"12"`,
		`null`:                `null`,
	} {
		if got := string(openText(json.RawMessage(in))); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	if openText(nil) != nil {
		t.Error("no answer stays no answer")
	}
}
