package bifrost_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

func TestRunAgainstFakeGateway(t *testing.T) {
	var got map[string]any
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"model":"m-real","choices":[{"message":{"content":"` + "```json\\n{\\\"verdict\\\":\\\"noise\\\"}\\n```" + `"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":2},"completion_tokens_details":{"reasoning_tokens":3}},
			"extra_fields":{"provider":"sail"}}`))
	}))
	defer srv.Close()

	m := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Classes: map[string]string{"fast": "alias-fast"},
		Params: map[string]map[string]any{"fast": {"max_tokens": 100}}})
	res, err := m.Run(tenant.Background(), driver.StepRequest{
		RunID: "r1", Agent: "a", Scenario: "s", ModelClass: "fast", Instructions: "do it",
		Params: map[string]any{"reasoning": "low", "max_output_tokens": 500, "response_format": "json"},
		Input:  json.RawMessage(`{"x":1}`), OutputSchema: json.RawMessage(`{"type":"object"}`),
		Feedback: []string{"missing verdict"}, Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		Now: time.Date(2026, 12, 28, 16, 0, 0, 0, time.FixedZone("", 3*3600)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"verdict":"noise"}` {
		t.Fatalf("output %s", res.Output)
	}
	u := res.Usage
	if u.InputTokens != 10 || u.OutputTokens != 5 || u.CachedTokens != 2 || u.ReasoningTokens != 3 ||
		u.Model != "m-real" || u.Provider != "sail" || u.FinishReason != "stop" {
		t.Fatalf("usage %+v", u)
	}
	if got["model"] != "alias-fast" || got["max_tokens"] != float64(500) || got["reasoning_effort"] != "low" {
		t.Fatalf("request %v", got)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 3 || !strings.Contains(msgs[2].(map[string]any)["content"].(string), "missing verdict") {
		t.Fatalf("feedback not sent: %v", msgs)
	}
	if text := msgs[1].(map[string]any)["content"].(string); text != "Now: Monday, 2026-12-28 16:00 +03:00\n\n{\"x\":1}" {
		t.Fatalf("the input: %q", text)
	}
	if hdr.Get("Authorization") != "Bearer k" || hdr.Get("x-bf-session-id") != "r1" ||
		hdr.Get("traceparent") != "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" {
		t.Fatalf("headers %v", hdr)
	}
}

func TestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"fast": "x"}})

	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "fast"}); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("err %v", err)
	}
	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "unknown"}); err == nil {
		t.Fatal("unknown class accepted")
	}
	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "fast", Tools: []string{"t"}}); !errors.Is(err, bifrost.ErrNoTools) {
		t.Fatalf("err %v", err)
	}
}

