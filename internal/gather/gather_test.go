package gather_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/integration"
)

func source(max int) gather.Source {
	return gather.Source{ID: "logs", Function: "store.lines", Max: max, Total: "$.found",
		Items: gather.Items{Path: "$.lines[*]", Fields: map[string]integration.AnswerField{"id": {Path: "$.id"}, "who": {Path: "$.by.name"}}}}
}

// What an answer comes to: the fields named, how many there are and whether that is all.
func TestTake(t *testing.T) {
	const two = `{"found":%,"lines":[{"id":12345678901234567890,"by":{"name":"kim","mail":"k@example.com"},"text":"a"},{"id":2,"by":{"name":"lee"}}]}`
	found := func(n string) string { return strings.Replace(two, "%", n, 1) }
	wrapped, _ := json.Marshal(map[string]string{"result": found("2")})
	twice, _ := json.Marshal(string(wrapped))
	for name, tc := range map[string]struct {
		max          int
		answer, want string
		err          string
	}{
		"all":              {10, found("2"), `{"items":[{"id":12345678901234567890,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"total":2,"complete":true}`, ""},
		"a page of more":   {10, found("209"), `{"items":[{"id":12345678901234567890,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"total":209,"complete":false,"why":"page"}`, ""},
		"more than wanted": {1, found("2"), `{"items":[{"id":12345678901234567890,"who":"kim"}],"count":1,"total":2,"complete":false,"why":"limit"}`, ""},
		"nobody says":      {10, found("null"), `{"items":[{"id":12345678901234567890,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"complete":false,"why":"unknown_total"}`, ""},
		"a text of JSON":   {10, string(wrapped), `{"items":[{"id":12345678901234567890,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"total":2,"complete":true}`, ""},
		"twice":            {10, string(twice), `{"items":[{"id":12345678901234567890,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"total":2,"complete":true}`, ""},
		"nothing":          {10, `{"found":0,"lines":[]}`, `{"items":[],"count":0,"total":0,"complete":true}`, ""},
		"nothing, unsaid":  {10, `{"lines":[]}`, `{"items":[],"count":0,"complete":false,"why":"unknown_total"}`, ""},
		"none of many":     {10, `{"found":7,"lines":[]}`, "", "there are 7 and gives none"},
		// a wrong path is not an empty list: an agent that ends on nothing would be silent for ever
		"no such place": {10, `{"found":0,"rows":[]}`, "", "no list at $.lines[*]"},
		"not a list":    {10, `{"lines":{"id":1}}`, "", "no list at"},
		"by id":         {10, `{"found":2,"lines":{"b":{"id":2,"by":{"name":"lee"}},"a":{"id":1,"by":{"name":"kim"}}}}`, `{"items":[{"id":1,"who":"kim"},{"id":2,"who":"lee"}],"count":2,"total":2,"complete":true}`, ""},
		"by id, none":   {10, `{"found":0,"lines":{}}`, `{"items":[],"count":0,"total":0,"complete":true}`, ""},
		"one level up":  {10, `{"lines":{"page":{"rows":[]},"meta":{"next":3}}}`, "", "no list at"},
		"null":          {10, `{"lines":null}`, "", "no list at"},
		"not JSON":      {10, `"<html>"`, "", "not JSON"},
	} {
		got, err := source(tc.max).Take(json.RawMessage(tc.answer))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %+v %v", name, got, err)
			}
			continue
		}
		b, _ := json.Marshal(got)
		if err != nil || string(b) != tc.want {
			t.Errorf("%s: %v\n%s\nwant %s", name, err, b, tc.want)
		}
	}
}

func TestTakeWholeRecordsAndLongTexts(t *testing.T) {
	s := gather.Source{ID: "a", Function: "s.f", Max: 5, Items: gather.Items{Path: "$[*]"}}
	long, _ := json.Marshal([]any{map[string]any{"t": strings.Repeat("ж", 2001), "in": []any{strings.Repeat("x", 3000)}}})
	got, err := s.Take(long)
	if err != nil {
		t.Fatal(err)
	}
	rec := got.Items[0].(map[string]any)
	if v := rec["t"].(string); len([]rune(v)) != 2007 || !strings.HasSuffix(v, "…cut]") {
		t.Errorf("a long text: %d", len([]rune(v)))
	}
	if v := rec["in"].([]any)[0].(string); !strings.HasSuffix(v, "…cut]") {
		t.Error("a text inside a list is not cut")
	}
	// a field no record has is told of: the description may be wrong
	lost := source(5)
	lost.Items.Fields["gone"] = integration.AnswerField{Path: "$.nowhere"}
	if got, err := lost.Take(json.RawMessage(`{"found":1,"lines":[{"id":1,"by":{"name":"kim"}}]}`)); err != nil || strings.Join(got.Absent, ",") != "gone" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestInto(t *testing.T) {
	got := map[string]gather.Result{"logs": {Items: []any{map[string]any{"id": 1}}, Count: 1}}
	if b, err := gather.Into(json.RawMessage(`{"channel":"c"}`), got); err != nil || string(b) != `{"channel":"c","gathered":{"logs":{"items":[{"id":1}],"count":1,"complete":false}}}` {
		t.Errorf("%s %v", b, err)
	}
	if b, err := gather.Into(nil, got); err != nil || !strings.HasPrefix(string(b), `{"gathered"`) {
		t.Errorf("no input: %s %v", b, err)
	}
	big := map[string]gather.Result{"logs": {Items: []any{strings.Repeat("x", gather.MaxBytes)}}}
	if _, err := gather.Into(nil, big); err == nil || !strings.Contains(err.Error(), "at most 1024") {
		t.Errorf("too much: %v", err)
	}
}

func TestEmptyOutcome(t *testing.T) {
	end, none, some := &gather.Empty{Outcome: "quiet"}, gather.Result{}, gather.Result{Count: 1}
	for name, tc := range map[string]struct {
		a, b *gather.Empty
		x, y gather.Result
		want string
	}{
		"both empty":       {end, end, none, none, "quiet"},
		"one has some":     {end, end, none, some, ""},
		"one does not end": {end, nil, none, none, ""},
	} {
		got, ok := gather.EmptyOutcome([]gather.Source{{ID: "a", Empty: tc.a}, {ID: "b", Empty: tc.b}}, map[string]gather.Result{"a": tc.x, "b": tc.y})
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v", name, got, ok)
		}
	}
	if _, ok := gather.EmptyOutcome(nil, nil); ok {
		t.Error("a scenario that gathers nothing ends")
	}
}
