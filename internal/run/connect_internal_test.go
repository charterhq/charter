package run

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

// A model that asks for the same card in other words is told to answer and is offered no more tools; another
// system, other functions of the same one and a state that changed are new.
func TestConnectionAskedAgain(t *testing.T) {
	state := "no_access"
	ask := func(_ context.Context, in connectAsk) (any, error) {
		if in.Kind == "" {
			return map[string]any{"connections": []string{state}}, nil
		}
		return map[string]any{"kind": in.Kind, "name": in.Name, "state": state}, nil
	}
	port := func() driver.ScopedTools {
		same := func(b json.RawMessage) json.RawMessage { return b }
		return newLinkPort(newConnectPort(noTools{}, ask, driver.ToolScope{}, same),
			fixedLinks([]EvalLink{{URL: "https://a.example/1", State: LinkRead, Text: "rules"}}), driver.ToolScope{}, same)
	}
	const first = `{"kind":"system","name":"tracker","note":"a","functions":[{"name":"get"},{"name":"assign","mode":"auto","when":"b"}]}`
	link := `{"urls":["https://a.example/1"]}`
	for name, c := range map[string]struct {
		calls []string
		again bool
	}{
		"once":                    {[]string{first}, false},
		"other words":             {[]string{first, `{"name":"tracker","kind":"system","functions":[{"when":"c","mode":"auto","name":"tracker.assign"},{"name":"get"}]}`}, true},
		"no functions":            {[]string{first, `{"kind":"system","name":"tracker"}`}, true},
		"another function":        {[]string{first, `{"kind":"system","name":"tracker","functions":[{"name":"close"}]}`}, false},
		"another mode":            {[]string{first, `{"kind":"system","name":"tracker","functions":[{"name":"get"},{"name":"assign","mode":"approval"}]}`}, false},
		"another system":          {[]string{first, `{"kind":"system","name":"wiki"}`}, false},
		"all of them once":        {[]string{first, `{}`}, false},
		"all of them twice":       {[]string{first, `{}`, `{}`}, true},
		"the state changed":       {[]string{first, "ok", first}, false},
		"new after a repeat":      {[]string{first, first, `{"kind":"system","name":"wiki"}`}, false},
		"a link after a repeat":   {[]string{first, first, link}, false},
		"a repeat after a link":   {[]string{link, first, first}, true},
		"a link again after card": {[]string{link, first, link}, true},
	} {
		state = "no_access"
		p := port()
		var out json.RawMessage
		for _, a := range c.calls {
			tool := ConnectTool
			switch a {
			case "ok":
				state = "ok"
				continue
			case link:
				tool = LinksTool
			}
			var err error
			if out, err = p.Call(context.Background(), tool, json.RawMessage(a)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if got := answerNow(p); got != c.again || strings.Contains(string(out), "answer the person now") != c.again {
			t.Errorf("%s: answer now %v, want %v: %s", name, got, c.again, out)
		}
		if c.again && !strings.Contains(string(out), "state") && !strings.Contains(string(out), "connections") {
			t.Errorf("%s: the state is not told: %s", name, out)
		}
	}

	called := &calledPort{ScopedTools: port()}
	for range 2 {
		if _, err := called.Call(context.Background(), ConnectTool, json.RawMessage(first)); err != nil {
			t.Fatal(err)
		}
	}
	if !called.AnswerNow() {
		t.Error("an evaluation lets the model go round")
	}
	if called.attempt(); called.AnswerNow() {
		t.Error("a corrected answer of an evaluation begins without the tools")
	}
}

// The keys of the owner are told to the model and are not kept in the conversation, which others read.
func TestKeysStayOutOfTheConversation(t *testing.T) {
	p, ok := stepPart(driver.StepEvent{Kind: driver.ToolAnswered, ID: "c", Tool: ConnectTool,
		Output: json.RawMessage(`{"kind":"system","name":"tracker","state":"no_access","keys":[{"name":"Service","acts_as":"anna","agents":[{"name":"secret-agent","changes":true}]}]}`)})
	if out := string(p.Output); !ok || !strings.Contains(out, `"state":"no_access"`) || strings.Contains(out, "keys") || strings.Contains(out, "anna") || strings.Contains(out, "secret-agent") {
		t.Errorf("the part: %s", out)
	}
}