// The model asks for tools twice, gets results and errors back, then answers.
func TestToolLoop(t *testing.T) {
	var reqs []map[string]any
	answers := []string{
		`{"choices":[{"message":{"content":"","reasoning":"look it up","tool_calls":[{"id":"c1","type":"function","function":{"name":"jira__jira_search","arguments":"{\"jql\":\"x\"}"}},{"id":"c2","type":"function","function":{"name":"rm__rf","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
		`{"choices":[{"message":{"content":"","tool_calls":[{"id":"c3","type":"function","function":{"name":"jira__jira_get_issue","arguments":""}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":2}}`,
		`{"model":"m","choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":4}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		reqs = append(reqs, body)
		_, _ = w.Write([]byte(answers[len(reqs)-1]))
	}))
	defer srv.Close()
	tools := &stub.Tools{Results: map[string]string{"jira.jira_search": `{"issues":[]}`}, Errors: map[string]string{"jira.jira_get_issue": "not found"},
		Deny: map[string]error{"rm.rf": driver.ErrDenied}}
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	var seen []string
	declared := []string{"jira.jira_search", "jira.jira_get_issue"}
	res, err := m.Run(tenant.Background(), driver.StepRequest{Agent: "a", ModelClass: "c", Input: json.RawMessage(`{}`),
		Tools: declared, MaxSteps: 5, ToolPort: tools.For(driver.ToolScope{Agent: "a", Declared: declared}),
		Progress: func(ev driver.StepEvent) { seen = append(seen, event(t, ev)) }})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"ok":true}` || res.Usage.InputTokens != 60 || res.Usage.ToolCalls != 2 || res.Usage.ToolErrors != 2 {
		t.Fatalf("result %s %+v", res.Output, res.Usage)
	}
	if strings.Join(tools.Calls, ",") != "a/jira.jira_search,a/jira.jira_get_issue" || tools.Args[1] != "{}" {
		t.Fatalf("calls %v %v", tools.Calls, tools.Args)
	}
	msgs := reqs[1]["messages"].([]any)
	last := func(i int) string { return msgs[len(msgs)-i].(map[string]any)["content"].(string) }
	if last(2) != `{"issues":[]}` || !strings.Contains(last(1), "not available") {
		t.Fatalf("tool results %q %q", last(2), last(1))
	}
	if reqs[0]["tool_choice"] != "auto" || len(reqs[0]["tools"].([]any)) != 2 {
		t.Fatalf("tools not offered: %v", reqs[0])
	}
	// people watching the run hear each model call with what it alone consumed, the reasoning and each
	// tool call with its result; a call of a tool the step does not have never runs, people see it failed
	want := []string{
		"model-call-started|model-1|||||",
		"model-call-ended|model-1|||||in=10 out=2 cost_unknown finish=tool_calls",
		"reasoning|reasoning-1|||||look it up",
		`tool-called|c1|jira.jira_search|{"jql":"x"}|||`,
		`tool-answered|c1|jira.jira_search||{"issues":[]}||`,
		"tool-called|c2|rm.rf|{}|||",
		`tool-answered|c2|rm.rf|||tool "rm.rf" is not available in this step|`,
		"model-call-started|model-2|||||",
		"model-call-ended|model-2|||||in=20 out=2 cost_unknown finish=tool_calls",
		"tool-called|c3|jira.jira_get_issue|{}|||",
		"tool-answered|c3|jira.jira_get_issue|||not found|",
		"model-call-started|model-3|||||",
		"model-call-ended|model-3|||||in=30 out=4 cost_unknown model=m finish=stop",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("progress\n%s", strings.Join(seen, "\n"))
	}
}

// event is one progress event as a line; every event carries the time of the driver.
func event(t *testing.T, ev driver.StepEvent) string {
	t.Helper()
	if ev.At.IsZero() && ev.Kind != driver.ModelReasoned {
		t.Errorf("%s %s without time", ev.Kind, ev.ID)
	}
	text := ev.Text
	if ev.Kind == driver.ModelCallEnded {
		u := ev.Call.Usage
		text = fmt.Sprintf("in=%d out=%d", u.InputTokens, u.OutputTokens)
		if u.Cost != 0 {
			text += fmt.Sprintf(" cost=%g", u.Cost)
		}
		if u.CostUnknown {
			text += " cost_unknown"
		}
		if u.Model != "" {
			text += " model=" + u.Model
		}
		if u.FinishReason != "" {
			text += " finish=" + u.FinishReason
		}
	}
	return strings.Join([]string{string(ev.Kind), ev.ID, ev.Tool, string(ev.Input), string(ev.Output), ev.Error, text}, "|")
}

// A failed call of the model still ends its pair; the usage of the attempt so far comes with the error.
func TestCallEventsOnError(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":1,"cost":0.25}}`))
			return
		}
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	var seen []string
	res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 3, ToolPort: port("t.f"),
		Progress: func(ev driver.StepEvent) { seen = append(seen, event(t, ev)) }})
	if err == nil {
		t.Fatal("no error")
	}
	if res.Usage.InputTokens != 7 || res.Usage.Cost != 0.25 || res.Usage.ToolCalls != 1 {
		t.Fatalf("usage of the attempt %+v", res.Usage)
	}
	if len(seen) != 6 || seen[4] != "model-call-started|model-2|||||" ||
		!strings.HasPrefix(seen[5], "model-call-ended|model-2||||") || strings.Count(seen[5], "|") != 6 ||
		strings.Split(seen[5], "|")[5] == "" || !strings.HasSuffix(seen[5], "|in=0 out=0") {
		t.Fatalf("progress\n%s", strings.Join(seen, "\n"))
	}
	if seen[1] != "model-call-ended|model-1|||||in=7 out=1 cost=0.25 finish=tool_calls" {
		t.Fatalf("priced call %q", seen[1])
	}
}

// The last step leaves the model no tools, so the loop always ends with an answer.
func TestToolLoopBudget(t *testing.T) {
	var choices []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		choices = append(choices, body["tool_choice"])
		if body["tool_choice"] == "none" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 3, ToolPort: port("t.f")})
	if err != nil || string(res.Output) != "{}" || res.Usage.ToolCalls != 2 {
		t.Fatalf("%s %+v %v", res.Output, res.Usage, err)
	}
	if len(choices) != 3 || choices[2] != "none" {
		t.Fatalf("tool_choice per step %v", choices)
	}
}

// roundPort says after its second call that the model goes round.
type roundPort struct {
	driver.ScopedTools
	calls *int
}

func (p roundPort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	*p.calls++
	return p.ScopedTools.Call(ctx, tool, args)
}

func (p roundPort) AnswerNow() bool { return *p.calls >= 2 }

// A port that says the model goes round gets no more calls: the next words of the model are the answer.
func TestAnswerNow(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if asked++; body["tool_choice"] == "none" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 8, ToolPort: roundPort{ScopedTools: port("t.f"), calls: new(int)}})
	if err != nil || string(res.Output) != "{}" || res.Usage.ToolCalls != 2 || asked != 3 {
		t.Fatalf("%s %+v %v, %d calls of the model", res.Output, res.Usage, err, asked)
	}
}

