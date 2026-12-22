package eventmap

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// spec reads a map the way a package writes it.
func spec(t *testing.T, y string) Spec {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(y), &v); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func compile(t *testing.T, y string) *Map {
	t.Helper()
	m, err := Compile(spec(t, y))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// a tracker: changes listed by field, the delivery in a header
const tracker = `
when:
  - all: [{path: $.kind, in: [ticket_created]}]
  - all:
      - {path: $.kind, in: [ticket_updated]}
      - {path: "$.changes[?@.field == 'status']", exists: true}
input:
  key: {path: $.ticket.key}
  status: {path: $.ticket.status.name}
  before: {path: "$.changes[?@.field == 'status'].from", optional: true}
  assignee: {path: $.ticket.assignee.name, optional: true}
object_key: [{path: $.ticket.key}]
delivery_id: [{header: X-Delivery-Id}]
`

// a code host: the key is made of two values, one a number
const codeHost = `
when:
  - all:
      - {path: $.action, not_in: [close, merge]}
      - {path: $.draft, in: [false]}
input:
  id: {path: $.request.id}
  labels: {path: "$.labels[*].title", list: true, optional: true}
object_key: [{path: $.project.path}, {path: $.request.number}]
delivery_id: [{header: idempotency-key}]
`

// a wiki: identifiers only, the delivery is made of the body
const wiki = `
input:
  page: {path: $.page.id}
object_key: [{path: $.page.id}]
delivery_id: [{path: $.event}, {path: $.page.id}, {path: $.timestamp}]
`

// a rule of a tracker that sends the whole ticket: no kind of event, no changes, no delivery ID. The
// time of the last change tells a repeat.
const wholeTicket = `
when: [{all: [{path: $.fields.project.key, in: [DEMO]}]}]
input:
  key: {path: $.key}
  status: {path: $.fields.status.name}
  components: {path: "$.fields.components[*].name", list: true, optional: true}
  labels: {path: "$.fields.labels[*]", list: true, optional: true}
object_key: [{path: $.key}]
delivery_id: [{path: $.key}, {path: $.fields.updated}]
`

func TestApply(t *testing.T) {
	for _, tc := range []struct {
		name, spec, body string
		header           map[string]string
		want             Event
		input            string
		missing          string // the field of a MissingError
	}{
		{name: "created", spec: tracker, header: map[string]string{"X-Delivery-Id": "d1"},
			body:  `{"kind":"ticket_created","ticket":{"key":"DEMO-1","status":{"name":"Open"},"assignee":null}}`,
			want:  Event{Wanted: true, ObjectKey: "DEMO-1", DeliveryID: "d1"},
			input: `{"key":"DEMO-1","status":"Open"}`},
		{name: "status changed", spec: tracker,
			body: `{"kind":"ticket_updated","changes":[{"field":"rank","from":"1"},{"field":"status","from":"Open","to":"Review"}],
				"ticket":{"key":"DEMO-1","status":{"name":"Review"},"assignee":{"name":"jane"}}}`,
			want:  Event{Wanted: true, ObjectKey: "DEMO-1"},
			input: `{"assignee":"jane","before":"Open","key":"DEMO-1","status":"Review"}`},
		{name: "another field changed", spec: tracker, body: `{"kind":"ticket_updated","changes":[{"field":"rank"}]}`},
		{name: "a field is gone", spec: tracker, body: `{"kind":"ticket_created","ticket":{"key":"DEMO-1","status":{"name":""}}}`, missing: "status"},
		{name: "numbers keep their digits", spec: codeHost, header: map[string]string{"Idempotency-Key": "k"},
			body:  `{"action":"open","draft":false,"project":{"path":"team/app"},"request":{"id":9007199254740993,"number":7},"labels":[{"title":"b"},{"title":"a"}]}`,
			want:  Event{Wanted: true, ObjectKey: "team/app/7", DeliveryID: "k"},
			input: `{"id":9007199254740993,"labels":["b","a"]}`},
		{name: "not wanted", spec: codeHost, body: `{"action":"merge","draft":false}`},
		{name: "no object", spec: codeHost, body: `{"action":"open","draft":false,"request":{"id":1}}`, missing: "object_key"},
		{name: "delivery of the body", spec: wiki, body: `{"event":"page_updated","timestamp":1766400000123,"page":{"id":42}}`,
			want: Event{Wanted: true, ObjectKey: "42", DeliveryID: "page_updated/42/1766400000123"}, input: `{"page":42}`},
		{name: "a whole ticket", spec: wholeTicket,
			body: `{"id":1,"key":"DEMO-1","changelog":{"histories":null},"fields":{"updated":1766400000123,"assignee":null,"labels":[],
				"project":{"key":"DEMO"},"status":{"name":"Done","id":3},"components":[{"name":"docs"}]}}`,
			want: Event{Wanted: true, ObjectKey: "DEMO-1", DeliveryID: "DEMO-1/1766400000123"}, input: `{"components":["docs"],"key":"DEMO-1","status":"Done"}`},
		{name: "half a delivery is none", spec: wiki, body: `{"event":"page_updated","page":{"id":42}}`,
			want: Event{Wanted: true, ObjectKey: "42"}, input: `{"page":42}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.header {
				h.Set(k, v)
			}
			got, err := compile(t, tc.spec).Apply([]byte(tc.body), h)
			var missing *MissingError
			if errors.As(err, &missing) != (tc.missing != "") || err != nil && missing == nil {
				t.Fatalf("err: %v", err)
			}
			if missing != nil && missing.Field != tc.missing {
				t.Fatalf("missing %s, want %s", missing.Field, tc.missing)
			}
			if string(got.Input) != tc.input {
				t.Errorf("input %s, want %s", got.Input, tc.input)
			}
			got.Input = nil
			if got.Wanted != tc.want.Wanted || got.ObjectKey != tc.want.ObjectKey || got.DeliveryID != tc.want.DeliveryID {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestApplyRefuses(t *testing.T) {
	m := compile(t, `{input: {v: {path: "$.a[*]"}}}`)
	for _, body := range []string{``, `{`, `{} {}`, `{"a":1}x`} {
		if _, err := m.Apply([]byte(body), nil); !errors.Is(err, ErrNotJSON) {
			t.Errorf("%q: %v", body, err)
		}
	}
	var missing *MissingError
	if _, err := m.Apply([]byte(`{"a":["secret-1","secret-2"]}`), nil); !errors.As(err, &missing) || strings.Contains(err.Error(), "secret") {
		t.Errorf("several values: %v", err)
	}
	key := compile(t, `{input: {v: {path: $.v}}, object_key: [{path: $.k}]}`)
	for _, k := range []string{`{}`, `[1]`, `"` + strings.Repeat("x", maxKey) + `"`} {
		if _, err := key.Apply([]byte(`{"v":0,"k":`+k+`}`), nil); !errors.As(err, &missing) {
			t.Errorf("key %.20s: %v", k, err)
		}
	}
	// zero and false are values
	if ev, err := key.Apply([]byte(`{"v":false,"k":0}`), nil); err != nil || ev.ObjectKey != "0" || string(ev.Input) != `{"v":false}` {
		t.Errorf("zero: %+v %v", ev, err)
	}
}

func TestConditions(t *testing.T) {
	for _, tc := range []struct {
		cond, body string
		want       bool
	}{
		{`{path: $.n, in: [5]}`, `{"n":5.0}`, true},
		{`{path: $.n, in: [5]}`, `{"n":"5"}`, false},
		{`{path: $.n, in: [9007199254740992]}`, `{"n":9007199254740993}`, false},
		{`{path: "$.l[*]", in: [b]}`, `{"l":["a","b"]}`, true},
		{`{path: "$.l[*]", not_in: [b]}`, `{"l":["a","b"]}`, false},
		{`{path: $.gone, not_in: [b]}`, `{}`, true},
		{`{path: $.gone, exists: false}`, `{"gone":null}`, true},
		{`{path: $.o, in: [x]}`, `{"o":{"x":1}}`, false},
		{`{path: "$['a.b,$?']", in: [x]}`, `{"a.b,$?":"x"}`, true},
	} {
		m := compile(t, `{when: [{all: [`+tc.cond+`]}], input: {all: {path: $}}}`)
		if ev, err := m.Apply([]byte(tc.body), nil); err != nil || ev.Wanted != tc.want {
			t.Errorf("%s on %s: %v %v", tc.cond, tc.body, ev.Wanted, err)
		}
	}
}

func TestCompileRefuses(t *testing.T) {
	for y, want := range map[string]string{
		`{}`:                                                      "input: takes 1 to",
		`{input: {a: {}}}`:                                        "input.a: path is required",
		`{input: {a: {path: a.b}}}`:                               "input.a: path a.b",
		`{input: {a: {path: $..b}}}`:                              ".. is not supported",
		`{input: {a: {path: "$[?@[?@.x]]"}}}`:                     "a filter inside a filter",
		`{input: {a: {path: "$.a[?@.x == $.y]"}}}`:                "$ inside a filter",
		`{input: {a: {path: "$[*,*][*,*]"}}}`:                     "a list of selectors",
		`{input: {a: {path: $.b}}, when: [{all: []}]}`:            "when[0]: all takes 1 to",
		`{input: {a: {path: $.b}}, when: [{all: [{path: $.a}]}]}`: "exactly one of in",
		`{input: {a: {path: $.b}}, when: [{all: [{path: $.a, in: [1], exists: true}]}]}`: "exactly one of in",
		`{input: {a: {path: $.b}}, when: [{all: [{path: $.a, in: []}]}]}`:                "takes 1 to",
		`{input: {a: {path: $.b}}, when: [{all: [{path: $.a, in: [[1]]}]}]}`:             "takes strings, numbers",
		`{input: {a: {path: $.b}}, object_key: [{}]}`:                                    "object_key[0]: exactly one of path",
		`{input: {a: {path: $.b}}, delivery_id: [{path: $.a, header: X-A}]}`:             "delivery_id[0]: exactly one of path",
	} {
		if _, err := Compile(spec(t, y)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", y, err, want)
		}
	}
}

// The largest body a webhook takes is mapped in time that does not explode on a hostile shape.
func TestApplyLargeBody(t *testing.T) {
	m := compile(t, tracker)
	body := []byte(`{"kind":"ticket_updated","changes":[` + strings.Repeat(`{"field":"x"},`, 70000) + `{"field":"status"}]}`)
	start := time.Now()
	if _, err := m.Apply(body, nil); err == nil {
		t.Fatal("the ticket is missing, no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	deep := []byte(strings.Repeat(`[`, 500000) + strings.Repeat(`]`, 500000))
	if _, err := m.Apply(deep, nil); !errors.Is(err, ErrNotJSON) {
		t.Errorf("deep: %v", err)
	}
}
