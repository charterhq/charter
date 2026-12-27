package integration

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func field(p string) AnswerField { return AnswerField{Path: p} }

// The fields of one record stay together. Empty is not absent: what the system stopped to give is named, a null, a
// value under a null and an empty list are not.
func TestRecords(t *testing.T) {
	deals := map[string]AnswerField{"deals": {Path: "$.items[*]", Fields: map[string]AnswerField{
		"id": field("$.id"), "amount": field("$.amount"), "owner": field("$.owner.name"), "tags": {Path: "$.tags[*]", List: true}}}}
	for _, tc := range []struct {
		name, doc, want   string
		fields            map[string]AnswerField
		absent, ambiguous []string
	}{
		{"a null and a missing name", `{"items":[{"id":1,"amount":null,"owner":null,"tags":[]},{"id":2,"amount":7,"owner":{"name":"Ann"}}]}`,
			`{"deals":[{"amount":null,"id":1,"owner":null,"tags":[]},{"amount":7,"id":2,"owner":"Ann"}]}`, deals, nil, nil},
		{"no record has it", `{"items":[{"id":1,"amount_cents":5,"owner":null,"tags":["a"]}]}`, `{"deals":[{"id":1,"owner":null,"tags":["a"]}]}`, deals, []string{"deals.amount"}, nil},
		{"no records", `{"items":[]}`, `{"deals":[]}`, deals, nil, nil},
		{"null for records", `{"items":null}`, `{"deals":[]}`, deals, nil, nil},
		{"the list has another name", `{"results":[{"id":1}]}`, `{"deals":[]}`, deals, []string{"deals"}, nil},
		{"not an object", `{"items":[null,"x",{"id":1,"amount":2,"owner":{"name":"A"},"tags":[]}]}`, `{"deals":[null,null,{"amount":2,"id":1,"owner":"A","tags":[]}]}`, deals, nil, nil},
		{"one object", `{"deal":{"id":3}}`, `{"deal":[{"id":3}]}`, map[string]AnswerField{"deal": {Path: "$.deal", Fields: map[string]AnswerField{"id": field("$.id")}}}, nil, nil},
		{"a list at the top", `[{"id":3},{"id":4}]`, `{"all":[{"id":3,"it":{"id":3}},{"id":4,"it":{"id":4}}]}`,
			map[string]AnswerField{"all": {Path: "$[*]", Fields: map[string]AnswerField{"id": field("$.id"), "it": field("$")}}}, nil, nil},
		{"several values", `{"a":[1,2],"r":[{"b":[1,2]}]}`, `{"r":[{}]}`,
			map[string]AnswerField{"a": field("$.a[*]"), "r": {Path: "$.r[*]", Fields: map[string]AnswerField{"b": field("$.b[*]")}}}, nil, []string{"a", "r.b"}},
		{"plain fields as before", `{"a":null,"p":{"x":null}}`, `{"l":[]}`, map[string]AnswerField{"a": field("$.a"), "y": field("$.p.x.y"), "z": field("$.z"), "l": {Path: "$.l[*]", List: true}},
			[]string{"l", "z"}, nil},
	} {
		var doc any
		if err := json.Unmarshal([]byte(tc.doc), &doc); err != nil {
			t.Fatal(err)
		}
		got, no, err := PickAnswer(tc.fields, doc)
		b, _ := json.Marshal(got)
		if err != nil || string(b) != tc.want || !reflect.DeepEqual(no, Notice{Absent: tc.absent, Ambiguous: tc.ambiguous}) {
			t.Errorf("%s: %s %+v %v, want %s", tc.name, b, no, err, tc.want)
		}
	}
	if _, _, err := PickAnswer(map[string]AnswerField{"deals": {Path: "$.items", Fields: map[string]AnswerField{"id": field("$.id")}}}, map[string]any{"items": []any{}}); !errors.Is(err, ErrRecords) {
		t.Errorf("a path to the list itself: %v", err)
	}
}

const listing = `
  deals:
    title: Deals
    effect: read
    input_schema: {type: object, properties: {stage: {type: string}}}
    request: {method: GET, path: /v2/deals, query: {limit: "50", action: list, stage: "{stage}"}}
    answer: `