// The call budget is of the run: an attempt after a failed validation gets what earlier attempts left,
// and with nothing left the model answers without tools.
func TestToolBudgetSpentByEarlierAttempts(t *testing.T) {
	for _, tc := range []struct {
		spent, calls int
		choice       any
	}{{spent: 1, calls: 1, choice: "auto"}, {spent: 2, calls: 0, choice: "none"}, {spent: 5, calls: 0, choice: "none"}} {
		var choices []any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			choices = append(choices, body["tool_choice"])
			if body["tool_choice"] == "none" || len(choices) > 1 {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"t__f","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
		}))
		m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
		res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 3, ToolPort: port("t.f"),
			MaxToolCalls: 2, ToolCallsSpent: tc.spent})
		srv.Close()
		if err != nil || string(res.Output) != "{}" || res.Usage.ToolCalls != tc.calls || len(choices) == 0 || choices[0] != tc.choice {
			t.Fatalf("spent %d: %s %+v %v choices %v", tc.spent, res.Output, res.Usage, err, choices)
		}
	}
}

// max_steps is of the run too: an attempt after earlier ones that spent the steps makes one call
// without tools, to answer; every call counts.
func TestStepBudgetSpentByEarlierAttempts(t *testing.T) {
	for _, tc := range []struct {
		spent, calls int
		choice       any
	}{{spent: 1, calls: 2, choice: "auto"}, {spent: 2, calls: 1, choice: "none"}, {spent: 7, calls: 1, choice: "none"}} {
		var choices []any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			choices = append(choices, body["tool_choice"])
			if body["tool_choice"] == "none" {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
		}))
		m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
		res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 3, ToolPort: port("t.f"),
			ModelCallsSpent: tc.spent})
		srv.Close()
		if err != nil || string(res.Output) != "{}" || res.Usage.ModelCalls != tc.calls || choices[0] != tc.choice {
			t.Fatalf("spent %d: %s %+v %v choices %v", tc.spent, res.Output, res.Usage, err, choices)
		}
	}
}

// A call over the budget is refused: a pair of events with the error, the count of calls stays.
func TestToolRefusedOverBudget(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"t__f","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	var seen []string
	res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, MaxSteps: 3, ToolPort: port("t.f"), MaxToolCalls: 1,
		Progress: func(ev driver.StepEvent) {
			if ev.Kind == driver.ToolCalled || ev.Kind == driver.ToolAnswered {
				seen = append(seen, event(t, ev))
			}
		}})
	if err != nil || res.Usage.ToolCalls != 1 || res.Usage.ToolErrors != 1 {
		t.Fatalf("budget %+v %v", res.Usage, err)
	}
	want := []string{
		"tool-called|a|t.f|{}|||", `tool-answered|a|t.f||{"ref":"stub-1"}||`,
		"tool-called|b|t.f|{}|||", "tool-answered|b|t.f|||tool call budget of the run is spent, answer with what you have|",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("progress\n%s", strings.Join(seen, "\n"))
	}
}

