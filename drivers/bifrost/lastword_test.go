package bifrost_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// A model that has no tools any more is told so, once, with the reason, before it answers. One that never had any, or
// still has some, hears nothing.
func TestToldThatNoToolsAreLeft(t *testing.T) {
	const word = "No more tool calls in this run"
	two := func(r *driver.StepRequest) { r.Tools, r.ToolPort = []string{"t.f"}, port("t.f") }
	for name, tc := range map[string]struct {
		change func(*driver.StepRequest)
		calls  int // the model calls a tool so many times when it may
		ended  string
		why    string
		roles  string // of the last request
	}{
		"steps": {func(r *driver.StepRequest) { two(r); r.MaxSteps = 3 }, 9, driver.EndedSteps, "the limit of steps", "system user assistant tool assistant tool user"},
		"calls": {func(r *driver.StepRequest) { two(r); r.MaxSteps, r.MaxToolCalls = 8, 1 }, 9, driver.EndedCalls, "the limit of tool calls", "system user assistant tool user"},
		"goes round": {func(r *driver.StepRequest) {
			two(r)
			r.MaxSteps, r.ToolPort = 8, roundPort{ScopedTools: port("t.f"), calls: new(int)}
		}, 9, driver.EndedRound, "the same call was repeated", "system user assistant tool assistant tool user"},
		// the request to correct is of the user too: one message, for some models take no two in a row
		"correcting": {func(r *driver.StepRequest) {
			two(r)
			r.MaxSteps, r.ModelCallsSpent, r.Feedback, r.Rejected = 3, 3, []string{"no verdict"}, json.RawMessage(`{}`)
		}, 9, driver.EndedSteps, "the limit of steps", "system user assistant user"},
		"answers by itself": {func(r *driver.StepRequest) { two(r); r.MaxSteps = 3 }, 1, "", "", "system user assistant tool"},
		"no tools":          {func(r *driver.StepRequest) { r.MaxSteps = 1 }, 0, "", "", "system user"},
		"reads what people gave": {func(r *driver.StepRequest) {
			r.Tools, r.ToolPort, r.Extra, r.ExtraSteps, r.MaxSteps = []string{"t.f", "core.open"}, port("t.f", "core.open"), []string{"core.open"}, 4, 1
		}, 0, "", "", "system user"},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			var last struct {
				Messages []struct {
					Role    string `json:"role"`
					Content any    `json:"content"`
				} `json:"messages"`
				Choice string `json:"tool_choice"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				last.Messages = nil
				_ = json.Unmarshal(b, &last)
				if asked++; asked > tc.calls || last.Choice == "none" {
					_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"t__f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
			}))
			defer srv.Close()
			var core []string
			req := driver.StepRequest{ModelClass: "c", Input: json.RawMessage(`{}`), Progress: func(ev driver.StepEvent) {
				if ev.Kind == driver.ModelCallStarted {
					for _, m := range ev.Call.Messages {
						if m.Source == driver.SourceCore {
							core = append(core, m.Text)
						}
					}
				}
			}}
			tc.change(&req)
			res, err := bifrost.New(bifrost.Config{URL: srv.URL, Classes: map[string]string{"c": "x"}}).Run(tenant.Background(), req)
			if err != nil || res.ToolsEnded != tc.ended {
				t.Fatalf("ended %q: %v", res.ToolsEnded, err)
			}
			var roles []string
			told := 0
			for _, m := range last.Messages {
				roles = append(roles, m.Role)
				if s, _ := m.Content.(string); strings.Contains(s, word) {
					told++
				}
			}
			if strings.Join(roles, " ") != tc.roles {
				t.Errorf("the talk: %v", roles)
			}
			if tc.ended == "" {
				if told != 0 || len(core) != 0 {
					t.Errorf("told %d times, %q", told, core)
				}
				return
			}
			end, _ := last.Messages[len(last.Messages)-1].Content.(string)
			if told != 1 || !strings.Contains(end, word+": "+tc.why) || !slices.ContainsFunc(core, func(s string) bool { return strings.Contains(s, tc.why) }) || len(core) != 1 {
				t.Errorf("told %d times, last %q, in the journal %q", told, end, core)
			}
		})
	}
}
