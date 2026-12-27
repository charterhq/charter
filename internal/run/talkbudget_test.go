package run

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHistoryBudget(t *testing.T) {
	e := &Engine{windows: map[string]int{"small": 9_000, "large": 1_000_000}}
	for class, want := range map[string]int{"small": 3_000, "large": historyMost, "other": historyUnknown} {
		if got := e.historyBudget(class); got != want {
			t.Errorf("%s: %d, want %d", class, got, want)
		}
	}
	e.windows["*"] = 30_000
	if got := e.historyBudget("other"); got != 10_000 {
		t.Errorf("the window of the other classes: %d", got)
	}
}

func fill(budget int, newestFirst ...string) ([]Turn, bool) {
	p := pastTurns{budget: budget}
	for _, s := range newestFirst {
		if !p.add(Turn{Role: "user", Text: s}) {
			break
		}
	}
	return p.take(), p.full
}

func TestPastTurns(t *testing.T) {
	word := strings.Repeat("word ", 40) // 50 tokens
	// everything fits: whole, the oldest first
	if h, full := fill(1000, word+"new", word+"old"); full || len(h) != 2 || h[0].Text != word+"old" || h[1].Text != word+"new" {
		t.Fatalf("a short talk: %v %+v", full, h)
	}
	// short messages end where the budget does
	many := make([]string, 100)
	for i := range many {
		many[i] = word
	}
	if h, full := fill(1000, many...); !full || len(h) != 11 {
		t.Fatalf("a long talk: %v, %d turns", full, len(h))
	}
	// a long message with room for it stays whole, though it takes most of the budget
	log := strings.Repeat("line 12;", 1500) // over 4000 tokens
	if h, full := fill(6000, word, log, word); full || len(h) != 3 || h[1].Text != log {
		t.Fatalf("a long message that fits: %v, %d turns", full, len(h))
	}
	// one that does not fit loses its middle, and what was before it stays
	huge := "BEGIN " + strings.Repeat("строка журнала 12; ", 60_000) + " END"
	h, full := fill(6000, word, huge, word+"before")
	if full || len(h) != 3 || h[0].Text != word+"before" {
		t.Fatalf("a huge message: %v, %d turns", full, len(h))
	}
	got, spent := h[1].Text, 0
	for _, x := range h {
		spent += turnTokens + tokensOf(x.Text)
	}
	if !strings.HasPrefix(got, "BEGIN ") || !strings.HasSuffix(got, " END") || !strings.Contains(got, "are left out here") || !utf8.ValidString(got) {
		t.Fatalf("the excerpt: %q ... %q", got[:60], got[len(got)-60:])
	}
	if spent > 6000 || spent < 5000 {
		t.Fatalf("the history takes %d tokens of 6000", spent)
	}
	// several huge ones share the budget
	if h, _ := fill(6000, huge, huge, huge, word); len(h) != 4 {
		t.Fatalf("three huge messages leave %d turns", len(h))
	}
	if h, full := fill(6000); full || h == nil || len(h) != 0 {
		t.Fatalf("no messages: %v %v", full, h)
	}
}

func TestExcerptCountsWhatIsLeftOut(t *testing.T) {
	s := strings.Repeat("я", 10_000)
	x := excerpt(s, 540)
	kept := strings.Count(x, "я")
	if kept < 1600 || kept > 1700 || !strings.Contains(x, "Charter: "+itoa(10_000-kept)+" characters") {
		t.Fatalf("kept %d: %s", kept, strings.ReplaceAll(x, "я", ""))
	}
	if x := excerpt(s, 100); strings.Contains(x, "я") || !strings.Contains(x, "10000 characters") {
		t.Fatalf("no room: %q", x)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestSchemaInput(t *testing.T) {
	in := json.RawMessage(`{"conversation":"c","message":{"text":"x"},"history":[],"earlier":{"missing":true}}`)
	if got := string(SchemaInput(json.RawMessage(`{"properties":{"message":{}},"additionalProperties":false}`), in)); strings.Contains(got, "earlier") || !strings.Contains(got, `"history":[]`) {
		t.Fatalf("a schema that does not know the field: %s", got)
	}
	if got := string(SchemaInput(json.RawMessage(`{"properties":{"earlier":{}}}`), in)); got != string(in) {
		t.Fatalf("a schema that names it: %s", got)
	}
	own := json.RawMessage(`{"earlier":"a field of the package"}`)
	if got := string(SchemaInput(json.RawMessage(`{}`), own)); got != string(own) {
		t.Fatalf("an input that is not a conversation: %s", got)
	}
}

func TestWithEarlier(t *testing.T) {
	for in, want := range map[string]bool{
		`{"conversation":"c","message":{},"earlier":{"missing":true}}`:  true,
		`{"conversation":"c","message":{},"earlier":{"missing":false}}`: false,
		`{"conversation":"c","message":{}}`:                             false,
		`{"earlier":{"missing":true}}`:                                  false,
	} {
		if got := withEarlier("do", json.RawMessage(in)) != "do"; got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}
