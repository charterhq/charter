package integration

import (
	"strings"
	"testing"
)

const canaried = trackly + `  deals:
    title: Deals
    effect: read
    input_schema: {type: object, additionalProperties: false, properties: {limit: {type: integer}}}
    request: {method: GET, path: /v2/deals, query: {limit: "{limit}"}}
  deal:
    title: A deal
    effect: read
    input_schema: {type: object, additionalProperties: false, required: [id], properties: {id: {type: string}}}
    request: {method: GET, path: "/v2/deals/{id}"}
canaries:
`

// A package says which reads the core tries a system with. They only read, their arguments fit, and a value nobody can
// write beforehand comes from another answer, one step.
func TestSystemCanaries(t *testing.T) {
	const list, one = "  - {function: deals, args: {limit: 3}, sample: true}\n", "  - {function: deal, from: {id: {function: deals, path: \"$.deals[0].id\"}}}\n"
	y, bad := ParseOwnSystem("trackly", []byte(canaried+one+list))
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	c := y.CanariesInOrder()
	if len(c) != 2 || c[0].Function != "deals" || y.Canaries[0].Function != "deal" {
		t.Fatalf("order: %+v", c)
	}
	if args, of := c[0].Arguments(nil); string(args) != `{"limit":3}` || of != "" {
		t.Errorf("%s %q", args, of)
	}
	answers := map[string]any{"deals": map[string]any{"deals": []any{map[string]any{"id": "D-7"}}}}
	if args, of := c[1].Arguments(answers); string(args) != `{"id":"D-7"}` || of != "" {
		t.Errorf("%s %q", args, of)
	}
	if args, of := c[1].Arguments(map[string]any{"deals": map[string]any{"deals": []any{}}}); args != nil || of != "deals" {
		t.Errorf("nothing to take: %s %q", args, of)
	}
	for body, want := range map[string]string{
		"  - {function: set_owner, args: {id: \"1\", owner: x}, sample: true}\n":                                   "a canary only reads",
		"  - {function: nothing, sample: true}\n":                                                                  "no function",
		"  - {function: deals}\n":                                                                                  "sample: true",
		"  - {function: deals, args: {limit: many}, sample: true}\n":                                               "canaries[0].args",
		"  - {function: deal, sample: true}\n":                                                                     "missing property 'id'",
		list + list:                                                                                                "there twice",
		list + "  - {function: deal, from: {id: {function: deal, path: \"$.id\"}}}\n":                              "no other canary",
		list + "  - {function: deal, from: {nr: {function: deals, path: \"$.id\"}}}\n":                             "no such argument",
		list + "  - {function: deal, from: {id: {function: deals, path: \"id[\"}}}\n":                              "from.id",
		list + "  - {function: deal, args: {id: \"1\"}, from: {id: {function: deals, path: \"$.deals[0].id\"}}}\n": "in args too",
		strings.Repeat(list, 6):                                                                                    "more than 5",
	} {
		if _, bad := ParseOwnSystem("trackly", []byte(canaried+body)); !strings.Contains(strings.Join(bad, "\n"), want) {
			t.Errorf("%s: %v, want %q", body, bad, want)
		}
	}
}