// Live call to a real gateway: CHARTER_BIFROST_URL, CHARTER_BIFROST_KEY, CHARTER_BIFROST_MODEL.
func TestLive(t *testing.T) {
	url, key, model := os.Getenv("CHARTER_BIFROST_URL"), os.Getenv("CHARTER_BIFROST_KEY"), os.Getenv("CHARTER_BIFROST_MODEL")
	if url == "" || key == "" || model == "" {
		t.Skip("live gateway is not configured")
	}
	m := bifrost.New(bifrost.Config{URL: url, Key: key, Classes: map[string]string{"c": model},
		Params: map[string]map[string]any{"c": {"max_tokens": 2000}}})
	res, err := m.Run(tenant.Background(), driver.StepRequest{
		RunID: "charter-live-test", Agent: "charter-test", Scenario: "live", ModelClass: "c",
		Instructions: "Classify the ticket.",
		Input:        json.RawMessage(`{"ticket":{"subject":"Refund","body":"I was charged twice"}}`),
		OutputSchema: json.RawMessage(`{"type":"object","required":["category"],"properties":{"category":{"enum":["billing","bug","other"]}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Output, &out); err != nil || out["category"] == nil {
		t.Fatalf("output %s", res.Output)
	}
	if res.Usage.InputTokens == 0 || res.Usage.Model == "" {
		t.Fatalf("usage %+v", res.Usage)
	}
	t.Logf("category=%v model=%s provider=%s tokens=%d/%d", out["category"], res.Usage.Model, res.Usage.Provider,
		res.Usage.InputTokens, res.Usage.OutputTokens)
}

func TestCost(t *testing.T) {
	cases := []struct {
		name, usage string
		want        float64
	}{
		{"gateway number", `"cost":0.5`, 0.5},
		{"gateway object", `"cost":{"total_cost":0.25}`, 0.25},
		{"price by provider and model", ``, (800*0.30 + 200*0.006 + 500*1.20) / 1e6},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			extra := ""
			if c.usage != "" {
				extra = "," + c.usage
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"model":"deepseek-v4.1-flash","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":1000,"completion_tokens":500,"prompt_tokens_details":{"cached_tokens":200}` + extra + `},
					"extra_fields":{"provider":"opencode-zen"}}`))
			}))
			defer srv.Close()
			m := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Classes: map[string]string{"c": "a"},
				Prices: map[string]bifrost.Price{
					"opencode-zen/deepseek-v4.1-flash": {Input: 0.30, CachedInput: 0.006, Output: 1.20},
					"opencode-zen":                     {Input: 9, Output: 9},
				}})
			res, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			if d := res.Usage.Cost - c.want; d > 1e-12 || d < -1e-12 {
				t.Fatalf("cost %v want %v", res.Usage.Cost, c.want)
			}
		})
	}
}

