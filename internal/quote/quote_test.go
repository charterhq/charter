package quote_test

import (
	"encoding/json"
	"testing"

	"github.com/charterhq/charter/internal/quote"
)

func call(tool string, args map[string]any, text string, cut bool) quote.Source {
	return quote.Source{Kind: "call", Tool: tool, Args: args, Text: text, Cut: cut}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"Ёлка «зеленая»!":            "елка зеленая",
		"a&nbsp;b &laquo;c&raquo;":   "a b c",
		"ответ <b>в течение</b> 2 с": "ответ в течение 2 с",
		"  ... ": "",
	} {
		if got := quote.Normalize(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestText(t *testing.T) {
	inner, _ := json.Marshal(map[string]any{"body": "Сервис отвечает\nв течение двух секунд"})
	page, _ := json.Marshal(map[string]any{"id": "42", "content": string(inner)})
	if got := quote.Normalize(quote.Text(string(page))); got != "42 сервис отвечает в течение двух секунд" &&
		got != "сервис отвечает в течение двух секунд 42" {
		t.Fatalf("nested JSON: %q", got)
	}
	// a cut answer: a JSON string with the start of the JSON and the cut mark
	cut, _ := json.Marshal(`{"content":"Лимит запросов – сто в минуту, после` + "\n[cut: 50 of 900 bytes]")
	if got := quote.Normalize(quote.Text(string(cut))); got != "content лимит запросов сто в минуту после" {
		t.Fatalf("cut answer: %q", got)
	}
}

func TestFind(t *testing.T) {
	sources := []quote.Source{
		{Kind: "input", Text: `{"issue":"DOC-1"}`},
		call("tracker.get_issue", map[string]any{"key": "DOC-1"}, `{"description":"Сервис <b>отвечает</b> в течение двух секунд."}`, false),
		call("wiki.get_page", map[string]any{"id": "100"}, `{"body":"Лимит &laquo;сто&raquo; запросов в минуту"}`, false),
		call("wiki.get_page", map[string]any{"id": "200"}, `{"body":"Общие правила платформы"}`, false),
		call("wiki.get_page", map[string]any{"id": "300"}, "\"{\\\"body\\\":\\\"Начало страницы\\n[cut: 20 of 900 bytes]\"", true),
	}
	object := quote.Filter{{Tool: "tracker.get_issue"}, {Tool: "wiki.get_page", Arg: "id", Values: []string{"100", "300"}}}
	for _, c := range []struct{ quote, want string }{
		{"отвечает в течение двух секунд", quote.Found},
		{"лимит «сто» запросов", quote.Found},
		{"общие правила платформы", quote.OtherSource},
		{"DOC-1", quote.OtherSource},
		{"ответ через минуту", quote.Unverifiable}, // page 300 is cut: the rest is unknown
		{"…", quote.Unverifiable},
	} {
		if got := quote.Find(c.quote, sources, object); got != c.want {
			t.Errorf("%q: %q, want %q", c.quote, got, c.want)
		}
	}
	whole := sources[:4]
	if got := quote.Find("ответ через минуту", whole, object); got != quote.NotFound {
		t.Errorf("not in whole sources: %q", got)
	}
	if got := quote.Find("общие правила платформы", whole, nil); got != quote.Found {
		t.Errorf("no filter allows every source: %q", got)
	}
}
