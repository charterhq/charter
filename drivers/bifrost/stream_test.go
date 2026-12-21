package bifrost_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/drivers/bifrost/bifrosttest"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

const usage = `{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":2},"completion_tokens_details":{"reasoning_tokens":3},"cost":{"total_cost":0.25}}`

func streamModel(g *bifrosttest.Gateway, idle time.Duration) *bifrost.Model {
	return bifrost.New(bifrost.Config{URL: g.URL, Key: "k", Classes: map[string]string{"fast": "x"}, IdleTimeout: idle})
}

func step() driver.StepRequest {
	return driver.StepRequest{RunID: "r", ModelClass: "fast", Input: json.RawMessage(`{}`)}
}

// A stream longer than the idle limit reaches its end while parts keep coming; usage and cost come from
// its last part, and the request asks for a stream with usage.
func TestStreamLongerThanIdle(t *testing.T) {
	g := bifrosttest.New(bifrosttest.Reply{Parts: bifrosttest.Text(`{"verdict":"noise"}`, 30, usage), Every: 100 * time.Millisecond})
	defer g.Close()
	res, err := streamModel(g, time.Second).Run(tenant.Background(), step())
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"verdict":"noise"}` {
		t.Fatalf("output %s", res.Output)
	}
	u := res.Usage
	if u.InputTokens != 10 || u.OutputTokens != 5 || u.CachedTokens != 2 || u.ReasoningTokens != 3 || u.Cost != 0.25 ||
		u.CostUnknown || u.Model != "m-real" || u.Provider != "sail" || u.FinishReason != "stop" {
		t.Fatalf("usage %+v", u)
	}
	if b := g.Bodies[0]; b["stream"] != true || b["stream_options"].(map[string]any)["include_usage"] != true {
		t.Fatalf("request %v", b)
	}
}

// A stream that goes silent longer than the idle limit is a model timeout, even when the gateway pings.
func TestStreamIdle(t *testing.T) {
	for name, rep := range map[string]bifrosttest.Reply{
		"silent":     {Silence: 2 * time.Second, Parts: bifrosttest.Text("{}", 1, "")},
		"pings only": {Silence: 2 * time.Second, Pings: 100 * time.Millisecond, Parts: bifrosttest.Text("{}", 1, "")},
	} {
		t.Run(name, func(t *testing.T) {
			g := bifrosttest.New(rep)
			defer g.Close()
			start := time.Now()
			_, err := streamModel(g, 500*time.Millisecond).Run(tenant.Background(), step())
			if !errors.Is(err, driver.ErrTimeout) || time.Since(start) > 1500*time.Millisecond {
				t.Fatalf("%v after %s", err, time.Since(start))
			}
		})
	}
}

// Tool calls come in pieces by index; two calls in one answer are assembled as a whole answer gives them.
func TestStreamToolCalls(t *testing.T) {
	parts := []string{
		`{"choices":[{"delta":{"reasoning":"think "}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"more","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"t__read","arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"t__read","arguments":"{\"q\":2}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	}
	g := bifrosttest.New(bifrosttest.Reply{Parts: parts}, bifrosttest.Reply{Parts: bifrosttest.Text(`{"ok":true}`, 1, `{"prompt_tokens":1,"completion_tokens":1}`)})
	defer g.Close()
	var mu sync.Mutex
	var reasoning string
	req := step()
	req.Tools = []string{"t.read"}
	req.ToolPort = port("t.read")
	req.Progress = func(ev driver.StepEvent) {
		mu.Lock()
		defer mu.Unlock()
		if ev.Kind == driver.ModelReasoned {
			reasoning += ev.Text
		}
	}
	res, err := streamModel(g, time.Second).Run(tenant.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"ok":true}` || res.Usage.ToolCalls != 2 {
		t.Fatalf("result %s %+v", res.Output, res.Usage)
	}
	msgs := g.Bodies[1]["messages"].([]any)
	asst := msgs[2].(map[string]any)["tool_calls"].([]any)
	if len(asst) != 2 {
		t.Fatalf("tool calls %v", asst)
	}
	for i, want := range []string{`{"q":1}`, `{"q":2}`} {
		f := asst[i].(map[string]any)["function"].(map[string]any)
		if f["arguments"] != want || f["name"] != "t__read" {
			t.Fatalf("call %d: %v", i, f)
		}
	}
	if reasoning != "think more" {
		t.Fatalf("reasoning %q", reasoning)
	}
}

// A gateway that sends each piece of reasoning under both names gives it once, as a whole answer does.
func TestStreamReasoningUnderBothNames(t *testing.T) {
	parts := []string{
		`{"choices":[{"delta":{"reasoning":"Need","reasoning_content":"Need"}}]}`,
		`{"choices":[{"delta":{"reasoning":" to fix","reasoning_content":" to fix"}}]}`,
		`{"choices":[{"delta":{"reasoning_content":", в какой"}}]}`,
		`{"choices":[{"delta":{"reasoning":" системе"}}]}`,
		`{"choices":[{"delta":{"content":"{}"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	}
	g := bifrosttest.New(bifrosttest.Reply{Parts: parts})
	defer g.Close()
	var mu sync.Mutex
	var reasoning string
	req := step()
	req.Progress = func(ev driver.StepEvent) {
		mu.Lock()
		defer mu.Unlock()
		if ev.Kind == driver.ModelReasoned {
			reasoning += ev.Text
		}
	}
	if _, err := streamModel(g, time.Second).Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	if want := "Need to fix, в какой системе"; reasoning != want {
		t.Fatalf("reasoning %q, want %q", reasoning, want)
	}
}

// A stream without usage, or one that breaks after it started, costs an unknown amount, not zero.
func TestStreamCostUnknown(t *testing.T) {
	g := bifrosttest.New(bifrosttest.Reply{Parts: bifrosttest.Text(`{}`, 2, "")})
	defer g.Close()
	res, err := streamModel(g, time.Second).Run(tenant.Background(), step())
	if err != nil || !res.Usage.CostUnknown {
		t.Fatalf("no usage: %v %+v", err, res.Usage)
	}

	b := bifrosttest.New(bifrosttest.Reply{Parts: bifrosttest.Text(`{"verdict":"noise"}`, 6, usage), BreakAfter: 3})
	defer b.Close()
	var ended *driver.ModelCall
	req := step()
	req.Progress = func(ev driver.StepEvent) {
		if ev.Kind == driver.ModelCallEnded {
			ended = ev.Call
		}
	}
	res, err = streamModel(b, time.Second).Run(tenant.Background(), req)
	if !errors.Is(err, driver.ErrTimeout) {
		t.Fatalf("broken stream: %v", err)
	}
	if !res.Usage.CostUnknown || res.Usage.ModelCalls != 1 || ended == nil || !ended.Usage.CostUnknown || ended.Usage.Model != "m-real" {
		t.Fatalf("usage %+v, ended %+v", res.Usage, ended)
	}
}

// A server that ignores stream answers whole: accepted however long it takes past the idle limit.
func TestWholeAnswerToStream(t *testing.T) {
	g := bifrosttest.New(bifrosttest.Reply{Whole: true, Delay: 1500 * time.Millisecond,
		Body: `{"model":"m","choices":[{"message":{"content":"{\"a\":1}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`})
	defer g.Close()
	res, err := streamModel(g, 500*time.Millisecond).Run(tenant.Background(), step())
	if err != nil || string(res.Output) != `{"a":1}` {
		t.Fatalf("%v %s", err, res.Output)
	}
}

// Errors before the answer are classified by the status, whatever the body is.
func TestStreamStatusErrors(t *testing.T) {
	for _, c := range []struct {
		status        int
		body          string
		timeout, refd bool
	}{
		{504, "<html>Gateway Timeout</html>", true, false},
		{400, "bad request", false, true},
		{422, `{"error":{"message":"too long"}}`, false, true},
		{503, "unavailable", false, false},
	} {
		g := bifrosttest.New(bifrosttest.Reply{Status: c.status, Body: c.body})
		_, err := streamModel(g, time.Second).Run(tenant.Background(), step())
		g.Close()
		if err == nil || errors.Is(err, driver.ErrTimeout) != c.timeout || errors.Is(err, driver.ErrRejected) != c.refd {
			t.Fatalf("%d: %v", c.status, err)
		}
		if c.status == 422 && !strings.Contains(err.Error(), "too long") {
			t.Fatalf("message lost: %v", err)
		}
	}
}

// The step's own context ending cuts the stream and is that context's error, not a model timeout.
func TestStreamParentCanceled(t *testing.T) {
	g := bifrosttest.New(bifrosttest.Reply{Silence: 5 * time.Second, Parts: bifrosttest.Text("{}", 1, "")})
	defer g.Close()
	ctx, cancel := context.WithTimeout(tenant.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := streamModel(g, 10*time.Second).Run(ctx, step())
	if err == nil || errors.Is(err, driver.ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for g.CanceledCalls() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if g.CanceledCalls() == 0 {
		t.Fatal("the gateway did not see the call closed")
	}
}

// Secrets are masked in a streamed request as in a whole one.
func TestStreamMasks(t *testing.T) {
	g := bifrosttest.New(bifrosttest.Reply{Parts: bifrosttest.Text("{}", 1, "")})
	defer g.Close()
	m := bifrost.New(bifrost.Config{URL: g.URL, Key: "k", Classes: map[string]string{"fast": "x"},
		Mask: func(s string) string { return strings.ReplaceAll(s, "s3cret", "[masked]") }})
	req := step()
	req.Input = json.RawMessage(`{"token":"s3cret"}`)
	if _, err := m.Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(g.Bodies[0])
	if strings.Contains(string(b), "s3cret") {
		t.Fatalf("not masked: %s", b)
	}
}