// Live tool loop: the live gateway variables above plus CHARTER_TEST_MCP_URL and CHARTER_TEST_MCP_KEY.
func TestLiveTools(t *testing.T) {
	url, key, model := os.Getenv("CHARTER_BIFROST_URL"), os.Getenv("CHARTER_BIFROST_KEY"), os.Getenv("CHARTER_BIFROST_MODEL")
	murl, mkey := os.Getenv("CHARTER_TEST_MCP_URL"), os.Getenv("CHARTER_TEST_MCP_KEY")
	if url == "" || key == "" || model == "" || murl == "" || mkey == "" {
		t.Skip("live gateways are not configured")
	}
	tools, err := mcp.NewBackend(mcp.BackendConfig{URL: murl, Header: func(context.Context, string) (string, string, string, error) {
		return "Authorization", "Bearer " + mkey, murl, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tools.Close() }()
	m := bifrost.New(bifrost.Config{URL: url, Key: key, Classes: map[string]string{"c": model},
		Params: map[string]map[string]any{"c": {"max_tokens": 4000}}})
	res, err := m.Run(tenant.Background(), driver.StepRequest{
		RunID: "live-tools", Agent: "live", ModelClass: "c", Params: map[string]any{"reasoning": "none"},
		Instructions: "Answer from tool results only. Call the tool, then answer.",
		Input:        json.RawMessage(`{"question":"How many Grafana datasources have type prometheus? Name them."}`),
		OutputSchema: json.RawMessage(`{"type":"object","required":["count","names"],"properties":{"count":{"type":"integer"},"names":{"type":"array","items":{"type":"string"}}}}`),
		Tools:        []string{"grafana.list_datasources"}, MaxSteps: 4, ToolPort: livePort{tools},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("output %s usage %+v", res.Output, res.Usage)
	if res.Usage.ToolCalls == 0 {
		t.Fatal("model answered without calling the tool")
	}
}

func TestAttachments(t *testing.T) {
	var got map[string]any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"error":{"message":"image input is not supported"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	req := driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{"message":{"text":"what is wrong?"}}`),
		Attachments: []driver.Attachment{
			{ID: "f1", Name: "shot.png", MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}},
			{ID: "f2", Name: "app.log", MediaType: "text/plain", Text: "level=error boom"},
		}}
	if _, err := m.Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	user := got["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(user) != 4 || user[0].(map[string]any)["text"] != `{"message":{"text":"what is wrong?"}}` {
		t.Fatalf("content %v", user)
	}
	img := user[2].(map[string]any)
	if img["type"] != "image_url" || img["image_url"].(map[string]any)["url"] != "data:image/png;base64,iVBORw==" {
		t.Fatalf("image part %v", img)
	}
	if txt := user[3].(map[string]any)["text"].(string); !strings.Contains(txt, `name="app.log"`) || !strings.Contains(txt, "level=error boom") {
		t.Fatalf("text part %q", txt)
	}

	// without files the content stays a string
	req.Attachments = nil
	if _, err := m.Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["messages"].([]any)[1].(map[string]any)["content"].(string); !ok {
		t.Fatalf("content %v", got["messages"])
	}

	// a refusal of the request is final; a gateway error is not
	status = http.StatusBadRequest
	if _, err := m.Run(tenant.Background(), req); !errors.Is(err, driver.ErrRejected) || !strings.Contains(err.Error(), "image input") {
		t.Fatalf("400: %v", err)
	}
	status = http.StatusBadGateway
	if _, err := m.Run(tenant.Background(), req); err == nil || errors.Is(err, driver.ErrRejected) {
		t.Fatalf("502: %v", err)
	}
}

// A provider named by CHARTER_MODEL_URL gets the base address plus /chat/completions and no gateway
// headers; a gateway keeps /v1/chat/completions and x-bf-*.
func TestDirectProvider(t *testing.T) {
	for _, c := range []struct {
		name    string
		direct  bool
		path    string
		gateway bool
	}{
		{"direct", true, "/v1/chat/completions", false},
		{"gateway", false, "/v1/chat/completions", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var path, model string
			var hdr http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, hdr = r.URL.Path, r.Header
				var body map[string]any
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				model, _ = body["model"].(string)
				_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{}}`))
			}))
			defer srv.Close()
			url := srv.URL
			if c.direct {
				url += "/v1" // the base address of an OpenAI-compatible provider carries the version
			}
			m := bifrost.New(bifrost.Config{URL: url, Key: "k", Direct: c.direct, Default: "default-model",
				Classes: map[string]string{"fast": "fast-model"}})
			if _, err := m.Run(tenant.Background(), driver.StepRequest{RunID: "r1", Agent: "a", Scenario: "s",
				ModelClass: "balanced", Input: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			if path != c.path {
				t.Fatalf("path %q, want %q", path, c.path)
			}
			if model != "default-model" {
				t.Fatalf("a class without a model goes to the default one, got %q", model)
			}
			for _, h := range []string{"x-bf-session-id", "x-bf-lh-agent", "x-bf-lh-scenario"} {
				if (hdr.Get(h) != "") != c.gateway {
					t.Fatalf("header %s = %q, gateway %v", h, hdr.Get(h), c.gateway)
				}
			}
		})
	}
}

// A direct provider names no provider in its answer: the price is found by the model name, and a call
// without a price is marked unknown instead of costing 0.
func TestCostByModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"gpt-x","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
	}))
	defer srv.Close()
	priced := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Direct: true, Default: "gpt-x",
		Prices: map[string]bifrost.Price{"gpt-x": {Input: 1, Output: 2}}})
	res, err := priced.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if want := (1000*1.0 + 500*2.0) / 1e6; res.Usage.Cost != want || res.Usage.CostUnknown {
		t.Fatalf("usage %+v, want cost %v", res.Usage, want)
	}
	unpriced := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Direct: true, Default: "gpt-x"})
	res, err = unpriced.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Usage.CostUnknown || res.Usage.Cost != 0 {
		t.Fatalf("usage %+v, want cost unknown", res.Usage)
	}
}

// Without a tools port, or with a port that is off, a step with tools fails as not configured: the
// core does not repeat it.
func TestNoToolsIsNotConfigured(t *testing.T) {
	m := bifrost.New(bifrost.Config{URL: "http://127.0.0.1:1", Key: "k", Default: "m"})
	for _, port := range []driver.ScopedTools{nil, offPort{}} {
		_, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, Input: json.RawMessage(`{}`), ToolPort: port})
		var nc *driver.ErrNotConfigured
		if !errors.As(err, &nc) || nc.Port != "tools" || strings.Contains(err.Error(), "CHARTER_MCP") {
			t.Fatalf("err %v", err)
		}
	}
}

