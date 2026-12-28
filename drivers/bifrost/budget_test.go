package bifrost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// A run keeps to its tokens. A reading is offered while there is room for it and for the answer after it, then the
// model is told to answer; when even the answer does not fit, the model is not asked.
func TestTokenLimit(t *testing.T) {
	page := strings.Repeat("abcd", 40_000) // 40 000 tokens by the estimate
	for name, tc := range map[string]struct {
		limit, spent int
		calls        int    // of the model
		ended        string // "" – it was not asked for the answer
		over         string // the tool read last; "-" – not over
	}{
		"no limit":                        {0, 0, 5, driver.EndedSteps, "-"},
		"room for everything":             {1_000_000, 0, 5, driver.EndedSteps, "-"},
		"one page and no answer":          {40_000, 0, 1, "", "t.f"},
		"three pages and an answer":       {250_000, 0, 4, driver.EndedTokens, "-"},
		"earlier attempts count":          {250_000, 120_000, 3, driver.EndedTokens, "-"},
		"nothing is left":                 {40_000, 39_500, 0, "", ""},
		"an answer without a single page": {3_000, 1_500, 1, driver.EndedTokens, "-"},
	} {
		t.Run(name, func(t *testing.T) {
			asked, sent := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var in struct {
					Choice string `json:"tool_choice"`
				}
				_ = json.Unmarshal(b, &in)
				asked++
				sent = 100 + strings.Count(string(b), page)*40_000
				msg, end := `{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]}`, "tool_calls"
				if in.Choice == "none" {
					msg, end = `{"content":"{}"}`, "stop"
				}
				_, _ = fmt.Fprintf(w, `{"choices":[{"message":%s,"finish_reason":%q}],"usage":{"prompt_tokens":%d,"completion_tokens":20}}`, msg, end, sent)
			}))
			defer srv.Close()
			res, err := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}}).Run(tenant.Background(), driver.StepRequest{
				ModelClass: "c", Input: json.RawMessage(`{}`), Tools: []string{"t.f"}, ToolPort: pagePort{ScopedTools: port("t.f"), page: page},
				MaxSteps: 5, TokensMax: tc.limit, TokensSpent: tc.spent})
			var over *driver.ErrBudget
			if errors.As(err, &over) != (tc.over != "-") || err != nil && over == nil {
				t.Fatalf("over: %v", err)
			}
			if over != nil && (over.After != tc.over || over.Limit != tc.limit || over.Spent != tc.spent+res.Usage.InputTokens+res.Usage.OutputTokens || over.Spent+over.Needed <= over.Limit) {
				t.Errorf("over %+v, used %+v", over, res.Usage)
			}
			if asked != tc.calls || res.ToolsEnded != tc.ended {
				t.Errorf("%d calls, ended %q", asked, res.ToolsEnded)
			}
			// SC-002: past the limit by no more than the output of one call and the slip of the estimate
			if all := tc.spent + res.Usage.InputTokens + res.Usage.OutputTokens; tc.limit > 0 && all > tc.limit+20+tc.limit/10 {
				t.Errorf("%d tokens of %d", all, tc.limit)
			}
		})
	}
}

// A model that asks for five pages at once gets those that fit, and still has room to answer.
func TestTokenLimitOfARound(t *testing.T) {
	page, asked, refused := strings.Repeat("abcd", 25_000), 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if asked++; asked == 1 {
			var calls []string
			for i := range 5 {
				calls = append(calls, fmt.Sprintf(`{"id":"c%d","type":"function","function":{"name":"t__f","arguments":"{}"}}`, i))
			}
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"tool_calls":[%s]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`, strings.Join(calls, ","))
			return
		}
		refused = strings.Count(string(b), "leaves no room for it")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":20}}`, strings.Count(string(b), page)*25_000)
	}))
	defer srv.Close()
	res, err := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}}).Run(tenant.Background(), driver.StepRequest{
		ModelClass: "c", Input: json.RawMessage(`{}`), Tools: []string{"t.f"}, ToolPort: pagePort{ScopedTools: port("t.f"), page: page}, MaxSteps: 5, TokensMax: 90_000})
	if err != nil || res.ToolsEnded != driver.EndedTokens || res.Usage.ToolCalls != 3 || refused != 2 || res.Usage.InputTokens > 90_000 {
		t.Errorf("%+v, %d refused, %v", res, refused, err)
	}
}

type pagePort struct {
	driver.ScopedTools
	page string
}

// A provider that tells no usage does not make the run free of its limit.
func TestUsageEstimated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"text\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	res, err := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}}).Run(tenant.Background(), driver.StepRequest{
		ModelClass: "c", Instructions: strings.Repeat("word ", 400), Input: json.RawMessage(`{}`), TokensMax: 10_000})
	if u := res.Usage; err != nil || !u.Estimated || !u.CostUnknown || u.InputTokens < 450 || u.InputTokens > 550 || u.OutputTokens < 10 {
		t.Errorf("%+v, %v", res.Usage, err)
	}
}

func (p pagePort) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(p.page), nil
}
