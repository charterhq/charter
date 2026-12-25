package run

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

func TestLinksIn(t *testing.T) {
	const a = "https://wiki.example.com/x"
	for text, want := range map[string]string{
		"see " + a + ".":                         a,
		"(" + a + ")":                            a,
		"[rules](" + a + "), then":               a,
		"[" + a + "](" + a + "/y)":               a + "/y",
		"<" + a + ">":                            a,
		"**" + a + "**":                          a,
		"HTTPS://Wiki.Example.com/x/#top":        a,
		a + "/Page_(old)":                        a + "/Page_(old)",
		"a line\n" + a + "?id=1&v=2\nand a line": a + "?id=1&v=2",
	} {
		if got := linksIn(text); !slices.Contains(got, want) {
			t.Errorf("%q: %v", text, got)
		}
	}
	for _, text := range []string{"no address", "ftp://wiki.example.com/x", "https://", "wiki.example.com/x"} {
		if got := linksIn(text); len(got) != 0 {
			t.Errorf("%q: %v", text, got)
		}
	}
	if slices.Contains(linksIn("https://wiki.example.com/12"), "https://wiki.example.com/1") {
		t.Error("the beginning of an address is another address")
	}
}

// The texts never leave with an event, also when the call after them carries the answer.
func TestWithoutTexts(t *testing.T) {
	answer := `{"items":[{"url":"https://a.example/1","state":"read","text":"MARK"}]}`
	var got []driver.StepEvent
	see := withoutTexts(func(ev driver.StepEvent) { got = append(got, ev) })
	msgs := []driver.CallMessage{{Source: driver.SourceTool, ToolCallID: "c1", Text: answer}, {Source: driver.SourceTool, ToolCallID: "c2", Text: `{"text":"MINE"}`}}
	see(driver.StepEvent{Kind: driver.ToolCalled, ID: "c1", Tool: LinksTool})
	see(driver.StepEvent{Kind: driver.ToolCalled, ID: "c2", Tool: "wiki.get"})
	see(driver.StepEvent{Kind: driver.ToolAnswered, ID: "c1", Tool: LinksTool, Output: json.RawMessage(answer)})
	see(driver.StepEvent{Kind: driver.ToolAnswered, ID: "c2", Tool: "wiki.get", Output: json.RawMessage(`{"text":"MINE"}`)})
	see(driver.StepEvent{Kind: driver.ModelCallStarted, ID: "m", Call: &driver.ModelCall{Messages: msgs}})
	b, _ := json.Marshal(got)
	if s := string(b); strings.Contains(s, "MARK") || strings.Count(s, "MINE") != 2 || !strings.Contains(s, "a.example/1") {
		t.Errorf("%s", s)
	}
	if !strings.Contains(msgs[0].Text, "MARK") {
		t.Error("the messages of the model are changed")
	}
}

func TestFixedLinks(t *testing.T) {
	p := newLinkPort(noTools{}, fixedLinks([]EvalLink{{URL: "https://a.example/1/", State: LinkRead, Text: "rules"}, {URL: "https://a.example/2", State: LinkNotOpened, Reason: "gone"}}),
		driver.ToolScope{}, func(b json.RawMessage) json.RawMessage { return b })
	out, err := p.Call(context.Background(), LinksTool, json.RawMessage(`{"urls":["https://a.example/1","https://a.example/2","https://a.example/3"]}`))
	if s := string(out); err != nil || !strings.Contains(s, `"text":"rules"`) || !strings.Contains(s, `"reason":"gone"`) || !strings.Contains(s, LinkNotGiven) {
		t.Errorf("%s %v", s, err)
	}
	if p.AnswerNow() {
		t.Error("the first call ends the calls")
	}
	called := &calledPort{ScopedTools: p}
	again, err := called.Call(context.Background(), LinksTool, json.RawMessage(`{"urls":["https://a.example/1#x","https://a.example/2"]}`))
	if s := string(again); err != nil || strings.Contains(s, `"text"`) || !strings.Contains(s, `"state":"read"`) || !strings.Contains(s, `"reason":"gone"`) || !strings.Contains(s, "answer the person now") {
		t.Errorf("asked again: %s %v", s, err)
	}
	if !p.AnswerNow() || !called.AnswerNow() {
		t.Error("a model that goes round is offered the tools")
	}
	for _, bad := range []string{`{}`, `{"urls":["a","b"],"offset":3}`, `{"urls":["1","2","3","4","5","6","7","8","9","10","11"]}`} {
		if _, err := p.Call(context.Background(), LinksTool, json.RawMessage(bad)); err == nil {
			t.Errorf("%s is taken", bad)
		}
	}
}

// The texts of links are not kept with the run: an answer that has to be corrected reads them again, and the model
// is not told that it has them.
func TestLinksAgain(t *testing.T) {
	same := func(b json.RawMessage) json.RawMessage { return b }
	read := &memSink{left: 1000}
	p := newLinkPort(noTools{}, fixedLinks([]EvalLink{{URL: "https://a.example/1", State: LinkRead, Text: "rules"}, {URL: "https://a.example/2", State: LinkNotOpened}}),
		driver.ToolScope{Reads: read}, same)
	for _, u := range []string{"1", "2"} {
		if _, err := p.Call(context.Background(), LinksTool, json.RawMessage(`{"urls":["https://a.example/`+u+`"]}`)); err != nil {
			t.Fatal(err)
		}
	}
	src := readSources(read.rows())
	if len(src) != 2 || !src[0].Bare || src[1].Bare || strings.Contains(src[0].Text, "rules") {
		t.Fatalf("%+v", src)
	}
	p.attempt()
	out, err := p.Call(context.Background(), LinksTool, json.RawMessage(`{"urls":["https://a.example/1"]}`))
	if err != nil || !strings.Contains(string(out), `"text":"rules"`) || p.AnswerNow() {
		t.Errorf("%s %v", out, err)
	}
}