func withAnswer(t *testing.T, answer string) (*System, string) {
	t.Helper()
	y, bad := ParseOwnSystem("trackly", []byte(strings.TrimRight(trackly, "\n")+listing+answer+"\n"))
	return y, strings.Join(bad, "\n")
}

func TestRecordsOfPackage(t *testing.T) {
	for answer, want := range map[string]string{
		`{deals: {path: "$.items[*]", fields: {}}}`:                                                               "name the fields",
		`{deals: {path: "$.items[*]", list: true, fields: {id: {path: "$.id"}}}}`:                                 "do not go together",
		`{deals: {path: "$.items[*]", fields: {in: {path: "$.in[*]", fields: {id: {path: "$.id"}}}}}}`:            "no records inside",
		`{deals: {path: "$.items[*]", fields: {id: {path: "id["}}}}`:                                              "answer.deals.fields.id",
		`{_charter: {path: "$.x"}}`:                                                                               "of the core",
		`{deals: {path: "$.items[*]", fields: {_charter: {path: "$.x"}}}}`:                                        "of the core",
		`{ids: {path: "$.items[*].id", list: true}, names: {path: "$.items[*].name", list: true}}`:                "",
		`{deals: {path: "$.items[*]", fields: {id: {path: "$.id"}, tags: {path: "$.tags[*].name", list: true}}}}`: "",
	} {
		if _, bad := withAnswer(t, answer); want == "" && bad != "" || !strings.Contains(bad, want) {
			t.Errorf("%s: %q, want %q", answer, bad, want)
		}
	}
	apart, _ := withAnswer(t, `{ids: {path: "$.items[*].id", list: true}, names: {path: "$.items[*].name", list: true}, tags: {path: "$.tags[*]", list: true}}`)
	if w := apart.AnswerWarnings(); len(w) != 1 || !strings.Contains(w[0], "ids, names are lists of the same records") {
		t.Errorf("lists that come apart: %v", w)
	}
	records, _ := withAnswer(t, `{total: {path: "$.total"}, deals: {path: "$.items[*]", fields: {id: {path: "$.id"}, name: {path: "$.name"}}}}`)
	f := records.Functions["deals"]
	if w := records.AnswerWarnings(); len(w) != 0 || strings.Join(f.AnswerNames(), " ") != "deals.id deals.name total" {
		t.Errorf("%v %v", w, f.AnswerNames())
	}
	if s := f.Request.Shown(); s != "GET /v2/deals?action=list&limit=50&stage={stage}" {
		t.Errorf("shown as %s", s)
	}
	if s := records.Functions["set_owner"].Request.Shown(); s != `PATCH /v2/deals/{id} {"owner":"{owner}"}` {
		t.Errorf("shown as %s", s)
	}
	// the first records ask for a new word, another field of them does not
	more, _ := withAnswer(t, `{deals: {path: "$.items[*]", fields: {id: {path: "$.id"}}}}`)
	a, _ := apart.Shown("deals", nil)
	b, _ := records.Shown("deals", nil)
	c, _ := more.Shown("deals", nil)
	if a == b || b != c {
		t.Errorf("digests %s %s %s", a, b, c)
	}
}

// What people agreed to at 0.39.0 is agreed to: the digests are of that release.
func TestDigestsStay(t *testing.T) {
	y, _ := ParseOwnSystem("trackly", []byte(trackly))
	raw, err := os.ReadFile("../../connectors/jira.yml")
	if err != nil {
		t.Fatal(err)
	}
	var c fileConnector
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	j := c.Functions["get_issue"]
	in, _ := json.Marshal(j.InputSchema)
	me, _ := y.Shown("me", nil)
	set, _ := y.Shown("set_owner", nil)
	for got, want := range map[string]string{
		me:  "sha256:d5edd86deb7e90449fd2c1685b33cf1463ebf7dccabce66c05d4ee2ff6489987",
		set: "sha256:c39d5d452b0b8000539eda39f64c902af842478c1ee7367519282c370c5a9a2b",
		functionDigest("get_issue", SystemFunction{Effect: j.Effect, Request: j.Request, Answer: j.Answer}, in): "sha256:4a8e3d762743983af6b89a0f2617dc6d7920833d33168015fca69d6da2923b07",
	} {
		if got != want {
			t.Errorf("%s, was %s", got, want)
		}
	}
}
