package mattermost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/signing"
)

type fakeApprovals struct {
	steps   []string
	seen    []string
	err     error
	waitID  string
	by, fp  string
	id      string
	approve bool
	calls   int
}

func (f *fakeApprovals) Resolve(_ context.Context, waitID string, by driver.Person, fp string, approve bool) error {
	f.calls++
	f.waitID, f.by, f.id, f.fp, f.approve = waitID, by.Login, by.ID, fp, approve
	return f.err
}

func (f *fakeApprovals) ResolveSteps(ctx context.Context, waitID string, by driver.Person, fp string, steps []string) error {
	f.steps = steps
	return f.Resolve(ctx, waitID, by, fp, true)
}

// Preview: tell goes only with status.
func (f *fakeApprovals) Preview(_ context.Context, _ string, steps []string) ([]driver.ApprovalStep, error) {
	f.seen = steps
	out := threeSteps()
	for i := range out[1:] {
		s := &out[i+1]
		if !slices.Contains(steps, s.ID) {
			s.State, s.Why = "declined", "left out by a person"
		} else if s.ID == "tell" && !slices.Contains(steps, "status") {
			s.State, s.Why = "declined", `left out with "Change the status"`
		}
	}
	return out, f.err
}

func threeSteps() []driver.ApprovalStep {
	return []driver.ApprovalStep{{ID: "note", Title: "Write a note", State: driver.StepDone},
		{ID: "label", Title: "Set the label", State: driver.StepWaiting, Args: json.RawMessage(`{"issue":"OPS-1","label":"a` + "`" + `b\n**Approve** all"}`)},
		{ID: "status", Title: "Change the status", State: driver.StepWaiting, Args: json.RawMessage(`{"to":31}`), Shown: map[string]string{"to": "In progress"}},
		{ID: "tell", Title: "Write to the channel", State: driver.StepWaiting, Args: json.RawMessage(`{"only":"mark-1","text":"see mark-1 \u00010\u0001"}`), Later: map[string]string{"mark-1": "[key: known after Set the label]"}}}
}

