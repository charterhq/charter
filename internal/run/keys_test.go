package run

import (
	"strings"
	"testing"
)

// A key pasted into a conversation is hidden; addresses, ids, hashes and words stay.
func TestHideKeys(t *testing.T) {
	// made-up keys, written in parts so that secret scanners do not take them for real ones
	for _, key := range []string{
		"sk-" + "proj-4fJk29dLqP0xVbN7wQe",
		"ghp" + "_A1b2C3d4E5f6G7h8I9j0KlMnOp",
		"Zq8vT2mN5xR7kL3pW9yB4cH6",
		"glpat" + "-xY7zQ2wE9rT4uI1oP6aS",
	} {
		got, n := hideKeys("my key is " + key + ", use it")
		if n != 1 || strings.Contains(got, key) || !strings.Contains(got, HiddenKey) {
			t.Errorf("%s: %q", key, got)
		}
	}
	for _, text := range []string{
		"see https://crm.example.com/api/v2/deals?limit=3",
		"commit 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b",
		"object 3f2504e0-4f89-11d3-9a0c-0305e82c3301",
		"the path /api/v2/deals/AbCdEfGh1234567890xyz",
		"CamelCaseIdentifierWithoutDigits",
		"an ordinary sentence with words",
	} {
		if got, n := hideKeys(text); n != 0 || got != text {
			t.Errorf("%q → %q", text, got)
		}
	}
	if takesKeys(Package{Scenarios: map[string]Scenario{"chat": {Tools: []string{"script.x"}}}}) ||
		!takesKeys(Package{Scenarios: map[string]Scenario{"chat": {Tools: []string{"script.x", BuiltinTrial}}}}) {
		t.Fatal("takesKeys")
	}
}
