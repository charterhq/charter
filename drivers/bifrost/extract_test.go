package bifrost

import "testing"

func TestExtractJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`:                              `{"a":1}`,
		"```json\n{\"a\":1}\n```":              `{"a":1}`,
		"Here it is:\n```json\n{\"a\":1}\n```": `{"a":1}`,
		`Done. {"a":{"b":2}} That is all.`:     `{"a":{"b":2}}`,
		`{"a":1} or {"a":2}`:                   `"{\"a\":1} or {\"a\":2}"`,
		`I start with the issue`:               `"I start with the issue"`,
	} {
		if got := extractJSON(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}