func press(t *testing.T, h http.Handler, path string, ctx map[string]string) (int, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"user_id": "u1", "user_name": "lead", "context": ctx})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b))))
	var out struct {
		Text string `json:"ephemeral_text"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Text
}

func TestButtonCallback(t *testing.T) {
	secret := []byte("s")
	c := New(Config{URL: "http://mm", Token: "t", Secret: secret, ApprovedText: "Подтвердил @%s"})
	signed := func(decision, signedAs string) map[string]string {
		return map[string]string{"wait_id": "w1", "fingerprint": "fp", "decision": decision, "sig": signing.Sign(secret, "w1", "fp", signedAs)}
	}

	a := &fakeApprovals{}
	if code, _ := press(t, c.Handler(a), "/actions/w1", signed("approve", "reject")); code != http.StatusForbidden || a.calls != 0 {
		t.Fatalf("forged decision: %d, calls %d", code, a.calls)
	}
	if code, _ := press(t, c.Handler(a), "/actions/w2", signed("approve", "approve")); code != http.StatusForbidden {
		t.Fatalf("other wait: %d", code)
	}
	code, text := press(t, c.Handler(a), "/actions/w1", signed("approve", "approve"))
	if code != http.StatusOK || text != "Подтвердил @lead" || !a.approve || a.by != "lead" || a.id != "u1" || a.fp != "fp" || a.waitID != "w1" {
		t.Fatalf("approve: %d %q %+v", code, text, a)
	}

	a = &fakeApprovals{err: driver.ErrWaitClosed}
	if _, text := press(t, c.Handler(a), "/actions/w1", signed("reject", "reject")); !strings.Contains(text, "already resolved") || a.approve {
		t.Fatalf("closed: %q", text)
	}
	a = &fakeApprovals{err: driver.ErrFingerprint}
	if _, text := press(t, c.Handler(a), "/actions/w1", signed("approve", "approve")); !strings.Contains(text, "Parameters changed") {
		t.Fatalf("changed: %q", text)
	}
	rec := httptest.NewRecorder()
	c.Handler(a).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/actions/w1", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET: %d", rec.Code)
	}
}

type drawn struct {
	Message string `json:"message"`
	Props   struct {
		Attachments []struct {
			Text    string `json:"text"`
			Actions []struct {
				ID, Name    string
				Integration struct {
					URL     string            `json:"url"`
					Context map[string]string `json:"context"`
				} `json:"integration"`
			} `json:"actions"`
		} `json:"attachments"`
	} `json:"props"`
}

func (d drawn) buttons() string {
	var out []string
	for _, a := range d.Props.Attachments[0].Actions {
		out = append(out, a.Name)
	}
	return strings.Join(out, " | ")
}

// A question about several changes in a chat: a press turns one off and on, the message is drawn anew by what the core
// says, and a yes names exactly what the message shows.
func TestStepButtons(t *testing.T) {
	var now drawn
	mm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&now)
			w.WriteHeader(http.StatusCreated)
		} else if r.URL.Path != "/api/v4/posts/p1" || r.Header.Get("Authorization") != "Bearer own" {
			t.Errorf("%s as %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"id":"p1","message":"the words of the agent"}`))
	}))
	defer mm.Close()
	c := New(Config{URL: mm.URL, Token: "common", Bots: map[string]string{"sorter": "own"}, Secret: []byte("s"), CallbackURL: "https://core.example"})
	if _, err := c.AskApproval(context.Background(), driver.ApprovalRequest{Message: driver.Message{Agent: "a", Text: "the words of the agent", Identities: map[string]string{DefaultSystem: "sorter"},
		Target: driver.Target{Channel: "ch"}}, WaitID: "w1", Fingerprint: "fp", Deadline: time.Now(), Steps: threeSteps(), Link: "https://core.example/ui/?run=1"}); err != nil {
		t.Fatal(err)
	}
	text := now.Props.Attachments[0].Text
	if now.buttons() != "✅ Set the label | ✅ Change the status | ✅ Write to the channel | Approve | Reject" || !strings.Contains(text, "✓ **Write a note**\n\n✅ **Set the label**\n") ||
		!strings.Contains(text, "> label: `a'b ⏎ **Approve** all`") || !strings.Contains(text, "> to: **In progress** `31`") || !strings.Contains(text, "> text: `see ` **(key: known after Set the label)** ` 0`") || !strings.Contains(text, "> only:  **(key: known after Set the label)** \n") {
		t.Fatalf("%s\n%s", now.buttons(), text)
	}
	a := &fakeApprovals{}
	do := func(button string, forge func(map[string]string)) (int, string) {
		t.Helper()
		for _, x := range now.Props.Attachments[0].Actions {
			if !strings.HasPrefix(x.Name, button) {
				continue
			}
			ctx := map[string]string{}
			for k, v := range x.Integration.Context {
				ctx[k] = v
			}
			if forge != nil {
				forge(ctx)
			}
			b, _ := json.Marshal(map[string]any{"user_name": "lead", "post_id": "p1", "context": ctx})
			rec := httptest.NewRecorder()
			c.Handler(a).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, strings.TrimPrefix(x.Integration.URL, "https://core.example/v1/drivers/mattermost"), strings.NewReader(string(b))))
			var out struct {
				Text   string `json:"ephemeral_text"`
				Update *drawn `json:"update"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			if out.Update != nil {
				now = *out.Update
			}
			return rec.Code, out.Text
		}
		t.Fatalf("no button %s in %s", button, now.buttons())
		return 0, ""
	}
	for k, v := range map[string]string{"steps": "label", "off": "label", "step": "tell", "decision": "reject", "bot": "other", "link": "https://evil.example", "fingerprint": "x"} {
		if code, _ := do("Approve", func(ctx map[string]string) { ctx[k] = v }); code != http.StatusForbidden || a.calls != 0 {
			t.Errorf("forged %s: %d", k, code)
		}
	}
	if code, _ := do("Approve", func(ctx map[string]string) { delete(ctx, "asked") }); code != http.StatusForbidden {
		t.Errorf("a press of the kind of before with a signature of this one: %d", code)
	}
	if code, _ := do("✅ Change", nil); code != 200 || now.Message != "the words of the agent" || !slices.Equal(a.seen, []string{"label", "tell"}) ||
		now.buttons() != "✅ Set the label | ⬜ Change the status | Approve 1/3 | Reject" || !strings.Contains(now.Props.Attachments[0].Text, `⬜ ~~Write to the channel~~ – left out with "Change the status"`) {
		t.Fatalf("off: %d %v %s\n%+v", code, a.seen, now.buttons(), now)
	}
	before := now
	if do("⬜ Change", nil); now.buttons() != "✅ Set the label | ✅ Change the status | ✅ Write to the channel | Approve | Reject" {
		t.Fatalf("on again: %s", now.buttons())
	}
	now = before
	if do("✅ Set", nil); now.buttons() != "⬜ Set the label | ⬜ Change the status | Reject" {
		t.Fatalf("nothing is left: %s", now.buttons())
	}
	now = before
	a.err = driver.ErrStepsChanged
	if _, said := do("Approve", nil); !strings.Contains(said, "Parameters changed") || now.buttons() != before.buttons() {
		t.Errorf("refused: %q %s", said, now.buttons())
	}
	a.err = nil
	if code, said := do("Approve", nil); code != 200 || !slices.Equal(a.steps, []string{"label"}) || a.by != "lead" || !strings.Contains(said, "Approved by @lead") ||
		len(now.Props.Attachments[0].Actions) != 0 || !strings.Contains(now.Props.Attachments[0].Text, "Approved by @lead") || !strings.Contains(now.Props.Attachments[0].Text, "✅ **Set the label**") {
		t.Errorf("yes: %d %q %v %+v", code, said, a.steps, now)
	}
}

// More changes than a chat has room for are asked about all at once, with a way to choose in the interface.
func TestManySteps(t *testing.T) {
	c := New(Config{Secret: []byte("s")})
	var steps []driver.ApprovalStep
	var ids []string
	for i := range maxToggles + 1 {
		id := string(rune('a' + i))
		ids = append(ids, id)
		steps = append(steps, driver.ApprovalStep{ID: id, Title: strings.Repeat("long ", 20), State: driver.StepWaiting, Args: json.RawMessage(`{"text":"` + strings.Repeat("x", 5000) + `"}`)})
	}
	at := c.attachment(question{wait: "w", link: "https://core.example/ui/", steps: steps}, ids)
	if n := len(at["actions"].([]map[string]any)); n != 2 || !strings.Contains(at["text"].(string), "https://core.example/ui/") || len(at["text"].(string)) > 10_000 {
		t.Errorf("%d buttons, %d bytes", n, len(at["text"].(string)))
	}
}