type offPort struct{}

func (offPort) List(context.Context) (driver.ToolList, error) {
	return driver.ToolList{}, &driver.ErrNotConfigured{Port: "tools", Missing: []string{"an integrations file"}}
}
func (offPort) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, &driver.ErrNotConfigured{Port: "tools"}
}

// port is a stub tools port that declares the tools.
func port(tools ...string) driver.ScopedTools {
	return (&stub.Tools{}).For(driver.ToolScope{Agent: "a", Declared: tools})
}

// Each call tells what it added to the conversation and what the model answered, in the neutral form
// of the port: the input with its files and the feedback first, then only the tool results.
func TestCallMessages(t *testing.T) {
	answers := []string{
		`{"choices":[{"message":{"content":"","reasoning":"look it up","tool_calls":[{"id":"c1","type":"function","function":{"name":"jira__jira_search","arguments":"{\"jql\":\"x\"}"}},{"id":"c2","type":"function","function":{"name":"rm__rf","arguments":""}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
		`{"choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":4}}`,
	}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		n++
		_, _ = w.Write([]byte(answers[n-1]))
	}))
	defer srv.Close()
	tools := &stub.Tools{Results: map[string]string{"jira.jira_search": `{"issues":[]}`}, Deny: map[string]error{"rm.rf": driver.ErrDenied}}
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	var seen []string
	_, err := m.Run(tenant.Background(), driver.StepRequest{Agent: "a", ModelClass: "c", Input: json.RawMessage(`{"q":1}`),
		Instructions: "secret rules", Feedback: []string{"missing field"}, Tools: []string{"jira.jira_search"}, MaxSteps: 5,
		ToolPort:    tools.For(driver.ToolScope{Agent: "a", Declared: []string{"jira.jira_search"}}),
		Attachments: []driver.Attachment{{ID: "f1", Name: "shot.png", MediaType: "image/png", Data: []byte{1}}},
		Progress: func(ev driver.StepEvent) {
			if ev.Call == nil {
				return
			}
			b, _ := json.Marshal(struct {
				M []driver.CallMessage `json:"m,omitempty"`
				R *driver.CallMessage  `json:"r,omitempty"`
			}{ev.Call.Messages, ev.Call.Response})
			seen = append(seen, string(ev.Kind)+" "+string(b))
		}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`model-call-started {"m":[{"role":"user","source":"input","text":"{\"q\":1}","files":[{"id":"f1","name":"shot.png","media_type":"image/png"}]},` +
			`{"role":"user","source":"feedback","text":"The previous answer failed validation:\n- missing field\nReturn the corrected JSON only."}]}`,
		`model-call-ended {"r":{"role":"assistant","source":"model","reasoning":"look it up","tool_calls":[{"id":"c1","tool":"jira.jira_search","input":{"jql":"x"}},{"id":"c2","tool":"rm.rf","input":{}}]}}`,
		`model-call-started {"m":[{"role":"tool","source":"tool","text":"{\"issues\":[]}","tool_call_id":"c1"},` +
			`{"role":"tool","source":"tool","text":"error: tool \"rm.rf\" is not available in this step","tool_call_id":"c2"}]}`,
		`model-call-ended {"r":{"role":"assistant","source":"model","text":"{\"ok\":true}"}}`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls\n%s", strings.Join(seen, "\n"))
	}
	for _, s := range seen {
		if strings.Contains(s, "secret rules") {
			t.Fatalf("instructions in the call messages: %s", s)
		}
	}
}

// A failed call has no response.
func TestCallMessagesOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	var ended *driver.ModelCall
	_, _ = m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`),
		Progress: func(ev driver.StepEvent) {
			if ev.Kind == driver.ModelCallEnded {
				ended = ev.Call
			}
		}})
	if ended == nil || ended.Response != nil {
		t.Fatalf("ended %+v", ended)
	}
}

// livePort is the tools port of the live test over one MCP gateway that names functions "<ref>-<function>".
type livePort struct{ t *mcp.Backend }

func (p livePort) List(ctx context.Context) (driver.ToolList, error) {
	defs, err := p.t.List(ctx, "live")
	var out []driver.ToolDef
	for _, d := range defs {
		if d.Name == "grafana-list_datasources" {
			d.Name = "grafana.list_datasources"
			out = append(out, d)
		}
	}
	return driver.ToolList{Defs: out}, err
}

func (p livePort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	return p.t.Call(ctx, "live", strings.Replace(tool, ".", "-", 1), args)
}

type listPort struct {
	l    driver.ToolList
	fail error
}

func (p listPort) List(context.Context) (driver.ToolList, error) { return p.l, nil }
func (p listPort) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, p.fail
}

// The first user message names the tools the step cannot use and the calls earlier attempts made; two
// tools with one name for the model are both left out; an unknown outcome stops the loop.
func TestToolNotesAndStop(t *testing.T) {
	var first map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if first == nil {
			_ = json.Unmarshal(b, &first)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"jira__create_issue","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	}))
	defer srv.Close()
	schema := json.RawMessage(`{"type":"object"}`)
	p := listPort{l: driver.ToolList{
		Defs:        []driver.ToolDef{{Name: "jira.create_issue", InputSchema: schema}, {Name: "a.b__c", InputSchema: schema}, {Name: "a__b.c", InputSchema: schema}},
		Unavailable: []driver.ToolNote{{Tool: "grafana.search", Reason: "server unavailable"}}},
		fail: fmt.Errorf("lost: %w", driver.ErrOutcomeUnknown)}
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	_, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{"q":1}`), Tools: []string{"jira.*"}, MaxSteps: 5,
		ToolPort: p, AlreadyDone: []driver.DoneCall{{Tool: "jira.create_issue", Args: `{"s":"x"}`, Result: `{"key":"A-1"}`}}})
	if !errors.Is(err, driver.ErrOutcomeUnknown) {
		t.Fatalf("an unknown outcome stops the loop: %v", err)
	}
	user := first["messages"].([]any)[1].(map[string]any)["content"].(string)
	for _, want := range []string{"Unavailable tools in this step: grafana.search (server unavailable), a.b__c (name clash), a__b.c (name clash)",
		"Already done in this run (do not repeat):\n- jira.create_issue {\"s\":\"x\"} -> {\"key\":\"A-1\"}", `{"q":1}`} {
		if !strings.Contains(user, want) {
			t.Fatalf("first message %q lacks %q", user, want)
		}
	}
	if tools := first["tools"].([]any); len(tools) != 1 {
		t.Fatalf("clashing names are offered: %v", tools)
	}
}

// FR-008: what goes to the model is masked like the journal: a secret in the input or the instructions,
// raw or in base64, does not reach the gateway, and the request stays valid JSON.
func TestRequestMasked(t *testing.T) {
	const key = "canary-0123/4567+89ab=cdef&k"
	b64 := base64.StdEncoding.EncodeToString([]byte(key))
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Default: "m", Mask: secret.NewSet([]string{key}).String})
	in, _ := json.Marshal(map[string]string{"raw": key, "b64": b64})
	if _, err := m.Run(tenant.Background(), driver.StepRequest{RunID: "r1", ModelClass: "c", Instructions: "use " + key, Input: in}); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(body) || !strings.Contains(string(body), secret.Mask) {
		t.Fatalf("request %s", body)
	}
	for _, f := range []string{key, b64[:len(b64)-4], strings.ReplaceAll(key, "&", `&`)} {
		if strings.Contains(string(body), f) {
			t.Fatalf("the request carries %q: %s", f, body)
		}
	}
}

// A streamed answer may go silent for IdleTimeout, 120 seconds by default; nothing bounds the whole call
// but the step's context.
func TestIdleTimeoutDefault(t *testing.T) {
	if got := bifrost.New(bifrost.Config{}).IdleTimeout(); got != 120*time.Second {
		t.Fatalf("default %s", got)
	}
	if got := bifrost.New(bifrost.Config{IdleTimeout: 30 * time.Second}).IdleTimeout(); got != 30*time.Second {
		t.Fatalf("set %s", got)
	}
}

// A retry after a rejected answer carries that answer before the feedback: the model sees what to fix.
func TestRejectedAnswer(t *testing.T) {
	var got struct {
		Messages []map[string]any `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"{\"verdict\":\"blockers\"}"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Classes: map[string]string{"fast": "x"}})
	var rejected bool
	_, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "fast", Instructions: "do it",
		Input: json.RawMessage(`{"x":1}`), Feedback: []string{"verdict must be blockers: 1 critical"},
		Rejected: json.RawMessage(`{"verdict":"ok"}`),
		Progress: func(ev driver.StepEvent) {
			if ev.Call == nil {
				return
			}
			for _, msg := range ev.Call.Messages {
				rejected = rejected || (msg.Source == driver.SourceModel && msg.Text == `{"verdict":"ok"}`)
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 4 || got.Messages[2]["role"] != "assistant" || got.Messages[2]["content"] != `{"verdict":"ok"}` ||
		!strings.Contains(got.Messages[3]["content"].(string), "verdict must be blockers") {
		t.Fatalf("messages %v", got.Messages)
	}
	if !rejected {
		t.Fatal("the journal does not show the rejected answer")
	}
}

// A new attempt gets what earlier ones read: the function, its arguments and the answer.
func TestAlreadyRead(t *testing.T) {
	var got struct {
		Messages []map[string]any `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Key: "k", Classes: map[string]string{"fast": "x"}})
	_, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "fast", Input: json.RawMessage(`{}`),
		Sources: []driver.Source{{Tool: "wiki.get_page", Args: json.RawMessage(`{"id":"100"}`), Text: `{"body":"limit 100"}`, Cut: true},
			{Tool: "charter.read_link", Args: json.RawMessage(`{"urls":["https://a.example"]}`), Text: `{"items":[]}`, Bare: true}}})
	if err != nil {
		t.Fatal(err)
	}
	user := got.Messages[1]["content"].(string)
	if !strings.Contains(user, "Already read in this run") || !strings.Contains(user, `- wiki.get_page {"id":"100"} (cut) -> {"body":"limit 100"}`) {
		t.Fatalf("user message:\n%s", user)
	}
	// a text that is not kept is read again, not taken for an empty page
	_, bare, ok := strings.Cut(user, "Read earlier in this run")
	if !ok || !strings.Contains(bare, "call again") || !strings.Contains(bare, "charter.read_link") || strings.Contains(bare, "wiki.get_page") {
		t.Fatalf("user message:\n%s", user)
	}
}

// The JSON mode goes only with a call that must answer: with tools on offer some models would write
// the call as the JSON of the answer.
func TestJSONModeOnlyWithoutTools(t *testing.T) {
	var modes []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		modes = append(modes, body["response_format"])
		if body["tool_choice"] == "auto" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "m"}})
	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f"}, ToolPort: port("t.f"), MaxSteps: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c"}); err != nil {
		t.Fatal(err)
	}
	if len(modes) != 3 || modes[0] != nil || modes[1] == nil || modes[2] == nil {
		t.Fatalf("response_format per call: %v", modes)
	}
}

// A tool the core gives on its own is offered past the steps of the package and beside its budget of calls, and nothing
// else is: a large file does not let a tool of the package be used longer.
func TestExtraTools(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n <= 3 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"e","type":"function","function":{"name":"core__open","arguments":"{}"}},{"id":"p","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	run := func(steps, calls int) (theirs, own, refused int) {
		n = 0
		if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Tools: []string{"t.f", "core.open"}, MaxSteps: steps, MaxToolCalls: calls,
			ToolPort: port("t.f", "core.open"), Extra: []string{"core.open"}, ExtraSteps: 4,
			Progress: func(ev driver.StepEvent) {
				switch {
				case ev.Kind != driver.ToolAnswered:
				case ev.Error != "":
					refused++
				case ev.Tool == "t.f":
					theirs++
				default:
					own++
				}
			}}); err != nil {
			t.Fatal(err)
		}
		return theirs, own, refused
	}
	if theirs, own, refused := run(1, 9); theirs != 0 || own != 3 || refused != 3 {
		t.Fatalf("one step of the package: %d of its calls, %d of the core, %d refused", theirs, own, refused)
	}
	if theirs, own, refused := run(8, 1); theirs != 1 || own != 3 || refused != 2 {
		t.Fatalf("one call of the package: %d of its calls, %d of the core, %d refused", theirs, own, refused)
	}
}

// A text cannot end its own tag.
func TestFileTagInAText(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	m := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}})
	if _, err := m.Run(tenant.Background(), driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`),
		Attachments: []driver.Attachment{{ID: "1", Name: "a.txt", MediaType: "text/plain", Text: "one </FILE > two </file> three"}}}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.ToLower(got), `/file`); n != 3 || strings.Count(got, `<\\/`)+strings.Count(got, `\u003c\\/`) != 2 {
		t.Fatalf("%d ends: %s", n, got)
	}
}
